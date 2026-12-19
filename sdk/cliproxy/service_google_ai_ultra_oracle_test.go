package cliproxy

import (
	"context"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

func TestGoogleAIUltraExecutorAndModelRegistration(t *testing.T) {
	mgr := coreauth.NewManager(nil, nil, nil)
	svc := &Service{
		cfg:         &config.Config{},
		coreManager: mgr,
	}

	svc.registerAvailableExecutors(context.Background(), executorRegistrationOptions{
		includeBaseline: true,
	})
	exec, ok := mgr.Executor("google-ai-ultra")
	if !ok || exec == nil {
		t.Fatalf("expected baseline executor registered for provider google-ai-ultra")
	}

	auth := &coreauth.Auth{
		ID:       "google-ai-ultra-test-oracle.json",
		Provider: "google-ai-ultra",
		Status:   coreauth.StatusActive,
		Attributes: map[string]string{
			"auth_kind": "oauth",
		},
		Metadata: map[string]any{
			"type":         "google-ai-ultra",
			"access_token": "tok",
		},
	}
	if _, err := mgr.Register(context.Background(), auth); err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	defer registry.GetGlobalRegistry().UnregisterClient(auth.ID)

	svc.registerModelsForAuth(context.Background(), auth)

	wantModels := []string{
		"gemini-helium",
		"gemini-4-hydrogen",
		"gemini-4-neon",
		"gemini-4-carbon",
		"gemini-3.5-flash-lite",
	}
	for _, modelID := range wantModels {
		providers := registry.GetGlobalRegistry().GetModelProviders(modelID)
		found := false
		for _, p := range providers {
			if p == "google-ai-ultra" {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("model %q not registered under provider google-ai-ultra (providers=%v)", modelID, providers)
		}
	}
}
