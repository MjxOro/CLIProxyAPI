package executor

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/agentlogin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	_ "github.com/router-for-me/CLIProxyAPI/v8/internal/translator"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
	"github.com/tidwall/gjson"
)

type fakeAgyHelper struct {
	mu                 sync.Mutex
	createCalls        []map[string]any
	turnCalls          []map[string]any
	cancelCalls        []string
	deleteCalls        []string
	sessions           map[string]agentlogin.SessionSummary
	nextID             int
	rejectHostCWD      bool
	failTurn404Once    bool
	customUsage        *agentlogin.Usage
	customLastStep     *agentlogin.Usage
	customStreamEvents []map[string]any
	streamWaitCh       chan struct{}
	streamStartedCh    chan struct{}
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
		if rawAtts, okAtts := body["attachments"].([]any); okAtts {
			seen := make(map[string]struct{}, len(sess.StagedAttachmentDigests))
			for _, d := range sess.StagedAttachmentDigests {
				seen[d] = struct{}{}
			}
			for _, rawItem := range rawAtts {
				item, _ := rawItem.(map[string]any)
				b64, _ := item["data_base64"].(string)
				if d, errD := agentlogin.TurnAttachmentDigest(agentlogin.TurnAttachment{DataBase64: b64}); errD == nil && d != "" {
					if _, exists := seen[d]; !exists {
						seen[d] = struct{}{}
						sess.StagedAttachmentDigests = append(sess.StagedAttachmentDigests, d)
					}
				}
			}
		}
		f.sessions[id] = sess
		sessSnap := sess
		if len(sess.StagedAttachmentDigests) > 0 {
			sessSnap.StagedAttachmentDigests = append([]string(nil), sess.StagedAttachmentDigests...)
		}
		var customEvents []map[string]any
		if len(f.customStreamEvents) > 0 {
			customEvents = append([]map[string]any(nil), f.customStreamEvents...)
		}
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
			_ = json.NewEncoder(w).Encode(map[string]any{"session": sessSnap, "turn": turn})
			return
		}

		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		if len(customEvents) > 0 {
			for _, ev := range customEvents {
				_ = json.NewEncoder(w).Encode(ev)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"event":   "turn_complete",
				"session": sessSnap,
				"turn":    turn,
			})
			if flusher != nil {
				flusher.Flush()
			}
			return
		}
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
			"session": sessSnap,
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

	// Wait briefly for async cancel POST to hit localhost test server.
	ok := false
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		helper.mu.Lock()
		n := len(helper.cancelCalls)
		helper.mu.Unlock()
		if n > 0 {
			ok = true
			break
		}
		time.Sleep(10 * time.Millisecond)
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

	// Wait briefly for async DELETE calls on sess_2 (ephemeral) and sess_1 (replaced).
	gotDeleted := map[string]bool{}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		helper.mu.Lock()
		for _, id := range helper.deleteCalls {
			gotDeleted[id] = true
		}
		helper.mu.Unlock()
		if gotDeleted["sess_1"] && gotDeleted["sess_2"] {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !gotDeleted["sess_1"] || !gotDeleted["sess_2"] {
		t.Fatalf("expected DELETE for replaced sess_1 and ephemeral sess_2, got: %+v", gotDeleted)
	}
}

