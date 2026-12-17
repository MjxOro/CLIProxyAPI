package cliproxy

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestBuildOpenAICompatibilityConfigModels_DiscoversFireworksCatalog(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/inference/v1/models" {
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		if got := r.Header.Get("Authorization"); got != "Bearer test-fireworks-key-0001" {
			t.Errorf("Authorization = %q, want Bearer test-fireworks-key-0001", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"object": "list",
			"data": [
				{"id": "accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast", "context_length": 1048576, "supports_image_input": true, "supports_tools": true},
				{"id": "accounts/fireworks/models/deepseek-v4p1-flash", "context_length": 1048576, "supports_image_input": true, "supports_tools": true},
				{"id": "accounts/fireworks/models/rune", "context_length": 262144, "supports_image_input": false, "supports_tools": true},
				{"id": "accounts/fireworks/routers/rune", "context_length": 262144, "supports_image_input": false, "supports_tools": true},
				{"id": "accounts/fireworks/models/qwen3-embedding-8b", "context_length": 40960, "supports_image_input": false, "supports_tools": false},
				{"id": "accounts/fireworks/models/qwen3-reranker-8b", "context_length": 40960, "supports_image_input": false, "supports_tools": false},
				{"id": "auto", "context_length": 0, "supports_image_input": true, "supports_tools": true},
				{"id": "firerouter/auto", "context_length": 0, "supports_image_input": true, "supports_tools": true}
			]
		}`))
	}))
	defer srv.Close()

	prevClient := fireworksCatalogClient
	fireworksCatalogClient = srv.Client()
	fireworksCatalogMu.Lock()
	delete(fireworksCatalogCache, srv.URL+"/inference/v1")
	fireworksCatalogMu.Unlock()
	t.Cleanup(func() {
		fireworksCatalogClient = prevClient
		fireworksCatalogMu.Lock()
		delete(fireworksCatalogCache, srv.URL+"/inference/v1")
		fireworksCatalogMu.Unlock()
	})

	compat := &config.OpenAICompatibility{
		Name:    "fireworks",
		Prefix:  "fireworks",
		BaseURL: srv.URL + "/inference/v1",
		APIKeyEntries: []config.OpenAICompatibilityAPIKey{
			{APIKey: "test-fireworks-key-0001"},
		},
	}

	models := buildOpenAICompatibilityConfigModels(compat)
	if len(models) != 4 {
		t.Fatalf("discovered %d models, want 4: %+v", len(models), models)
	}
	if models[0].ID != "deepseek-v4p1-flash" || models[0].MetadataModelID != "accounts/fireworks/models/deepseek-v4p1-flash" || models[0].ContextLength != 1048576 {
		t.Fatalf("models[0] = %+v", models[0])
	}
	if models[1].ID != "deepseek-v4p1-flash-1214-ultrafast" || models[1].MetadataModelID != "accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast" {
		t.Fatalf("models[1] = %+v", models[1])
	}
	if models[2].ID != "routers/rune" || models[2].MetadataModelID != "accounts/fireworks/routers/rune" {
		t.Fatalf("models[2] (colliding router slug) = %+v", models[2])
	}
	if models[3].ID != "rune" || models[3].MetadataModelID != "accounts/fireworks/models/rune" {
		t.Fatalf("models[3] = %+v", models[3])
	}

	// Second call must hit the TTL cache rather than querying upstream again.
	_ = buildOpenAICompatibilityConfigModels(compat)
	if got := hits.Load(); got != 1 {
		t.Fatalf("upstream /inference/v1/models hits = %d, want 1 (cached)", got)
	}

	// Prefixed catalog registration forces fireworks/ prefix while preserving full upstream MetadataModelID.
	prefixed := applyModelPrefixes(models, compat.Prefix, true)
	if len(prefixed) != 4 {
		t.Fatalf("prefixed fireworks models len = %d, want 4", len(prefixed))
	}
	if prefixed[1].ID != "fireworks/deepseek-v4p1-flash-1214-ultrafast" || prefixed[1].MetadataModelID != "accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast" {
		t.Fatalf("prefixed[1] = %+v", prefixed[1])
	}
}
