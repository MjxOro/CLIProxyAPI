package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/agentlogin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	_ "github.com/router-for-me/CLIProxyAPI/v8/internal/translator"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
	"github.com/tidwall/gjson"
)

type fakeAgyHelper struct {
	mu              sync.Mutex
	createCalls     []map[string]any
	turnCalls       []map[string]any
	cancelCalls     []string
	deleteCalls     []string
	sessions        map[string]agentlogin.SessionSummary
	nextID          int
	rejectHostCWD   bool
	failTurn404Once bool
	customUsage     *agentlogin.Usage
	customLastStep  *agentlogin.Usage
	streamWaitCh    chan struct{}
	streamStartedCh chan struct{}
}

func newFakeAgyHelper(t *testing.T) (*fakeAgyHelper, *httptest.Server) {
	t.Helper()
	f := &fakeAgyHelper{
		sessions: make(map[string]agentlogin.SessionSummary),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /agy/sessions", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		list := make([]agentlogin.SessionSummary, 0, len(f.sessions))
		for _, s := range f.sessions {
			list = append(list, s)
		}
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"sessions": list})
	})
	mux.HandleFunc("POST /agy/sessions", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.createCalls = append(f.createCalls, body)
		cwd, _ := body["cwd"].(string)
		if f.rejectHostCWD && cwd != "" {
			f.mu.Unlock()
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "cwd is outside allowed host roots"})
			return
		}
		f.nextID++
		id := fmt.Sprintf("sess_%d", f.nextID)
		title, _ := body["title"].(string)
		model, _ := body["model"].(string)
		effort, _ := body["effort"].(string)
		mode, _ := body["mode"].(string)
		summary := agentlogin.SessionSummary{
			ID:     id,
			Title:  title,
			Status: "idle",
			Model:  model,
			Effort: effort,
			Mode:   mode,
			CWD:    cwd,
		}
		f.sessions[id] = summary
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"session": agentlogin.SessionDetail{SessionSummary: summary}})
	})
	mux.HandleFunc("POST /agy/sessions/{id}/turns", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		body["session_id"] = id

		f.mu.Lock()
		f.turnCalls = append(f.turnCalls, body)
		if f.failTurn404Once {
			f.failTurn404Once = false
			delete(f.sessions, id)
			f.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "session not found"})
			return
		}
		sess, ok := f.sessions[id]
		if !ok {
			f.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "session not found"})
			return
		}
		sess.TurnsCount++
		f.sessions[id] = sess
		waitCh := f.streamWaitCh
		startedCh := f.streamStartedCh
		f.mu.Unlock()

		stream, _ := body["stream"].(bool)
		prompt, _ := body["prompt"].(string)
		reply := "echo:" + prompt
		usage := agentlogin.Usage{
			InputTokens:     500,
			OutputTokens:    120,
			ThinkingTokens:  30,
			CacheReadTokens: 9500,
			TotalTokens:     10120,
		}
		var lastStep agentlogin.Usage
		f.mu.Lock()
		if f.customUsage != nil {
			usage = *f.customUsage
		}
		if f.customLastStep != nil {
			lastStep = *f.customLastStep
		}
		f.mu.Unlock()
		turn := agentlogin.TurnRecord{
			Index:         sess.TurnsCount,
			Prompt:        prompt,
			Response:      reply,
			Status:        "SUCCESS",
			Usage:         usage,
			LastStepUsage: lastStep,
		}

		if !stream {
			_ = json.NewEncoder(w).Encode(map[string]any{"session": sess, "turn": turn})
			return
		}

		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"event": "step_update",
			"step_update": map[string]any{
				"step_type":  "thinking",
				"text_delta": "checking files",
			},
		})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"event": "step_update",
			"step_update": map[string]any{
				"step_type":  "agent_response",
				"text_delta": "hello ",
			},
		})
		if flusher != nil {
			flusher.Flush()
		}
		if startedCh != nil {
			select {
			case <-startedCh:
			default:
				close(startedCh)
			}
		}
		if waitCh != nil {
			select {
			case <-waitCh:
			case <-r.Context().Done():
				return
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"event": "step_update",
			"step_update": map[string]any{
				"step_type":  "agent_response",
				"text_delta": "world",
			},
		})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"event":   "turn_complete",
			"session": sess,
			"turn":    turn,
		})
		if flusher != nil {
			flusher.Flush()
		}
	})
	mux.HandleFunc("POST /agy/sessions/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		f.mu.Lock()
		f.cancelCalls = append(f.cancelCalls, id)
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"session_id": id, "cancelled": true})
	})
	mux.HandleFunc("DELETE /agy/sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		f.mu.Lock()
		f.deleteCalls = append(f.deleteCalls, id)
		delete(f.sessions, id)
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"deleted": true, "session_id": id})
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return f, srv
}

