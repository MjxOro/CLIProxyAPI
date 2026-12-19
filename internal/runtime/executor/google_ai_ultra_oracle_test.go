package executor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestGeminiExecutor_GoogleAIUltraRoutingHeadersAndAPIKeyIsolation(t *testing.T) {
	t.Run("google-ai-ultra uses createPerUserQuota, Bearer auth, and omp User-Agent", func(t *testing.T) {
		var gotPath, gotAuth, gotAPIKey, gotUA, gotAccept string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")
			gotAPIKey = r.Header.Get("x-goog-api-key")
			gotUA = r.Header.Get("User-Agent")
			gotAccept = r.Header.Get("Accept")
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: interaction.completed\ndata: {\"interaction\":{\"id\":\"i1\",\"status\":\"completed\",\"outputs\":[{\"type\":\"text\",\"text\":\"ok\"}]}}\n\n"))
		}))
		defer srv.Close()

		exec := NewGeminiInteractionsExecutor(&config.Config{})
		auth := &cliproxyauth.Auth{
			ID:       "ultra-1.json",
			Provider: "google-ai-ultra",
			Attributes: map[string]string{
				"base_url":  srv.URL,
				"auth_kind": "oauth",
			},
			Metadata: map[string]any{
				"type":         "google-ai-ultra",
				"access_token": "ya29.ultra-token",
				"expired":      time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			},
		}

		res, err := exec.ExecuteStream(context.Background(), auth, cliproxyexecutor.Request{
			Model:   "gemini-4-neon",
			Payload: []byte(`{"model":"gemini-4-neon","messages":[{"role":"user","content":"hi"}]}`),
		}, cliproxyexecutor.Options{
			SourceFormat: sdktranslator.FormatOpenAI,
		})
		if err != nil {
			t.Fatalf("ExecuteStream() error = %v", err)
		}
		for range res.Chunks {
		}

		if gotPath != "/v1beta/interactions:createPerUserQuota" {
			t.Fatalf("upstream path = %q, want /v1beta/interactions:createPerUserQuota", gotPath)
		}
		if gotAuth != "Bearer ya29.ultra-token" {
			t.Fatalf("Authorization = %q, want Bearer ya29.ultra-token", gotAuth)
		}
		if gotAPIKey != "" {
			t.Fatalf("x-goog-api-key must be empty for google-ai-ultra, got %q", gotAPIKey)
		}
		if !strings.HasPrefix(gotUA, "omp/") {
			t.Fatalf("User-Agent = %q, want prefix omp/", gotUA)
		}
		if !strings.Contains(gotAccept, "text/event-stream") {
			t.Fatalf("Accept = %q, want text/event-stream", gotAccept)
		}
	})

	t.Run("gemini-interactions API key keeps /v1beta/interactions and x-goog-api-key", func(t *testing.T) {
		var gotPath, gotAuth, gotAPIKey string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")
			gotAPIKey = r.Header.Get("x-goog-api-key")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"i2","status":"completed","outputs":[{"type":"text","text":"ok"}]}`))
		}))
		defer srv.Close()

		exec := NewGeminiInteractionsExecutor(&config.Config{})
		auth := &cliproxyauth.Auth{
			ID:       "gemini-interactions:apikey:1",
			Provider: "gemini-interactions",
			Attributes: map[string]string{
				"api_key":  "AIza-test-key",
				"base_url": srv.URL,
			},
		}

		_, err := exec.Execute(context.Background(), auth, cliproxyexecutor.Request{
			Model:   "gemini-2.5-pro",
			Payload: []byte(`{"model":"gemini-2.5-pro","messages":[{"role":"user","content":"hi"}]}`),
		}, cliproxyexecutor.Options{
			SourceFormat: sdktranslator.FormatOpenAI,
		})
		if err != nil {
			t.Fatalf("Execute() error = %v", err)
		}
		if gotPath != "/v1beta/interactions" {
			t.Fatalf("API-key path = %q, want /v1beta/interactions", gotPath)
		}
		if gotAPIKey != "AIza-test-key" {
			t.Fatalf("x-goog-api-key = %q, want AIza-test-key", gotAPIKey)
		}
		if gotAuth != "" {
			t.Fatalf("Authorization must be empty for API-key auth, got %q", gotAuth)
		}
	})

	t.Run("GeminiExecutor implements RequestAuthPreparer for expired google-ai-ultra tokens", func(t *testing.T) {
		var exec any = NewGeminiInteractionsExecutor(&config.Config{})
		preparer, ok := exec.(cliproxyauth.RequestAuthPreparer)
		if !ok {
			t.Fatalf("GeminiExecutor must implement cliproxyauth.RequestAuthPreparer so expired google-ai-ultra tokens refresh before dispatch")
		}
		expiredAuth := &cliproxyauth.Auth{
			ID:       "ultra-expired.json",
			Provider: "google-ai-ultra",
			Metadata: map[string]any{
				"access_token":  "stale",
				"refresh_token": "rt-1",
				"expired":       time.Now().Add(-5 * time.Minute).UTC().Format(time.RFC3339),
			},
		}
		if !preparer.ShouldPrepareRequestAuth(expiredAuth) {
			t.Fatalf("ShouldPrepareRequestAuth() = false for expired google-ai-ultra token, want true")
		}
		freshAuth := &cliproxyauth.Auth{
			ID:       "ultra-fresh.json",
			Provider: "google-ai-ultra",
			Metadata: map[string]any{
				"access_token":  "fresh",
				"refresh_token": "rt-1",
				"expired":       time.Now().Add(30 * time.Minute).UTC().Format(time.RFC3339),
			},
		}
		if preparer.ShouldPrepareRequestAuth(freshAuth) {
			t.Fatalf("ShouldPrepareRequestAuth() = true for fresh google-ai-ultra token, want false")
		}
	})
}
