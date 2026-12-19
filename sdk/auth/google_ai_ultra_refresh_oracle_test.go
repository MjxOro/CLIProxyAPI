package auth

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

type stubGoogleAIUltraExecutor struct {
	refreshedID chan string
	freshHits   atomic.Int32
}

func (s *stubGoogleAIUltraExecutor) Identifier() string { return "google-ai-ultra" }

func (s *stubGoogleAIUltraExecutor) Execute(context.Context, *cliproxyauth.Auth, cliproxyexecutor.Request, cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	return cliproxyexecutor.Response{}, nil
}

func (s *stubGoogleAIUltraExecutor) ExecuteStream(context.Context, *cliproxyauth.Auth, cliproxyexecutor.Request, cliproxyexecutor.Options) (*cliproxyexecutor.StreamResult, error) {
	return nil, nil
}

func (s *stubGoogleAIUltraExecutor) CountTokens(context.Context, *cliproxyauth.Auth, cliproxyexecutor.Request, cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	return cliproxyexecutor.Response{}, nil
}

func (s *stubGoogleAIUltraExecutor) HttpRequest(context.Context, *cliproxyauth.Auth, *http.Request) (*http.Response, error) {
	return nil, nil
}

func (s *stubGoogleAIUltraExecutor) Refresh(_ context.Context, a *cliproxyauth.Auth) (*cliproxyauth.Auth, error) {
	if a.ID == "ultra-fresh" {
		s.freshHits.Add(1)
	}
	updated := a.Clone()
	if updated.Metadata == nil {
		updated.Metadata = make(map[string]any)
	}
	updated.Metadata["access_token"] = "refreshed-access-token"
	updated.Metadata["expired"] = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	select {
	case s.refreshedID <- a.ID:
	default:
	}
	return updated, nil
}

func TestGoogleAIUltraRefreshLeadRegistered(t *testing.T) {
	const want = 5 * time.Minute

	lead := cliproxyauth.ProviderRefreshLead("google-ai-ultra", nil)
	if lead == nil {
		t.Fatalf("ProviderRefreshLead(%q, nil) = nil, want %v", "google-ai-ultra", want)
	}
	if *lead != want {
		t.Fatalf("ProviderRefreshLead(%q, nil) = %v, want %v", "google-ai-ultra", *lead, want)
	}

	// Mutating the returned pointer must not corrupt subsequent lookups.
	*lead = 99 * time.Hour
	leadAgain := cliproxyauth.ProviderRefreshLead("Google-AI-Ultra", nil)
	if leadAgain == nil || *leadAgain != want {
		t.Fatalf("ProviderRefreshLead(%q, nil) after mutation = %v, want %v", "Google-AI-Ultra", leadAgain, want)
	}
}

func TestGoogleAIUltraAutoRefreshSchedulesBeforeExpiry(t *testing.T) {
	exec := &stubGoogleAIUltraExecutor{refreshedID: make(chan string, 4)}
	mgr := cliproxyauth.NewManager(nil, nil, nil)
	mgr.RegisterExecutor(exec)

	now := time.Now().UTC()
	dueAuth := &cliproxyauth.Auth{
		ID:       "ultra-due",
		Provider: "google-ai-ultra",
		Metadata: map[string]any{
			"type":          "google-ai-ultra",
			"auth_kind":     "oauth",
			"access_token":  "expiring-soon-token",
			"refresh_token": "rt-due",
			"expired":       now.Add(2 * time.Minute).Format(time.RFC3339),
		},
	}
	freshAuth := &cliproxyauth.Auth{
		ID:       "ultra-fresh",
		Provider: "google-ai-ultra",
		Metadata: map[string]any{
			"type":          "google-ai-ultra",
			"auth_kind":     "oauth",
			"access_token":  "fresh-token",
			"refresh_token": "rt-fresh",
			"expired":       now.Add(45 * time.Minute).Format(time.RFC3339),
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if _, err := mgr.Register(ctx, dueAuth); err != nil {
		t.Fatalf("Register(dueAuth) error = %v", err)
	}
	if _, err := mgr.Register(ctx, freshAuth); err != nil {
		t.Fatalf("Register(freshAuth) error = %v", err)
	}

	mgr.StartAutoRefresh(ctx, 10*time.Millisecond)
	defer mgr.StopAutoRefresh()

	select {
	case id := <-exec.refreshedID:
		if id != "ultra-due" {
			t.Fatalf("unexpected refreshed auth ID %q, want %q", id, "ultra-due")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for auto-refresh loop to refresh expiring google-ai-ultra auth")
	}

	if got := exec.freshHits.Load(); got != 0 {
		t.Fatalf("fresh google-ai-ultra auth was refreshed %d times, want 0", got)
	}
}
