package auth

import (
	"testing"

	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

func TestResolveDynamicCompatUpstreamModel_FireworksShortAlias(t *testing.T) {
	reg := registry.GetGlobalRegistry()
	clientID := "test-fireworks-dynamic-alias-client"
	provider := "openai-compatible-fireworks"

	reg.RegisterClient(clientID, provider, []*registry.ModelInfo{
		{
			ID:              "fireworks/deepseek-v4p1-flash-1214-ultrafast",
			MetadataModelID: "accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast",
			OwnedBy:         "fireworks",
			Type:            "openai-compatibility",
		},
	})
	t.Cleanup(func() {
		reg.UnregisterClient(clientID)
	})

	a := &Auth{
		ID:       clientID,
		Provider: "openai-compatibility",
		Prefix:   "fireworks",
		Attributes: map[string]string{
			"auth_kind":    AuthKindAPIKey,
			"compat_name":  "fireworks",
			"provider_key": provider,
			"base_url":     "https://api.fireworks.ai/inference/v1",
			"api_key":      "test-fireworks-key-0001",
		},
	}

	m := NewManager(nil, nil, nil)
	m.SetConfig(&internalconfig.Config{
		OpenAICompatibility: []internalconfig.OpenAICompatibility{
			{
				Name:    "fireworks",
				Prefix:  "fireworks",
				BaseURL: "https://api.fireworks.ai/inference/v1",
				APIKeyEntries: []internalconfig.OpenAICompatibilityAPIKey{
					{APIKey: "test-fireworks-key-0001"},
				},
			},
		},
	})

	if got := m.ResolveExecutionModel(a, "fireworks/deepseek-v4p1-flash-1214-ultrafast"); got != "accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast" {
		t.Fatalf("ResolveExecutionModel = %q, want accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast", got)
	}

	if got := m.ResolveExecutionModel(a, "fireworks/deepseek-v4p1-flash-1214-ultrafast(high)"); got != "accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast(high)" {
		t.Fatalf("ResolveExecutionModel with suffix = %q, want accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast(high)", got)
	}

	res := m.resolveAPIKeyModelAliasWithResult(a, "deepseek-v4p1-flash-1214-ultrafast")
	if res.UpstreamModel != "accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast" || !res.ForceMapping {
		t.Fatalf("resolveAPIKeyModelAliasWithResult = %+v", res)
	}
}
