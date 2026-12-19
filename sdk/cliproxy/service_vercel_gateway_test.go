package cliproxy

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestBuildOpenAICompatibilityConfigModels_DiscoversVercelGatewayCatalog(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		if got := r.Header.Get("Authorization"); got != "Bearer test-vercel-key-0001" {
			t.Errorf("Authorization = %q, want Bearer test-vercel-key-0001", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"object": "list",
			"data": [
				{"id": "anthropic/claude-opus-5.5", "name": "Claude Opus 5.5", "type": "language", "context_window": 1000000, "max_tokens": 128000, "pricing": {"input": "0.000004", "output": "0.00002", "input_cache_read": "0.0000002"}},
				{"id": "anthropic/claude-opus-5.5-batch", "name": "Claude Opus 5.5 Batch", "type": "language", "context_window": 1000000, "max_tokens": 128000},
				{"id": "openai/gpt-6.1-sol", "name": "GPT 6.1 Sol", "type": "language", "context_window": 400000, "max_tokens": 64000},
				{"id": "alibaba/happywan", "name": "HappyWan", "type": "video", "context_window": 0, "max_tokens": 0}
			]
		}`))
	}))
	defer srv.Close()

	prevClient := vercelCatalogClient
	vercelCatalogClient = srv.Client()
	vercelCatalogMu.Lock()
	delete(vercelCatalogCache, srv.URL+"/v1")
	vercelCatalogMu.Unlock()
	t.Cleanup(func() {
		vercelCatalogClient = prevClient
		vercelCatalogMu.Lock()
		delete(vercelCatalogCache, srv.URL+"/v1")
		vercelCatalogMu.Unlock()
	})

	compat := &config.OpenAICompatibility{
		Name:    "vercel",
		Prefix:  "vercel",
		BaseURL: srv.URL + "/v1",
		APIKeyEntries: []config.OpenAICompatibilityAPIKey{
			{APIKey: "test-vercel-key-0001"},
		},
	}

	models := buildOpenAICompatibilityConfigModels(compat)
	if len(models) != 2 {
		t.Fatalf("discovered %d models, want 2 (language non-batch): %+v", len(models), models)
	}
	if models[0].ID != "anthropic/claude-opus-5.5" || models[0].ContextLength != 1000000 || models[0].OwnedBy != "vercel" {
		t.Fatalf("models[0] = %+v", models[0])
	}
	if models[1].ID != "openai/gpt-6.1-sol" || models[1].MaxCompletionTokens != 64000 {
		t.Fatalf("models[1] = %+v", models[1])
	}
	if models[0].DiscoveryMetadata == nil || models[0].DiscoveryMetadata.Pricing == nil ||
		models[0].DiscoveryMetadata.Pricing.Prompt != "0.000004" ||
		models[0].DiscoveryMetadata.Pricing.Completion != "0.00002" ||
		models[0].DiscoveryMetadata.Pricing.InputCacheRead != "0.0000002" {
		t.Fatalf("models[0] pricing metadata = %+v", models[0].DiscoveryMetadata)
	}
	if models[1].DiscoveryMetadata != nil {
		t.Fatalf("models[1] without pricing got metadata %+v", models[1].DiscoveryMetadata)
	}

	// Second call must hit the TTL cache rather than querying upstream again.
	_ = buildOpenAICompatibilityConfigModels(compat)
	if got := hits.Load(); got != 1 {
		t.Fatalf("upstream /v1/models hits = %d, want 1 (cached)", got)
	}

	// Prefixed catalog registration for vercel forces the vercel/ prefix so models never collide.
	prefixed := applyModelPrefixes(models, compat.Prefix, true)
	if len(prefixed) != 2 || prefixed[0].ID != "vercel/anthropic/claude-opus-5.5" || prefixed[1].ID != "vercel/openai/gpt-6.1-sol" {
		t.Fatalf("prefixed vercel models = %+v", prefixed)
	}
}
