package registry

import (
	"reflect"
	"testing"
)

func TestHiddenModelExcludedFromListingsButRoutable(t *testing.T) {
	r := newTestModelRegistry()
	r.RegisterClient("client-og", "opengateway", []*ModelInfo{
		{
			ID:              "visible-model",
			Object:          "model",
			OwnedBy:         "opengateway",
			Type:            "openai-compatibility",
			DisplayName:     "Visible Model",
			Created:         1700000001,
			UpstreamModelID: "upstream-visible",
		},
		{
			ID:              "legacy-hidden-model",
			Object:          "model",
			OwnedBy:         "opengateway",
			Type:            "openai-compatibility",
			DisplayName:     "Legacy Hidden Model",
			Created:         1700000002,
			Hidden:          true,
			UpstreamModelID: "upstream-legacy",
		},
	})

	for _, handlerType := range []string{"openai", "claude", "gemini"} {
		listed := r.GetAvailableModels(handlerType)
		if len(listed) != 1 {
			t.Fatalf("GetAvailableModels(%q) len = %d, want 1 (%v)", handlerType, len(listed), listed)
		}
		if handlerType == "gemini" {
			if got := listed[0]["name"]; got != "visible-model" {
				t.Fatalf("GetAvailableModels(%q)[0].name = %v, want visible-model", handlerType, got)
			}
		} else if got := listed[0]["id"]; got != "visible-model" {
			t.Fatalf("GetAvailableModels(%q)[0].id = %v, want visible-model", handlerType, got)
		}
	}

	infos := r.GetAvailableModelInfos()
	if len(infos) != 1 || infos[0].ID != "visible-model" {
		t.Fatalf("GetAvailableModelInfos() = %+v, want only visible-model", infos)
	}

	byProvider := r.GetAvailableModelsByProvider("opengateway")
	if len(byProvider) != 1 || byProvider[0].ID != "visible-model" {
		t.Fatalf("GetAvailableModelsByProvider() = %+v, want only visible-model", byProvider)
	}

	// Routing and direct inspection APIs must keep returning the hidden model.
	if providers := r.GetModelProviders("legacy-hidden-model"); !reflect.DeepEqual(providers, []string{"opengateway"}) {
		t.Fatalf("GetModelProviders(hidden) = %v, want [opengateway]", providers)
	}
	if !r.ClientSupportsModel("client-og", "legacy-hidden-model") {
		t.Fatal("ClientSupportsModel(hidden) = false, want true")
	}
	if count := r.GetModelCount("legacy-hidden-model"); count != 1 {
		t.Fatalf("GetModelCount(hidden) = %d, want 1", count)
	}
	if info := r.GetModelInfo("legacy-hidden-model", "opengateway"); info == nil || info.ID != "legacy-hidden-model" || !info.Hidden {
		t.Fatalf("GetModelInfo(hidden) = %+v, want hidden model info", info)
	}
	clientModels := r.GetModelsForClient("client-og")
	if len(clientModels) != 2 {
		t.Fatalf("GetModelsForClient() len = %d, want 2", len(clientModels))
	}
	clientModelsEpoch, epoch := r.GetModelsAndEpochForClient("client-og")
	if len(clientModelsEpoch) != 2 || epoch == 0 {
		t.Fatalf("GetModelsAndEpochForClient() = (%d, %d), want (2, >0)", len(clientModelsEpoch), epoch)
	}
}