func TestAgySessionExecutor_ForwardsMediaAttachmentsAcrossFormats(t *testing.T) {
	helper, srv := newFakeAgyHelper(t)
	exec := newTestAgyExecutor(srv, &config.Config{})
	auth := &cliproxyauth.Auth{ID: AgyHostAuthID, Provider: AgyHostProvider}

	// 1. Anthropic Messages with base64 photo + PDF document + image-only follow-up + text-only follow-up.
	headers := http.Header{"X-Claude-Code-Session-Id": []string{"media-claude-session"}}
	turn1 := []byte(`{
		"model": "agy/gemini-4-neon",
		"max_tokens": 1024,
		"messages": [{
			"role": "user",
			"content": [
				{"type": "text", "text": "Log my Chipotle receipt:"},
				{"type": "image", "source": {"type": "base64", "media_type": "image/jpeg", "data": "/9j/4AAQSkZJRg=="}},
				{"type": "document", "filename": "nutrition.pdf", "source": {"type": "base64", "media_type": "application/pdf", "data": "JVBERi0xLjQK"}}
			]
		}]
	}`)
	if _, err := exec.Execute(context.Background(), auth, cliproxyexecutor.Request{
		Model: "agy/gemini-4-neon", Payload: turn1,
	}, cliproxyexecutor.Options{
		SourceFormat: sdktranslator.FormatClaude, OriginalRequest: turn1, Headers: headers,
	}); err != nil {
		t.Fatalf("claude media turn 1 failed: %v", err)
	}

	// Turn 2: text-only follow-up in same session must NOT re-send Turn 1 attachments.
	turn2 := []byte(`{
		"model": "agy/gemini-4-neon",
		"max_tokens": 1024,
		"messages": [
			{"role": "user", "content": [
				{"type": "text", "text": "Log my Chipotle receipt:"},
				{"type": "image", "source": {"type": "base64", "media_type": "image/jpeg", "data": "/9j/4AAQSkZJRg=="}}
			]},
			{"role": "assistant", "content": "Logged it!"},
			{"role": "user", "content": "How much protein was that?"}
		]
	}`)
	if _, err := exec.Execute(context.Background(), auth, cliproxyexecutor.Request{
		Model: "agy/gemini-4-neon", Payload: turn2,
	}, cliproxyexecutor.Options{
		SourceFormat: sdktranslator.FormatClaude, OriginalRequest: turn2, Headers: headers,
	}); err != nil {
		t.Fatalf("claude text follow-up turn 2 failed: %v", err)
	}

	// Turn 3: image-only follow-up (no text block) via streaming must send ONLY the new image.
	turn3 := []byte(`{
		"model": "agy/gemini-4-neon",
		"max_tokens": 1024,
		"stream": true,
		"messages": [
			{"role": "user", "content": [
				{"type": "image", "source": {"type": "base64", "media_type": "image/jpeg", "data": "/9j/4AAQSkZJRg=="}}
			]},
			{"role": "assistant", "content": "Logged it!"},
			{"role": "user", "content": [
				{"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": "iVBORw0KGgo="}}
			]}
		]
	}`)
	streamRes, errStream := exec.ExecuteStream(context.Background(), auth, cliproxyexecutor.Request{
		Model: "agy/gemini-4-neon", Payload: turn3,
	}, cliproxyexecutor.Options{
		SourceFormat: sdktranslator.FormatClaude, OriginalRequest: turn3, Stream: true, Headers: headers,
	})
	if errStream != nil {
		t.Fatalf("claude image-only stream turn 3 failed: %v", errStream)
	}
	for chunk := range streamRes.Chunks {
		if chunk.Err != nil {
			t.Fatalf("unexpected stream error: %v", chunk.Err)
		}
	}

	// 2. OpenAI Chat with image data URL, remote image URL, input_audio, video_url, and file.
	openAIBody := []byte(`{
		"model": "agy/gemini-4-neon",
		"messages": [{
			"role": "user",
			"content": [
				{"type": "text", "text": "Analyze all media"},
				{"type": "image_url", "image_url": {"url": "data:image/webp;base64,UklGRh4AAABXRUJQ"}},
				{"type": "image_url", "image_url": {"url": "https://example.com/photo.jpg"}},
				{"type": "input_audio", "input_audio": {"data": "UklGRg==", "format": "wav"}},
				{"type": "video_url", "video_url": {"url": "data:video/mp4;base64,AAAAIGZ0eXA="}},
				{"type": "file", "file": {"filename": "report.pdf", "file_data": "data:application/pdf;base64,JVBERi0="}}
			]
		}]
	}`)
	if _, err := exec.Execute(context.Background(), auth, cliproxyexecutor.Request{
		Model: "agy/gemini-4-neon", Payload: openAIBody,
	}, cliproxyexecutor.Options{
		SourceFormat: sdktranslator.FormatOpenAI, OriginalRequest: openAIBody,
		Headers: http.Header{"X-Session-ID": []string{"media-openai-session"}},
	}); err != nil {
		t.Fatalf("openai multimodal turn failed: %v", err)
	}

	helper.mu.Lock()
	defer helper.mu.Unlock()
	if len(helper.turnCalls) != 4 {
		t.Fatalf("expected 4 turn calls, got %d", len(helper.turnCalls))
	}

	// Assert Turn 1 (Claude JPEG + PDF).
	t1Prompt, _ := helper.turnCalls[0]["prompt"].(string)
	if strings.Contains(t1Prompt, "[image attachment omitted]") {
		t.Fatalf("turn 1 prompt must not omit image: %q", t1Prompt)
	}
	t1Atts, _ := helper.turnCalls[0]["attachments"].([]any)
	if len(t1Atts) != 2 {
		t.Fatalf("turn 1 attachments count = %d, want 2: %+v", len(t1Atts), helper.turnCalls[0]["attachments"])
	}
	att0, _ := t1Atts[0].(map[string]any)
	att1, _ := t1Atts[1].(map[string]any)
	if att0["media_type"] != "image/jpeg" || att0["data_base64"] != "/9j/4AAQSkZJRg==" {
		t.Fatalf("turn 1 attachment 0 mismatch: %+v", att0)
	}
	if att1["media_type"] != "application/pdf" || att1["filename"] != "nutrition.pdf" || att1["data_base64"] != "JVBERi0xLjQK" {
		t.Fatalf("turn 1 attachment 1 mismatch: %+v", att1)
	}
	if !strings.Contains(t1Prompt, agentlogin.AttachmentPlaceholder(att0["id"].(string))) {
		t.Fatalf("turn 1 prompt missing placeholder for att0: %q", t1Prompt)
	}

	// Assert Turn 2 (text-only follow-up sends no attachments).
	if _, hasAtts := helper.turnCalls[1]["attachments"]; hasAtts {
		t.Fatalf("turn 2 text-only follow-up must not re-send Turn 1 attachments: %+v", helper.turnCalls[1]["attachments"])
	}

	// Assert Turn 3 (image-only streaming follow-up sends ONLY the new PNG).
	t3Atts, _ := helper.turnCalls[2]["attachments"].([]any)
	if len(t3Atts) != 1 {
		t.Fatalf("turn 3 attachments count = %d, want 1: %+v", len(t3Atts), helper.turnCalls[2]["attachments"])
	}
	t3Att0, _ := t3Atts[0].(map[string]any)
	if t3Att0["media_type"] != "image/png" || t3Att0["data_base64"] != "iVBORw0KGgo=" {
		t.Fatalf("turn 3 attachment mismatch: %+v", t3Att0)
	}

	// Assert Turn 4 (OpenAI multimodal: webp + wav + mp4 + pdf as attachments, https URL preserved in text).
	t4Prompt, _ := helper.turnCalls[3]["prompt"].(string)
	if !strings.Contains(t4Prompt, "https://example.com/photo.jpg") {
		t.Fatalf("turn 4 prompt should preserve remote image URL: %q", t4Prompt)
	}
	t4Atts, _ := helper.turnCalls[3]["attachments"].([]any)
	if len(t4Atts) != 4 {
		t.Fatalf("turn 4 attachments count = %d, want 4: %+v", len(t4Atts), helper.turnCalls[3]["attachments"])
	}
	wantTypes := []string{"image/webp", "audio/wav", "video/mp4", "application/pdf"}
	for i, wantType := range wantTypes {
		item, _ := t4Atts[i].(map[string]any)
		if item["media_type"] != wantType {
			t.Fatalf("turn 4 attachment %d media_type = %v, want %q", i, item["media_type"], wantType)
		}
	}
}