func newTestAgyExecutor(srv *httptest.Server, cfg *config.Config) *AgySessionExecutor {
	exec := NewAgySessionExecutor(cfg, "")
	exec.baseURL = srv.URL
	exec.httpClient = srv.Client()
	return exec
}

func TestAgySessionExecutor_MultiTurnSessionReuseAndDeltaPrompt(t *testing.T) {
	helper, srv := newFakeAgyHelper(t)
	exec := newTestAgyExecutor(srv, &config.Config{})
	auth := &cliproxyauth.Auth{ID: AgyHostAuthID, Provider: AgyHostProvider}

	headers := http.Header{"X-Claude-Code-Session-Id": []string{"omp-session-42"}}
	turn1Payload := []byte(`{
		"model": "agy/gemini-4-neon",
		"max_tokens": 1024,
		"output_config": {"effort": "xhigh"},
		"messages": [
			{"role": "user", "content": [
				{"type": "text", "text": "<system-reminder>\nToday: 2026-12-09; current working directory: '/home/mjxoro/projects/CLIProxyAPI'.\n</system-reminder>"},
				{"type": "text", "text": "Fix the cache bug"}
			]}
		]
	}`)

	resp1, err1 := exec.Execute(context.Background(), auth, cliproxyexecutor.Request{
		Model:   "agy/gemini-4-neon",
		Payload: turn1Payload,
	}, cliproxyexecutor.Options{
		SourceFormat:    sdktranslator.FormatClaude,
		OriginalRequest: turn1Payload,
		Headers:         headers,
	})
	if err1 != nil {
		t.Fatalf("turn 1 Execute failed: %v", err1)
	}

	if got := gjson.GetBytes(resp1.Payload, "usage.input_tokens").Int(); got != 500 {
		t.Fatalf("turn 1 Anthropic uncached input_tokens = %d, want 500 (body=%s)", got, string(resp1.Payload))
	}
	if got := gjson.GetBytes(resp1.Payload, "usage.cache_read_input_tokens").Int(); got != 9500 {
		t.Fatalf("turn 1 Anthropic cache_read_input_tokens = %d, want 9500", got)
	}
	if got := gjson.GetBytes(resp1.Payload, "usage.output_tokens").Int(); got != 120 {
		t.Fatalf("turn 1 Anthropic output_tokens = %d, want 120", got)
	}

	helper.mu.Lock()
	if len(helper.createCalls) != 1 {
		t.Fatalf("expected 1 session create call, got %d", len(helper.createCalls))
	}
	create := helper.createCalls[0]
	helper.mu.Unlock()

	if create["mode"] != "auto" {
		t.Fatalf("create mode = %v, want auto", create["mode"])
	}
	if create["model"] != "gemini-4-neon" {
		t.Fatalf("create model = %v, want gemini-4-neon", create["model"])
	}
	if create["effort"] != "xhigh" {
		t.Fatalf("create effort = %v, want xhigh", create["effort"])
	}
	if create["cwd"] != "/home/mjxoro/projects/CLIProxyAPI" {
		t.Fatalf("create cwd = %v, want /home/mjxoro/projects/CLIProxyAPI", create["cwd"])
	}

	// Turn 2 mutates/prunes earlier history (simulating OMP compaction/pruning).
	// The executor must reuse the same persistent session and send ONLY the new user delta.
	turn2Payload := []byte(`{
		"model": "agy/gemini-4-neon",
		"max_tokens": 1024,
		"output_config": {"effort": "low"},
		"messages": [
			{"role": "user", "content": "[pruned earlier message]"},
			{"role": "assistant", "content": "Done fixing"},
			{"role": "user", "content": "Now run the tests"}
		]
	}`)
	_, err2 := exec.Execute(context.Background(), auth, cliproxyexecutor.Request{
		Model:   "agy/gemini-4-neon",
		Payload: turn2Payload,
	}, cliproxyexecutor.Options{
		SourceFormat:    sdktranslator.FormatClaude,
		OriginalRequest: turn2Payload,
		Headers:         headers,
	})
	if err2 != nil {
		t.Fatalf("turn 2 Execute failed: %v", err2)
	}

	helper.mu.Lock()
	defer helper.mu.Unlock()
	if len(helper.createCalls) != 1 {
		t.Fatalf("turn 2 should reuse existing session, got %d create calls", len(helper.createCalls))
	}
	if len(helper.turnCalls) != 2 {
		t.Fatalf("expected 2 turn calls, got %d", len(helper.turnCalls))
	}
	turn2 := helper.turnCalls[1]
	if turn2["prompt"] != "Now run the tests" {
		t.Fatalf("turn 2 prompt = %q, want only delta %q", turn2["prompt"], "Now run the tests")
	}
	if turn2["effort"] != "low" {
		t.Fatalf("turn 2 effort = %v, want low", turn2["effort"])
	}
	if turn2["mode"] != "auto" {
		t.Fatalf("turn 2 mode = %v, want auto", turn2["mode"])
	}
}

