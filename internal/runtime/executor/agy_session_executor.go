package executor

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/agentlogin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/thinking"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
	log "github.com/sirupsen/logrus"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	// AgyHostProvider identifies the host-backed persistent agy session executor.
	AgyHostProvider = "agy-host"
	// AgyHostAuthID is the synthetic runtime auth ID for the host agy session bridge.
	AgyHostAuthID = "agy-host"

	agyModelPrefix                = "agy/"
	agyDefaultMode                = "auto"
	agyDefaultEffort              = "high"
	agySessionTitlePref           = "hub-sess:"
	agyMaxSeedBytes               = 110_000
	agyMaxTurnAttachments         = 20
	agyMaxTurnAttachmentBytes     = 48 << 20
	agyMaxToolProgressTargetRunes = 140
	agyCancelTimeout              = 5 * time.Second
	agyHelperControlWait          = 10 * time.Second
)

var (
	agyCWDPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)current working directory:\s*['"]([^'"\r\n]+)['"]`),
		regexp.MustCompile(`(?i)primary working directory:\s*([^\r\n]+)`),
		regexp.MustCompile(`(?i)(?:^|\n)\s*working directory:\s*([^\r\n]+)`),
		regexp.MustCompile(`(?i)(?:^|\n)\s*cwd:\s*['"]?(/[^\s'"\r\n]+)['"]?`),
	}
)

type agySessionBinding struct {
	sessionID     string
	cwd           string
	turns         int
	lastUsed      time.Time
	stagedDigests map[string]struct{}
}

// AgySessionExecutor serves agy/* models on /v1/messages and /v1/chat/completions by
// routing each client session to a persistent native agy terminal-agent session on
// cliproxy-agent-login (/agy/sessions). Unmodified agy runs with its own tools and
// --mode auto + --dangerously-skip-permissions while keeping its native --conversation
// prompt cache warm across follow-up turns.
type AgySessionExecutor struct {
	cfg        *config.Config
	socketPath string
	baseURL    string
	httpClient *http.Client

	mu       sync.Mutex
	bindings map[string]*agySessionBinding
}

// NewAgySessionExecutor constructs an AgySessionExecutor targeting socketPath.
func NewAgySessionExecutor(cfg *config.Config, socketPath string) *AgySessionExecutor {
	return &AgySessionExecutor{
		cfg:        cfg,
		socketPath: strings.TrimSpace(socketPath),
		baseURL:    "http://agent-login",
		bindings:   make(map[string]*agySessionBinding),
	}
}

// Identifier implements cliproxyauth.ProviderExecutor.
func (e *AgySessionExecutor) Identifier() string {
	return AgyHostProvider
}

// UsesConfig reports whether the executor is already bound to cfg.
func (e *AgySessionExecutor) UsesConfig(cfg *config.Config) bool {
	return e != nil && e.cfg == cfg
}

// SetConfig updates the active config snapshot without dropping live session bindings.
func (e *AgySessionExecutor) SetConfig(cfg *config.Config) {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.cfg = cfg
	e.mu.Unlock()
}

func (e *AgySessionExecutor) currentConfig() *config.Config {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	cfg := e.cfg
	e.mu.Unlock()
	return cfg
}

func (e *AgySessionExecutor) resolveSocket(auth *cliproxyauth.Auth) string {
	if auth != nil && auth.Attributes != nil {
		if sock := strings.TrimSpace(auth.Attributes["socket_path"]); sock != "" {
			return sock
		}
	}
	if e != nil {
		return strings.TrimSpace(e.socketPath)
	}
	return ""
}

func (e *AgySessionExecutor) helperClient(auth *cliproxyauth.Auth) (*http.Client, string, error) {
	if e != nil && e.httpClient != nil {
		base := strings.TrimRight(strings.TrimSpace(e.baseURL), "/")
		if base == "" {
			base = "http://agent-login"
		}
		return e.httpClient, base, nil
	}
	socket := e.resolveSocket(auth)
	if socket == "" {
		return nil, "", statusErr{code: http.StatusServiceUnavailable, msg: "host agy helper socket is not configured"}
	}
	base := "http://agent-login"
	if e != nil && strings.TrimSpace(e.baseURL) != "" {
		base = strings.TrimRight(strings.TrimSpace(e.baseURL), "/")
	}
	return agentlogin.Client(socket), base, nil
}

// Refresh is a no-op because the host agy CLI owns its own Google OAuth login.
func (e *AgySessionExecutor) Refresh(_ context.Context, auth *cliproxyauth.Auth) (*cliproxyauth.Auth, error) {
	return auth, nil
}

// HttpRequest forwards a raw HTTP request to the host agent-login helper.
func (e *AgySessionExecutor) HttpRequest(ctx context.Context, auth *cliproxyauth.Auth, req *http.Request) (*http.Response, error) {
	if req == nil {
		return nil, fmt.Errorf("agy session executor: request is nil")
	}
	if ctx == nil {
		ctx = req.Context()
	}
	client, _, errClient := e.helperClient(auth)
	if errClient != nil {
		return nil, errClient
	}
	return client.Do(req.WithContext(ctx))
}

// CountTokens estimates input tokens locally using the OpenAI chat tokenizer.
func (e *AgySessionExecutor) CountTokens(ctx context.Context, _ *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	cfg := e.currentConfig()
	baseModel := thinking.ParseSuffix(req.Model).ModelName
	from := opts.SourceFormat
	responseFormat := cliproxyexecutor.ResponseFormatOrSource(opts)
	to := sdktranslator.FromString("openai")

	translated, updatesChanged, errTranslate := helps.TranslateRequestWithAPIKeyModelCompatibilityAndUpdateIntent(
		ctx, opts.Headers, cfg, from, to, baseModel, req.Payload, false, false,
	)
	if errTranslate != nil {
		return cliproxyexecutor.Response{}, errTranslate
	}
	originalTranslated := append([]byte(nil), translated...)
	if len(opts.OriginalRequest) > 0 {
		originalTranslated, _, _ = helps.TranslateRequestWithAPIKeyModelCompatibilityAndUpdateIntent(
			ctx, opts.Headers, cfg, from, to, baseModel, opts.OriginalRequest, false, false,
		)
	}
	translated, errThink := helps.ApplyRequestThinking(translated, req, opts, from.String(), to.String(), e.Identifier(), updatesChanged)
	if errThink != nil {
		return cliproxyexecutor.Response{}, errThink
	}
	translated = helps.NewPayloadFinalizer(cfg, e.Identifier(), baseModel, to.String(), "", originalTranslated, req, opts)(translated)

	enc, errTok := helps.TokenizerForModel(stripAgyModelPrefix(baseModel))
	if errTok != nil {
		return cliproxyexecutor.Response{}, fmt.Errorf("agy session executor: tokenizer init failed: %w", errTok)
	}
	count, errCount := helps.CountOpenAIChatTokens(enc, translated)
	if errCount != nil {
		return cliproxyexecutor.Response{}, fmt.Errorf("agy session executor: token counting failed: %w", errCount)
	}
	usageJSON := helps.BuildOpenAIUsageJSON(count)
	translatedUsage := sdktranslator.TranslateTokenCount(ctx, to, responseFormat, count, usageJSON)
	return cliproxyexecutor.Response{Payload: translatedUsage}, nil
}

type agyPreparedRequest struct {
	baseModel      string
	nativeModel    string
	effort         string
	cwd            string
	clientSession  string
	titleTag       string
	ephemeral      bool
	translated     []byte
	from           sdktranslator.Format
	to             sdktranslator.Format
	responseFormat sdktranslator.Format
	messages       []agyChatMessage
	lastAssistant  int
}

type agyChatMessage struct {
	role        string
	text        string
	attachments []agentlogin.TurnAttachment
	toolCalls   []string
	toolCallID  string
	toolName    string
}

func (e *AgySessionExecutor) prepareRequest(ctx context.Context, req cliproxyexecutor.Request, opts cliproxyexecutor.Options, stream bool) (*agyPreparedRequest, error) {
	cfg := e.currentConfig()
	parsedModel := thinking.ParseSuffix(req.Model)
	baseModel := strings.TrimSpace(parsedModel.ModelName)
	if baseModel == "" {
		baseModel = strings.TrimSpace(req.Model)
	}
	nativeModel := stripAgyModelPrefix(baseModel)
	if nativeModel == "" {
		return nil, statusErr{code: http.StatusBadRequest, msg: "missing agy model name"}
	}

	from := opts.SourceFormat
	responseFormat := cliproxyexecutor.ResponseFormatOrSource(opts)
	to := sdktranslator.FromString("openai")

	originalPayload := req.Payload
	if len(opts.OriginalRequest) > 0 {
		originalPayload = opts.OriginalRequest
	}
	originalTranslated, translated, updatesChanged, errTranslate := helps.TranslateRequestPairWithAPIKeyModelCompatibilityAndUpdateIntent(
		ctx, opts.Headers, cfg, from, to, baseModel, originalPayload, req.Payload, stream, false,
	)
	if errTranslate != nil {
		return nil, errTranslate
	}
	originalTranslated = helps.SetStringIfDifferent(originalTranslated, "model", baseModel)
	translated = helps.SetStringIfDifferent(translated, "model", baseModel)

	translated, errThink := helps.ApplyRequestThinking(translated, req, opts, from.String(), to.String(), e.Identifier(), updatesChanged)
	if errThink != nil {
		return nil, errThink
	}

	requestedModel := helps.PayloadRequestedModel(opts, req.Model)
	requestPath := helps.PayloadRequestPath(opts)
	translated = helps.ApplyPayloadConfigWithRequest(cfg, baseModel, to.String(), from.String(), "", translated, originalTranslated, requestedModel, requestPath, opts.Headers)

	messages := parseOpenAIMessagesForAgy(translated)
	lastAssistant := -1
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].role == "assistant" {
			lastAssistant = i
			break
		}
	}

	effort := extractAgyEffort(parsedModel, translated, originalPayload, req.Payload)
	cwd := extractAgyCWD(opts.Headers, messages)
	clientSession := resolveAgySessionKey(ctx, messages, cwd)
	titleTag := agySessionTitleTag(clientSession)
	ephemeral := isEphemeralAgyRequest(messages)

	return &agyPreparedRequest{
		baseModel:      baseModel,
		nativeModel:    nativeModel,
		effort:         effort,
		cwd:            cwd,
		clientSession:  clientSession,
		titleTag:       titleTag,
		ephemeral:      ephemeral,
		translated:     translated,
		from:           from,
		to:             to,
		responseFormat: responseFormat,
		messages:       messages,
		lastAssistant:  lastAssistant,
	}, nil
}

// Execute runs a non-streaming turn on the persistent host agy session.
func (e *AgySessionExecutor) Execute(ctx context.Context, auth *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (resp cliproxyexecutor.Response, err error) {
	ctx = helps.EnsureSessionContext(ctx, opts, req.Payload)
	prepared, errPrep := e.prepareRequest(ctx, req, opts, false)
	if errPrep != nil {
		return resp, errPrep
	}

	reporter := helps.NewExecutorUsageReporter(ctx, e, prepared.baseModel, auth)
	defer reporter.TrackFailure(ctx, &err)
	reporter.SetTranslatedReasoningEffort(prepared.translated, prepared.to.String())

	client, baseURL, errClient := e.helperClient(auth)
	if errClient != nil {
		err = errClient
		return resp, err
	}

	sessionID, reused, stagedDigests, errSession := e.ensureSession(ctx, client, baseURL, prepared)
	if errSession != nil {
		err = errSession
		return resp, err
	}
	defer func() {
		if prepared.ephemeral && sessionID != "" {
			go e.deleteSessionAsync(client, baseURL, sessionID)
		}
	}()

	prompt, attachments := buildAgyPromptAndAttachments(prepared, reused, stagedDigests)
	turn, respSession, statusCode, errTurn := e.runNonStreamTurn(ctx, client, baseURL, sessionID, prepared.nativeModel, prepared.effort, prompt, attachments)
	if statusCode == http.StatusNotFound && reused {
		// Session was removed externally on the host helper; recreate and seed once.
		e.dropBinding(prepared.clientSession, sessionID)
		sessionID, _, errSession = e.createAndBindSession(ctx, client, baseURL, prepared)
		if errSession != nil {
			err = errSession
			return resp, err
		}
		prompt, attachments = buildAgyPromptAndAttachments(prepared, false, nil)
		turn, respSession, _, errTurn = e.runNonStreamTurn(ctx, client, baseURL, sessionID, prepared.nativeModel, prepared.effort, prompt, attachments)
	}
	if errTurn != nil {
		err = errTurn
		return resp, err
	}

	if !prepared.ephemeral {
		e.recordTurnSuccess(prepared.clientSession, sessionID, respSession, attachments)
	}

	clientUsage := selectClientReportedUsage(turn.Usage, turn.LastStepUsage)
	openAIBody := buildAgyOpenAICompletionJSON(req.Model, turn.Response, clientUsage)
	var param any
	out := sdktranslator.TranslateNonStream(ctx, prepared.to, prepared.responseFormat, req.Model, helps.ApplyPatchOriginalRequest(req, opts), prepared.translated, openAIBody, &param)
	if helps.ApplyPatchTranslationError(param) != nil || len(out) == 0 {
		err = statusErr{code: http.StatusBadGateway, msg: helps.ApplyPatchUpstreamErrorMessage}
		return cliproxyexecutor.Response{}, err
	}

	hubUsageBody := buildAgyOpenAICompletionJSON(req.Model, "", turn.Usage)
	reporter.Publish(ctx, helps.ParseOpenAIUsage(hubUsageBody))
	if prepared.responseFormat == sdktranslator.FormatOpenAIResponse {
		out = helps.EnsureResponsesUsageDetails(out)
	}
	return cliproxyexecutor.Response{Payload: out}, nil
}

// ExecuteStream streams a turn on the persistent host agy session and translates it
// into the caller's requested API format (Claude Messages, OpenAI Chat, Responses, etc.).
func (e *AgySessionExecutor) ExecuteStream(ctx context.Context, auth *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (_ *cliproxyexecutor.StreamResult, err error) {
	ctx = helps.EnsureSessionContext(ctx, opts, req.Payload)
	prepared, errPrep := e.prepareRequest(ctx, req, opts, true)
	if errPrep != nil {
		return nil, errPrep
	}

	reporter := helps.NewExecutorUsageReporter(ctx, e, prepared.baseModel, auth)
	defer reporter.TrackFailure(ctx, &err)
	reporter.SetTranslatedReasoningEffort(prepared.translated, prepared.to.String())

	client, baseURL, errClient := e.helperClient(auth)
	if errClient != nil {
		err = errClient
		return nil, err
	}

	sessionID, reused, stagedDigests, errSession := e.ensureSession(ctx, client, baseURL, prepared)
	if errSession != nil {
		err = errSession
		return nil, err
	}

	prompt, attachments := buildAgyPromptAndAttachments(prepared, reused, stagedDigests)
	httpResp, errOpen := e.openStreamTurn(ctx, client, baseURL, sessionID, prepared.nativeModel, prepared.effort, prompt, attachments)
	if errOpen != nil && reused {
		var se statusErr
		if errors.As(errOpen, &se) && se.code == http.StatusNotFound {
			e.dropBinding(prepared.clientSession, sessionID)
			sessionID, _, errSession = e.createAndBindSession(ctx, client, baseURL, prepared)
			if errSession != nil {
				err = errSession
				return nil, err
			}
			prompt, attachments = buildAgyPromptAndAttachments(prepared, false, nil)
			httpResp, errOpen = e.openStreamTurn(ctx, client, baseURL, sessionID, prepared.nativeModel, prepared.effort, prompt, attachments)
		}
	}
	if errOpen != nil {
		if prepared.ephemeral && sessionID != "" {
			go e.deleteSessionAsync(client, baseURL, sessionID)
		}
		err = errOpen
		return nil, err
	}

	claudeInputTokens := helps.NewClaudeInputTokenState(prepared.from, prepared.to, prepared.responseFormat, helps.ApplyPatchOriginalRequest(req, opts))
	out := make(chan cliproxyexecutor.StreamChunk)
	activeSessionID := sessionID
	sentAttachments := attachments

	go func() {
		defer close(out)
		defer func() {
			if prepared.ephemeral && activeSessionID != "" {
				e.deleteSessionAsync(client, baseURL, activeSessionID)
			}
		}()
		defer func() {
			if errClose := httpResp.Body.Close(); errClose != nil {
				log.Debugf("agy session executor: close stream body: %v", errClose)
			}
		}()

		cancelStop := make(chan struct{})
		defer close(cancelStop)
		go func() {
			select {
			case <-ctx.Done():
				e.cancelSessionAsync(client, baseURL, activeSessionID)
			case <-cancelStop:
				if ctx.Err() != nil {
					e.cancelSessionAsync(client, baseURL, activeSessionID)
				}
			}
		}()

		completionID := "chatcmpl-" + uuid.NewString()
		created := time.Now().Unix()
		var param any
		emittedText := false
		sentFinish := false
		var finalUsage agentlogin.Usage
		var lastStepUsage agentlogin.Usage
		lastStepIndex := -1
		hasLastStepIndex := false
		seenToolSteps := make(map[int]struct{})
		var completedSession *agentlogin.SessionSummary
		var streamErr error

		emitOpenAIFrame := func(payload []byte) bool {
			streamLine := append([]byte("data: "), payload...)
			chunks := helps.TranslateStreamWithClaudeInputTokens(
				ctx, prepared.to, prepared.responseFormat, req.Model,
				helps.ApplyPatchOriginalRequest(req, opts), prepared.translated,
				streamLine, &param, claudeInputTokens,
			)
			for i := range chunks {
				select {
				case out <- cliproxyexecutor.StreamChunk{Payload: chunks[i]}:
				case <-ctx.Done():
					return false
				}
			}
			return true
		}

		emitDone := func() bool {
			chunks := helps.TranslateStreamWithClaudeInputTokens(
				ctx, prepared.to, prepared.responseFormat, req.Model,
				helps.ApplyPatchOriginalRequest(req, opts), prepared.translated,
				[]byte("data: [DONE]"), &param, claudeInputTokens,
			)
			for i := range chunks {
				select {
				case out <- cliproxyexecutor.StreamChunk{Payload: chunks[i]}:
				case <-ctx.Done():
					return false
				}
			}
			return true
		}

		type ndjsonEvent struct {
			Event      string `json:"event"`
			Error      string `json:"error"`
			StepUpdate *struct {
				StepIndex *int              `json:"step_index"`
				State     string            `json:"state"`
				StepType  string            `json:"step_type"`
				TextDelta string            `json:"text_delta"`
				ToolName  string            `json:"tool_name"`
				ToolInfo  *agyStepToolInfo  `json:"tool_info"`
				Usage     *agentlogin.Usage `json:"usage"`
			} `json:"step_update"`
			Result *struct {
				Status   string           `json:"status"`
				Response string           `json:"response"`
				Error    string           `json:"error"`
				Usage    agentlogin.Usage `json:"usage"`
			} `json:"result"`
			Session *agentlogin.SessionSummary `json:"session"`
			Turn    *agentlogin.TurnRecord     `json:"turn"`
		}

		reader := bufio.NewReaderSize(httpResp.Body, 64*1024)
		for {
			line, errRead := reader.ReadBytes('\n')
			if len(line) > 0 {
				trimmed := bytes.TrimSpace(line)
				if len(trimmed) > 0 {
					var ev ndjsonEvent
					if json.Unmarshal(trimmed, &ev) == nil {
						switch ev.Event {
						case "step_update":
							if ev.StepUpdate != nil {
								if ev.StepUpdate.Usage != nil && (ev.StepUpdate.Usage.InputTokens > 0 || ev.StepUpdate.Usage.CacheReadTokens > 0 || ev.StepUpdate.Usage.OutputTokens > 0) {
									if ev.StepUpdate.StepIndex != nil {
										idx := *ev.StepUpdate.StepIndex
										if !hasLastStepIndex || idx >= lastStepIndex {
											lastStepIndex = idx
											hasLastStepIndex = true
											lastStepUsage = *ev.StepUpdate.Usage
										}
									} else if !hasLastStepIndex {
										lastStepUsage = *ev.StepUpdate.Usage
									}
								}
								switch strings.ToLower(strings.TrimSpace(ev.StepUpdate.StepType)) {
								case "agent_response":
									if ev.StepUpdate.TextDelta != "" {
										emittedText = true
										chunk := buildAgyOpenAIChunkJSON(completionID, created, req.Model, ev.StepUpdate.TextDelta, "", "", nil)
										if !emitOpenAIFrame(chunk) {
											return
										}
									}
								case "thinking", "thought", "agent_thought", "reasoning":
									if ev.StepUpdate.TextDelta != "" {
										chunk := buildAgyOpenAIChunkJSON(completionID, created, req.Model, "", ev.StepUpdate.TextDelta, "", nil)
										if !emitOpenAIFrame(chunk) {
											return
										}
									}
								case "tool", "tool_call":
									state := strings.ToUpper(strings.TrimSpace(ev.StepUpdate.State))
									if state == "" || state == "ACTIVE" {
										if ev.StepUpdate.StepIndex != nil {
											if _, seen := seenToolSteps[*ev.StepUpdate.StepIndex]; seen {
												break
											}
										}
										if progressLine := formatAgyToolStepProgress(ev.StepUpdate.ToolName, ev.StepUpdate.ToolInfo); progressLine != "" {
											if ev.StepUpdate.StepIndex != nil {
												seenToolSteps[*ev.StepUpdate.StepIndex] = struct{}{}
											}
											chunk := buildAgyOpenAIChunkJSON(completionID, created, req.Model, "", progressLine, "", nil)
											if !emitOpenAIFrame(chunk) {
												return
											}
										}
									}
								}
							}
						case "error":
							msg := strings.TrimSpace(ev.Error)
							if msg == "" {
								msg = "agy turn failed"
							}
							streamErr = statusErr{code: http.StatusBadGateway, msg: msg}
						case "turn_complete":
							if ev.Session != nil {
								completedSession = ev.Session
							}
							if ev.Turn != nil {
								finalUsage = ev.Turn.Usage
								if ev.Turn.LastStepUsage.InputTokens > 0 || ev.Turn.LastStepUsage.CacheReadTokens > 0 {
									lastStepUsage = ev.Turn.LastStepUsage
								}
								if strings.EqualFold(ev.Turn.Status, "ERROR") || strings.EqualFold(ev.Turn.Status, "CANCELLED") {
									msg := strings.TrimSpace(ev.Turn.Error)
									if msg == "" {
										msg = "agy turn " + strings.ToLower(ev.Turn.Status)
									}
									streamErr = statusErr{code: http.StatusBadGateway, msg: msg}
									break
								}
								if !emittedText && ev.Turn.Response != "" {
									emittedText = true
									chunk := buildAgyOpenAIChunkJSON(completionID, created, req.Model, ev.Turn.Response, "", "", nil)
									if !emitOpenAIFrame(chunk) {
										return
									}
								}
								clientUsage := selectClientReportedUsage(finalUsage, lastStepUsage)
								finishChunk := buildAgyOpenAIChunkJSON(completionID, created, req.Model, "", "", "stop", &clientUsage)
								if !emitOpenAIFrame(finishChunk) {
									return
								}
								if !emitDone() {
									return
								}
								sentFinish = true
							}
						}
					}
				}
			}
			if streamErr != nil {
				break
			}
			if errRead != nil {
				if !errors.Is(errRead, io.EOF) {
					streamErr = errRead
				}
				break
			}
		}

		if streamErr != nil {
			reporter.PublishFailure(ctx, streamErr)
			select {
			case out <- cliproxyexecutor.StreamChunk{Err: streamErr}:
			case <-ctx.Done():
			}
			return
		}

		if ctx.Err() != nil {
			return
		}

		if !sentFinish {
			clientUsage := selectClientReportedUsage(finalUsage, lastStepUsage)
			finishChunk := buildAgyOpenAIChunkJSON(completionID, created, req.Model, "", "", "stop", &clientUsage)
			if !emitOpenAIFrame(finishChunk) {
				return
			}
			if !emitDone() {
				return
			}
		}

		if !prepared.ephemeral {
			e.recordTurnSuccess(prepared.clientSession, activeSessionID, completedSession, sentAttachments)
		}
		usagePayload := buildAgyOpenAICompletionJSON(req.Model, "", finalUsage)
		reporter.Publish(ctx, helps.ParseOpenAIUsage(usagePayload))
	}()

	headers := http.Header{"Content-Type": []string{"text/event-stream"}}
	return &cliproxyexecutor.StreamResult{Headers: headers, Chunks: out}, nil
}

func (e *AgySessionExecutor) ensureSession(ctx context.Context, client *http.Client, baseURL string, prepared *agyPreparedRequest) (string, bool, map[string]struct{}, error) {
	if prepared.ephemeral {
		id, reused, errCreate := e.createSession(ctx, client, baseURL, prepared, false)
		return id, reused, nil, errCreate
	}
	hasPriorAssistant := prepared.lastAssistant >= 0

	e.mu.Lock()
	existing := e.bindings[prepared.clientSession]
	var boundID string
	var boundTurns int
	var boundStaged map[string]struct{}
	if existing != nil {
		boundID = existing.sessionID
		boundTurns = existing.turns
		boundStaged = cloneDigestSet(existing.stagedDigests)
	}
	e.mu.Unlock()

	if boundID != "" {
		if !hasPriorAssistant && boundTurns > 0 {
			// Client started a brand-new conversation (no prior assistant turn) under the same
			// session header (e.g. /clear or compaction). Delete the superseded agy session and
			// start a fresh one rather than mixing history or leaving orphans on disk.
			e.dropBinding(prepared.clientSession, boundID)
			go e.deleteSessionAsync(client, baseURL, boundID)
		} else {
			return boundID, true, boundStaged, nil
		}
	}

	// Across hub container restarts/deploys, recover the existing persistent session on
	// cliproxy-agent-login by matching the deterministic title tag if the client already has
	// prior assistant turns.
	if hasPriorAssistant {
		if recovered, ok := e.findSessionByTitle(ctx, client, baseURL, prepared.titleTag); ok {
			staged := digestSetFromSlice(recovered.StagedAttachmentDigests)
			turns := recovered.TurnsCount
			if turns < 1 {
				turns = 1
			}
			e.mu.Lock()
			e.bindings[prepared.clientSession] = &agySessionBinding{
				sessionID:     recovered.ID,
				cwd:           prepared.cwd,
				turns:         turns,
				lastUsed:      time.Now(),
				stagedDigests: staged,
			}
			snapshot := cloneDigestSet(staged)
			e.mu.Unlock()
			return recovered.ID, true, snapshot, nil
		}
	}

	id, reused, errCreate := e.createAndBindSession(ctx, client, baseURL, prepared)
	return id, reused, nil, errCreate
}

func (e *AgySessionExecutor) createAndBindSession(ctx context.Context, client *http.Client, baseURL string, prepared *agyPreparedRequest) (string, bool, error) {
	return e.createSession(ctx, client, baseURL, prepared, true)
}

func (e *AgySessionExecutor) createSession(ctx context.Context, client *http.Client, baseURL string, prepared *agyPreparedRequest, bind bool) (string, bool, error) {
	title := prepared.titleTag
	if prepared.ephemeral {
		title = agySessionTitlePref + "ephemeral"
	}
	id, status, errMsg, errCreate := e.postCreateSession(ctx, client, baseURL, title, prepared.nativeModel, prepared.effort, prepared.cwd)
	if errCreate != nil && status == http.StatusBadRequest && prepared.cwd != "" {
		// Remote machine cwd doesn't exist on the hub host (or is outside allowed roots):
		// transparently fall back to a managed scratch workspace on the hub host.
		log.Debugf("agy session executor: host cwd %q rejected (%s); falling back to managed workspace", prepared.cwd, errMsg)
		id, status, errMsg, errCreate = e.postCreateSession(ctx, client, baseURL, title, prepared.nativeModel, prepared.effort, "")
	}
	if errCreate != nil {
		if status == 0 {
			status = http.StatusBadGateway
		}
		if errMsg == "" {
			errMsg = errCreate.Error()
		}
		return "", false, statusErr{code: status, msg: "agy session create: " + errMsg}
	}

	if bind {
		e.mu.Lock()
		e.bindings[prepared.clientSession] = &agySessionBinding{
			sessionID: id,
			cwd:       prepared.cwd,
			turns:     0,
			lastUsed:  time.Now(),
		}
		e.mu.Unlock()
	}
	return id, false, nil
}

func (e *AgySessionExecutor) postCreateSession(ctx context.Context, client *http.Client, baseURL, title, model, effort, cwd string) (string, int, string, error) {
	payload := map[string]any{
		"title":  title,
		"model":  model,
		"effort": effort,
		"mode":   agyDefaultMode,
	}
	if cwd != "" {
		payload["cwd"] = cwd
	}
	raw, errMarshal := json.Marshal(payload)
	if errMarshal != nil {
		return "", 0, "", errMarshal
	}
	reqCtx, cancel := context.WithTimeout(ctx, agyHelperControlWait)
	defer cancel()
	httpReq, errReq := http.NewRequestWithContext(reqCtx, http.MethodPost, baseURL+"/agy/sessions", bytes.NewReader(raw))
	if errReq != nil {
		return "", 0, "", errReq
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpResp, errDo := client.Do(httpReq)
	if errDo != nil {
		return "", http.StatusBadGateway, errDo.Error(), errDo
	}
	defer func() {
		if errClose := httpResp.Body.Close(); errClose != nil {
			log.Debugf("agy session executor: close create response: %v", errClose)
		}
	}()
	body, _ := io.ReadAll(io.LimitReader(httpResp.Body, 1<<20))
	if httpResp.StatusCode < 200 || httpResp.StatusCode >= 300 {
		msg := extractHelperError(body, httpResp.Status)
		return "", httpResp.StatusCode, msg, errors.New(msg)
	}
	var parsed struct {
		Session agentlogin.SessionDetail `json:"session"`
	}
	if errUnmarshal := json.Unmarshal(body, &parsed); errUnmarshal != nil || strings.TrimSpace(parsed.Session.ID) == "" {
		return "", http.StatusBadGateway, "invalid session response from agent helper", fmt.Errorf("invalid create session response")
	}
	return parsed.Session.ID, httpResp.StatusCode, "", nil
}

func (e *AgySessionExecutor) findSessionByTitle(ctx context.Context, client *http.Client, baseURL, titleTag string) (agentlogin.SessionSummary, bool) {
	if titleTag == "" {
		return agentlogin.SessionSummary{}, false
	}
	reqCtx, cancel := context.WithTimeout(ctx, agyHelperControlWait)
	defer cancel()
	httpReq, errReq := http.NewRequestWithContext(reqCtx, http.MethodGet, baseURL+"/agy/sessions", nil)
	if errReq != nil {
		return agentlogin.SessionSummary{}, false
	}
	httpResp, errDo := client.Do(httpReq)
	if errDo != nil {
		return agentlogin.SessionSummary{}, false
	}
	defer func() {
		if errClose := httpResp.Body.Close(); errClose != nil {
			log.Debugf("agy session executor: close list sessions response: %v", errClose)
		}
	}()
	if httpResp.StatusCode != http.StatusOK {
		return agentlogin.SessionSummary{}, false
	}
	var parsed struct {
		Sessions []agentlogin.SessionSummary `json:"sessions"`
	}
	if errDecode := json.NewDecoder(io.LimitReader(httpResp.Body, 4<<20)).Decode(&parsed); errDecode != nil {
		return agentlogin.SessionSummary{}, false
	}
	// Sessions are returned newest-first by agentlogin; pick the first matching active session
	// that has already completed at least one turn.
	for _, s := range parsed.Sessions {
		if s.Title == titleTag && s.TurnsCount > 0 && strings.TrimSpace(s.ID) != "" {
			return s, true
		}
	}
	return agentlogin.SessionSummary{}, false
}

func (e *AgySessionExecutor) runNonStreamTurn(ctx context.Context, client *http.Client, baseURL, sessionID, model, effort, prompt string, attachments []agentlogin.TurnAttachment) (agentlogin.TurnRecord, *agentlogin.SessionSummary, int, error) {
	payload := map[string]any{
		"prompt": prompt,
		"model":  model,
		"effort": effort,
		"mode":   agyDefaultMode,
		"stream": false,
	}
	if len(attachments) > 0 {
		payload["attachments"] = attachments
	}
	raw, errMarshal := json.Marshal(payload)
	if errMarshal != nil {
		return agentlogin.TurnRecord{}, nil, 0, errMarshal
	}
	httpReq, errReq := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/agy/sessions/"+url.PathEscape(sessionID)+"/turns", bytes.NewReader(raw))
	if errReq != nil {
		return agentlogin.TurnRecord{}, nil, 0, errReq
	}
	httpReq.Header.Set("Content-Type", "application/json")

	cancelStop := make(chan struct{})
	defer close(cancelStop)
	go func() {
		select {
		case <-ctx.Done():
			e.cancelSessionAsync(client, baseURL, sessionID)
		case <-cancelStop:
			if ctx.Err() != nil {
				e.cancelSessionAsync(client, baseURL, sessionID)
			}
		}
	}()

	httpResp, errDo := client.Do(httpReq)
	if errDo != nil {
		return agentlogin.TurnRecord{}, nil, http.StatusBadGateway, statusErr{code: http.StatusBadGateway, msg: "agy turn request failed: " + errDo.Error()}
	}
	defer func() {
		if errClose := httpResp.Body.Close(); errClose != nil {
			log.Debugf("agy session executor: close turn response: %v", errClose)
		}
	}()
	body, errRead := io.ReadAll(io.LimitReader(httpResp.Body, 16<<20))
	if errRead != nil {
		return agentlogin.TurnRecord{}, nil, httpResp.StatusCode, errRead
	}
	if httpResp.StatusCode < 200 || httpResp.StatusCode >= 300 {
		msg := extractHelperError(body, httpResp.Status)
		return agentlogin.TurnRecord{}, nil, httpResp.StatusCode, statusErr{code: httpResp.StatusCode, msg: msg}
	}
	var parsed struct {
		Session *agentlogin.SessionSummary `json:"session"`
		Turn    agentlogin.TurnRecord      `json:"turn"`
	}
	if errUnmarshal := json.Unmarshal(body, &parsed); errUnmarshal != nil {
		return agentlogin.TurnRecord{}, nil, http.StatusBadGateway, statusErr{code: http.StatusBadGateway, msg: "invalid turn response from agent helper"}
	}
	if strings.EqualFold(parsed.Turn.Status, "ERROR") || strings.EqualFold(parsed.Turn.Status, "CANCELLED") {
		msg := strings.TrimSpace(parsed.Turn.Error)
		if msg == "" {
			msg = "agy turn " + strings.ToLower(parsed.Turn.Status)
		}
		return parsed.Turn, parsed.Session, http.StatusBadGateway, statusErr{code: http.StatusBadGateway, msg: msg}
	}
	return parsed.Turn, parsed.Session, httpResp.StatusCode, nil
}

func (e *AgySessionExecutor) openStreamTurn(ctx context.Context, client *http.Client, baseURL, sessionID, model, effort, prompt string, attachments []agentlogin.TurnAttachment) (*http.Response, error) {
	payload := map[string]any{
		"prompt": prompt,
		"model":  model,
		"effort": effort,
		"mode":   agyDefaultMode,
		"stream": true,
	}
	if len(attachments) > 0 {
		payload["attachments"] = attachments
	}
	raw, errMarshal := json.Marshal(payload)
	if errMarshal != nil {
		return nil, errMarshal
	}
	httpReq, errReq := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/agy/sessions/"+url.PathEscape(sessionID)+"/turns", bytes.NewReader(raw))
	if errReq != nil {
		return nil, errReq
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpResp, errDo := client.Do(httpReq)
	if errDo != nil {
		return nil, statusErr{code: http.StatusBadGateway, msg: "agy stream turn failed: " + errDo.Error()}
	}
	if httpResp.StatusCode < 200 || httpResp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(httpResp.Body, 1<<20))
		if errClose := httpResp.Body.Close(); errClose != nil {
			log.Debugf("agy session executor: close error stream response: %v", errClose)
		}
		msg := extractHelperError(body, httpResp.Status)
		return nil, statusErr{code: httpResp.StatusCode, msg: msg}
	}
	return httpResp, nil
}

func (e *AgySessionExecutor) cancelSessionAsync(client *http.Client, baseURL, sessionID string) {
	if client == nil || sessionID == "" {
		return
	}
	cancelCtx, cancel := context.WithTimeout(context.Background(), agyCancelTimeout)
	defer cancel()
	req, errReq := http.NewRequestWithContext(cancelCtx, http.MethodPost, baseURL+"/agy/sessions/"+url.PathEscape(sessionID)+"/cancel", nil)
	if errReq != nil {
		return
	}
	resp, errDo := client.Do(req)
	if errDo != nil {
		return
	}
	if errClose := resp.Body.Close(); errClose != nil {
		log.Debugf("agy session executor: close cancel response: %v", errClose)
	}
}

func (e *AgySessionExecutor) deleteSessionAsync(client *http.Client, baseURL, sessionID string) {
	if client == nil || sessionID == "" {
		return
	}
	delCtx, cancel := context.WithTimeout(context.Background(), agyCancelTimeout)
	defer cancel()
	req, errReq := http.NewRequestWithContext(delCtx, http.MethodDelete, baseURL+"/agy/sessions/"+url.PathEscape(sessionID), nil)
	if errReq != nil {
		return
	}
	resp, errDo := client.Do(req)
	if errDo != nil {
		return
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	if errClose := resp.Body.Close(); errClose != nil {
		log.Debugf("agy session executor: close delete response: %v", errClose)
	}
}

func (e *AgySessionExecutor) recordTurnSuccess(clientSession, sessionID string, helperSession *agentlogin.SessionSummary, sentAttachments []agentlogin.TurnAttachment) {
	sentDigests := make([]string, 0, len(sentAttachments))
	for _, att := range sentAttachments {
		if digest, errDigest := agentlogin.TurnAttachmentDigest(att); errDigest == nil && digest != "" {
			sentDigests = append(sentDigests, digest)
		}
	}

	e.mu.Lock()
	if b, ok := e.bindings[clientSession]; ok && b.sessionID == sessionID {
		b.turns++
		b.lastUsed = time.Now()
		if len(sentDigests) > 0 || (helperSession != nil && len(helperSession.StagedAttachmentDigests) > 0) {
			if b.stagedDigests == nil {
				b.stagedDigests = make(map[string]struct{})
			}
			for _, d := range sentDigests {
				b.stagedDigests[d] = struct{}{}
			}
			if helperSession != nil {
				for _, d := range helperSession.StagedAttachmentDigests {
					if trimmed := strings.TrimSpace(d); trimmed != "" {
						b.stagedDigests[trimmed] = struct{}{}
					}
				}
			}
		}
	}
	e.mu.Unlock()
}

func digestSetFromSlice(digests []string) map[string]struct{} {
	if len(digests) == 0 {
		return nil
	}
	out := make(map[string]struct{}, len(digests))
	for _, d := range digests {
		if trimmed := strings.TrimSpace(d); trimmed != "" {
			out[trimmed] = struct{}{}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func cloneDigestSet(src map[string]struct{}) map[string]struct{} {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]struct{}, len(src))
	for d := range src {
		out[d] = struct{}{}
	}
	return out
}

func (e *AgySessionExecutor) dropBinding(clientSession, sessionID string) {
	e.mu.Lock()
	if b, ok := e.bindings[clientSession]; ok && (sessionID == "" || b.sessionID == sessionID) {
		delete(e.bindings, clientSession)
	}
	e.mu.Unlock()
}

func stripAgyModelPrefix(model string) string {
	m := strings.TrimSpace(model)
	if strings.HasPrefix(strings.ToLower(m), agyModelPrefix) {
		return strings.TrimSpace(m[len(agyModelPrefix):])
	}
	return m
}

func parseOpenAIMessagesForAgy(payload []byte) []agyChatMessage {
	msgsNode := gjson.GetBytes(payload, "messages")
	if !msgsNode.Exists() || !msgsNode.IsArray() {
		return nil
	}
	rawMsgs := msgsNode.Array()
	out := make([]agyChatMessage, 0, len(rawMsgs))
	nextAttID := 0
	for _, m := range rawMsgs {
		role := strings.ToLower(strings.TrimSpace(m.Get("role").String()))
		if role == "" {
			continue
		}
		text, attachments := extractOpenAIMessageParts(m.Get("content"), &nextAttID)
		item := agyChatMessage{
			role:        role,
			text:        text,
			attachments: attachments,
			toolCallID:  strings.TrimSpace(m.Get("tool_call_id").String()),
			toolName:    strings.TrimSpace(m.Get("name").String()),
		}
		if tc := m.Get("tool_calls"); tc.Exists() && tc.IsArray() {
			for _, call := range tc.Array() {
				name := strings.TrimSpace(call.Get("function.name").String())
				args := strings.TrimSpace(call.Get("function.arguments").String())
				if name != "" {
					if len(args) > 512 {
						args = args[:512] + "..."
					}
					item.toolCalls = append(item.toolCalls, fmt.Sprintf("%s(%s)", name, args))
				}
			}
		}
		out = append(out, item)
	}
	return out
}

func extractOpenAIMessageParts(content gjson.Result, nextAttID *int) (string, []agentlogin.TurnAttachment) {
	if !content.Exists() || content.Type == gjson.Null {
		return "", nil
	}
	if content.Type == gjson.String {
		return content.String(), nil
	}
	if !content.IsArray() {
		return content.Raw, nil
	}
	var sb strings.Builder
	var attachments []agentlogin.TurnAttachment
	appendLine := func(s string) {
		if s == "" {
			return
		}
		if sb.Len() > 0 {
			sb.WriteString("\n")
		}
		sb.WriteString(s)
	}
	addAttachment := func(filename, mediaType, dataBase64 string) {
		*nextAttID++
		id := fmt.Sprintf("att_%d", *nextAttID)
		attachments = append(attachments, agentlogin.TurnAttachment{
			ID:         id,
			Filename:   strings.TrimSpace(filename),
			MediaType:  strings.TrimSpace(mediaType),
			DataBase64: strings.TrimSpace(dataBase64),
		})
		appendLine(agentlogin.AttachmentPlaceholder(id))
	}

	for _, part := range content.Array() {
		pType := strings.ToLower(strings.TrimSpace(part.Get("type").String()))
		switch pType {
		case "text", "input_text", "output_text", "":
			appendLine(part.Get("text").String())

		case "image_url", "image", "input_image":
			rawURL, filename, mediaType, b64 := extractAgyImageOrVideoPart(part, "image_url")
			switch {
			case b64 != "":
				addAttachment(filename, mediaType, b64)
			case rawURL != "":
				appendLine("[Attached image URL: " + rawURL + "]")
			default:
				appendLine("[image attachment unavailable]")
			}

		case "video_url", "video", "input_video":
			rawURL, filename, mediaType, b64 := extractAgyImageOrVideoPart(part, "video_url")
			switch {
			case b64 != "":
				addAttachment(filename, mediaType, b64)
			case rawURL != "":
				appendLine("[Attached video URL: " + rawURL + "]")
			default:
				appendLine("[video attachment unavailable]")
			}

		case "input_audio", "audio":
			rawURL, filename, mediaType, b64 := extractAgyAudioPart(part)
			switch {
			case b64 != "":
				addAttachment(filename, mediaType, b64)
			case rawURL != "":
				appendLine("[Attached audio URL: " + rawURL + "]")
			default:
				appendLine("[audio attachment unavailable]")
			}

		case "file", "input_file", "document":
			rawURL, filename, mediaType, b64, inlineText := extractAgyFilePart(part)
			switch {
			case inlineText != "":
				if filename != "" {
					appendLine(fmt.Sprintf("[Attached document %s]:\n%s", filename, inlineText))
				} else {
					appendLine(inlineText)
				}
			case b64 != "":
				addAttachment(filename, mediaType, b64)
			case rawURL != "":
				if filename != "" {
					appendLine(fmt.Sprintf("[Attached file (%s) URL: %s]", filename, rawURL))
				} else {
					appendLine("[Attached file URL: " + rawURL + "]")
				}
			default:
				appendLine("[file attachment unavailable]")
			}
		}
	}
	return sb.String(), attachments
}

func extractAgyImageOrVideoPart(part gjson.Result, nestedKey string) (rawURL, filename, mediaType, dataBase64 string) {
	filename = firstNonEmptyAgy(part.Get("filename").String(), part.Get("name").String())
	if nested := part.Get(nestedKey); nested.Exists() {
		if nested.Type == gjson.String {
			rawURL = strings.TrimSpace(nested.String())
		} else {
			rawURL = strings.TrimSpace(nested.Get("url").String())
		}
	}
	if rawURL == "" {
		rawURL = strings.TrimSpace(part.Get("url").String())
	}
	if rawURL != "" {
		if mt, b64, ok := parseDataURLToBase64(rawURL, ""); ok {
			return "", filename, mt, b64
		}
		return rawURL, filename, "", ""
	}
	if source := part.Get("source"); source.Exists() {
		switch strings.ToLower(strings.TrimSpace(source.Get("type").String())) {
		case "base64":
			data := strings.TrimSpace(source.Get("data").String())
			if data != "" {
				return "", filename, strings.TrimSpace(source.Get("media_type").String()), data
			}
		case "url":
			if u := strings.TrimSpace(source.Get("url").String()); u != "" {
				if mt, b64, ok := parseDataURLToBase64(u, ""); ok {
					return "", filename, mt, b64
				}
				return u, filename, "", ""
			}
		}
	}
	return "", filename, "", ""
}

func extractAgyAudioPart(part gjson.Result) (rawURL, filename, mediaType, dataBase64 string) {
	filename = firstNonEmptyAgy(part.Get("filename").String(), part.Get("name").String())
	audioNode := part.Get("input_audio")
	if !audioNode.Exists() {
		audioNode = part.Get("audio")
	}
	format := strings.TrimSpace(firstNonEmptyAgy(audioNode.Get("format").String(), part.Get("format").String()))
	mediaType = agyAudioMediaTypeFromFormat(format)
	data := strings.TrimSpace(firstNonEmptyAgy(audioNode.Get("data").String(), part.Get("data").String()))
	if data != "" {
		if mt, b64, ok := parseDataURLToBase64(data, mediaType); ok {
			return "", filename, mt, b64
		}
		return "", filename, mediaType, data
	}
	u := strings.TrimSpace(firstNonEmptyAgy(
		part.Get("audio_url.url").String(),
		part.Get("audio_url").String(),
		audioNode.Get("url").String(),
		part.Get("url").String(),
	))
	if u != "" {
		if mt, b64, ok := parseDataURLToBase64(u, mediaType); ok {
			return "", filename, mt, b64
		}
		return u, filename, mediaType, ""
	}
	return "", filename, mediaType, ""
}

func extractAgyFilePart(part gjson.Result) (rawURL, filename, mediaType, dataBase64, inlineText string) {
	fileNode := part.Get("file")
	filename = strings.TrimSpace(firstNonEmptyAgy(
		fileNode.Get("filename").String(),
		part.Get("filename").String(),
		part.Get("title").String(),
		fileNode.Get("name").String(),
	))
	fileData := strings.TrimSpace(firstNonEmptyAgy(
		fileNode.Get("file_data").String(),
		part.Get("file_data").String(),
	))
	if fileData != "" {
		if mt, b64, ok := parseDataURLToBase64(fileData, ""); ok {
			return "", filename, mt, b64, ""
		}
		return "", filename, strings.TrimSpace(firstNonEmptyAgy(fileNode.Get("mime_type").String(), part.Get("mime_type").String())), fileData, ""
	}
	if source := part.Get("source"); source.Exists() {
		switch strings.ToLower(strings.TrimSpace(source.Get("type").String())) {
		case "base64":
			if data := strings.TrimSpace(source.Get("data").String()); data != "" {
				return "", filename, strings.TrimSpace(source.Get("media_type").String()), data, ""
			}
		case "text":
			if data := source.Get("data").String(); data != "" {
				return "", filename, strings.TrimSpace(source.Get("media_type").String()), "", data
			}
		case "url":
			if u := strings.TrimSpace(source.Get("url").String()); u != "" {
				if mt, b64, ok := parseDataURLToBase64(u, ""); ok {
					return "", filename, mt, b64, ""
				}
				return u, filename, "", "", ""
			}
		}
	}
	fileURL := strings.TrimSpace(firstNonEmptyAgy(
		fileNode.Get("file_url").String(),
		part.Get("file_url").String(),
		fileNode.Get("url").String(),
		part.Get("url").String(),
	))
	if fileURL != "" {
		if mt, b64, ok := parseDataURLToBase64(fileURL, ""); ok {
			return "", filename, mt, b64, ""
		}
		return fileURL, filename, "", "", ""
	}
	return "", filename, "", "", ""
}

func parseDataURLToBase64(rawURL, fallbackMediaType string) (mediaType, dataBase64 string, ok bool) {
	trimmed := strings.TrimSpace(rawURL)
	if len(trimmed) < 5 || !strings.EqualFold(trimmed[:5], "data:") {
		return "", "", false
	}
	rest := trimmed[5:]
	comma := strings.IndexByte(rest, ',')
	if comma < 0 {
		return "", "", false
	}
	meta := rest[:comma]
	payload := rest[comma+1:]
	isBase64 := false
	parts := strings.Split(meta, ";")
	if len(parts) > 0 {
		mediaType = strings.TrimSpace(parts[0])
		for _, p := range parts[1:] {
			if strings.EqualFold(strings.TrimSpace(p), "base64") {
				isBase64 = true
			}
		}
	}
	if mediaType == "" {
		mediaType = fallbackMediaType
	}
	if isBase64 {
		dataBase64 = strings.TrimSpace(payload)
		return mediaType, dataBase64, dataBase64 != ""
	}
	decoded, errUnescape := url.PathUnescape(payload)
	if errUnescape != nil {
		decoded = payload
	}
	if decoded == "" {
		return "", "", false
	}
	return mediaType, base64.StdEncoding.EncodeToString([]byte(decoded)), true
}

func agyAudioMediaTypeFromFormat(format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "mp3", "mpeg":
		return "audio/mpeg"
	case "wav", "wave":
		return "audio/wav"
	case "ogg":
		return "audio/ogg"
	case "opus":
		return "audio/opus"
	case "flac":
		return "audio/flac"
	case "aac":
		return "audio/aac"
	case "m4a", "mp4":
		return "audio/mp4"
	case "webm":
		return "audio/webm"
	default:
		if strings.Contains(format, "/") {
			return strings.ToLower(strings.TrimSpace(format))
		}
		return "audio/wav"
	}
}

func firstNonEmptyAgy(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func extractAgyEffort(parsed thinking.SuffixResult, translated, originalPayload, reqPayload []byte) string {
	if parsed.HasSuffix {
		if norm := normalizeAgyEffort(parsed.RawSuffix); norm != "" {
			return norm
		}
	}
	candidates := []string{
		gjson.GetBytes(translated, "reasoning_effort").String(),
		gjson.GetBytes(translated, "reasoning.effort").String(),
		gjson.GetBytes(originalPayload, "output_config.effort").String(),
		gjson.GetBytes(originalPayload, "reasoning_effort").String(),
		gjson.GetBytes(originalPayload, "reasoning.effort").String(),
		gjson.GetBytes(reqPayload, "output_config.effort").String(),
		gjson.GetBytes(reqPayload, "reasoning_effort").String(),
		gjson.GetBytes(reqPayload, "reasoning.effort").String(),
	}
	for _, c := range candidates {
		if norm := normalizeAgyEffort(c); norm != "" {
			return norm
		}
	}
	for _, raw := range [][]byte{originalPayload, reqPayload, translated} {
		if budget := gjson.GetBytes(raw, "thinking.budget_tokens"); budget.Exists() && budget.Int() > 0 {
			return agyEffortFromBudget(budget.Int())
		}
	}
	return agyDefaultEffort
}

func normalizeAgyEffort(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "low", "minimal", "min":
		return "low"
	case "medium", "med":
		return "medium"
	case "high":
		return "high"
	case "xhigh", "very_high":
		return "xhigh"
	case "max":
		return "max"
	default:
		return ""
	}
}

func agyEffortFromBudget(budget int64) string {
	switch {
	case budget <= 2048:
		return "low"
	case budget <= 8192:
		return "medium"
	case budget <= 24576:
		return "high"
	default:
		return "xhigh"
	}
}

func extractAgyCWD(headers http.Header, messages []agyChatMessage) string {
	if headers != nil {
		if raw := strings.TrimSpace(headers.Get("X-Agy-Cwd")); raw != "" {
			if cleaned := cleanAbsoluteCWD(raw); cleaned != "" {
				return cleaned
			}
		}
	}
	// Prefer the most recent mention (e.g. latest user message <system-reminder> or system prompt).
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].text == "" {
			continue
		}
		for _, re := range agyCWDPatterns {
			if m := re.FindStringSubmatch(messages[i].text); len(m) >= 2 {
				if cleaned := cleanAbsoluteCWD(m[1]); cleaned != "" {
					return cleaned
				}
			}
		}
	}
	return ""
}

func cleanAbsoluteCWD(raw string) string {
	p := strings.TrimSpace(raw)
	p = strings.Trim(p, "\"'`.,;")
	if p == "" || strings.ContainsAny(p, "\r\n\x00") {
		return ""
	}
	if !strings.HasPrefix(p, "/") {
		return ""
	}
	cleaned := filepath.Clean(p)
	if cleaned == "/" || !path.IsAbs(cleaned) {
		return ""
	}
	return cleaned
}

