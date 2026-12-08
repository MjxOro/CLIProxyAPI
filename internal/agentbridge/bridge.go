// Package agentbridge serves an OpenAI-compatible chat API backed by the host's
// Antigravity CLI (agy), so the hub can offer the models of the Google account agy is
// signed in with. Each request is one agy turn in headless mode with every tool denied:
// agy only answers, it never runs commands, reads files or browses on the host.
//
// Conversations map onto agy's own: after each answer the bridge remembers which agy
// conversation holds that exact history, and a follow-up request that extends it resumes
// the conversation with only the new message. Any other history is sent once, flattened
// into the first prompt of a new conversation.
package agentbridge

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
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
)

// denyAllTools is the per-run settings override: every tool that could touch the host,
// the network or MCP servers is denied, workspace included (deny beats allow).
const denyAllTools = `{"permissions":{"deny":["command(*)","read_file(*)","write_file(*)","read_url(*)","execute_url(*)","mcp(*)"]}}`

const (
	maxConversations = 2048
	conversationTTL  = 24 * time.Hour
	modelsTTL        = 5 * time.Minute
	maxRequestBody   = 32 << 20
	maxStderr        = 16 << 10
)

// Config locates agy and bounds the work.
type Config struct {
	// Agy is the agy binary.
	Agy string
	// Workspace is the empty directory agy runs in.
	Workspace string
	// MaxConcurrent bounds simultaneous agy runs; requests beyond it wait.
	MaxConcurrent int
}

// Bridge is the http.Handler for /v1/models and /v1/chat/completions.
type Bridge struct {
	cfg  Config
	slot chan struct{}

	mu            sync.Mutex
	conversations map[string]conversation
	models        []Model
	modelsAt      time.Time
}

// Model is one model the signed-in agy account can use.
type Model struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

type conversation struct {
	id   string
	used time.Time
}

// New returns a Bridge. The workspace directory is created owner-only if missing.
func New(cfg Config) (*Bridge, error) {
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = 4
	}
	if errMkdir := os.MkdirAll(cfg.Workspace, 0o700); errMkdir != nil {
		return nil, fmt.Errorf("create agy workspace: %w", errMkdir)
	}
	return &Bridge{cfg: cfg, slot: make(chan struct{}, cfg.MaxConcurrent), conversations: map[string]conversation{}}, nil
}

// Handler serves GET /v1/models and POST /v1/chat/completions.
func (b *Bridge) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/models", b.handleModels)
	mux.HandleFunc("POST /v1/chat/completions", b.handleChat)
	return mux
}

