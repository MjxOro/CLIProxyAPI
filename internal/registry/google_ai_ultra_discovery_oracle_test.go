package registry

import (
	"reflect"
	"sync"
	"testing"
)

func TestGoogleAIUltraDiscoveryMetadataAndOpenAIEmission(t *testing.T) {
	wantModels := map[string]struct {
		displayName string
		levels      []string
		defLevel    string
	}{
		"gemini-helium": {
			displayName: "Gemini Helium",
			levels:      []string{"minimal", "low", "medium", "high", "xhigh"},
			defLevel:    "medium",
		},
		"gemini-4-hydrogen": {
			displayName: "Gemini 4 Hydrogen",
			levels:      []string{"low", "medium", "high", "xhigh"},
			defLevel:    "medium",
		},
		"gemini-4-neon": {
			displayName: "Gemini 4 Neon",
			levels:      []string{"low", "medium", "high", "xhigh"},
			defLevel:    "medium",
		},
		"gemini-4-carbon": {
			displayName: "Gemini 4 Carbon",
			levels:      []string{"low", "medium", "high"},
			defLevel:    "medium",
		},
		"gemini-3.5-flash-lite": {
			displayName: "Gemini 3.5 Flash-Lite",
			levels:      []string{"minimal", "low", "medium", "high"},
			defLevel:    "medium",
		},
	}

	ultraModels := GetGoogleAIUltraModels()
	if len(ultraModels) != len(wantModels) {
		t.Fatalf("GetGoogleAIUltraModels() len = %d, want %d", len(ultraModels), len(wantModels))
	}

	r := newTestModelRegistry()
	r.RegisterClient("google-ai-ultra-oracle.json", "google-ai-ultra", ultraModels)

	// Register a generic model with Thinking.Levels but NO DiscoveryMetadata to verify
	// reasoning levels are opt-in via DiscoveryMetadata and not emitted globally.
	r.RegisterClient("claude-oracle.json", "claude", []*ModelInfo{
		{
			ID:                  "claude-generic-thinking-only",
			Object:              "model",
			OwnedBy:             "anthropic",
			Type:                "claude",
			DisplayName:         "Claude Generic",
			ContextLength:       200000,
			MaxCompletionTokens: 64000,
			Thinking: &ThinkingSupport{
				Levels: []string{"low", "medium", "high"},
			},
		},
	})

	listed := r.GetAvailableModels("openai")
	byID := make(map[string]map[string]any, len(listed))
	for _, entry := range listed {
		id, _ := entry["id"].(string)
		byID[id] = entry
	}

	for id, want := range wantModels {
		entry, ok := byID[id]
		if !ok {
			t.Fatalf("model %q missing from GetAvailableModels(openai)", id)
		}
		if got := entry["context_window"]; got != 1048576 {
			t.Errorf("%s context_window = %#v, want 1048576", id, got)
		}
		if got := entry["max_output_tokens"]; got != 65536 {
			t.Errorf("%s max_output_tokens = %#v, want 65536", id, got)
		}
		if got, ok := entry["input_modalities"].([]string); !ok || !reflect.DeepEqual(got, []string{"text", "image"}) {
			t.Errorf("%s input_modalities = %#v, want [text image]", id, entry["input_modalities"])
		}
		meta, ok := entry["metadata"].(map[string]any)
		if !ok {
			t.Fatalf("%s metadata = %#v, want map[string]any", id, entry["metadata"])
		}
		if got := meta["display_name"]; got != want.displayName {
			t.Errorf("%s metadata.display_name = %#v, want %q", id, got, want.displayName)
		}
		if got, ok := meta["supported_reasoning_levels"].([]string); !ok || !reflect.DeepEqual(got, want.levels) {
			t.Errorf("%s metadata.supported_reasoning_levels = %#v, want %v", id, meta["supported_reasoning_levels"], want.levels)
		}
		if got := meta["default_reasoning_level"]; got != want.defLevel {
			t.Errorf("%s metadata.default_reasoning_level = %#v, want %q", id, got, want.defLevel)
		}
		for _, forbidden := range []string{"metadata_model_id", "MetadataModelID", "upstream_model_id", "UpstreamModelID", "hidden"} {
			if _, leaked := entry[forbidden]; leaked {
				t.Errorf("%s leaked internal field %q", id, forbidden)
			}
		}

		// Static lookup must also resolve Ultra models (needed by thinking normalization
		// before or independent of dynamic client registration).
		staticInfo := LookupStaticModelInfo(id)
		if staticInfo == nil {
			t.Errorf("LookupStaticModelInfo(%q) = nil, want non-nil", id)
		} else if staticInfo.Thinking == nil || !reflect.DeepEqual(staticInfo.Thinking.Levels, want.levels) {
			t.Errorf("LookupStaticModelInfo(%q).Thinking.Levels = %#v, want %v", id, staticInfo.Thinking, want.levels)
		}
	}

	genericEntry, ok := byID["claude-generic-thinking-only"]
	if !ok {
		t.Fatalf("claude-generic-thinking-only missing from GetAvailableModels(openai)")
	}
	if _, hasMeta := genericEntry["metadata"]; hasMeta {
		t.Fatalf("model without DiscoveryMetadata must not emit metadata, got %#v", genericEntry["metadata"])
	}
}

