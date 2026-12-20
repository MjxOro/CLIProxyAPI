package cliproxy

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	log "github.com/sirupsen/logrus"
)

const (
	testFireworks1214Short    = "deepseek-v4p1-flash-1214-ultrafast"
	testFireworks1214Upstream = "accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast"
	testFireworksAutoShort    = "auto"
	testFireworksAutoUpstream = "auto"
)

func cleanupFireworksCacheForBaseURL(t *testing.T, srv *httptest.Server, baseURL string) {
	t.Helper()
	prevClient := fireworksCatalogClient
	if srv != nil {
		fireworksCatalogClient = srv.Client()
	}
	clear := func() {
		fireworksCatalogMu.Lock()
		for k := range fireworksCatalogCache {
			if strings.Contains(k, baseURL) {
				delete(fireworksCatalogCache, k)
			}
		}
		fireworksCatalogMu.Unlock()
	}
	clear()
	t.Cleanup(func() {
		fireworksCatalogClient = prevClient
		clear()
	})
}

func runtimeFireworksCatalogJSON() string {
	return `{"object":"list","data":[` +
		`{"kind":"router","usage_identifier":"accounts/fireworks/routers/auto","display_name":"Nexus Auto"},` +
		`{"id":"accounts/fireworks/models/deepseek-v4p1-flash-1214","serverless_mode":"ultrafast","usage_identifier":"` + testFireworks1214Upstream + `","use_cases":["coding"],"context_length":1048576,"supports_image_input":true,"supports_tools":true}` +
		`]}`
}

// Live traffic (hub.db), live config.yaml, service_fireworks_test.go, fireworks_alias_test.go,
// hub_status_test.go, and pricing.test.ts all use the 1214 DeepSeek V4.1 Flash ultrafast router.
// Official Fireworks Nexus docs (open-models, plans, auto, llm-gateways) state that Pro/Team
// accept only `auto` (full path accounts/fireworks/routers/auto); direct open models require Enterprise.
func TestFireworksNexus_SeedIncludes1214UltrafastAndAuto(t *testing.T) {
	seed := fireworksSeedModels("fireworks")

	ultrafast := findModelByID(seed, testFireworks1214Short)
	if ultrafast == nil {
		t.Fatalf("cold-start seed missing %s (got %v); repo/live router is 1214, not 1017", testFireworks1214Short, modelIDs(seed))
	}
	if ultrafast.MetadataModelID != testFireworks1214Upstream {
		t.Fatalf("ultrafast MetadataModelID = %q, want %q", ultrafast.MetadataModelID, testFireworks1214Upstream)
	}
	if ultrafast.ContextLength != 1048576 || !reflect.DeepEqual(ultrafast.SupportedInputModalities, []string{"text", "image"}) {
		t.Fatalf("unexpected ultrafast seed metadata: ctx=%d modalities=%v", ultrafast.ContextLength, ultrafast.SupportedInputModalities)
	}
	if ultrafast.Thinking == nil || !reflect.DeepEqual(ultrafast.Thinking.Levels, []string{"low", "medium", "high", "max"}) {
		t.Fatalf("unexpected ultrafast thinking levels: %+v", ultrafast.Thinking)
	}

	autoModel := findModelByID(seed, testFireworksAutoShort)
	if autoModel == nil {
		t.Fatalf("cold-start seed missing Nexus Pro/Team %s entry (got %v)", testFireworksAutoShort, modelIDs(seed))
	}
	if autoModel.MetadataModelID != testFireworksAutoUpstream {
		t.Fatalf("auto MetadataModelID = %q, want %q", autoModel.MetadataModelID, testFireworksAutoUpstream)
	}
	if autoModel.Thinking == nil || !reflect.DeepEqual(autoModel.Thinking.Levels, []string{"low", "medium", "high", "xhigh", "max"}) {
		t.Fatalf("unexpected auto thinking levels: %+v", autoModel.Thinking)
	}
}