// handleModels lists agy's models; ?refresh=1 skips the short cache (after a sign-in or
// plan change).
func (b *Bridge) handleModels(w http.ResponseWriter, r *http.Request) {
	models, errModels := b.listModels(r.Context(), r.URL.Query().Get("refresh") != "")
	if errModels != nil {
		writeError(w, http.StatusBadGateway, errModels.Error())
		return
	}
	data := make([]map[string]any, 0, len(models))
	for _, model := range models {
		data = append(data, map[string]any{"id": model.ID, "name": model.Name, "object": "model", "owned_by": "google-antigravity"})
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

// listModels runs `agy models` (cached briefly); each line is "<id>\t<display name>".
func (b *Bridge) listModels(ctx context.Context, refresh bool) ([]Model, error) {
	b.mu.Lock()
	if !refresh && b.models != nil && time.Since(b.modelsAt) < modelsTTL {
		models := b.models
		b.mu.Unlock()
		return models, nil
	}
	b.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, b.cfg.Agy, "models")
	cmd.Dir = b.cfg.Workspace
	out, errRun := cmd.Output()
	if errRun != nil {
		return nil, fmt.Errorf("agy models: %w (is agy signed in? sign in from the hub's Agents page)", errRun)
	}
	models := parseModels(string(out))
	b.mu.Lock()
	b.models, b.modelsAt = models, time.Now()
	b.mu.Unlock()
	return models, nil
}

func parseModels(out string) []Model {
	models := []Model{}
	for _, line := range strings.Split(out, "\n") {
		id, name, _ := strings.Cut(strings.TrimSpace(line), "\t")
		if id = strings.TrimSpace(id); id != "" && !strings.Contains(id, " ") {
			models = append(models, Model{ID: id, Name: strings.TrimSpace(name)})
		}
	}
	return models
}

type chatRequest struct {
	Model           string        `json:"model"`
	Messages        []chatMessage `json:"messages"`
	Stream          bool          `json:"stream"`
	ReasoningEffort string        `json:"reasoning_effort"`
	StreamOptions   *struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
}

// agyEfforts is agy's effort ladder, lowest first.
var agyEfforts = []string{"low", "medium", "high", "xhigh", "max"}

// effort turns the client's reasoning level into agy's --effort for model: the highest effort
// agy offers for it at or below the request (minimal counts as low), else its lowest. It is
// empty when the client sent none, or agy lists no efforts for model (an id that already
// names one, such as gemini-4-hydrogen-high); agy then uses its own default.
func (b *Bridge) effort(ctx context.Context, model, requested string) string {
	requested = strings.ToLower(strings.TrimSpace(requested))
	if requested == "minimal" {
		requested = "low"
	}
	wanted := slices.Index(agyEfforts, requested)
	if wanted < 0 || model == "" {
		return ""
	}
	models, errModels := b.listModels(ctx, false)
	if errModels != nil {
		return ""
	}
	chosen, lowest := -1, len(agyEfforts)
	for _, listed := range models {
		suffix, ok := strings.CutPrefix(listed.ID, model+"-")
		offered := slices.Index(agyEfforts, suffix)
		if !ok || offered < 0 {
			continue
		}
		lowest = min(lowest, offered)
		if offered <= wanted {
			chosen = max(chosen, offered)
		}
	}
	switch {
	case chosen >= 0:
		return agyEfforts[chosen]
	case lowest < len(agyEfforts):
		return agyEfforts[lowest]
	}
	return ""
}

type chatMessage struct {
	Role      string          `json:"role"`
	Content   json.RawMessage `json:"content"`
	ToolCalls []struct {
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
}

// turn is one message reduced to text.
type turn struct {
	role string
	text string
}

func (b *Bridge) handleChat(w http.ResponseWriter, r *http.Request) {
	var req chatRequest
	if errDecode := json.NewDecoder(io.LimitReader(r.Body, maxRequestBody)).Decode(&req); errDecode != nil {
		writeError(w, http.StatusBadRequest, "invalid request body: "+errDecode.Error())
		return
	}
	model := strings.TrimSpace(req.Model)
	turns := make([]turn, 0, len(req.Messages))
	for _, message := range req.Messages {
		turns = append(turns, turn{role: message.Role, text: messageText(message)})
	}
	last := -1
	for i := len(turns) - 1; i >= 0; i-- {
		if turns[i].role == "user" {
			last = i
			break
		}
	}
	if last < 0 {
		writeError(w, http.StatusBadRequest, "the request has no user message")
		return
	}

	history, tail := turns[:last], turns[last:]
	conversationID := b.lookup(historyKey(model, history))
	prompt := joinTurns(tail)
	if conversationID == "" {
		prompt = freshPrompt(history, tail)
	}

	select {
	case b.slot <- struct{}{}:
		defer func() { <-b.slot }()
	case <-r.Context().Done():
		return
	}

	created := time.Now().Unix()
	completionID := "chatcmpl-agy-" + shortHash(fmt.Sprint(created, prompt))
	var stream *sseWriter
	if req.Stream {
		stream = newSSEWriter(w, completionID, model, created)
	}
	onDelta := func(text string) {
		if stream != nil {
			stream.delta(text)
		}
	}
	result, errRun := b.run(r.Context(), model, b.effort(r.Context(), model, req.ReasoningEffort), prompt, conversationID, onDelta)
	if errRun != nil {
		if stream != nil && stream.started {
			stream.fail(errRun.Error())
			return
		}
		writeError(w, http.StatusBadGateway, errRun.Error())
		return
	}
	b.remember(historyKey(model, append(append([]turn(nil), turns...), turn{role: "assistant", text: result.Response})), result.ConversationID)

	usage := result.usage()
	if stream != nil {
		stream.finish(usage, req.StreamOptions != nil && req.StreamOptions.IncludeUsage)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":      completionID,
		"object":  "chat.completion",
		"created": created,
		"model":   model,
		"choices": []map[string]any{{
			"index":         0,
			"message":       map[string]any{"role": "assistant", "content": result.Response},
			"finish_reason": "stop",
		}},
		"usage": usage,
	})
}

// agyResult is agy's terminal "result" event.
type agyResult struct {
	ConversationID string `json:"conversation_id"`
	Status         string `json:"status"`
	Response       string `json:"response"`
	Error          string `json:"error"`
	Usage          struct {
		InputTokens     int64 `json:"input_tokens"`
		OutputTokens    int64 `json:"output_tokens"`
		ThinkingTokens  int64 `json:"thinking_tokens"`
		CacheReadTokens int64 `json:"cache_read_tokens"`
		TotalTokens     int64 `json:"total_tokens"`
	} `json:"usage"`
}

func (r agyResult) usage() map[string]any {
	return map[string]any{
		"prompt_tokens":             r.Usage.InputTokens,
		"completion_tokens":         r.Usage.OutputTokens,
		"total_tokens":              r.Usage.InputTokens + r.Usage.OutputTokens,
		"prompt_tokens_details":     map[string]any{"cached_tokens": r.Usage.CacheReadTokens},
		"completion_tokens_details": map[string]any{"reasoning_tokens": r.Usage.ThinkingTokens},
	}
}

type agyEvent struct {
	Event          string `json:"event"`
	ConversationID string `json:"conversation_id"`
	StepUpdate     *struct {
		StepType  string `json:"step_type"`
		TextDelta string `json:"text_delta"`
	} `json:"step_update"`
	Result *agyResult `json:"result"`
}

// run is one agy turn. The prompt goes in on stdin (no argument length limit); answer
// text is passed to onDelta as it streams.
func (b *Bridge) run(ctx context.Context, model, effort, prompt, conversationID string, onDelta func(string)) (agyResult, error) {
	args := []string{"--input-format", "stream-json", "--output-format", "stream-json", "--settings", denyAllTools}
	if model != "" {
		args = append(args, "--model", model)
	}
	if effort != "" {
		args = append(args, "--effort", effort)
	}
	if conversationID != "" {
		args = append(args, "--conversation", conversationID)
	}
	input, _ := json.Marshal(map[string]any{"event": "user", "message": map[string]string{"content": prompt}})
	cmd := exec.CommandContext(ctx, b.cfg.Agy, args...)
	cmd.Dir = b.cfg.Workspace
	cmd.Stdin = bytes.NewReader(append(input, '\n'))
	stderr := &boundedBuffer{max: maxStderr}
	cmd.Stderr = stderr
	stdout, errPipe := cmd.StdoutPipe()
	if errPipe != nil {
		return agyResult{}, fmt.Errorf("agy output: %w", errPipe)
	}
	if errStart := cmd.Start(); errStart != nil {
		return agyResult{}, fmt.Errorf("start agy: %w", errStart)
	}

	var result *agyResult
	startedID := ""
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64<<10), 16<<20)
	for scanner.Scan() {
		var ev agyEvent
		if errDecode := json.Unmarshal(scanner.Bytes(), &ev); errDecode != nil {
			continue
		}
		switch {
		case ev.Event == "init":
			startedID = ev.ConversationID
		case ev.Event == "step_update" && ev.StepUpdate != nil && ev.StepUpdate.StepType == "agent_response" && ev.StepUpdate.TextDelta != "":
			onDelta(ev.StepUpdate.TextDelta)
		case ev.Event == "result" && ev.Result != nil:
			result = ev.Result
		}
	}
	errWait := cmd.Wait()
	if ctx.Err() != nil {
		return agyResult{}, ctx.Err()
	}
	if result == nil {
		detail := lastLine(stderr.String())
		if errWait != nil && detail == "" {
			detail = errWait.Error()
		}
		return agyResult{}, agyError(detail)
	}
	if result.Status != "SUCCESS" {
		detail := result.Error
		if detail == "" {
			detail = lastLine(stderr.String())
		}
		return agyResult{}, agyError(fmt.Sprintf("%s: %s", strings.ToLower(result.Status), detail))
	}
	if result.ConversationID == "" {
		result.ConversationID = startedID
	}
	return *result, nil
}