func TestDiscoveryMetadataReasoningCloneEdgeCasesAndConcurrency(t *testing.T) {
	orig := &OpenAIDiscoveryMetadata{
		SupportedReasoningLevels: []string{" low ", "", "  ", "high"},
		DefaultReasoningLevel:    " high ",
	}
	cloned := CloneOpenAIDiscoveryMetadata(orig)
	if cloned == nil {
		t.Fatal("CloneOpenAIDiscoveryMetadata() = nil, want non-nil")
	}
	cloned.SupportedReasoningLevels[0] = "mutated"
	if orig.SupportedReasoningLevels[0] != " low " {
		t.Fatalf("orig.SupportedReasoningLevels mutated via clone: %v", orig.SupportedReasoningLevels)
	}

	r := newTestModelRegistry()
	r.RegisterClient("client-reasoning-only", "custom", []*ModelInfo{
		{
			ID:                "reasoning-only-model",
			Object:            "model",
			OwnedBy:           "custom",
			DiscoveryMetadata: orig,
		},
		{
			ID:                "empty-meta-model",
			Object:            "model",
			OwnedBy:           "custom",
			DiscoveryMetadata: &OpenAIDiscoveryMetadata{DisplayName: "   ", SupportedReasoningLevels: []string{"", "  "}, DefaultReasoningLevel: "  "},
		},
	})

	// Mutating caller-supplied slice after RegisterClient must not affect registry.
	orig.SupportedReasoningLevels[3] = "tampered"

	first := r.GetAvailableModels("openai")
	byID := make(map[string]map[string]any, len(first))
	for _, m := range first {
		byID[m["id"].(string)] = m
	}

	rm := byID["reasoning-only-model"]
	meta, ok := rm["metadata"].(map[string]any)
	if !ok {
		t.Fatalf("reasoning-only-model metadata = %#v, want map[string]any", rm["metadata"])
	}
	if _, hasDisplay := meta["display_name"]; hasDisplay {
		t.Fatalf("unexpected display_name in reasoning-only metadata: %#v", meta)
	}
	levels, ok := meta["supported_reasoning_levels"].([]string)
	if !ok || !reflect.DeepEqual(levels, []string{"low", "high"}) {
		t.Fatalf("supported_reasoning_levels = %#v, want [low high]", meta["supported_reasoning_levels"])
	}
	if got := meta["default_reasoning_level"]; got != "high" {
		t.Fatalf("default_reasoning_level = %#v, want high", got)
	}

	if _, hasMeta := byID["empty-meta-model"]["metadata"]; hasMeta {
		t.Fatalf("whitespace-only DiscoveryMetadata must not emit metadata, got %#v", byID["empty-meta-model"]["metadata"])
	}

	// Mutating returned cached map slice must not corrupt cached snapshot.
	levels[0] = "corrupted"
	second := r.GetAvailableModels("openai")
	for _, m := range second {
		if m["id"] == "reasoning-only-model" {
			gotLevels := m["metadata"].(map[string]any)["supported_reasoning_levels"].([]string)
			if !reflect.DeepEqual(gotLevels, []string{"low", "high"}) {
				t.Fatalf("cached supported_reasoning_levels corrupted: %#v", gotLevels)
			}
		}
	}

	// Concurrency check under -race: concurrent GetAvailableModels + RegisterClient.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				if idx%2 == 0 {
					r.RegisterClient("google-ai-ultra-race.json", "google-ai-ultra", GetGoogleAIUltraModels())
				} else {
					_ = r.GetAvailableModels("openai")
				}
			}
		}(i)
	}
	wg.Wait()
}