func TestAgySessionExecutor_RemoteCWDFallsBackToManagedWorkspace(t *testing.T) {
	helper, srv := newFakeAgyHelper(t)
	helper.rejectHostCWD = true
	exec := newTestAgyExecutor(srv, &config.Config{})
	auth := &cliproxyauth.Auth{ID: AgyHostAuthID, Provider: AgyHostProvider}

	payload := []byte(`{
		"model": "agy/gemini-4-hydrogen",
		"messages": [
			{"role": "system", "content": "Primary working directory: /Users/matthew/macbook-repo"},
			{"role": "user", "content": "Summarize architecture"}
		]
	}`)
	resp, errExec := exec.Execute(context.Background(), auth, cliproxyexecutor.Request{
		Model:   "agy/gemini-4-hydrogen",
		Payload: payload,
	}, cliproxyexecutor.Options{
		SourceFormat:    sdktranslator.FormatOpenAI,
		OriginalRequest: payload,
	})
	if errExec != nil {
		t.Fatalf("Execute failed after cwd fallback: %v", errExec)
	}
	if got := gjson.GetBytes(resp.Payload, "choices.0.message.content").String(); got != "echo:Summarize architecture" {
		t.Fatalf("unexpected reply: %q", got)
	}
	helper.mu.Lock()
	defer helper.mu.Unlock()
	if len(helper.createCalls) != 2 {
		t.Fatalf("expected 2 create attempts (host cwd then managed fallback), got %d", len(helper.createCalls))
	}
	if helper.createCalls[0]["cwd"] != "/Users/matthew/macbook-repo" {
		t.Fatalf("first create cwd = %v, want /Users/matthew/macbook-repo", helper.createCalls[0]["cwd"])
	}
	if _, hasCWD := helper.createCalls[1]["cwd"]; hasCWD {
		t.Fatalf("fallback create should omit cwd for managed workspace, got %v", helper.createCalls[1]["cwd"])
	}
}

