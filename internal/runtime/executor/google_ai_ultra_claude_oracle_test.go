package executor

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	_ "github.com/router-for-me/CLIProxyAPI/v8/internal/thinking/provider/interactions"
	_ "github.com/router-for-me/CLIProxyAPI/v8/internal/translator/interactions/claude"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
	"github.com/tidwall/gjson"
)

func TestGeminiUltraExecutor_ClaudeAdaptiveEffortPreservesXHigh(t *testing.T) {
	var gotPath, gotAuth, gotAPIKey, gotUA string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotAPIKey = r.Header.Get("x-goog-api-key")
		gotUA = r.Header.Get("User-Agent")
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: interaction.completed\ndata: {\"interaction\":{\"id\":\"i1\",\"status\":\"completed\",\"outputs\":[{\"type\":\"text\",\"text\":\"ok\"}]}}\n\n"))
	}))
	defer srv.Close()

	exec := NewGeminiUltraExecutor(&config.Config{})
	auth := &cliproxyauth.Auth{
		ID:       "ultra-claude-oracle.json",
		Provider: "google-ai-ultra",
		Attributes: map[string]string{
			"base_url":  srv.URL,
			"auth_kind": "oauth",
		},
		Metadata: map[string]any{
			"type":         "google-ai-ultra",
			"access_token": "ya29.ultra-claude-token",
			"expired":      time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		},
	}

	claudePayload := []byte(`{"model":"gemini-4-neon","max_tokens":1024,"stream":true,"thinking":{"type":"adaptive"},"output_config":{"effort":"xhigh"},"messages":[{"role":"user","content":"hi"}]}`)
	res, err := exec.ExecuteStream(context.Background(), auth, cliproxyexecutor.Request{
		Model:   "gemini-4-neon",
		Payload: claudePayload,
	}, cliproxyexecutor.Options{
		SourceFormat:    sdktranslator.FormatClaude,
		OriginalRequest: claudePayload,
	})
	if err != nil {
		t.Fatalf("ExecuteStream() error = %v", err)
	}
	for range res.Chunks {
	}

	if gotPath != "/v1beta/interactions:createPerUserQuota" {
		t.Fatalf("upstream path = %q, want /v1beta/interactions:createPerUserQuota", gotPath)
	}
	if gotAuth != "Bearer ya29.ultra-claude-token" {
		t.Fatalf("Authorization = %q, want Bearer ya29.ultra-claude-token", gotAuth)
	}
	if gotAPIKey != "" {
		t.Fatalf("x-goog-api-key must be empty, got %q", gotAPIKey)
	}
	if !strings.HasPrefix(gotUA, "omp/") {
		t.Fatalf("User-Agent = %q, want prefix omp/", gotUA)
	}
	if gotLevel := gjson.GetBytes(gotBody, "generation_config.thinking_level").String(); gotLevel != "xhigh" {
		t.Fatalf("generation_config.thinking_level = %q, want xhigh (body=%s)", gotLevel, string(gotBody))
	}
}