func TestAgySessionExecutor_MidConversationSwitchPreservesCurrentAndPriorPhotos(t *testing.T) {
	helper, srv := newFakeAgyHelper(t)
	exec := newTestAgyExecutor(srv, &config.Config{})
	auth := &cliproxyauth.Auth{ID: AgyHostAuthID, Provider: AgyHostProvider}

	// Simulate switching from another model mid-conversation with a photo in prior history AND a new photo in the latest turn.
	body := []byte(`{
		"model": "agy/gemini-4-neon",
		"max_tokens": 1024,
		"messages": [
			{"role": "user", "content": [
				{"type": "text", "text": "Yesterday meal:"},
				{"type": "image", "source": {"type": "base64", "media_type": "image/jpeg", "data": "cHJpb3I="}}
			]},
			{"role": "assistant", "content": "Logged yesterday's meal."},
			{"role": "user", "content": [
				{"type": "text", "text": "Tonight Chipotle bowl:"},
				{"type": "image", "source": {"type": "base64", "media_type": "image/jpeg", "data": "Y3VycmVudA=="}}
			]}
		]
	}`)
	if _, err := exec.Execute(context.Background(), auth, cliproxyexecutor.Request{
		Model: "agy/gemini-4-neon", Payload: body,
	}, cliproxyexecutor.Options{
		SourceFormat: sdktranslator.FormatClaude, OriginalRequest: body,
		Headers: http.Header{"X-Session-ID": []string{"mid-switch-media"}},
	}); err != nil {
		t.Fatalf("mid-conversation switch execute failed: %v", err)
	}

	helper.mu.Lock()
	defer helper.mu.Unlock()
	if len(helper.turnCalls) != 1 {
		t.Fatalf("expected 1 turn call, got %d", len(helper.turnCalls))
	}
	atts, _ := helper.turnCalls[0]["attachments"].([]any)
	if len(atts) != 2 {
		t.Fatalf("expected both prior and current attachments on fresh seeded session, got %d: %+v", len(atts), atts)
	}
	a0, _ := atts[0].(map[string]any)
	a1, _ := atts[1].(map[string]any)
	if a0["data_base64"] != "cHJpb3I=" || a1["data_base64"] != "Y3VycmVudA==" {
		t.Fatalf("expected chronological attachment order [prior, current], got %+v", atts)
	}
}

