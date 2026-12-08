package agentbridge

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeAgy mimics agy's headless stream-json mode: it records its arguments and stdin,
// answers "Hello there" in two deltas, and continues the conversation it was given.
const fakeAgy = `#!/bin/sh
if [ "$1" = "models" ]; then printf 'gemini-test-high\tGemini Test (High)\ngemini-test-low\tGemini Test (Low)\ngemini-test-xhigh\tGemini Test (XHigh)\nclaude-test\tClaude Test\n'; exit 0; fi
input=$(cat)
printf '%s\n' "$*" >> "$FAKE_AGY_DIR/calls"
printf '%s\n' "$input" >> "$FAKE_AGY_DIR/inputs"
if [ -n "$FAKE_AGY_FAIL" ]; then
  echo "Error: authentication required. Run 'agy' to log in, then retry." >&2
  printf '{"event":"result","result":{"status":"ERROR","error":"authentication failed or timed out"}}\n'
  exit 1
fi
conv=conv-1
case "$*" in *--conversation*) conv=$(printf '%s' "$*" | sed 's/.*--conversation \([^ ]*\).*/\1/');; esac
printf '{"event":"init","conversation_id":"%s","init":{}}\n' "$conv"
printf '{"event":"step_update","step_update":{"step_type":"tool","state":"ERROR","tool_name":"run_command"}}\n'
printf '{"event":"step_update","step_update":{"step_type":"agent_response","state":"ACTIVE","text_delta":"Hello "}}\n'
printf '{"event":"step_update","step_update":{"step_type":"agent_response","state":"DONE","text_delta":"there"}}\n'
printf '{"event":"result","result":{"conversation_id":"%s","status":"SUCCESS","response":"Hello there","usage":{"input_tokens":10,"output_tokens":3,"thinking_tokens":1,"cache_read_tokens":4}}}\n' "$conv"
`

func newFakeBridge(t *testing.T) (*Bridge, string) {
	t.Helper()
	dir := t.TempDir()
	agy := filepath.Join(dir, "agy")
	if errWrite := os.WriteFile(agy, []byte(fakeAgy), 0o755); errWrite != nil {
		t.Fatal(errWrite)
	}
	t.Setenv("FAKE_AGY_DIR", dir)
	bridge, errNew := New(Config{Agy: agy, Workspace: filepath.Join(dir, "workspace")})
	if errNew != nil {
		t.Fatal(errNew)
	}
	return bridge, dir
}

func chat(t *testing.T, bridge *Bridge, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	bridge.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body)))
	return rec
}