func TestAgySessionExecutor_HubRestartRecoversSessionByTitle(t *testing.T) {
	helper, srv := newFakeAgyHelper(t)
	auth := &cliproxyauth.Auth{ID: AgyHostAuthID, Provider: AgyHostProvider}
	headers := http.Header{"X-Session-ID": []string{"persistent-conv-99"}}

	exec1 := newTestAgyExecutor(srv, &config.Config{})
	turn1 := []byte(`{"model":"agy/gemini-4-neon","messages":[{"role":"user","content":"Step 1"}]}`)
	if _, err := exec1.Execute(context.Background(), auth, cliproxyexecutor.Request{Model: "agy/gemini-4-neon", Payload: turn1}, cliproxyexecutor.Options{
		SourceFormat: sdktranslator.FormatOpenAI, OriginalRequest: turn1, Headers: headers,
	}); err != nil {
		t.Fatalf("exec1 turn 1 failed: %v", err)
	}

	// Simulate a brand-new hub container after zero-downtime rollout.
	exec2 := newTestAgyExecutor(srv, &config.Config{})
	turn2 := []byte(`{"model":"agy/gemini-4-neon","messages":[{"role":"user","content":"Step 1"},{"role":"assistant","content":"echo:Step 1"},{"role":"user","content":"Step 2"}]}`)
	if _, err := exec2.Execute(context.Background(), auth, cliproxyexecutor.Request{Model: "agy/gemini-4-neon", Payload: turn2}, cliproxyexecutor.Options{
		SourceFormat: sdktranslator.FormatOpenAI, OriginalRequest: turn2, Headers: headers,
	}); err != nil {
		t.Fatalf("exec2 turn 2 failed: %v", err)
	}

	helper.mu.Lock()
	defer helper.mu.Unlock()
	if len(helper.createCalls) != 1 {
		t.Fatalf("exec2 should have recovered session by title, got %d create calls", len(helper.createCalls))
	}
	if helper.turnCalls[1]["session_id"] != helper.turnCalls[0]["session_id"] {
		t.Fatalf("expected same session_id across restart: %v vs %v", helper.turnCalls[0]["session_id"], helper.turnCalls[1]["session_id"])
	}
	if helper.turnCalls[1]["prompt"] != "Step 2" {
		t.Fatalf("expected delta prompt 'Step 2', got %q", helper.turnCalls[1]["prompt"])
	}
}

func TestAgySessionExecutor_FreshConversationAfterClearCreatesNewSession(t *testing.T) {
	helper, srv := newFakeAgyHelper(t)
	exec := newTestAgyExecutor(srv, &config.Config{})
	auth := &cliproxyauth.Auth{ID: AgyHostAuthID, Provider: AgyHostProvider}
	headers := http.Header{"X-Session-ID": []string{"reused-header"}}

	reqA := []byte(`{"model":"agy/gemini-4-neon","messages":[{"role":"user","content":"First topic"}]}`)
	if _, err := exec.Execute(context.Background(), auth, cliproxyexecutor.Request{Model: "agy/gemini-4-neon", Payload: reqA}, cliproxyexecutor.Options{
		SourceFormat: sdktranslator.FormatOpenAI, OriginalRequest: reqA, Headers: headers,
	}); err != nil {
		t.Fatalf("first chat failed: %v", err)
	}

	// Second request has no prior assistant messages -> brand new chat after /clear.
	reqB := []byte(`{"model":"agy/gemini-4-neon","messages":[{"role":"user","content":"Unrelated new chat"}]}`)
	if _, err := exec.Execute(context.Background(), auth, cliproxyexecutor.Request{Model: "agy/gemini-4-neon", Payload: reqB}, cliproxyexecutor.Options{
		SourceFormat: sdktranslator.FormatOpenAI, OriginalRequest: reqB, Headers: headers,
	}); err != nil {
		t.Fatalf("second chat failed: %v", err)
	}

	helper.mu.Lock()
	defer helper.mu.Unlock()
	if len(helper.createCalls) != 2 {
		t.Fatalf("expected 2 distinct sessions after /clear, got %d", len(helper.createCalls))
	}
	if helper.turnCalls[0]["session_id"] == helper.turnCalls[1]["session_id"] {
		t.Fatalf("expected different session IDs, both used %v", helper.turnCalls[0]["session_id"])
	}
}