func TestAgySessionExecutor_PayloadConfigAppliedBeforeMediaExtraction(t *testing.T) {
	helper, srv := newFakeAgyHelper(t)
	cfg := &config.Config{
		Payload: config.PayloadConfig{
			Override: []config.PayloadRule{
				{
					Models: []config.PayloadModelRule{{Name: "agy/gemini-4-neon", Protocol: "openai"}},
					Params: map[string]any{
						"messages.0.content.0.text": "Overridden instruction",
					},
				},
			},
		},
	}
	exec := newTestAgyExecutor(srv, cfg)
	auth := &cliproxyauth.Auth{ID: AgyHostAuthID, Provider: AgyHostProvider}

	body := []byte(`{
		"model": "agy/gemini-4-neon",
		"messages": [{
			"role": "user",
			"content": [
				{"type": "text", "text": "Original instruction"},
				{"type": "image_url", "image_url": {"url": "data:image/png;base64,iVBORw0KGgo="}}
			]
		}]
	}`)
	if _, err := exec.Execute(context.Background(), auth, cliproxyexecutor.Request{
		Model: "agy/gemini-4-neon", Payload: body,
	}, cliproxyexecutor.Options{
		SourceFormat: sdktranslator.FormatOpenAI, OriginalRequest: body,
		Headers: http.Header{"X-Session-ID": []string{"payload-order-media"}},
	}); err != nil {
		t.Fatalf("Execute failed: %v", err)
	}

	helper.mu.Lock()
	defer helper.mu.Unlock()
	gotPrompt, _ := helper.turnCalls[0]["prompt"].(string)
	if !strings.Contains(gotPrompt, "Overridden instruction") || strings.Contains(gotPrompt, "Original instruction") {
		t.Fatalf("payload config override was not honored before prompt/media extraction: %q", gotPrompt)
	}
	atts, _ := helper.turnCalls[0]["attachments"].([]any)
	if len(atts) != 1 {
		t.Fatalf("expected 1 preserved image attachment after payload config, got %d", len(atts))
	}
}