func resolveAgySessionKey(ctx context.Context, messages []agyChatMessage, cwd string) string {
	if id := strings.TrimSpace(util.SessionIDFromContext(ctx)); id != "" {
		return "sid:" + id
	}
	// Stateless fallback: fingerprint cwd + first non-system user turn so follow-ups reuse
	// the same persistent agy session when no explicit session header is sent.
	h := sha256.New()
	h.Write([]byte(cwd))
	h.Write([]byte{0})
	for _, m := range messages {
		if m.role == "user" && (strings.TrimSpace(m.text) != "" || len(m.attachments) > 0) {
			h.Write([]byte(strings.TrimSpace(m.text)))
			for _, att := range m.attachments {
				h.Write([]byte{0})
				h.Write([]byte(att.MediaType))
				h.Write([]byte{0})
				sum := sha256.Sum256([]byte(att.DataBase64))
				h.Write(sum[:])
			}
			break
		}
	}
	return "anon:" + hex.EncodeToString(h.Sum(nil))[:24]
}

func agySessionTitleTag(sessionKey string) string {
	sum := sha256.Sum256([]byte(sessionKey))
	return agySessionTitlePref + hex.EncodeToString(sum[:])[:16]
}

// isEphemeralAgyRequest detects one-shot harness maintenance calls (such as OMP
// compaction/handoff summary turns) that should not create a retained persistent agy session.
func isEphemeralAgyRequest(messages []agyChatMessage) bool {
	var lastUser string
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].role == "user" && strings.TrimSpace(messages[i].text) != "" {
			lastUser = messages[i].text
			break
		}
	}
	if lastUser == "" {
		return false
	}
	if strings.Contains(lastUser, "Additional focus: Threshold-triggered maintenance:") {
		return true
	}
	if strings.Contains(lastUser, "</output>") &&
		strings.Contains(lastUser, "## Key Decisions") &&
		strings.Contains(lastUser, "## Next Steps") {
		return true
	}
	return false
}

