package executor

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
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

	agyModelPrefix       = "agy/"
	agyDefaultMode       = "auto"
	agyDefaultEffort     = "high"
	agySessionTitlePref  = "hub-sess:"
	agyMaxSeedBytes      = 110_000
	agyCancelTimeout     = 5 * time.Second
	agyHelperControlWait = 10 * time.Second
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
	sessionID string
	cwd       string
	turns     int
	lastUsed  time.Time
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
	role       string
	text       string
	toolCalls  []string
	toolCallID string
	toolName   string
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

	sessionID, reused, errSession := e.ensureSession(ctx, client, baseURL, prepared)
	if errSession != nil {
		err = errSession
		return resp, err
	}
	defer func() {
		if prepared.ephemeral && sessionID != "" {
			go e.deleteSessionAsync(client, baseURL, sessionID)
		}
	}()

	prompt := buildAgyPrompt(prepared, reused)
	turn, statusCode, errTurn := e.runNonStreamTurn(ctx, client, baseURL, sessionID, prepared.nativeModel, prepared.effort, prompt)
	if statusCode == http.StatusNotFound && reused {
		// Session was removed externally on the host helper; recreate and seed once.
		e.dropBinding(prepared.clientSession, sessionID)
		sessionID, _, errSession = e.createAndBindSession(ctx, client, baseURL, prepared)
		if errSession != nil {
			err = errSession
			return resp, err
		}
		prompt = buildAgyPrompt(prepared, false)
		turn, _, errTurn = e.runNonStreamTurn(ctx, client, baseURL, sessionID, prepared.nativeModel, prepared.effort, prompt)
	}
	if errTurn != nil {
		err = errTurn
		return resp, err
	}

	if !prepared.ephemeral {
		e.recordTurnSuccess(prepared.clientSession, sessionID)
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

	sessionID, reused, errSession := e.ensureSession(ctx, client, baseURL, prepared)
	if errSession != nil {
		err = errSession
		return nil, err
	}

	prompt := buildAgyPrompt(prepared, reused)
	httpResp, errOpen := e.openStreamTurn(ctx, client, baseURL, sessionID, prepared.nativeModel, prepared.effort, prompt)
	if errOpen != nil && reused {
		var se statusErr
		if errors.As(errOpen, &se) && se.code == http.StatusNotFound {
			e.dropBinding(prepared.clientSession, sessionID)
			sessionID, _, errSession = e.createAndBindSession(ctx, client, baseURL, prepared)
			if errSession != nil {
				err = errSession
				return nil, err
			}
			prompt = buildAgyPrompt(prepared, false)
			httpResp, errOpen = e.openStreamTurn(ctx, client, baseURL, sessionID, prepared.nativeModel, prepared.effort, prompt)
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
				StepType  string            `json:"step_type"`
				TextDelta string            `json:"text_delta"`
				Usage     *agentlogin.Usage `json:"usage"`
			} `json:"step_update"`
			Result *struct {
				Status   string           `json:"status"`
				Response string           `json:"response"`
				Error    string           `json:"error"`
				Usage    agentlogin.Usage `json:"usage"`
			} `json:"result"`
			Turn *agentlogin.TurnRecord `json:"turn"`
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
								if ev.StepUpdate.TextDelta != "" {
									switch strings.ToLower(strings.TrimSpace(ev.StepUpdate.StepType)) {
									case "agent_response":
										emittedText = true
										chunk := buildAgyOpenAIChunkJSON(completionID, created, req.Model, ev.StepUpdate.TextDelta, "", "", nil)
										if !emitOpenAIFrame(chunk) {
											return
										}
									case "thinking", "thought", "agent_thought", "reasoning":
										chunk := buildAgyOpenAIChunkJSON(completionID, created, req.Model, "", ev.StepUpdate.TextDelta, "", nil)
										if !emitOpenAIFrame(chunk) {
											return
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
			e.recordTurnSuccess(prepared.clientSession, activeSessionID)
		}
		usagePayload := buildAgyOpenAICompletionJSON(req.Model, "", finalUsage)
		reporter.Publish(ctx, helps.ParseOpenAIUsage(usagePayload))
	}()

	headers := http.Header{"Content-Type": []string{"text/event-stream"}}
	return &cliproxyexecutor.StreamResult{Headers: headers, Chunks: out}, nil
}

func (e *AgySessionExecutor) ensureSession(ctx context.Context, client *http.Client, baseURL string, prepared *agyPreparedRequest) (string, bool, error) {
	if prepared.ephemeral {
		return e.createSession(ctx, client, baseURL, prepared, false)
	}
	hasPriorAssistant := prepared.lastAssistant >= 0

	e.mu.Lock()
	existing := e.bindings[prepared.clientSession]
	var boundID string
	var boundTurns int
	if existing != nil {
		boundID = existing.sessionID
		boundTurns = existing.turns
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
			return boundID, true, nil
		}
	}

	// Across hub container restarts/deploys, recover the existing persistent session on
	// cliproxy-agent-login by matching the deterministic title tag if the client already has
	// prior assistant turns.
	if hasPriorAssistant {
		if recoveredID, ok := e.findSessionByTitle(ctx, client, baseURL, prepared.titleTag); ok {
			e.mu.Lock()
			e.bindings[prepared.clientSession] = &agySessionBinding{
				sessionID: recoveredID,
				cwd:       prepared.cwd,
				turns:     1,
				lastUsed:  time.Now(),
			}
			e.mu.Unlock()
			return recoveredID, true, nil
		}
	}

	return e.createAndBindSession(ctx, client, baseURL, prepared)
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

func (e *AgySessionExecutor) findSessionByTitle(ctx context.Context, client *http.Client, baseURL, titleTag string) (string, bool) {
	if titleTag == "" {
		return "", false
	}
	reqCtx, cancel := context.WithTimeout(ctx, agyHelperControlWait)
	defer cancel()
	httpReq, errReq := http.NewRequestWithContext(reqCtx, http.MethodGet, baseURL+"/agy/sessions", nil)
	if errReq != nil {
		return "", false
	}
	httpResp, errDo := client.Do(httpReq)
	if errDo != nil {
		return "", false
	}
	defer func() {
		if errClose := httpResp.Body.Close(); errClose != nil {
			log.Debugf("agy session executor: close list sessions response: %v", errClose)
		}
	}()
	if httpResp.StatusCode != http.StatusOK {
		return "", false
	}
	var parsed struct {
		Sessions []agentlogin.SessionSummary `json:"sessions"`
	}
	if errDecode := json.NewDecoder(io.LimitReader(httpResp.Body, 4<<20)).Decode(&parsed); errDecode != nil {
		return "", false
	}
	// Sessions are returned newest-first by agentlogin; pick the first matching active session
	// that has already completed at least one turn.
	for _, s := range parsed.Sessions {
		if s.Title == titleTag && s.TurnsCount > 0 && strings.TrimSpace(s.ID) != "" {
			return s.ID, true
		}
	}
	return "", false
}

func (e *AgySessionExecutor) runNonStreamTurn(ctx context.Context, client *http.Client, baseURL, sessionID, model, effort, prompt string) (agentlogin.TurnRecord, int, error) {
	payload := map[string]any{
		"prompt": prompt,
		"model":  model,
		"effort": effort,
		"mode":   agyDefaultMode,
		"stream": false,
	}
	raw, errMarshal := json.Marshal(payload)
	if errMarshal != nil {
		return agentlogin.TurnRecord{}, 0, errMarshal
	}
	httpReq, errReq := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/agy/sessions/"+url.PathEscape(sessionID)+"/turns", bytes.NewReader(raw))
	if errReq != nil {
		return agentlogin.TurnRecord{}, 0, errReq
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
		return agentlogin.TurnRecord{}, http.StatusBadGateway, statusErr{code: http.StatusBadGateway, msg: "agy turn request failed: " + errDo.Error()}
	}
	defer func() {
		if errClose := httpResp.Body.Close(); errClose != nil {
			log.Debugf("agy session executor: close turn response: %v", errClose)
		}
	}()
	body, errRead := io.ReadAll(io.LimitReader(httpResp.Body, 16<<20))
	if errRead != nil {
		return agentlogin.TurnRecord{}, httpResp.StatusCode, errRead
	}
	if httpResp.StatusCode < 200 || httpResp.StatusCode >= 300 {
		msg := extractHelperError(body, httpResp.Status)
		return agentlogin.TurnRecord{}, httpResp.StatusCode, statusErr{code: httpResp.StatusCode, msg: msg}
	}
	var parsed struct {
		Turn agentlogin.TurnRecord `json:"turn"`
	}
	if errUnmarshal := json.Unmarshal(body, &parsed); errUnmarshal != nil {
		return agentlogin.TurnRecord{}, http.StatusBadGateway, statusErr{code: http.StatusBadGateway, msg: "invalid turn response from agent helper"}
	}
	if strings.EqualFold(parsed.Turn.Status, "ERROR") || strings.EqualFold(parsed.Turn.Status, "CANCELLED") {
		msg := strings.TrimSpace(parsed.Turn.Error)
		if msg == "" {
			msg = "agy turn " + strings.ToLower(parsed.Turn.Status)
		}
		return parsed.Turn, http.StatusBadGateway, statusErr{code: http.StatusBadGateway, msg: msg}
	}
	return parsed.Turn, httpResp.StatusCode, nil
}

func (e *AgySessionExecutor) openStreamTurn(ctx context.Context, client *http.Client, baseURL, sessionID, model, effort, prompt string) (*http.Response, error) {
	payload := map[string]any{
		"prompt": prompt,
		"model":  model,
		"effort": effort,
		"mode":   agyDefaultMode,
		"stream": true,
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

func (e *AgySessionExecutor) recordTurnSuccess(clientSession, sessionID string) {
	e.mu.Lock()
	if b, ok := e.bindings[clientSession]; ok && b.sessionID == sessionID {
		b.turns++
		b.lastUsed = time.Now()
	}
	e.mu.Unlock()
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
	for _, m := range rawMsgs {
		role := strings.ToLower(strings.TrimSpace(m.Get("role").String()))
		if role == "" {
			continue
		}
		item := agyChatMessage{
			role:       role,
			text:       extractOpenAIMessageText(m.Get("content")),
			toolCallID: strings.TrimSpace(m.Get("tool_call_id").String()),
			toolName:   strings.TrimSpace(m.Get("name").String()),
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

func extractOpenAIMessageText(content gjson.Result) string {
	if !content.Exists() || content.Type == gjson.Null {
		return ""
	}
	if content.Type == gjson.String {
		return content.String()
	}
	if !content.IsArray() {
		return content.Raw
	}
	var sb strings.Builder
	for _, part := range content.Array() {
		pType := strings.ToLower(strings.TrimSpace(part.Get("type").String()))
		switch pType {
		case "text", "input_text", "output_text", "":
			if txt := part.Get("text").String(); txt != "" {
				if sb.Len() > 0 {
					sb.WriteString("\n")
				}
				sb.WriteString(txt)
			}
		case "image_url", "image":
			if sb.Len() > 0 {
				sb.WriteString("\n")
			}
			sb.WriteString("[image attachment omitted]")
		}
	}
	return sb.String()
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
		if m.role == "user" && strings.TrimSpace(m.text) != "" {
			h.Write([]byte(strings.TrimSpace(m.text)))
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

// buildAgyPrompt builds the prompt sent to agy:
//   - On an existing session (reused=true), sends only the new messages after the last
//     assistant message so agy continues its native --conversation trajectory with warm cache.
//   - On a new session with prior assistant turns (e.g. switching models mid-session from
//     Opus to Neon), seeds a bounded summary of earlier turns plus the latest user request.
//   - On a clean first turn, sends the user message(s) directly.
func buildAgyPrompt(prepared *agyPreparedRequest, reused bool) string {
	if prepared == nil || len(prepared.messages) == 0 {
		return ""
	}
	msgs := prepared.messages

	if reused && prepared.lastAssistant >= 0 {
		tail := msgs[prepared.lastAssistant+1:]
		if prompt := joinDeltaMessages(tail); prompt != "" {
			return truncateAgyPromptTail(prompt, agyMaxSeedBytes)
		}
	}

	if prepared.lastAssistant < 0 {
		var parts []string
		for _, m := range msgs {
			if m.role == "user" {
				if t := strings.TrimSpace(m.text); t != "" {
					parts = append(parts, t)
				}
			}
		}
		if len(parts) > 0 {
			return truncateAgyPromptTail(strings.Join(parts, "\n\n"), agyMaxSeedBytes)
		}
		return truncateAgyPromptTail(joinDeltaMessages(msgs), agyMaxSeedBytes)
	}

	// Brand new session mid-conversation (e.g. switched from another model):
	// include bounded prior history plus the trailing new turn.
	tail := joinDeltaMessages(msgs[prepared.lastAssistant+1:])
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
	return truncateAgyPromptTail(strings.TrimSpace(sb.String()), agyMaxSeedBytes)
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
		text = text[:4000] + "\n...[truncated]"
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

func truncateAgyPromptTail(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	const notice = "[Earlier text omitted to fit agy CLI argument limit]\n\n"
	keep := maxBytes - len(notice)
	if keep <= 0 {
		return s[len(s)-maxBytes:]
	}
	return notice + s[len(s)-keep:]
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