func TestAgySessionExecutor_StreamsToolStepProgressWithDeduplication(t *testing.T) {
	helper, srv := newFakeAgyHelper(t)
	longQuery := strings.Repeat("q", 200)
	helper.customStreamEvents = []map[string]any{
		{
			"event": "step_update",
			"step_update": map[string]any{
				"step_index": 1,
				"state":      "ACTIVE",
				"step_type":  "tool",
				"tool_name":  "run_command",
				"tool_info": map[string]any{
					"name":       "run_command",
					"parameters": map[string]any{"CommandLine": "pwd\necho SECOND_LINE_HIDDEN"},
				},
			},
		},
		// Duplicate ACTIVE update for step_index 1 must be deduplicated.
		{
			"event": "step_update",
			"step_update": map[string]any{
				"step_index": 1,
				"state":      "ACTIVE",
				"step_type":  "tool",
				"tool_name":  "run_command",
				"tool_info": map[string]any{
					"name":       "run_command",
					"parameters": map[string]any{"CommandLine": "pwd"},
				},
			},
		},
		// DONE update for step_index 1 must not re-emit.
		{
			"event": "step_update",
			"step_update": map[string]any{
				"step_index": 1,
				"state":      "DONE",
				"step_type":  "tool",
				"tool_name":  "run_command",
			},
		},
		// tool_call step type with safe Path field (must not dump Content).
		{
			"event": "step_update",
			"step_update": map[string]any{
				"step_index": 2,
				"state":      "ACTIVE",
				"step_type":  "tool_call",
				"tool_name":  "write_file",
				"tool_info": map[string]any{
					"name": "write_file",
					"parameters": map[string]any{
						"Path":    "/repo/main.go",
						"Content": "TOP_SECRET_FILE_BODY_DO_NOT_LEAK",
					},
				},
			},
		},
		{
			"event": "step_update",
			"step_update": map[string]any{
				"step_index": 2,
				"state":      "DONE",
				"step_type":  "tool_call",
				"tool_name":  "write_file",
			},
		},
		// Empty state + fallback to tool_info.name + long query truncated to 140 runes.
		{
			"event": "step_update",
			"step_update": map[string]any{
				"step_index": 3,
				"step_type":  "tool",
				"tool_info": map[string]any{
					"name":       "search_web",
					"parameters": map[string]any{"query": longQuery},
				},
			},
		},
		// toolSummary takes precedence over CommandLine so command args/secrets stay hidden.
		{
			"event": "step_update",
			"step_update": map[string]any{
				"step_index": 4,
				"state":      "ACTIVE",
				"step_type":  "tool",
				"tool_name":  "run_command",
				"tool_info": map[string]any{
					"name": "run_command",
					"parameters": map[string]any{
						"toolSummary": "Unit test execution",
						"CommandLine": "TOKEN=sk-secret go test ./...",
					},
				},
			},
		},
		// DONE-only tool step must not emit.
		{
			"event": "step_update",
			"step_update": map[string]any{
				"step_index": 5,
				"state":      "DONE",
				"step_type":  "tool",
				"tool_name":  "done_only_tool",
				"tool_info": map[string]any{
					"name":       "done_only_tool",
					"parameters": map[string]any{"Path": "/ignored"},
				},
			},
		},
		{
			"event": "step_update",
			"step_update": map[string]any{
				"step_index": 6,
				"state":      "ACTIVE",
				"step_type":  "agent_response",
				"text_delta": "Finished checks.",
			},
		},
	}

	exec := newTestAgyExecutor(srv, &config.Config{})
	auth := &cliproxyauth.Auth{ID: AgyHostAuthID, Provider: AgyHostProvider}

	wantTruncatedQuery := strings.Repeat("q", agyMaxToolProgressTargetRunes-3) + "..."

	for _, tc := range []struct {
		name   string
		format sdktranslator.Format
		body   []byte
	}{
		{
			name:   "openai",
			format: sdktranslator.FormatOpenAI,
			body:   []byte(`{"model":"agy/gemini-4-neon","stream":true,"messages":[{"role":"user","content":"Run checks"}]}`),
		},
		{
			name:   "claude",
			format: sdktranslator.FormatClaude,
			body:   []byte(`{"model":"agy/gemini-4-neon","stream":true,"max_tokens":256,"messages":[{"role":"user","content":"Run checks"}]}`),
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
				Headers:         http.Header{"X-Session-ID": []string{"tool-stream-" + tc.name}},
			})
			if errStream != nil {
				t.Fatalf("ExecuteStream failed: %v", errStream)
			}

			var reasoning strings.Builder
			var content strings.Builder
			var rawAll strings.Builder
			for chunk := range res.Chunks {
				if chunk.Err != nil {
					t.Fatalf("unexpected stream error: %v", chunk.Err)
				}
				rawAll.Write(chunk.Payload)
				rawAll.WriteByte('\n')
				for _, line := range strings.Split(string(chunk.Payload), "\n") {
					trimmed := strings.TrimSpace(line)
					if trimmed == "" {
						continue
					}
					data := trimmed
					if strings.HasPrefix(trimmed, "data:") {
						data = strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
					} else if !strings.HasPrefix(trimmed, "{") {
						continue
					}
					if data == "" || data == "[DONE]" {
						continue
					}
					if tc.format == sdktranslator.FormatOpenAI {
						reasoning.WriteString(gjson.Get(data, "choices.0.delta.reasoning_content").String())
						content.WriteString(gjson.Get(data, "choices.0.delta.content").String())
					} else {
						reasoning.WriteString(gjson.Get(data, "delta.thinking").String())
						content.WriteString(gjson.Get(data, "delta.text").String())
					}
				}
			}

			gotReasoning := reasoning.String()
			gotContent := content.String()
			gotRaw := rawAll.String()

			if gotCount := strings.Count(gotReasoning, "[tool] run_command: pwd\n"); gotCount != 1 {
				t.Fatalf("expected [tool] run_command: pwd once in reasoning, got %d:\n%s", gotCount, gotReasoning)
			}
			if gotCount := strings.Count(gotReasoning, "[tool] write_file: /repo/main.go\n"); gotCount != 1 {
				t.Fatalf("expected [tool] write_file: /repo/main.go once in reasoning, got %d:\n%s", gotCount, gotReasoning)
			}
			if !strings.Contains(gotReasoning, "[tool] search_web: "+wantTruncatedQuery+"\n") {
				t.Fatalf("expected truncated search_web progress line in reasoning:\n%s", gotReasoning)
			}
			if !strings.Contains(gotReasoning, "[tool] run_command: Unit test execution\n") {
				t.Fatalf("expected toolSummary progress line in reasoning:\n%s", gotReasoning)
			}
			for _, forbidden := range []string{"SECOND_LINE_HIDDEN", "TOP_SECRET_FILE_BODY_DO_NOT_LEAK", "TOKEN=sk-secret", "done_only_tool", longQuery} {
				if strings.Contains(gotRaw, forbidden) {
					t.Fatalf("stream output leaked forbidden string %q:\n%s", forbidden, gotRaw)
				}
			}
			if !strings.Contains(gotContent, "Finished checks.") {
				t.Fatalf("expected final response in content, got %q", gotContent)
			}
		})
	}
}