// selectClientReportedUsage chooses the token usage reported back to API clients (OMP, Claude Code).
// A single agy turn can execute many internal tool-call steps, so turnUsage is the cumulative sum
// across every step (accurate for hub billing/stats, but inflated for a client's context window
// meter). Reporting lastStepUsage reflects the true context window occupancy at the end of the turn.
func selectClientReportedUsage(turnUsage, lastStepUsage agentlogin.Usage) agentlogin.Usage {
	if lastStepUsage.InputTokens <= 0 && lastStepUsage.CacheReadTokens <= 0 {
		return turnUsage
	}
	out := lastStepUsage
	if out.OutputTokens <= 0 {
		out.OutputTokens = turnUsage.OutputTokens
	}
	if out.ThinkingTokens <= 0 {
		out.ThinkingTokens = turnUsage.ThinkingTokens
	}
	if out.TotalTokens <= 0 {
		out.TotalTokens = out.InputTokens + out.CacheReadTokens + out.OutputTokens
	}
	return out
}

// buildAgyPromptAndAttachments builds the prompt and inline media attachments sent to agy:
//   - On an existing session (reused=true), sends only the new messages and attachments after
//     the last assistant message so agy continues its native --conversation trajectory with warm cache,
//     while recovering any prior-turn media attachments whose digests were never staged on this session.
//   - On a new session with prior assistant turns (e.g. switching models mid-session from
//     Opus to Neon), seeds a bounded summary of earlier turns plus the latest user request,
//     prioritizing current-turn attachments while retaining recent prior-turn media when budget allows.
//   - On a clean first turn, sends the user message(s) and their attachments directly.
func buildAgyPromptAndAttachments(prepared *agyPreparedRequest, reused bool, stagedDigests map[string]struct{}) (string, []agentlogin.TurnAttachment) {
	if prepared == nil || len(prepared.messages) == 0 {
		return "", nil
	}
	msgs := prepared.messages

	if reused && prepared.lastAssistant >= 0 {
		tail := msgs[prepared.lastAssistant+1:]
		prior := msgs[:prepared.lastAssistant+1]
		prompt := joinDeltaMessages(tail)
		if prompt != "" || hasAnyAgyAttachments(tail) || hasAnyAgyAttachments(prior) {
			prompt = truncateAgyPromptTail(prompt, agyMaxSeedBytes)
			tailAtts := selectAgyTurnAttachments(tail, nil, &prompt)
			recovered := selectUnstagedPriorAttachments(prior, tailAtts, stagedDigests)
			if len(recovered) > 0 {
				placeholders := make([]string, 0, len(recovered))
				for _, att := range recovered {
					placeholders = append(placeholders, agentlogin.AttachmentPlaceholder(att.ID))
				}
				note := "[Earlier attached media not previously staged: " + strings.Join(placeholders, ", ") + "]"
				if len(prompt)+len(note)+2 > agyMaxSeedBytes {
					prompt = truncateAgyPromptTail(prompt, max(agyMaxSeedBytes-len(note)-2, 0))
				}
				if prompt != "" {
					prompt += "\n\n" + note
				} else {
					prompt = note
				}
				atts := make([]agentlogin.TurnAttachment, 0, len(recovered)+len(tailAtts))
				atts = append(atts, recovered...)
				atts = append(atts, tailAtts...)
				return prompt, atts
			}
			if prompt != "" || len(tailAtts) > 0 {
				return prompt, tailAtts
			}
		}
	}

	if prepared.lastAssistant < 0 {
		var parts []string
		var userMsgs []agyChatMessage
		for _, m := range msgs {
			if m.role == "user" {
				userMsgs = append(userMsgs, m)
				if t := strings.TrimSpace(m.text); t != "" {
					parts = append(parts, t)
				}
			}
		}
		if len(parts) > 0 || hasAnyAgyAttachments(userMsgs) {
			prompt := truncateAgyPromptTail(strings.Join(parts, "\n\n"), agyMaxSeedBytes)
			atts := selectAgyTurnAttachments(userMsgs, nil, &prompt)
			return prompt, atts
		}
		prompt := truncateAgyPromptTail(joinDeltaMessages(msgs), agyMaxSeedBytes)
		atts := selectAgyTurnAttachments(msgs, nil, &prompt)
		return prompt, atts
	}

	// Brand new session mid-conversation (e.g. switched from another model):
	// include bounded prior history plus the trailing new turn.
	tailMsgs := msgs[prepared.lastAssistant+1:]
	priorMsgs := msgs[:prepared.lastAssistant+1]
	tail := joinDeltaMessages(tailMsgs)
	historyBudget := agyMaxSeedBytes - len(tail) - 512
	var priorLines []string
	if historyBudget > 1024 {
		used := 0
		for i := prepared.lastAssistant; i >= 0; i-- {
			m := msgs[i]
			if m.role == "system" {
				continue
			}
			line := formatHistoryLine(m)
			if line == "" {
				continue
			}
			if used+len(line)+2 > historyBudget {
				if used == 0 {
					line = line[len(line)-min(len(line), historyBudget):]
					priorLines = append(priorLines, line)
				}
				break
			}
			priorLines = append(priorLines, line)
			used += len(line) + 2
		}
		for i, j := 0, len(priorLines)-1; i < j; i, j = i+1, j-1 {
			priorLines[i], priorLines[j] = priorLines[j], priorLines[i]
		}
	}

	var sb strings.Builder
	if len(priorLines) > 0 {
		sb.WriteString("<prior-conversation>\n")
		sb.WriteString(strings.Join(priorLines, "\n\n"))
		sb.WriteString("\n</prior-conversation>\n\n")
	}
	if tail != "" {
		sb.WriteString(tail)
	}
	prompt := truncateAgyPromptTail(strings.TrimSpace(sb.String()), agyMaxSeedBytes)
	atts := selectAgyTurnAttachments(tailMsgs, priorMsgs, &prompt)
	return prompt, atts
}