func TestMultiClientHiddenVisibilitySemantics(t *testing.T) {
	r := newTestModelRegistry()

	// Register visible client first, then hidden client second so reg.Info gets overwritten by hidden info.
	r.RegisterClient("client-visible", "provider-b", []*ModelInfo{
		{
			ID:          "shared-model",
			Object:      "model",
			OwnedBy:     "provider-b",
			DisplayName: "Visible Shared Model",
			Created:     1700000100,
			DiscoveryMetadata: &OpenAIDiscoveryMetadata{
				DisplayName:   "Visible Shared Model",
				ContextWindow: 128000,
			},
		},
	})
	r.RegisterClient("client-hidden", "provider-a", []*ModelInfo{
		{
			ID:          "shared-model",
			Object:      "model",
			OwnedBy:     "provider-a",
			DisplayName: "Hidden Shared Model",
			Created:     1700000101,
			Hidden:      true,
		},
	})

	// Model must remain listed globally because client-visible exposes it visibly,
	// and must use the visible client's metadata rather than the hidden client's info.
	openaiModels := r.GetAvailableModels("openai")
	if len(openaiModels) != 1 {
		t.Fatalf("GetAvailableModels(openai) len = %d, want 1", len(openaiModels))
	}
	if got := openaiModels[0]["owned_by"]; got != "provider-b" {
		t.Fatalf("visible model owned_by = %v, want provider-b", got)
	}
	if got := openaiModels[0]["context_window"]; got != 128000 {
		t.Fatalf("visible model context_window = %v, want 128000", got)
	}

	infos := r.GetAvailableModelInfos()
	if len(infos) != 1 || infos[0].Hidden || infos[0].OwnedBy != "provider-b" {
		t.Fatalf("GetAvailableModelInfos() = %+v, want visible provider-b info", infos)
	}

	// Per-provider visibility: hidden on provider-a, visible on provider-b.
	if provA := r.GetAvailableModelsByProvider("provider-a"); len(provA) != 0 {
		t.Fatalf("GetAvailableModelsByProvider(provider-a) = %+v, want empty", provA)
	}
	if provB := r.GetAvailableModelsByProvider("provider-b"); len(provB) != 1 || provB[0].ID != "shared-model" {
		t.Fatalf("GetAvailableModelsByProvider(provider-b) = %+v, want [shared-model]", provB)
	}

	// Unregistering the visible client makes the model hidden again.
	r.UnregisterClient("client-visible")

	if listed := r.GetAvailableModels("openai"); len(listed) != 0 {
		t.Fatalf("GetAvailableModels(openai) after unregister = %+v, want empty", listed)
	}
	if listed := r.GetAvailableModelInfos(); len(listed) != 0 {
		t.Fatalf("GetAvailableModelInfos() after unregister = %+v, want empty", listed)
	}
	if provA := r.GetAvailableModelsByProvider("provider-a"); len(provA) != 0 {
		t.Fatalf("GetAvailableModelsByProvider(provider-a) after unregister = %+v, want empty", provA)
	}

	// Still routable via client-hidden.
	if !r.ClientSupportsModel("client-hidden", "shared-model") {
		t.Fatal("ClientSupportsModel(client-hidden, shared-model) = false, want true")
	}
	if count := r.GetModelCount("shared-model"); count != 1 {
		t.Fatalf("GetModelCount(shared-model) = %d, want 1", count)
	}
}

func TestResolveClientUpstreamModel(t *testing.T) {
	r := newTestModelRegistry()
	r.RegisterClient("client-og", "opengateway", []*ModelInfo{
		{
			ID:              "deepseek/deepseek-v4.1-flash-1214-ultrafast",
			UpstreamModelID: "  deepseek/deepseek-v4.1-flash-ultrafast  ",
		},
		{
			ID: "direct-model",
		},
	})

	if got := r.ResolveClientUpstreamModel("client-og", "deepseek/deepseek-v4.1-flash-1214-ultrafast"); got != "deepseek/deepseek-v4.1-flash-ultrafast" {
		t.Fatalf("exact ResolveClientUpstreamModel() = %q, want deepseek/deepseek-v4.1-flash-ultrafast", got)
	}
	if got := r.ResolveClientUpstreamModel("client-og", "DEEPSEEK/DeepSeek-V4.1-Flash-1214-UltraFast"); got != "deepseek/deepseek-v4.1-flash-ultrafast" {
		t.Fatalf("case-insensitive ResolveClientUpstreamModel() = %q, want deepseek/deepseek-v4.1-flash-ultrafast", got)
	}
	if got := r.ResolveClientUpstreamModel("client-og", "direct-model"); got != "" {
		t.Fatalf("unset UpstreamModelID = %q, want empty", got)
	}
	if got := r.ResolveClientUpstreamModel("client-og", "unknown-model"); got != "" {
		t.Fatalf("unknown model = %q, want empty", got)
	}
	if got := r.ResolveClientUpstreamModel("unknown-client", "deepseek/deepseek-v4.1-flash-1214-ultrafast"); got != "" {
		t.Fatalf("unknown client = %q, want empty", got)
	}
	if got := r.ResolveClientUpstreamModel("", "deepseek/deepseek-v4.1-flash-1214-ultrafast"); got != "" {
		t.Fatalf("empty client = %q, want empty", got)
	}
}

