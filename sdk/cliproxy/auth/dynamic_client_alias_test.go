package auth

import (
	"context"
	"reflect"
	"testing"

	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestDynamicClientUpstreamModelAliasResolution(t *testing.T) {
	const (
		authID         = "dynamic-alias-opengateway-auth"
		publicAlias    = "deepseek/deepseek-v4.1-flash-1214-ultrafast"
		upstreamTarget = "deepseek/deepseek-v4.1-flash-ultrafast"
		directModel    = "deepseek/deepseek-v4.1-flash-ultrafast"
		staticAlias    = "deepseek/static-override"
		staticTarget   = "deepseek/static-upstream"
		dynamicIgnored = "deepseek/dynamic-should-not-win"
	)

	reg := registry.GetGlobalRegistry()
	reg.RegisterClient(authID, "openai-compatibility", []*registry.ModelInfo{
		{
			ID:              publicAlias,
			UpstreamModelID: upstreamTarget,
			Hidden:          true,
		},
		{
			ID: directModel,
		},
		{
			ID:              staticAlias,
			UpstreamModelID: dynamicIgnored,
		},
	})
	t.Cleanup(func() {
		reg.UnregisterClient(authID)
	})

	cfg := &internalconfig.Config{
		OpenAICompatibility: []internalconfig.OpenAICompatibility{
			{
				Name:    "opengateway",
				BaseURL: "https://opengateway.example.com/v1",
				APIKeyEntries: []internalconfig.OpenAICompatibilityAPIKey{
					{APIKey: "og-key"},
				},
				Models: []internalconfig.OpenAICompatibilityModel{
					{
						Name:         staticTarget,
						Alias:        staticAlias,
						ForceMapping: false,
					},
				},
			},
		},
	}

	mgr := NewManager(nil, nil, nil)
	mgr.SetConfig(cfg)

	auth := &Auth{
		ID:       authID,
		Provider: "opengateway",
		Attributes: map[string]string{
			AttributeAPIKey: "og-key",
			"compat_name":   "opengateway",
			"provider_key":  "opengateway",
		},
	}
	if _, err := mgr.Register(context.Background(), auth); err != nil {
		t.Fatalf("Register auth: %v", err)
	}

	t.Run("dynamic alias without suffix", func(t *testing.T) {
		if got := mgr.executionModelCandidates(auth, publicAlias); !reflect.DeepEqual(got, []string{upstreamTarget}) {
			t.Fatalf("executionModelCandidates() = %v, want [%s]", got, upstreamTarget)
		}
		if got := mgr.ResolveExecutionModel(auth, publicAlias); got != upstreamTarget {
			t.Fatalf("ResolveExecutionModel() = %q, want %q", got, upstreamTarget)
		}

		candidates, pooled, aliasResult, routing := mgr.executionModelCandidatesWithAlias(auth, publicAlias)
		if pooled || !reflect.DeepEqual(candidates, []string{upstreamTarget}) {
			t.Fatalf("executionModelCandidatesWithAlias() candidates = %v pooled=%v, want [%s] pooled=false", candidates, pooled, upstreamTarget)
		}
		wantAlias := OAuthModelAliasResult{
			UpstreamModel: upstreamTarget,
			ForceMapping:  true,
			OriginalAlias: publicAlias,
		}
		if aliasResult != wantAlias {
			t.Fatalf("aliasResult = %+v, want %+v", aliasResult, wantAlias)
		}

		attemptAlias := resolveAttemptAliasResult(routing, auth, publicAlias, candidates[0], aliasResult)
		if attemptAlias != wantAlias {
			t.Fatalf("resolveAttemptAliasResult() = %+v, want %+v", attemptAlias, wantAlias)
		}

		resp := &cliproxyexecutor.Response{Payload: []byte(`{"id":"1","model":"` + upstreamTarget + `"}`)}
		rewriteForceMappedResponse(resp, attemptAlias)
		wantPayload := `{"id":"1","model":"` + publicAlias + `"}`
		if string(resp.Payload) != wantPayload {
			t.Fatalf("rewritten response = %s, want %s", resp.Payload, wantPayload)
		}
	})

	t.Run("dynamic alias preserves thinking suffix", func(t *testing.T) {
		requested := publicAlias + "(high)"
		wantUpstream := upstreamTarget + "(high)"

		if got := mgr.executionModelCandidates(auth, requested); !reflect.DeepEqual(got, []string{wantUpstream}) {
			t.Fatalf("executionModelCandidates() = %v, want [%s]", got, wantUpstream)
		}
		if got := mgr.ResolveExecutionModel(auth, requested); got != wantUpstream {
			t.Fatalf("ResolveExecutionModel() = %q, want %q", got, wantUpstream)
		}

		candidates, pooled, aliasResult, routing := mgr.executionModelCandidatesWithAlias(auth, requested)
		if pooled || !reflect.DeepEqual(candidates, []string{wantUpstream}) {
			t.Fatalf("executionModelCandidatesWithAlias() candidates = %v pooled=%v, want [%s] pooled=false", candidates, pooled, wantUpstream)
		}
		wantAlias := OAuthModelAliasResult{
			UpstreamModel: wantUpstream,
			ForceMapping:  true,
			OriginalAlias: publicAlias,
		}
		if aliasResult != wantAlias {
			t.Fatalf("aliasResult = %+v, want %+v", aliasResult, wantAlias)
		}
		if attemptAlias := resolveAttemptAliasResult(routing, auth, requested, candidates[0], aliasResult); attemptAlias != wantAlias {
			t.Fatalf("resolveAttemptAliasResult() = %+v, want %+v", attemptAlias, wantAlias)
		}
	})

	t.Run("direct upstream without UpstreamModelID passes through", func(t *testing.T) {
		candidates, pooled, aliasResult, _ := mgr.executionModelCandidatesWithAlias(auth, directModel)
		if pooled || !reflect.DeepEqual(candidates, []string{directModel}) {
			t.Fatalf("candidates = %v pooled=%v, want [%s] pooled=false", candidates, pooled, directModel)
		}
		if aliasResult.UpstreamModel != directModel || aliasResult.ForceMapping || aliasResult.OriginalAlias != "" {
			t.Fatalf("aliasResult = %+v, want passthrough without force mapping", aliasResult)
		}
	})

	t.Run("static config alias takes precedence over dynamic upstream", func(t *testing.T) {
		if got := mgr.executionModelCandidates(auth, staticAlias); !reflect.DeepEqual(got, []string{staticTarget}) {
			t.Fatalf("executionModelCandidates() = %v, want [%s]", got, staticTarget)
		}
		if got := mgr.ResolveExecutionModel(auth, staticAlias); got != staticTarget {
			t.Fatalf("ResolveExecutionModel() = %q, want %q", got, staticTarget)
		}

		candidates, pooled, aliasResult, routing := mgr.executionModelCandidatesWithAlias(auth, staticAlias)
		if pooled || !reflect.DeepEqual(candidates, []string{staticTarget}) {
			t.Fatalf("executionModelCandidatesWithAlias() = %v pooled=%v, want [%s] pooled=false", candidates, pooled, staticTarget)
		}
		if aliasResult.UpstreamModel != staticTarget || aliasResult.ForceMapping {
			t.Fatalf("aliasResult = %+v, want static upstream %q with ForceMapping=false", aliasResult, staticTarget)
		}

		// Also verify slow path directly with empty fast-path table.
		slowRouting := &apiKeyModelRoutingSnapshot{config: routing.config}
		if got := mgr.applyAPIKeyModelAliasWithRouting(slowRouting, auth, staticAlias); got != staticTarget {
			t.Fatalf("applyAPIKeyModelAliasWithRouting(slow) = %q, want %q", got, staticTarget)
		}
	})
}

func TestDynamicClientUpstreamModelAliasWithPrefix(t *testing.T) {
	const (
		authID         = "dynamic-alias-prefixed-auth"
		prefix         = "og"
		bareAlias      = "deepseek/deepseek-v4.1-flash-1214-ultrafast"
		prefixedAlias  = prefix + "/" + bareAlias
		upstreamTarget = "deepseek/deepseek-v4.1-flash-ultrafast"
	)

	reg := registry.GetGlobalRegistry()
	reg.RegisterClient(authID, "openai-compatibility", []*registry.ModelInfo{
		{
			ID:              prefixedAlias,
			UpstreamModelID: upstreamTarget,
		},
	})
	t.Cleanup(func() {
		reg.UnregisterClient(authID)
	})

	mgr := NewManager(nil, nil, nil)
	mgr.SetConfig(&internalconfig.Config{})

	auth := &Auth{
		ID:       authID,
		Provider: "opengateway",
		Prefix:   prefix,
		Attributes: map[string]string{
			AttributeAPIKey: "og-key",
			"compat_name":   "opengateway",
			"provider_key":  "opengateway",
		},
	}
	if _, err := mgr.Register(context.Background(), auth); err != nil {
		t.Fatalf("Register auth: %v", err)
	}

	// Exact prefixed request.
	if got := mgr.ResolveExecutionModel(auth, prefixedAlias); got != upstreamTarget {
		t.Fatalf("ResolveExecutionModel(prefixed) = %q, want %q", got, upstreamTarget)
	}

	// Prefixed request with thinking suffix.
	requested := prefixedAlias + "(high)"
	wantUpstream := upstreamTarget + "(high)"
	candidates, pooled, aliasResult, routing := mgr.executionModelCandidatesWithAlias(auth, requested)
	if pooled || !reflect.DeepEqual(candidates, []string{wantUpstream}) {
		t.Fatalf("executionModelCandidatesWithAlias(prefixed+suffix) = %v pooled=%v, want [%s]", candidates, pooled, wantUpstream)
	}
	wantAlias := OAuthModelAliasResult{
		UpstreamModel: wantUpstream,
		ForceMapping:  true,
		OriginalAlias: bareAlias,
	}
	if aliasResult != wantAlias {
		t.Fatalf("aliasResult = %+v, want %+v", aliasResult, wantAlias)
	}
	if attemptAlias := resolveAttemptAliasResult(routing, auth, requested, candidates[0], aliasResult); attemptAlias != wantAlias {
		t.Fatalf("resolveAttemptAliasResult() = %+v, want %+v", attemptAlias, wantAlias)
	}
}

func TestDynamicClientUpstreamModelAliasKeylessCompatAuth(t *testing.T) {
	const (
		authID         = "dynamic-alias-keyless-compat-auth"
		publicAlias    = "local/model-alias"
		upstreamTarget = "local/model-upstream"
	)

	reg := registry.GetGlobalRegistry()
	reg.RegisterClient(authID, "openai-compatibility", []*registry.ModelInfo{
		{
			ID:              publicAlias,
			UpstreamModelID: upstreamTarget,
		},
	})
	t.Cleanup(func() {
		reg.UnregisterClient(authID)
	})

	mgr := NewManager(nil, nil, nil)
	mgr.SetConfig(&internalconfig.Config{})

	auth := &Auth{
		ID:       authID,
		Provider: "openai-compatibility:keyless",
		Attributes: map[string]string{
			AttributeSource: "config:keyless[0]",
			"compat_name":   "keyless",
			"provider_key":  "openai-compatibility:keyless",
		},
	}
	if _, err := mgr.Register(context.Background(), auth); err != nil {
		t.Fatalf("Register auth: %v", err)
	}

	if got := mgr.ResolveExecutionModel(auth, publicAlias); got != upstreamTarget {
		t.Fatalf("ResolveExecutionModel(keyless) = %q, want %q", got, upstreamTarget)
	}
	candidates, _, aliasResult, _ := mgr.executionModelCandidatesWithAlias(auth, publicAlias)
	if !reflect.DeepEqual(candidates, []string{upstreamTarget}) || !aliasResult.ForceMapping || aliasResult.OriginalAlias != publicAlias {
		t.Fatalf("keyless executionModelCandidatesWithAlias() = (%v, %+v), want upstream %q with force mapping", candidates, aliasResult, upstreamTarget)
	}
}