func hasAnyAgyAttachments(msgs []agyChatMessage) bool {
	for _, m := range msgs {
		if len(m.attachments) > 0 {
			return true
		}
	}
	return false
}

func estimateAttachmentDecodedBytes(att agentlogin.TurnAttachment) int {
	return (len(att.DataBase64) * 3) / 4
}

func selectUnstagedPriorAttachments(prior []agyChatMessage, tailAtts []agentlogin.TurnAttachment, stagedDigests map[string]struct{}) []agentlogin.TurnAttachment {
	if len(prior) == 0 || len(tailAtts) >= agyMaxTurnAttachments {
		return nil
	}
	totalCount := len(tailAtts)
	totalBytes := 0
	covered := make(map[string]struct{}, len(stagedDigests)+len(tailAtts))
	for d := range stagedDigests {
		covered[d] = struct{}{}
	}
	for _, att := range tailAtts {
		totalBytes += estimateAttachmentDecodedBytes(att)
		if digest, errDigest := agentlogin.TurnAttachmentDigest(att); errDigest == nil && digest != "" {
			covered[digest] = struct{}{}
		}
	}
	if totalBytes >= agyMaxTurnAttachmentBytes {
		return nil
	}

	var recovered []agentlogin.TurnAttachment
	for i := len(prior) - 1; i >= 0 && totalCount < agyMaxTurnAttachments; i-- {
		atts := prior[i].attachments
		for j := len(atts) - 1; j >= 0 && totalCount < agyMaxTurnAttachments; j-- {
			att := atts[j]
			digest, errDigest := agentlogin.TurnAttachmentDigest(att)
			if errDigest != nil || digest == "" {
				continue
			}
			if _, seen := covered[digest]; seen {
				continue
			}
			est := estimateAttachmentDecodedBytes(att)
			if totalBytes+est > agyMaxTurnAttachmentBytes {
				continue
			}
			totalCount++
			totalBytes += est
			covered[digest] = struct{}{}
			recovered = append(recovered, att)
		}
	}
	// Restore chronological order after selecting newest-first within remaining budget.
	for i, j := 0, len(recovered)-1; i < j; i, j = i+1, j-1 {
		recovered[i], recovered[j] = recovered[j], recovered[i]
	}
	return recovered
}