func TestDiscoveryMetadataCloneAndOpenAIMapEmission(t *testing.T) {
	orig := &OpenAIDiscoveryMetadata{
		DisplayName:     "DeepSeek V4.1 Flash",
		ContextWindow:   131072,
		MaxOutputTokens: 16384,
		InputModalities: []string{"text", "image"},
		Pricing: &OpenAIDiscoveryPricing{
			Prompt:          "0.00000027",
			Completion:      "0.0000011",
			InputCacheRead:  "0.00000007",
			InputCacheWrite: "0.00000014",
		},
	}

	cloned := CloneOpenAIDiscoveryMetadata(orig)
	if cloned == nil {
		t.Fatal("CloneOpenAIDiscoveryMetadata() = nil, want non-nil")
	}
	cloned.InputModalities[0] = "audio"
	cloned.Pricing.Prompt = "999"
	if orig.InputModalities[0] != "text" {
		t.Fatalf("orig.InputModalities mutated: %v", orig.InputModalities)
	}
	if orig.Pricing.Prompt != "0.00000027" {
		t.Fatalf("orig.Pricing.Prompt mutated: %q", orig.Pricing.Prompt)
	}
	if CloneOpenAIDiscoveryMetadata(nil) != nil {
		t.Fatal("CloneOpenAIDiscoveryMetadata(nil) != nil")
	}

	r := newTestModelRegistry()
	r.RegisterClient("client-og", "opengateway", []*ModelInfo{
		{
			ID:                "deepseek/deepseek-v4.1-flash",
			Object:            "model",
			OwnedBy:           "opengateway",
			Created:           1700000200,
			MetadataModelID:   "internal-meta-id",
			UpstreamModelID:   "internal-upstream-id",
			DiscoveryMetadata: orig,
		},
	})

	// Mutating caller-supplied metadata after registration must not affect registry.
	orig.InputModalities[1] = "video"
	orig.Pricing.Completion = "888"

	first := r.GetAvailableModels("openai")
	if len(first) != 1 {
		t.Fatalf("GetAvailableModels(openai) len = %d, want 1", len(first))
	}
	m := first[0]

	if got := m["context_window"]; got != 131072 {
		t.Fatalf("context_window = %v, want 131072", got)
	}
	if got := m["max_output_tokens"]; got != 16384 {
		t.Fatalf("max_output_tokens = %v, want 16384", got)
	}
	if got, ok := m["input_modalities"].([]string); !ok || !reflect.DeepEqual(got, []string{"text", "image"}) {
		t.Fatalf("input_modalities = %#v, want [text image]", m["input_modalities"])
	}
	pricing, ok := m["pricing"].(map[string]string)
	if !ok {
		t.Fatalf("pricing type = %T, want map[string]string", m["pricing"])
	}
	wantPricing := map[string]string{
		"prompt":            "0.00000027",
		"completion":        "0.0000011",
		"input_cache_read":  "0.00000007",
		"input_cache_write": "0.00000014",
	}
	if !reflect.DeepEqual(pricing, wantPricing) {
		t.Fatalf("pricing = %#v, want %#v", pricing, wantPricing)
	}
	meta, ok := m["metadata"].(map[string]any)
	if !ok || meta["display_name"] != "DeepSeek V4.1 Flash" {
		t.Fatalf("metadata = %#v, want display_name DeepSeek V4.1 Flash", m["metadata"])
	}

	for _, forbidden := range []string{"metadata_model_id", "MetadataModelID", "upstream_model_id", "UpstreamModelID", "hidden"} {
		if _, exists := m[forbidden]; exists {
			t.Fatalf("internal field %q leaked in openai model map: %#v", forbidden, m)
		}
	}

	// Mutating cached map values (including pricing map and metadata) must not corrupt cached snapshot.
	pricing["prompt"] = "mutated"
	meta["display_name"] = "mutated"
	m["input_modalities"].([]string)[0] = "mutated"

	second := r.GetAvailableModels("openai")
	secondPricing := second[0]["pricing"].(map[string]string)
	if secondPricing["prompt"] != "0.00000027" {
		t.Fatalf("cached pricing mutated: %#v", secondPricing)
	}
	secondMeta := second[0]["metadata"].(map[string]any)
	if secondMeta["display_name"] != "DeepSeek V4.1 Flash" {
		t.Fatalf("cached metadata mutated: %#v", secondMeta)
	}
	secondModalities := second[0]["input_modalities"].([]string)
	if secondModalities[0] != "text" {
		t.Fatalf("cached input_modalities mutated: %#v", secondModalities)
	}
}