// Separate Fireworks accounts/keys (e.g., Enterprise vs Pro/Team, or suspended platform key vs Nexus key)
// share https://api.fireworks.ai/inference/v1. Caching solely by baseURL cross-contaminates catalogs.
// Cache keys must never store raw API keys in plaintext.
func TestFireworksNexus_CatalogCacheIsolatesAccountsAndRedactsKey(t *testing.T) {
	const (
		enterpriseKey = "fw_test_enterprise_acct_key_0001"
		proTeamKey    = "fw_test_pro_team_acct_key_000002"
	)

	var entCatalogHits, proCatalogHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/verifyApiKey":
			switch r.Header.Get("Authorization") {
			case "Bearer " + enterpriseKey:
				w.Header().Set("x-fireworks-account-id", "accounts/acct-ent")
				w.WriteHeader(http.StatusOK)
			case "Bearer " + proTeamKey:
				w.Header().Set("x-fireworks-account-id", "accounts/acct-pro")
				w.WriteHeader(http.StatusOK)
			default:
				http.Error(w, "unauthorized", http.StatusUnauthorized)
			}
		case "/v1/accounts/acct-ent/nexusPlans":
			if r.Header.Get("Authorization") != "Bearer "+enterpriseKey {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			fireworksTestPlanHandler(w, "ENTERPRISE", true)
		case "/v1/accounts/acct-pro/nexusPlans":
			if r.Header.Get("Authorization") != "Bearer "+proTeamKey {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			fireworksTestPlanHandler(w, "PRO", false)
		case "/v1/serverless/models":
			switch r.Header.Get("Authorization") {
			case "Bearer " + enterpriseKey:
				entCatalogHits.Add(1)
				_, _ = w.Write([]byte(runtimeFireworksCatalogJSON()))
			case "Bearer " + proTeamKey:
				proCatalogHits.Add(1)
				_, _ = w.Write([]byte(runtimeFireworksCatalogJSON()))
			default:
				http.Error(w, "unauthorized", http.StatusUnauthorized)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	baseURL := srv.URL + "/inference/v1"
	cleanupFireworksCacheForBaseURL(t, srv, baseURL)

	entCompat := &config.OpenAICompatibility{
		Name:          "fireworks",
		Prefix:        "fireworks",
		BaseURL:       baseURL,
		APIKeyEntries: []config.OpenAICompatibilityAPIKey{{APIKey: enterpriseKey}},
	}
	proCompat := &config.OpenAICompatibility{
		Name:          "fireworks-nexus",
		Prefix:        "fireworks",
		BaseURL:       baseURL,
		APIKeyEntries: []config.OpenAICompatibilityAPIKey{{APIKey: proTeamKey}},
	}

	var wg sync.WaitGroup
	var entModels, proModels []*ModelInfo
	wg.Add(2)
	go func() {
		defer wg.Done()
		entModels = fetchFireworksModels(entCompat)
	}()
	go func() {
		defer wg.Done()
		proModels = fetchFireworksModels(proCompat)
	}()
	wg.Wait()

	if findModelByID(entModels, testFireworks1214Short) == nil || findModelByID(entModels, testFireworksAutoShort) == nil {
		t.Fatalf("enterprise catalog must include 1214 + synthesized auto: %v", modelIDs(entModels))
	}
	if findModelByID(proModels, testFireworksAutoShort) == nil || findModelByID(proModels, testFireworks1214Short) != nil {
		t.Fatalf("pro/team key got contaminated catalog: %v", modelIDs(proModels))
	}
	if entCatalogHits.Load() != 1 || proCatalogHits.Load() != 1 {
		t.Fatalf("expected 1 catalog fetch per key (ent=%d, pro=%d)", entCatalogHits.Load(), proCatalogHits.Load())
	}

	// Second wave with same keys must hit cache (still 1 hit each).
	_ = fetchFireworksModels(entCompat)
	_ = fetchFireworksModels(proCompat)
	if entCatalogHits.Load() != 1 || proCatalogHits.Load() != 1 {
		t.Fatalf("expected cached hits on second wave (ent=%d, pro=%d)", entCatalogHits.Load(), proCatalogHits.Load())
	}

	// Security invariant: raw API keys must never be stored as cache map keys.
	fireworksCatalogMu.Lock()
	for k := range fireworksCatalogCache {
		if strings.Contains(k, enterpriseKey) || strings.Contains(k, proTeamKey) {
			fireworksCatalogMu.Unlock()
			t.Fatalf("fireworksCatalogCache key leaked raw API key: %q", k)
		}
	}
	fireworksCatalogMu.Unlock()
}

// Live hub failures are HTTP 412 PRECONDITION_FAILED ("Account ... is suspended ...").
// Nexus Pro/Team direct-model failures are HTTP 403. Non-200 diagnostics must surface
// the sanitized upstream error detail without leaking API keys.
func TestFireworksNexus_Non200LogsSanitizedDiagnosticWithoutSecret(t *testing.T) {
	const apiKey = "fw_test_suspended_key_secret_999"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusPreconditionFailed)
		_, _ = w.Write([]byte(`{"error":{"message":"Account mjxoro is suspended for key ` + apiKey + `. Go to https://fireworks.ai/account/billing","code":"PRECONDITION_FAILED","type":"error"}}`))
	}))
	defer srv.Close()

	baseURL := srv.URL + "/inference/v1"
	cleanupFireworksCacheForBaseURL(t, srv, baseURL)

	var buf bytes.Buffer
	var logMu sync.Mutex
	logger := log.StandardLogger()
	prevOut := logger.Out
	prevLevel := logger.GetLevel()
	logger.SetOutput(&lockedWriter{mu: &logMu, buf: &buf})
	logger.SetLevel(log.WarnLevel)
	t.Cleanup(func() {
		logger.SetOutput(prevOut)
		logger.SetLevel(prevLevel)
	})

	compat := &config.OpenAICompatibility{
		Name:          "fireworks",
		Prefix:        "fireworks",
		BaseURL:       baseURL,
		APIKeyEntries: []config.OpenAICompatibilityAPIKey{{APIKey: apiKey}},
	}
	_ = fetchFireworksModels(compat)

	logMu.Lock()
	logged := buf.String()
	logMu.Unlock()

	if strings.Contains(logged, apiKey) {
		t.Fatalf("log output leaked raw API key: %s", logged)
	}
	if !strings.Contains(logged, "412") {
		t.Fatalf("log output missing HTTP status 412: %s", logged)
	}
	if !strings.Contains(strings.ToLower(logged), "suspended") && !strings.Contains(logged, "PRECONDITION_FAILED") {
		t.Fatalf("log output missing upstream suspension diagnostic: %s", logged)
	}
}

type lockedWriter struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (lw *lockedWriter) Write(p []byte) (int, error) {
	lw.mu.Lock()
	defer lw.mu.Unlock()
	return lw.buf.Write(p)
}

func modelIDs(models []*ModelInfo) []string {
	out := make([]string, 0, len(models))
	for _, m := range models {
		if m != nil {
			out = append(out, m.ID)
		}
	}
	return out
}