type agyStepToolInfo struct {
	Name       string          `json:"name"`
	Parameters json.RawMessage `json:"parameters"`
}

var agyToolTargetKeys = []string{
	"toolSummary",
	"Path",
	"TargetFile",
	"path",
	"file_path",
	"AbsolutePath",
	"CommandLine",
	"command",
	"cmd",
	"query",
	"Query",
	"SearchPath",
	"DirectoryPath",
	"directory",
	"Url",
	"url",
}

func formatAgyToolStepProgress(toolName string, info *agyStepToolInfo) string {
	name := firstNonEmptyLine(toolName)
	if name == "" && info != nil {
		name = firstNonEmptyLine(info.Name)
	}
	if name == "" {
		return ""
	}
	target := extractAgyToolTarget(info)
	if target != "" {
		return fmt.Sprintf("[tool] %s: %s\n", name, target)
	}
	return fmt.Sprintf("[tool] %s\n", name)
}

func extractAgyToolTarget(info *agyStepToolInfo) string {
	if info == nil || len(bytes.TrimSpace(info.Parameters)) == 0 {
		return ""
	}
	params := gjson.ParseBytes(info.Parameters)
	if !params.IsObject() {
		return ""
	}
	for _, key := range agyToolTargetKeys {
		val := params.Get(key)
		if !val.Exists() || val.Type != gjson.String {
			continue
		}
		if line := firstNonEmptyLine(val.String()); line != "" {
			return truncateRunes(line, agyMaxToolProgressTargetRunes)
		}
	}
	return ""
}