func TestAgySessionExecutor_DeletedSession404RecreatesAndSeeds(t *testing.T) {
	helper, srv := newFakeAgyHelper(t)
	exec := newTestAgyExecutor(srv, &config.Config{})
	auth := &cliproxyauth.Auth{ID: AgyHostAuthID, Provider: AgyHostProvider}
	headers := http.Header{"X-Session-ID": []string{"evicted-session"}}

	t1 := []byte(`{"model":"agy/gemini-4-neon","messages":[{"role":"user","content":"Alpha"}]}`)
	if _, err := exec.Execute(context.Background(), auth, cliproxyexecutor.Request{Model: "agy/gemini-4-neon", Payload: t1}, cliproxyexecutor.Options{
		SourceFormat: sdktranslator.FormatOpenAI, OriginalRequest: t1, Headers: headers,
	}); err != nil {
		t.Fatalf("turn 1 failed: %v", err)
	}

	helper.mu.Lock()
	helper.failTurn404Once = true
	helper.mu.Unlock()

	t2 := []byte(`{"model":"agy/gemini-4-neon","messages":[{"role":"user","content":"Alpha"},{"role":"assistant","content":"Beta"},{"role":"user","content":"Gamma"}]}`)
	if _, err := exec.Execute(context.Background(), auth, cliproxyexecutor.Request{Model: "agy/gemini-4-neon", Payload: t2}, cliproxyexecutor.Options{
		SourceFormat: sdktranslator.FormatOpenAI, OriginalRequest: t2, Headers: headers,
	}); err != nil {
		t.Fatalf("turn 2 after 404 recovery failed: %v", err)
	}

	helper.mu.Lock()
	defer helper.mu.Unlock()
	if len(helper.createCalls) != 2 {
		t.Fatalf("expected session recreation on 404, got %d create calls", len(helper.createCalls))
	}
	reseededPrompt, _ := helper.turnCalls[len(helper.turnCalls)-1]["prompt"].(string)
	if !strings.Contains(reseededPrompt, "<prior-conversation>") || !strings.Contains(reseededPrompt, "Gamma") {
		t.Fatalf("reseeded prompt missing prior conversation or new turn: %q", reseededPrompt)
	}
}

func TestAgySessionExecutor_StreamAnthropicAndOpenAI(t *testing.T) {
	_, srv := newFakeAgyHelper(t)
	exec := newTestAgyExecutor(srv, &config.Config{})
	auth := &cliproxyauth.Auth{ID: AgyHostAuthID, Provider: AgyHostProvider}

	for _, tc := range []struct {
		name   string
		format sdktranslator.Format
		body   []byte
		want   string
	}{
		{
			name:   "anthropic stream",
			format: sdktranslator.FormatClaude,
			body:   []byte(`{"model":"agy/gemini-4-neon","stream":true,"max_tokens":256,"messages":[{"role":"user","content":"Say hi"}]}`),
			want:   "hello ",
		},
		{
			name:   "openai stream",
			format: sdktranslator.FormatOpenAI,
			body:   []byte(`{"model":"agy/gemini-4-neon","stream":true,"messages":[{"role":"user","content":"Say hi"}]}`),
			want:   "world",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, errStream := exec.ExecuteStream(context.Background(), auth, cliproxyexecutor.Request{
				Model:   "agy/gemini-4-neon",
				Payload: tc.body,
			}, cliproxyexecutor.Options{
				SourceFormat:    tc.format,
				OriginalRequest: tc.body,
				Stream:          true,
				Headers:         http.Header{"X-Session-ID": []string{"stream-" + tc.name}},
			})
			if errStream != nil {
				t.Fatalf("ExecuteStream failed: %v", errStream)
			}
			var combined strings.Builder
			for chunk := range res.Chunks {
				if chunk.Err != nil {
					t.Fatalf("unexpected stream error: %v", chunk.Err)
				}
				combined.Write(chunk.Payload)
				combined.WriteByte('\n')
			}
			if !strings.Contains(combined.String(), tc.want) {
				t.Fatalf("stream output missing %q:\n%s", tc.want, combined.String())
			}
		})
	}
}