func lastLineOf(t *testing.T, path string) string {
	t.Helper()
	data, errRead := os.ReadFile(path)
	if errRead != nil {
		t.Fatal(errRead)
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	return lines[len(lines)-1]
}

func TestChatStartsThenResumesTheAgyConversation(t *testing.T) {
	bridge, dir := newFakeBridge(t)

	rec := chat(t, bridge, `{"model":"gemini-test-high","messages":[{"role":"system","content":"Be brief."},{"role":"user","content":"hi"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("first turn = %d %s", rec.Code, rec.Body.String())
	}
	var first struct {
		Choices []struct {
			Message struct{ Content string } `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens        int64 `json:"prompt_tokens"`
			CompletionTokens    int64 `json:"completion_tokens"`
			PromptTokensDetails struct {
				CachedTokens int64 `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
	}
	if errDecode := json.Unmarshal(rec.Body.Bytes(), &first); errDecode != nil {
		t.Fatal(errDecode)
	}
	if first.Choices[0].Message.Content != "Hello there" || first.Usage.PromptTokens != 10 || first.Usage.CompletionTokens != 3 || first.Usage.PromptTokensDetails.CachedTokens != 4 {
		t.Fatalf("first turn body = %s", rec.Body.String())
	}
	args := lastLineOf(t, filepath.Join(dir, "calls"))
	if !strings.Contains(args, "--model gemini-test-high") || !strings.Contains(args, `"deny":["command(*)"`) || strings.Contains(args, "--conversation") {
		t.Fatalf("first turn args = %s", args)
	}
	if input := lastLineOf(t, filepath.Join(dir, "inputs")); !strings.Contains(input, "Be brief.") || !strings.Contains(input, "hi") {
		t.Fatalf("first turn input = %s", input)
	}

	// The client sends the history back with the answer it got: only the new message goes
	// to agy, in the same conversation.
	rec = chat(t, bridge, `{"model":"gemini-test-high","messages":[{"role":"system","content":"Be brief."},{"role":"user","content":"hi"},
		{"role":"assistant","content":[{"type":"text","text":"Hello there\n"}]},{"role":"user","content":"again"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("second turn = %d %s", rec.Code, rec.Body.String())
	}
	if args := lastLineOf(t, filepath.Join(dir, "calls")); !strings.Contains(args, "--conversation conv-1") {
		t.Fatalf("second turn did not resume: %s", args)
	}
	if input := lastLineOf(t, filepath.Join(dir, "inputs")); input != `{"event":"user","message":{"content":"again"}}` {
		t.Fatalf("second turn input = %s", input)
	}

	// A history agy never saw (different answer) starts over with the transcript.
	rec = chat(t, bridge, `{"model":"gemini-test-high","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"Something else"},{"role":"user","content":"again"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("unknown history = %d %s", rec.Code, rec.Body.String())
	}
	if args := lastLineOf(t, filepath.Join(dir, "calls")); strings.Contains(args, "--conversation") {
		t.Fatalf("unknown history resumed a conversation: %s", args)
	}
	if input := lastLineOf(t, filepath.Join(dir, "inputs")); !strings.Contains(input, "Conversation so far") || !strings.Contains(input, "Assistant: Something else") {
		t.Fatalf("unknown history input = %s", input)
	}
}

func TestChatStreamsChunks(t *testing.T) {
	bridge, _ := newFakeBridge(t)
	rec := chat(t, bridge, `{"model":"gemini-test-high","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream = %d %v", rec.Code, rec.Header())
	}
	var content strings.Builder
	var finish string
	var usage map[string]any
	done := false
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		payload, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		if payload == "[DONE]" {
			done = true
			continue
		}
		var chunk struct {
			Choices []struct {
				Delta        struct{ Content string } `json:"delta"`
				FinishReason *string                  `json:"finish_reason"`
			} `json:"choices"`
			Usage map[string]any `json:"usage"`
		}
		if errDecode := json.Unmarshal([]byte(payload), &chunk); errDecode != nil {
			t.Fatalf("bad chunk %q: %v", payload, errDecode)
		}
		for _, choice := range chunk.Choices {
			content.WriteString(choice.Delta.Content)
			if choice.FinishReason != nil {
				finish = *choice.FinishReason
			}
		}
		if chunk.Usage != nil {
			usage = chunk.Usage
		}
	}
	if content.String() != "Hello there" || finish != "stop" || !done || usage["prompt_tokens"] != float64(10) {
		t.Fatalf("stream content %q finish %q done %v usage %v\n%s", content.String(), finish, done, usage, rec.Body.String())
	}
}

func TestChatReportsSignedOutAgy(t *testing.T) {
	bridge, _ := newFakeBridge(t)
	t.Setenv("FAKE_AGY_FAIL", "1")
	rec := chat(t, bridge, `{"model":"gemini-test-high","messages":[{"role":"user","content":"hi"}]}`)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "not signed in") {
		t.Fatalf("signed-out agy = %d %s", rec.Code, rec.Body.String())
	}
	if rec = chat(t, bridge, `{"model":"x","messages":[{"role":"system","content":"only instructions"}]}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("no user message = %d", rec.Code)
	}
}

func TestModelsListsAgyModels(t *testing.T) {
	bridge, _ := newFakeBridge(t)
	rec := httptest.NewRecorder()
	bridge.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":"gemini-test-high"`) || !strings.Contains(rec.Body.String(), `"id":"claude-test"`) {
		t.Fatalf("models = %d %s", rec.Code, rec.Body.String())
	}
}

// The client's reasoning level becomes agy's --effort, clamped to the efforts agy offers for
// the model: the highest one at or below the request, else the lowest.
func TestChatPassesTheReasoningLevelAsEffort(t *testing.T) {
	bridge, dir := newFakeBridge(t)
	for _, tc := range []struct{ model, reasoning, want string }{
		{"gemini-test", "max", "--effort xhigh"},
		{"gemini-test", "medium", "--effort low"},
		{"gemini-test", "minimal", "--effort low"},
		{"gemini-test", "high", "--effort high"},
		{"gemini-test", "", ""},
		{"gemini-test", "none", ""},
		{"gemini-test-high", "xhigh", ""},
	} {
		body := `{"model":"` + tc.model + `","reasoning_effort":"` + tc.reasoning + `","messages":[{"role":"user","content":"` + tc.model + tc.reasoning + `"}]}`
		if rec := chat(t, bridge, body); rec.Code != http.StatusOK {
			t.Fatalf("%s/%s: %d %s", tc.model, tc.reasoning, rec.Code, rec.Body.String())
		}
		call := lastLineOf(t, filepath.Join(dir, "calls"))
		if tc.want == "" && strings.Contains(call, "--effort") || tc.want != "" && !strings.Contains(call, "--model "+tc.model+" "+tc.want) {
			t.Fatalf("%s/%s: agy called with %q, want %q", tc.model, tc.reasoning, call, tc.want)
		}
	}
}