func firstNonEmptyLine(raw string) string {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	for _, line := range strings.Split(normalized, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		return strings.Join(strings.Fields(trimmed), " ")
	}
	return ""
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-3]) + "..."
}

func selectAgyTurnAttachments(primary, secondary []agyChatMessage, prompt *string) []agentlogin.TurnAttachment {
	var selectedPrimary []agentlogin.TurnAttachment
	var selectedSecondary []agentlogin.TurnAttachment
	selectedIDs := make(map[string]bool)
	totalBytes := 0

	canAdd := func(att agentlogin.TurnAttachment) bool {
		if len(selectedPrimary)+len(selectedSecondary) >= agyMaxTurnAttachments {
			return false
		}
		est := estimateAttachmentDecodedBytes(att)
		if totalBytes+est > agyMaxTurnAttachmentBytes {
			return false
		}
		totalBytes += est
		return true
	}

	// Always prioritize current-turn attachments first.
	for _, m := range primary {
		for _, att := range m.attachments {
			if canAdd(att) {
				selectedPrimary = append(selectedPrimary, att)
				selectedIDs[att.ID] = true
			}
		}
	}

	// For freshly seeded sessions, include the most recent prior-turn attachments whose
	// placeholders survived into the seeded prompt, within remaining budget.
	if len(secondary) > 0 && prompt != nil && *prompt != "" {
		for i := len(secondary) - 1; i >= 0; i-- {
			atts := secondary[i].attachments
			for j := len(atts) - 1; j >= 0; j-- {
				att := atts[j]
				if !strings.Contains(*prompt, agentlogin.AttachmentPlaceholder(att.ID)) {
					continue
				}
				if canAdd(att) {
					selectedSecondary = append(selectedSecondary, att)
					selectedIDs[att.ID] = true
				}
			}
		}
		// Restore chronological order for prior-turn attachments.
		for i, j := 0, len(selectedSecondary)-1; i < j; i, j = i+1, j-1 {
			selectedSecondary[i], selectedSecondary[j] = selectedSecondary[j], selectedSecondary[i]
		}
	}

	// Replace any unselected placeholder so raw internal tokens never reach agy.
	if prompt != nil && *prompt != "" {
		replaceUnselected := func(msgs []agyChatMessage, label string) {
			for _, m := range msgs {
				for _, att := range m.attachments {
					if !selectedIDs[att.ID] {
						*prompt = strings.ReplaceAll(*prompt, agentlogin.AttachmentPlaceholder(att.ID), label)
					}
				}
			}
		}
		replaceUnselected(secondary, "[earlier media attachment not included]")
		replaceUnselected(primary, "[media attachment omitted due to turn attachment limit]")
	}

	if len(selectedSecondary) == 0 {
		return selectedPrimary
	}
	out := make([]agentlogin.TurnAttachment, 0, len(selectedSecondary)+len(selectedPrimary))
	out = append(out, selectedSecondary...)
	out = append(out, selectedPrimary...)
	return out
}