func TestAgySessionExecutor_CancelOnContextAbort(t *testing.T) {
	helper, srv := newFakeAgyHelper(t)
	helper.streamWaitCh = make(chan struct{})
	helper.streamStartedCh = make(chan struct{})
	defer close(helper.streamWaitCh)

	exec := newTestAgyExecutor(srv, &config.Config{})
	auth := &cliproxyauth.Auth{ID: AgyHostAuthID, Provider: AgyHostProvider}

	ctx, cancel := context.WithCancel(context.Background())
	body := []byte(`{"model":"agy/gemini-4-neon","stream":true,"messages":[{"role":"user","content":"Long task"}]}`)
	res, errStream := exec.ExecuteStream(ctx, auth, cliproxyexecutor.Request{
		Model:   "agy/gemini-4-neon",
		Payload: body,
	}, cliproxyexecutor.Options{
		SourceFormat:    sdktranslator.FormatOpenAI,
		OriginalRequest: body,
		Stream:          true,
		Headers:         http.Header{"X-Session-ID": []string{"abort-sess"}},
	})
	if errStream != nil {
		t.Fatalf("ExecuteStream failed: %v", errStream)
	}

	<-helper.streamStartedCh
	cancel()
	for range res.Chunks {
	}

	// Wait briefly via channel-safe poll for async cancel POST to hit localhost test server.
	ok := false
	for range 100 {
		helper.mu.Lock()
		n := len(helper.cancelCalls)
		helper.mu.Unlock()
		if n > 0 {
			ok = true
			break
		}
		// Yield to scheduler without long sleeps.
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/agy/sessions", nil)
		if r, err := srv.Client().Do(req); err == nil {
			_ = r.Body.Close()
		}
	}
	if !ok {
		t.Fatalf("expected POST /agy/sessions/{id}/cancel after client abort")
	}
}

func TestAgySessionExecutor_ReportsLastStepContextUsageInsteadOfCumulativeSum(t *testing.T) {
	helper, srv := newFakeAgyHelper(t)
	helper.customUsage = &agentlogin.Usage{
		InputTokens:     160000,
		OutputTokens:    28000,
		ThinkingTokens:  12000,
		CacheReadTokens: 2550000,
		TotalTokens:     188000,
	}
	helper.customLastStep = &agentlogin.Usage{
		InputTokens:     12000,
		OutputTokens:    1500,
		ThinkingTokens:  300,
		CacheReadTokens: 128000,
		TotalTokens:     13500,
	}

	exec := newTestAgyExecutor(srv, &config.Config{})
	auth := &cliproxyauth.Auth{ID: AgyHostAuthID, Provider: AgyHostProvider}

	// Non-streaming Claude Messages response must report last-step context size (12k + 128k),
	// not the 2.71M cumulative multi-step sum.
	body := []byte(`{"model":"agy/gemini-4-neon","max_tokens":256,"messages":[{"role":"user","content":"Check repo"}]}`)
	resp, err := exec.Execute(context.Background(), auth, cliproxyexecutor.Request{
		Model:   "agy/gemini-4-neon",
		Payload: body,
	}, cliproxyexecutor.Options{
		SourceFormat:    sdktranslator.FormatClaude,
		OriginalRequest: body,
		Headers:         http.Header{"X-Session-ID": []string{"ctx-usage-sess"}},
	})
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	inTok := gjson.GetBytes(resp.Payload, "usage.input_tokens").Int()
	cacheTok := gjson.GetBytes(resp.Payload, "usage.cache_read_input_tokens").Int()
	outTok := gjson.GetBytes(resp.Payload, "usage.output_tokens").Int()
	if inTok != 12000 || cacheTok != 128000 || outTok != 1500 {
		t.Fatalf("non-stream Claude usage = in:%d cache:%d out:%d, want 12000/128000/1500; payload=%s", inTok, cacheTok, outTok, resp.Payload)
	}

	// Streaming OpenAI response must likewise report prompt_tokens = 140000, cached_tokens = 128000.
	streamBody := []byte(`{"model":"agy/gemini-4-neon","stream":true,"messages":[{"role":"user","content":"Check repo"}]}`)
	res, errStream := exec.ExecuteStream(context.Background(), auth, cliproxyexecutor.Request{
		Model:   "agy/gemini-4-neon",
		Payload: streamBody,
	}, cliproxyexecutor.Options{
		SourceFormat:    sdktranslator.FormatOpenAI,
		OriginalRequest: streamBody,
		Stream:          true,
		Headers:         http.Header{"X-Session-ID": []string{"ctx-usage-stream"}},
	})
	if errStream != nil {
		t.Fatalf("ExecuteStream failed: %v", errStream)
	}
	var combined strings.Builder
	for chunk := range res.Chunks {
		if chunk.Err != nil {
			t.Fatalf("unexpected stream error: %v", chunk.Err)
		}
		combined.Write(chunk.Payload)
		combined.WriteByte('\n')
	}
	if !strings.Contains(combined.String(), `"prompt_tokens":140000`) || !strings.Contains(combined.String(), `"cached_tokens":128000`) {
		t.Fatalf("stream usage did not use last-step context window:\n%s", combined.String())
	}
}