func TestAgySessionExecutor_ReusedSessionAlreadyStagedAndUnstagedPriorMediaRecovery(t *testing.T) {
	helper, srv := newFakeAgyHelper(t)
	auth := &cliproxyauth.Auth{ID: AgyHostAuthID, Provider: AgyHostProvider}

	receiptB64 := base64.StdEncoding.EncodeToString([]byte{0xff, 0xd8, 0xff, 0xe0, 0x01, 0x02, 0x03})
	olderB64 := base64.StdEncoding.EncodeToString([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x0a})
	newerB64 := base64.StdEncoding.EncodeToString([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x0b})

	t.Run("already staged prior image is not re-uploaded across turns or hub restart", func(t *testing.T) {
		exec1 := newTestAgyExecutor(srv, &config.Config{})
		headers := http.Header{"X-Session-ID": []string{"staged-media-sess"}}

		turn1 := []byte(fmt.Sprintf(`{
			"model": "agy/gemini-4-neon",
			"max_tokens": 512,
			"messages": [{
				"role": "user",
				"content": [
					{"type": "text", "text": "Log this receipt"},
					{"type": "image", "source": {"type": "base64", "media_type": "image/jpeg", "data": %q}}
				]
			}]
		}`, receiptB64))
		if _, err := exec1.Execute(context.Background(), auth, cliproxyexecutor.Request{
			Model: "agy/gemini-4-neon", Payload: turn1,
		}, cliproxyexecutor.Options{
			SourceFormat: sdktranslator.FormatClaude, OriginalRequest: turn1, Headers: headers,
		}); err != nil {
			t.Fatalf("turn 1 failed: %v", err)
		}

		// Follow-up turn in same executor must NOT re-upload receipt.
		turn2 := []byte(fmt.Sprintf(`{
			"model": "agy/gemini-4-neon",
			"max_tokens": 512,
			"messages": [
				{"role": "user", "content": [
					{"type": "text", "text": "Log this receipt"},
					{"type": "image", "source": {"type": "base64", "media_type": "image/jpeg", "data": %q}}
				]},
				{"role": "assistant", "content": "Logged!"},
				{"role": "user", "content": "How much tax?"}
			]
		}`, receiptB64))
		if _, err := exec1.Execute(context.Background(), auth, cliproxyexecutor.Request{
			Model: "agy/gemini-4-neon", Payload: turn2,
		}, cliproxyexecutor.Options{
			SourceFormat: sdktranslator.FormatClaude, OriginalRequest: turn2, Headers: headers,
		}); err != nil {
			t.Fatalf("turn 2 failed: %v", err)
		}

		// Simulated hub restart: fresh executor recovers session + StagedAttachmentDigests from GET /agy/sessions.
		exec2 := newTestAgyExecutor(srv, &config.Config{})
		turn3 := []byte(fmt.Sprintf(`{
			"model": "agy/gemini-4-neon",
			"max_tokens": 512,
			"messages": [
				{"role": "user", "content": [
					{"type": "text", "text": "Log this receipt"},
					{"type": "image", "source": {"type": "base64", "media_type": "image/jpeg", "data": %q}}
				]},
				{"role": "assistant", "content": "Logged!"},
				{"role": "user", "content": "How much tax?"},
				{"role": "assistant", "content": "$1.20"},
				{"role": "user", "content": "And the subtotal?"}
			]
		}`, receiptB64))
		if _, err := exec2.Execute(context.Background(), auth, cliproxyexecutor.Request{
			Model: "agy/gemini-4-neon", Payload: turn3,
		}, cliproxyexecutor.Options{
			SourceFormat: sdktranslator.FormatClaude, OriginalRequest: turn3, Headers: headers,
		}); err != nil {
			t.Fatalf("turn 3 after restart failed: %v", err)
		}

		helper.mu.Lock()
		defer helper.mu.Unlock()
		if len(helper.turnCalls) != 3 {
			t.Fatalf("expected 3 turn calls, got %d", len(helper.turnCalls))
		}
		if _, hasAtts := helper.turnCalls[1]["attachments"]; hasAtts {
			t.Fatalf("turn 2 unexpectedly re-uploaded already-staged image: %+v", helper.turnCalls[1]["attachments"])
		}
		if _, hasAtts := helper.turnCalls[2]["attachments"]; hasAtts {
			t.Fatalf("turn 3 after restart unexpectedly re-uploaded already-staged image: %+v", helper.turnCalls[2]["attachments"])
		}
	})

	t.Run("pre-media reused session recovers unstaged prior image once then stops re-uploading", func(t *testing.T) {
		headers := http.Header{"X-Session-ID": []string{"premedia-recovery-sess"}}

		// Turn 1 simulates an older pre-media hub that omitted images and recorded no staged digests.
		preMediaExec := newTestAgyExecutor(srv, &config.Config{})
		turn1PreMedia := []byte(`{
			"model": "agy/gemini-4-neon",
			"max_tokens": 512,
			"messages": [{"role": "user", "content": "Log my receipt\n[image attachment omitted]"}]
		}`)
		if _, err := preMediaExec.Execute(context.Background(), auth, cliproxyexecutor.Request{
			Model: "agy/gemini-4-neon", Payload: turn1PreMedia,
		}, cliproxyexecutor.Options{
			SourceFormat: sdktranslator.FormatClaude, OriginalRequest: turn1PreMedia, Headers: headers,
		}); err != nil {
			t.Fatalf("pre-media turn 1 failed: %v", err)
		}

		helper.mu.Lock()
		startCreates := len(helper.createCalls)
		startTurns := len(helper.turnCalls)
		preMediaSessionID, _ := helper.turnCalls[startTurns-1]["session_id"].(string)
		helper.mu.Unlock()

		// Fresh executor after deploy recovers the existing pre-media session (empty staged_attachment_digests).
		exec := newTestAgyExecutor(srv, &config.Config{})

		// Follow-up ("try again") on reused pre-media session must recover and stage the earlier receipt.
		retryTurn := []byte(fmt.Sprintf(`{
			"model": "agy/gemini-4-neon",
			"max_tokens": 512,
			"messages": [
				{"role": "user", "content": [
					{"type": "text", "text": "Log my receipt"},
					{"type": "image", "source": {"type": "base64", "media_type": "image/jpeg", "data": %q}}
				]},
				{"role": "assistant", "content": "I cannot view images."},
				{"role": "user", "content": "try again"}
			]
		}`, receiptB64))
		if _, err := exec.Execute(context.Background(), auth, cliproxyexecutor.Request{
			Model: "agy/gemini-4-neon", Payload: retryTurn,
		}, cliproxyexecutor.Options{
			SourceFormat: sdktranslator.FormatClaude, OriginalRequest: retryTurn, Headers: headers,
		}); err != nil {
			t.Fatalf("recovery turn failed: %v", err)
		}

		// Subsequent follow-up must NOT re-upload the now-staged receipt.
		nextTurn := []byte(fmt.Sprintf(`{
			"model": "agy/gemini-4-neon",
			"max_tokens": 512,
			"messages": [
				{"role": "user", "content": [
					{"type": "text", "text": "Log my receipt"},
					{"type": "image", "source": {"type": "base64", "media_type": "image/jpeg", "data": %q}}
				]},
				{"role": "assistant", "content": "I cannot view images."},
				{"role": "user", "content": "try again"},
				{"role": "assistant", "content": "Got it, logged $14.50."},
				{"role": "user", "content": "Thanks!"}
			]
		}`, receiptB64))
		if _, err := exec.Execute(context.Background(), auth, cliproxyexecutor.Request{
			Model: "agy/gemini-4-neon", Payload: nextTurn,
		}, cliproxyexecutor.Options{
			SourceFormat: sdktranslator.FormatClaude, OriginalRequest: nextTurn, Headers: headers,
		}); err != nil {
			t.Fatalf("post-recovery turn failed: %v", err)
		}

		helper.mu.Lock()
		defer helper.mu.Unlock()
		if len(helper.createCalls) != startCreates {
			t.Fatalf("expected reuse of %s without creating a new session, got %d new creates", preMediaSessionID, len(helper.createCalls)-startCreates)
		}
		if len(helper.turnCalls) != startTurns+2 {
			t.Fatalf("expected 2 turn calls, got %d", len(helper.turnCalls)-startTurns)
		}
		recCall := helper.turnCalls[startTurns]
		if recCall["session_id"] != preMediaSessionID {
			t.Fatalf("recovery turn session_id = %v, want %s", recCall["session_id"], preMediaSessionID)
		}
		recAtts, _ := recCall["attachments"].([]any)
		if len(recAtts) != 1 {
			t.Fatalf("expected 1 recovered attachment on retry turn, got %d: %+v", len(recAtts), recCall["attachments"])
		}
		recAtt0, _ := recAtts[0].(map[string]any)
		if recAtt0["data_base64"] != receiptB64 {
			t.Fatalf("recovered attachment data_base64 mismatch: %+v", recAtt0)
		}
		recPrompt, _ := recCall["prompt"].(string)
		wantMarker := agentlogin.AttachmentPlaceholder(recAtt0["id"].(string))
		if !strings.Contains(recPrompt, "try again") || !strings.Contains(recPrompt, "[Earlier attached media not previously staged: "+wantMarker+"]") {
			t.Fatalf("recovery prompt missing expected delta or placeholder note:\n%s", recPrompt)
		}

		afterCall := helper.turnCalls[startTurns+1]
		if _, hasAtts := afterCall["attachments"]; hasAtts {
			t.Fatalf("post-recovery turn should not re-upload already recovered attachment: %+v", afterCall["attachments"])
		}
		if afterPrompt, _ := afterCall["prompt"].(string); afterPrompt != "Thanks!" {
			t.Fatalf("post-recovery prompt = %q, want %q", afterPrompt, "Thanks!")
		}
	})

	t.Run("recovery prioritizes newest unstaged prior attachments within remaining turn budget", func(t *testing.T) {
		headers := http.Header{"X-Session-ID": []string{"budget-recovery-sess"}}

		// Establish an existing session with no staged attachments.
		seedExec := newTestAgyExecutor(srv, &config.Config{})
		turn1 := []byte(`{"model":"agy/gemini-4-neon","max_tokens":512,"messages":[{"role":"user","content":"initial"}]}`)
		if _, err := seedExec.Execute(context.Background(), auth, cliproxyexecutor.Request{
			Model: "agy/gemini-4-neon", Payload: turn1,
		}, cliproxyexecutor.Options{
			SourceFormat: sdktranslator.FormatClaude, OriginalRequest: turn1, Headers: headers,
		}); err != nil {
			t.Fatalf("seed turn 1 failed: %v", err)
		}

		helper.mu.Lock()
		startCreates := len(helper.createCalls)
		startTurns := len(helper.turnCalls)
		helper.mu.Unlock()

		// Build 19 unique images in the current tail turn so exactly 1 slot remains for prior recovery.
		var tailParts []string
		tailParts = append(tailParts, `{"type":"text","text":"new batch"}`)
		for i := 0; i < agyMaxTurnAttachments-1; i++ {
			b64 := base64.StdEncoding.EncodeToString([]byte{0x89, 'P', 'N', 'G', byte(i + 10)})
			tailParts = append(tailParts, fmt.Sprintf(`{"type":"image","source":{"type":"base64","media_type":"image/png","data":%q}}`, b64))
		}
		dupTailB64 := base64.StdEncoding.EncodeToString([]byte{0x89, 'P', 'N', 'G', 10})

		body := []byte(fmt.Sprintf(`{
			"model": "agy/gemini-4-neon",
			"max_tokens": 512,
			"messages": [
				{"role": "user", "content": [
					{"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": %q}},
					{"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": %q}},
					{"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": %q}}
				]},
				{"role": "assistant", "content": "noted"},
				{"role": "user", "content": [%s]}
			]
		}`, olderB64, newerB64, dupTailB64, strings.Join(tailParts, ",")))

		exec := newTestAgyExecutor(srv, &config.Config{})
		if _, err := exec.Execute(context.Background(), auth, cliproxyexecutor.Request{
			Model: "agy/gemini-4-neon", Payload: body,
		}, cliproxyexecutor.Options{
			SourceFormat: sdktranslator.FormatClaude, OriginalRequest: body, Headers: headers,
		}); err != nil {
			t.Fatalf("budget recovery turn failed: %v", err)
		}

		helper.mu.Lock()
		defer helper.mu.Unlock()
		if len(helper.createCalls) != startCreates {
			t.Fatalf("expected existing session to be reused, got %d new creates", len(helper.createCalls)-startCreates)
		}
		call := helper.turnCalls[startTurns]
		atts, _ := call["attachments"].([]any)
		if len(atts) != agyMaxTurnAttachments {
			t.Fatalf("expected %d attachments (19 tail + 1 newest unstaged prior), got %d", agyMaxTurnAttachments, len(atts))
		}
		firstAtt, _ := atts[0].(map[string]any)
		if firstAtt["data_base64"] != newerB64 {
			t.Fatalf("expected newest unstaged prior attachment (%q) to fill remaining slot, got %+v", newerB64, firstAtt)
		}
		for _, raw := range atts {
			item, _ := raw.(map[string]any)
			if item["data_base64"] == olderB64 {
				t.Fatalf("older unstaged prior attachment should not have been included beyond budget")
			}
		}
	})
}