func joinDeltaMessages(msgs []agyChatMessage) string {
	var parts []string
	for _, m := range msgs {
		if m.role == "system" {
			continue
		}
		t := strings.TrimSpace(m.text)
		if t == "" {
			continue
		}
		if m.role == "tool" {
			label := m.toolName
			if label == "" {
				label = m.toolCallID
			}
			if label != "" {
				parts = append(parts, fmt.Sprintf("[tool %s]: %s", label, t))
			} else {
				parts = append(parts, "[tool]: "+t)
			}
			continue
		}
		parts = append(parts, t)
	}
	return strings.TrimSpace(strings.Join(parts, "\n\n"))
}

func formatHistoryLine(m agyChatMessage) string {
	text := strings.TrimSpace(m.text)
	if len(text) > 4000 {
		text = trimBrokenAttachmentPlaceholder(text[:4000]) + "\n...[truncated]"
	}
	switch m.role {
	case "user":
		if text == "" {
			return ""
		}
		return "User: " + text
	case "assistant":
		if text == "" && len(m.toolCalls) == 0 {
			return ""
		}
		if len(m.toolCalls) > 0 {
			if text != "" {
				return "Assistant: " + text + "\n[tools called: " + strings.Join(m.toolCalls, ", ") + "]"
			}
			return "Assistant: [tools called: " + strings.Join(m.toolCalls, ", ") + "]"
		}
		return "Assistant: " + text
	case "tool":
		if text == "" {
			return ""
		}
		if len(text) > 1200 {
			text = text[:1200] + "...[truncated]"
		}
		return "Tool(" + m.toolName + "): " + text
	default:
		if text == "" {
			return ""
		}
		return strings.ToUpper(m.role[:1]) + m.role[1:] + ": " + text
	}
}

