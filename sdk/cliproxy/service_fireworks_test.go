package cliproxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestBuildOpenAICompatibilityConfigModels_DiscoversFireworksCatalog(t *testing.T) {
	var verifyHits, planHits, catalogHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer fw_test-fireworks-key-0001" {
			t.Errorf("Authorization = %q, want Bearer fw_test-fireworks-key-0001", got)
		}
		switch r.URL.Path {
		case "/verifyApiKey":
			verifyHits.Add(1)
			w.Header().Set("x-fireworks-account-id", "accounts/acct-test")
			w.WriteHeader(http.StatusOK)
		case "/v1/accounts/acct-test/nexusPlans":
			planHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"nexusPlans":[{"tier":"ENTERPRISE","state":"ACTIVE","allowModelChoice":true}]}`))
		case "/v1/serverless/models":
			if r.URL.Query().Get("use_cases") != "coding" {
				http.Error(w, "missing use_cases=coding", http.StatusBadRequest)
				return
			}
			catalogHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Query().Get("pageToken") == "" {
				_, _ = w.Write([]byte(`{
					"object":"list",
					"nextPageToken":"page2",
					"data":[
						{"kind":"router","usage_identifier":"accounts/fireworks/routers/auto","display_name":"Nexus Auto"},
						{"id":"accounts/fireworks/models/deepseek-v4p1-flash-1214","serverless_mode":"standard","use_cases":["coding"],"context_length":1048576,"supports_image_input":true,"supports_tools":true,"aliases":["accounts/fireworks/routers/deepseek-flash-latest"]},
						{"id":"accounts/fireworks/models/deepseek-v4p1-flash-1214","serverless_mode":"ultrafast","usage_identifier":"accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast","context_length":1048576,"input_modalities":["text","image"],"supports_tools":true},
						{"id":"accounts/fireworks/models/rune","serverless_mode":"standard","use_cases":["coding"],"context_length":262144,"supports_image_input":false,"supports_tools":true},
						{"id":"accounts/fireworks/models/qwen3-embedding-8b","serverless_mode":"standard","use_cases":["coding"],"context_length":40960,"supports_image_input":false,"supports_tools":false}
					]
				}`))
				return
			}
			_, _ = w.Write([]byte(`{
				"object":"list",
				"data":[
					{"id":"accounts/fireworks/routers/rune","serverless_mode":"standard","use_cases":["coding"],"context_length":262144,"supports_image_input":false,"supports_tools":true},
					{"id":"accounts/fireworks/models/kimi-k3-fast-only","serverless_mode":"fast","use_cases":["coding"],"context_length":1048576,"supports_image_input":true,"supports_tools":true,"aliases":["accounts/fireworks/routers/kimi-fast-latest","accounts/fireworks/routers/kimi-latest"]}
				]
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	baseURL := srv.URL + "/inference/v1"
	resetFireworksCatalogForTest(t, srv, baseURL)

	compat := &config.OpenAICompatibility{
		Name:    "fireworks",
		Prefix:  "fireworks",
		BaseURL: baseURL,
		APIKeyEntries: []config.OpenAICompatibilityAPIKey{
			{APIKey: "fw_test-fireworks-key-0001"},
		},
	}

	models := buildOpenAICompatibilityConfigModels(compat)
	wantIDs := []string{
		"auto",
		"deepseek-flash-latest",
		"deepseek-v4p1-flash-1214",
		"deepseek-v4p1-flash-1214-ultrafast",
		"kimi-fast-latest",
		"routers/rune",
		"rune",
	}
	if len(models) != len(wantIDs) {
		t.Fatalf("discovered %d models, want %d: got %v", len(models), len(wantIDs), modelIDs(models))
	}
	for i, want := range wantIDs {
		if models[i].ID != want {
			t.Fatalf("models[%d].ID = %q, want %q (all=%v)", i, models[i].ID, want, modelIDs(models))
		}
	}

	auto := findModelByID(models, "auto")
	if auto == nil || auto.MetadataModelID != "auto" {
		t.Fatalf("auto = %+v, want MetadataModelID auto", auto)
	}
	standard := findModelByID(models, "deepseek-v4p1-flash-1214")
	if standard == nil || standard.MetadataModelID != "accounts/fireworks/models/deepseek-v4p1-flash-1214" || standard.ContextLength != 1048576 {
		t.Fatalf("standard model = %+v", standard)
	}
	if standard.Thinking == nil || strings.Join(standard.Thinking.Levels, ",") != "low,medium,high,max" {
		t.Fatalf("standard thinking = %+v", standard.Thinking)
	}
	ultrafast := findModelByID(models, "deepseek-v4p1-flash-1214-ultrafast")
	if ultrafast == nil || ultrafast.MetadataModelID != "accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast" {
		t.Fatalf("ultrafast = %+v", ultrafast)
	}
	alias := findModelByID(models, "deepseek-flash-latest")
	if alias == nil || alias.MetadataModelID != "accounts/fireworks/routers/deepseek-flash-latest" {
		t.Fatalf("standard alias = %+v", alias)
	}
	if findModelByID(models, "kimi-k3-fast-only") != nil || findModelByID(models, "kimi-latest") != nil {
		t.Fatalf("fast-only model should omit bare id and standard alias: %v", modelIDs(models))
	}
	fastAlias := findModelByID(models, "kimi-fast-latest")
	if fastAlias == nil || fastAlias.MetadataModelID != "accounts/fireworks/routers/kimi-fast-latest" {
		t.Fatalf("fast alias = %+v", fastAlias)
	}
	if findModelByID(models, "rune") == nil || findModelByID(models, "routers/rune") == nil {
		t.Fatalf("expected colliding router to fall back to routers/rune: %v", modelIDs(models))
	}
	if findModelByID(models, "qwen3-embedding-8b") != nil {
		t.Fatalf("embedding model must be skipped: %v", modelIDs(models))
	}

	// Second call must hit the TTL cache rather than querying upstream again.
	_ = buildOpenAICompatibilityConfigModels(compat)
	if verifyHits.Load() != 1 || planHits.Load() != 1 || catalogHits.Load() != 2 {
		t.Fatalf("upstream hits after cached call: verify=%d plan=%d catalog=%d, want 1/1/2", verifyHits.Load(), planHits.Load(), catalogHits.Load())
	}

	// Prefixed catalog registration forces fireworks/ prefix while preserving full upstream MetadataModelID.
	prefixed := applyModelPrefixes(models, compat.Prefix, true)
	if len(prefixed) != len(wantIDs) {
		t.Fatalf("prefixed fireworks models len = %d, want %d", len(prefixed), len(wantIDs))
	}
	prefixedUltrafast := findModelByID(prefixed, "fireworks/deepseek-v4p1-flash-1214-ultrafast")
	if prefixedUltrafast == nil || prefixedUltrafast.MetadataModelID != "accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast" {
		t.Fatalf("prefixed ultrafast = %+v", prefixedUltrafast)
	}
}
