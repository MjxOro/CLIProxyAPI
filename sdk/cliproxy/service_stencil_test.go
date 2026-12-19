package cliproxy

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestParseStencilModelsMapsRoster(t *testing.T) {
	raw := []byte(`{"data":[
		{"id":"google/gemini-4-neon","name":"Gemini 4 Neon","contextWindow":1048576,"capabilities":["streaming","vision","tools","reasoning"],"listPrice":{"input":3,"output":15,"cacheRead":0.15,"cacheWrite":3.75}},
		{"id":"anthropic/claude-opus-5-5","name":"Claude Opus 5.5","contextWindow":1000000,"capabilities":["streaming","reasoning"]},
		{"id":"spotlight-ranker","name":"Ranker","capabilities":["reasoning"]},
		{"id":"gone/model","name":"Gone","capabilities":["streaming"],"available":false}
	]}`)
	models, err := parseStencilModels(raw, "stencil")
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 {
		t.Fatalf("len = %d, want 2: %+v", len(models), models)
	}
	byID := map[string]*ModelInfo{}
	for _, m := range models {
		byID[m.ID] = m
		if m.MetadataModelID != m.ID {
			t.Fatalf("%s MetadataModelID = %q", m.ID, m.MetadataModelID)
		}
	}
	neon := byID["google/gemini-4-neon"]
	if neon == nil || neon.ContextLength != 1048576 || neon.DisplayName != "Gemini 4 Neon" {
		t.Fatalf("neon = %+v", neon)
	}
	if len(neon.SupportedInputModalities) != 2 || neon.Thinking == nil {
		t.Fatalf("neon modalities/thinking = %+v / %+v", neon.SupportedInputModalities, neon.Thinking)
	}
	if neon.DiscoveryMetadata == nil || neon.DiscoveryMetadata.Pricing == nil || neon.DiscoveryMetadata.Pricing.Prompt == "" {
		t.Fatalf("neon pricing = %+v", neon.DiscoveryMetadata)
	}
	if byID["anthropic/claude-opus-5-5"] == nil {
		t.Fatalf("missing anthropic model")
	}
}

func TestStencilCompatDetectionAndFallbackSeed(t *testing.T) {
	compat := &config.OpenAICompatibility{Name: "stencil", BaseURL: "https://cloud.stencil.so/v1"}
	if !isStencilCompat(compat) || !isStencilProviderName("Stencil") {
		t.Fatalf("stencil detection failed")
	}
	if isStencilCompat(&config.OpenAICompatibility{Name: "fireworks"}) {
		t.Fatalf("fireworks detected as stencil")
	}
	seeds := stencilSeedModels("stencil")
	if len(seeds) == 0 {
		t.Fatalf("expected seed models")
	}
	for _, m := range seeds {
		if m.ID == "" || m.MetadataModelID == "" {
			t.Fatalf("bad seed %+v", m)
		}
	}
}