func agyError(detail string) error {
	if strings.Contains(detail, "authentication") || strings.Contains(detail, "sign in") {
		return errors.New("agy is not signed in on the hub box: sign in from the hub's Agents page (" + detail + ")")
	}
	if detail == "" {
		detail = "no answer"
	}
	return errors.New("agy: " + detail)
}

func (b *Bridge) lookup(key string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	entry, ok := b.conversations[key]
	if !ok || time.Since(entry.used) > conversationTTL {
		return ""
	}
	return entry.id
}

func (b *Bridge) remember(key, id string) {
	if id == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	if len(b.conversations) >= maxConversations {
		oldestKey, oldest := "", now
		for k, entry := range b.conversations {
			if entry.used.Before(oldest) {
				oldestKey, oldest = k, entry.used
			}
		}
		delete(b.conversations, oldestKey)
	}
	b.conversations[key] = conversation{id: id, used: now}
}

// historyKey identifies a conversation's messages for one model.
func historyKey(model string, turns []turn) string {
	if len(turns) == 0 {
		return ""
	}
	hash := sha256.New()
	hash.Write([]byte(model))
	for _, t := range turns {
		hash.Write([]byte{0x1e})
		hash.Write([]byte(t.role))
		hash.Write([]byte{0x1f})
		hash.Write([]byte(strings.TrimSpace(t.text)))
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// freshPrompt starts a new agy conversation: system text as instructions, earlier
// messages as a transcript, then the new message.
func freshPrompt(history, tail []turn) string {
	var instructions, transcript []string
	for _, t := range history {
		switch t.role {
		case "system", "developer":
			instructions = append(instructions, t.text)
		default:
			transcript = append(transcript, roleLabel(t.role)+": "+t.text)
		}
	}
	if len(instructions) == 0 && len(transcript) == 0 {
		return joinTurns(tail)
	}
	var prompt strings.Builder
	if len(instructions) > 0 {
		prompt.WriteString("Instructions for this conversation:\n")
		prompt.WriteString(strings.Join(instructions, "\n\n"))
		prompt.WriteString("\n\n")
	}
	if len(transcript) > 0 {
		prompt.WriteString("Conversation so far:\n")
		prompt.WriteString(strings.Join(transcript, "\n\n"))
		prompt.WriteString("\n\nContinue the conversation. The user now says:\n")
	}
	prompt.WriteString(joinTurns(tail))
	return prompt.String()
}

func joinTurns(turns []turn) string {
	parts := make([]string, 0, len(turns))
	for _, t := range turns {
		if t.role == "user" || len(turns) == 1 {
			parts = append(parts, t.text)
		} else {
			parts = append(parts, roleLabel(t.role)+": "+t.text)
		}
	}
	return strings.Join(parts, "\n\n")
}

func roleLabel(role string) string {
	switch role {
	case "assistant":
		return "Assistant"
	case "tool":
		return "Tool result"
	case "system", "developer":
		return "Instructions"
	default:
		return "User"
	}
}

// messageText flattens OpenAI message content (a string or typed parts) and tool calls.
func messageText(message chatMessage) string {
	var parts []string
	var text string
	if errString := json.Unmarshal(message.Content, &text); errString == nil {
		parts = append(parts, text)
	} else {
		var items []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if errItems := json.Unmarshal(message.Content, &items); errItems == nil {
			for _, item := range items {
				switch item.Type {
				case "text", "input_text", "output_text":
					parts = append(parts, item.Text)
				case "image_url", "input_image", "image":
					parts = append(parts, "[image omitted: the agy bridge passes text only]")
				}
			}
		}
	}
	for _, call := range message.ToolCalls {
		parts = append(parts, fmt.Sprintf("[called tool %s with %s]", call.Function.Name, call.Function.Arguments))
	}
	return strings.Join(parts, "\n")
}

func lastLine(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

func shortHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:8])
}