func TestAgySessionExecutor_DeletesReplacedAndEphemeralCompactionSessions(t *testing.T) {
	helper, srv := newFakeAgyHelper(t)
	exec := newTestAgyExecutor(srv, &config.Config{})
	auth := &cliproxyauth.Auth{ID: AgyHostAuthID, Provider: AgyHostProvider}
	headers := http.Header{"X-Session-ID": []string{"cleanup-sess"}}

	// Turn 1 binds sess_1.
	body1 := []byte(`{"model":"agy/gemini-4-neon","messages":[{"role":"user","content":"First"}]}`)
	if _, err := exec.Execute(context.Background(), auth, cliproxyexecutor.Request{
		Model: "agy/gemini-4-neon", Payload: body1,
	}, cliproxyexecutor.Options{
		SourceFormat: sdktranslator.FormatOpenAI, OriginalRequest: body1, Headers: headers,
	}); err != nil {
		t.Fatalf("turn 1 failed: %v", err)
	}

	// Compaction / handoff maintenance turn should be ephemeral and auto-deleted without disturbing sess_1.
	compactBody := []byte(`{"model":"agy/gemini-4-neon","messages":[{"role":"user","content":"Context replaced. The <handoff> below...\n## Key Decisions\n## Next Steps\n</output>\n<instruction>\nAdditional focus: Threshold-triggered maintenance: preserve state.\n</instruction>"}]}`)
	if _, err := exec.Execute(context.Background(), auth, cliproxyexecutor.Request{
		Model: "agy/gemini-4-neon", Payload: compactBody,
	}, cliproxyexecutor.Options{
		SourceFormat: sdktranslator.FormatOpenAI, OriginalRequest: compactBody, Headers: headers,
	}); err != nil {
		t.Fatalf("compaction turn failed: %v", err)
	}

	// /clear (no prior assistant turn) under the same session header replaces and deletes sess_1.
	bodyClear := []byte(`{"model":"agy/gemini-4-neon","messages":[{"role":"user","content":"Fresh topic"}]}`)
	if _, err := exec.Execute(context.Background(), auth, cliproxyexecutor.Request{
		Model: "agy/gemini-4-neon", Payload: bodyClear,
	}, cliproxyexecutor.Options{
		SourceFormat: sdktranslator.FormatOpenAI, OriginalRequest: bodyClear, Headers: headers,
	}); err != nil {
		t.Fatalf("clear turn failed: %v", err)
	}

	// Poll briefly for async DELETE calls on sess_2 (ephemeral) and sess_1 (replaced).
	gotDeleted := map[string]bool{}
	for range 100 {
		helper.mu.Lock()
		for _, id := range helper.deleteCalls {
			gotDeleted[id] = true
		}
		helper.mu.Unlock()
		if gotDeleted["sess_1"] && gotDeleted["sess_2"] {
			break
		}
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/agy/sessions", nil)
		if r, err := srv.Client().Do(req); err == nil {
			_ = r.Body.Close()
		}
	}
	if !gotDeleted["sess_1"] || !gotDeleted["sess_2"] {
		t.Fatalf("expected DELETE for replaced sess_1 and ephemeral sess_2, got: %+v", gotDeleted)
	}
}