func trimBrokenAttachmentPlaceholder(s string) string {
	const prefix = "<<AGY_ATTACHMENT:"
	idx := strings.LastIndex(s, prefix)
	if idx < 0 {
		return s
	}
	if !strings.Contains(s[idx:], ">>") {
		return strings.TrimRight(s[:idx], " \t\r\n")
	}
	return s
}

func truncateAgyPromptTail(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	const notice = "[Earlier text omitted to fit agy CLI argument limit]\n\n"
	keep := maxBytes - len(notice)
	if keep <= 0 {
		return s[len(s)-maxBytes:]
	}
	kept := s[len(s)-keep:]
	if head := kept[:min(len(kept), 32)]; strings.Contains(head, ">>") {
		closeIdx := strings.Index(head, ">>")
		openIdx := strings.Index(head, "<<")
		if openIdx < 0 || closeIdx < openIdx {
			kept = strings.TrimLeft(kept[closeIdx+2:], " \t\r\n")
		}
	}
	return notice + kept
}

func extractHelperError(body []byte, fallback string) string {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 {
		if msg := strings.TrimSpace(gjson.GetBytes(trimmed, "error.message").String()); msg != "" {
			return msg
		}
		if msg := strings.TrimSpace(gjson.GetBytes(trimmed, "error").String()); msg != "" {
			return msg
		}
		if len(trimmed) < 512 {
			return string(trimmed)
		}
		return string(trimmed[:512])
	}
	return fallback
}

func buildAgyOpenAIUsageMap(u agentlogin.Usage) map[string]any {
	// agy reports input_tokens as uncached input separate from cache_read_tokens.
	// OpenAI chat completions use subset semantics where prompt_tokens includes cached_tokens.
	promptTokens := u.InputTokens + u.CacheReadTokens
	completionTokens := u.OutputTokens
	totalTokens := promptTokens + completionTokens
	out := map[string]any{
		"prompt_tokens":     promptTokens,
		"completion_tokens": completionTokens,
		"total_tokens":      totalTokens,
		"prompt_tokens_details": map[string]any{
			"cached_tokens": u.CacheReadTokens,
		},
	}
	if u.ThinkingTokens > 0 {
		out["completion_tokens_details"] = map[string]any{
			"reasoning_tokens": u.ThinkingTokens,
		}
	}
	return out
}

func buildAgyOpenAICompletionJSON(model, content string, usage agentlogin.Usage) []byte {
	payload := map[string]any{
		"id":      "chatcmpl-" + uuid.NewString(),
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   model,
		"choices": []map[string]any{
			{
				"index": 0,
				"message": map[string]any{
					"role":    "assistant",
					"content": content,
				},
				"finish_reason": "stop",
			},
		},
		"usage": buildAgyOpenAIUsageMap(usage),
	}
	raw, _ := json.Marshal(payload)
	return raw
}

func buildAgyOpenAIChunkJSON(id string, created int64, model, contentDelta, reasoningDelta, finishReason string, usage *agentlogin.Usage) []byte {
	delta := map[string]any{}
	if contentDelta != "" {
		delta["content"] = contentDelta
	}
	if reasoningDelta != "" {
		delta["reasoning_content"] = reasoningDelta
	}
	choice := map[string]any{
		"index": 0,
		"delta": delta,
	}
	if finishReason != "" {
		choice["finish_reason"] = finishReason
	} else {
		choice["finish_reason"] = nil
	}
	chunk := map[string]any{
		"id":      id,
		"object":  "chat.completion.chunk",
		"created": created,
		"model":   model,
		"choices": []map[string]any{choice},
	}
	if usage != nil {
		chunk["usage"] = buildAgyOpenAIUsageMap(*usage)
	}
	raw, _ := json.Marshal(chunk)
	// Ensure delta is always present even when empty on finish chunks.
	if !gjson.GetBytes(raw, "choices.0.delta").Exists() {
		raw, _ = sjson.SetRawBytes(raw, "choices.0.delta", []byte(`{}`))
	}
	return raw
}