// boundedBuffer keeps the first max bytes written to it.
type boundedBuffer struct {
	max int
	buf bytes.Buffer
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string { return b.buf.String() }

// sseWriter streams chat.completion.chunk events.
type sseWriter struct {
	w       http.ResponseWriter
	flusher http.Flusher
	id      string
	model   string
	created int64
	started bool
}

func newSSEWriter(w http.ResponseWriter, id, model string, created int64) *sseWriter {
	flusher, _ := w.(http.Flusher)
	return &sseWriter{w: w, flusher: flusher, id: id, model: model, created: created}
}

func (s *sseWriter) start() {
	if s.started {
		return
	}
	s.started = true
	header := s.w.Header()
	header.Set("Content-Type", "text/event-stream")
	header.Set("Cache-Control", "no-cache")
	s.w.WriteHeader(http.StatusOK)
	s.chunk(map[string]any{"role": "assistant", "content": ""}, nil, nil)
}

func (s *sseWriter) delta(text string) {
	s.start()
	s.chunk(map[string]any{"content": text}, nil, nil)
}

func (s *sseWriter) finish(usage map[string]any, includeUsage bool) {
	s.start()
	stop := "stop"
	s.chunk(map[string]any{}, &stop, nil)
	if includeUsage {
		s.chunk(nil, nil, usage)
	}
	s.write("data: [DONE]\n\n")
}

// fail ends a stream that already started: the error goes out as a final event.
func (s *sseWriter) fail(message string) {
	payload, _ := json.Marshal(map[string]any{"error": map[string]string{"message": message, "type": "upstream_error"}})
	s.write("data: " + string(payload) + "\n\n")
}

func (s *sseWriter) chunk(delta map[string]any, finish *string, usage map[string]any) {
	body := map[string]any{"id": s.id, "object": "chat.completion.chunk", "created": s.created, "model": s.model}
	if delta != nil {
		choice := map[string]any{"index": 0, "delta": delta, "finish_reason": nil}
		if finish != nil {
			choice["finish_reason"] = *finish
		}
		body["choices"] = []any{choice}
	} else {
		body["choices"] = []any{}
	}
	if usage != nil {
		body["usage"] = usage
	}
	payload, _ := json.Marshal(body)
	s.write("data: " + string(payload) + "\n\n")
}

func (s *sseWriter) write(text string) {
	if _, errWrite := io.WriteString(s.w, text); errWrite != nil {
		log.Debugf("agy bridge: write stream: %v", errWrite)
		return
	}
	if s.flusher != nil {
		s.flusher.Flush()
	}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if errEncode := json.NewEncoder(w).Encode(body); errEncode != nil {
		log.Debugf("agy bridge: write response: %v", errEncode)
	}
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"message": message, "type": "upstream_error"}})
}
