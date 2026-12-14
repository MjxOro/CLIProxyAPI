package openai

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
)

func TestOpenAIModels_DiscoveryMetadataPassthroughAndCompatibility(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const (
		clientID      = "openai-models-discovery-test-client"
		plainModelID  = "openai-discovery-plain-model"
		richModelID   = "openai-discovery-rich-model"
		hiddenModelID = "openai-discovery-hidden-model"
	)

	modelRegistry := registry.GetGlobalRegistry()
	modelRegistry.RegisterClient(clientID, "opengateway", []*registry.ModelInfo{
		{
			ID:                  plainModelID,
			Object:              "model",
			Created:             1700000010,
			OwnedBy:             "openai",
			Type:                "openai",
			DisplayName:         "Plain Model",
			ContextLength:       128000,
			MaxCompletionTokens: 16384,
			MetadataModelID:     "internal-plain-meta",
			UpstreamModelID:     "internal-plain-upstream",
		},
		{
			ID:              richModelID,
			Object:          "model",
			Created:         1700000020,
			OwnedBy:         "opengateway",
			Type:            "openai-compatibility",
			DisplayName:     "Rich Model",
			MetadataModelID: "internal-rich-meta",
			UpstreamModelID: "internal-rich-upstream",
			DiscoveryMetadata: &registry.OpenAIDiscoveryMetadata{
				DisplayName:     "Rich Discovery Model",
				ContextWindow:   200000,
				MaxOutputTokens: 32768,
				InputModalities: []string{"text", "image"},
				Pricing: &registry.OpenAIDiscoveryPricing{
					Prompt:          "0.000001",
					Completion:      "0.000004",
					InputCacheRead:  "0.00000025",
					InputCacheWrite: "0.00000125",
				},
			},
		},
		{
			ID:              hiddenModelID,
			Object:          "model",
			Created:         1700000030,
			OwnedBy:         "opengateway",
			Hidden:          true,
			UpstreamModelID: "internal-hidden-upstream",
		},
	})
	t.Cleanup(func() {
		modelRegistry.UnregisterClient(clientID)
	})

	base := handlers.NewBaseAPIHandlers(&config.SDKConfig{}, nil)
	handler := NewOpenAIAPIHandler(base)

	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)

	handler.OpenAIModels(ctx)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}

	var payload struct {
		Object string           `json:"object"`
		Data   []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if payload.Object != "list" {
		t.Fatalf("object = %q, want list", payload.Object)
	}

	byID := make(map[string]map[string]any, len(payload.Data))
	for _, entry := range payload.Data {
		id, _ := entry["id"].(string)
		byID[id] = entry
	}

	if _, exists := byID[hiddenModelID]; exists {
		t.Fatalf("hidden model %q was exposed in /v1/models: %#v", hiddenModelID, byID[hiddenModelID])
	}

	// Plain model (DiscoveryMetadata == nil) must emit strictly the 4 base fields.
	plain, ok := byID[plainModelID]
	if !ok {
		t.Fatalf("missing plain model %q in response", plainModelID)
	}
	wantPlain := map[string]any{
		"id":       plainModelID,
		"object":   "model",
		"created":  float64(1700000010),
		"owned_by": "openai",
	}
	if !reflect.DeepEqual(plain, wantPlain) {
		t.Fatalf("plain model = %#v, want strictly %#v", plain, wantPlain)
	}

	// Rich model must emit the 4 base fields plus the 5 discovery fields and no internal fields.
	rich, ok := byID[richModelID]
	if !ok {
		t.Fatalf("missing rich model %q in response", richModelID)
	}
	wantRich := map[string]any{
		"id":                richModelID,
		"object":            "model",
		"created":           float64(1700000020),
		"owned_by":          "opengateway",
		"context_window":    float64(200000),
		"max_output_tokens": float64(32768),
		"input_modalities":  []any{"text", "image"},
		"pricing": map[string]any{
			"prompt":            "0.000001",
			"completion":        "0.000004",
			"input_cache_read":  "0.00000025",
			"input_cache_write": "0.00000125",
		},
		"metadata": map[string]any{
			"display_name": "Rich Discovery Model",
		},
	}
	if !reflect.DeepEqual(rich, wantRich) {
		t.Fatalf("rich model = %#v, want %#v", rich, wantRich)
	}

	for _, forbidden := range []string{"metadata_model_id", "MetadataModelID", "upstream_model_id", "UpstreamModelID", "hidden", "display_name", "type", "context_length", "max_completion_tokens"} {
		if _, exists := rich[forbidden]; exists {
			t.Fatalf("unexpected field %q exposed on rich model: %#v", forbidden, rich)
		}
	}
}
