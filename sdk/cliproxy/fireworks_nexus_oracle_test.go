package cliproxy

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

const (
	testFireworksUltrafastShort    = "deepseek-v4p1-flash-1214-ultrafast"
	testFireworksUltrafastUpstream = "accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast"
	testFireworksAPIKey            = "fw_test_oracle_key_placeholder_0001"
)

var wantDeepSeekV41ThinkingLevels = []string{"low", "medium", "high", "max"}

func resetFireworksCatalogForTest(t *testing.T, srv *httptest.Server, baseURL string) {
	t.Helper()
	prevClient := fireworksCatalogClient
	if srv != nil {
		fireworksCatalogClient = srv.Client()
	}
	deleteFireworksCatalogEntriesForBaseURL(baseURL)
	t.Cleanup(func() {
		fireworksCatalogClient = prevClient
		deleteFireworksCatalogEntriesForBaseURL(baseURL)
	})
}

func deleteFireworksCatalogEntriesForBaseURL(baseURL string) {
	fireworksCatalogMu.Lock()
	defer fireworksCatalogMu.Unlock()
	deleteFireworksCatalogEntriesForBaseURLLocked(baseURL)
}

func deleteFireworksCatalogEntriesForBaseURLLocked(baseURL string) {
	for key := range fireworksCatalogCache {
		if strings.Contains(key, baseURL) {
			delete(fireworksCatalogCache, key)
		}
	}
}

func fireworksCatalogEntryForBaseURLLocked(baseURL string) (string, fireworksCatalogCacheEntry, bool) {
	for key, entry := range fireworksCatalogCache {
		if strings.Contains(key, baseURL) {
			return key, entry, true
		}
	}
	return "", fireworksCatalogCacheEntry{}, false
}

func findModelByID(models []*ModelInfo, id string) *ModelInfo {
	for _, m := range models {
		if m != nil && m.ID == id {
			return m
		}
	}
	return nil
}

func fireworksTestPlanHandler(w http.ResponseWriter, tier string, allowChoice bool) {
	w.Header().Set("Content-Type", "application/json")
	choice := "false"
	if allowChoice {
		choice = "true"
	}
	_, _ = w.Write([]byte(`{"nexusPlans":[{"tier":"` + tier + `","state":"ACTIVE","allowModelChoice":` + choice + `}]}`))
}

func fireworksTestCatalogRowJSON() string {
	return `{"object":"list","data":[` +
		`{"kind":"router","usage_identifier":"auto","display_name":"Nexus Auto"},` +
		`{"id":"accounts/fireworks/models/deepseek-v4p1-flash-1214","serverless_mode":"ultrafast","usage_identifier":"` + testFireworksUltrafastUpstream + `","use_cases":["coding"],"context_length":1048576,"supports_image_input":true,"supports_tools":true}` +
		`]}`
}

// Translates TLA+ invariant SeedNeverCachedAsLive:
// Cold-start failure must return a seed catalog containing deepseek-v4p1-flash-1214-ultrafast
// without caching the seed as a live TTL entry, so the next HTTP 200 recovers immediately.
func TestFireworksNexus_ColdStartFallbackIncludesDeepSeekUltrafast(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	var catalogHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/verifyApiKey":
			w.Header().Set("x-fireworks-account-id", "accounts/acct-cold")
			w.WriteHeader(http.StatusOK)
		case "/v1/accounts/acct-cold/nexusPlans":
			fireworksTestPlanHandler(w, "ENTERPRISE", true)
		case "/v1/serverless/models":
			catalogHits.Add(1)
			if fail.Load() {
				http.Error(w, "service unavailable", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(fireworksTestCatalogRowJSON()))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	baseURL := srv.URL + "/inference/v1"
	resetFireworksCatalogForTest(t, srv, baseURL)

	compat := &config.OpenAICompatibility{
		Name:          "fireworks",
		Prefix:        "fireworks",
		BaseURL:       baseURL,
		APIKeyEntries: []config.OpenAICompatibilityAPIKey{{APIKey: testFireworksAPIKey}},
	}

	seed := fetchFireworksModels(compat)
	ultrafast := findModelByID(seed, testFireworksUltrafastShort)
	if ultrafast == nil {
		t.Fatalf("cold-start fallback missing %s: %+v", testFireworksUltrafastShort, seed)
	}
	if ultrafast.MetadataModelID != testFireworksUltrafastUpstream {
		t.Fatalf("seed MetadataModelID = %q, want %q", ultrafast.MetadataModelID, testFireworksUltrafastUpstream)
	}
	if ultrafast.ContextLength != 1048576 {
		t.Fatalf("seed ContextLength = %d, want 1048576", ultrafast.ContextLength)
	}
	if ultrafast.Thinking == nil || !reflect.DeepEqual(ultrafast.Thinking.Levels, wantDeepSeekV41ThinkingLevels) {
		t.Fatalf("seed Thinking = %+v, want Levels=%v", ultrafast.Thinking, wantDeepSeekV41ThinkingLevels)
	}
	if !reflect.DeepEqual(ultrafast.SupportedInputModalities, []string{"text", "image"}) {
		t.Fatalf("seed SupportedInputModalities = %v, want [text image]", ultrafast.SupportedInputModalities)
	}
	if auto := findModelByID(seed, "auto"); auto == nil || auto.MetadataModelID != "auto" {
		t.Fatalf("seed missing bare auto entry: %+v", seed)
	}
	if strings.Contains(ultrafast.DisplayName, testFireworksAPIKey) || strings.Contains(ultrafast.MetadataModelID, testFireworksAPIKey) {
		t.Fatalf("seed leaked API key in ModelInfo")
	}

	// Seed must NOT have been cached as a live TTL entry.
	fireworksCatalogMu.Lock()
	_, _, cached := fireworksCatalogEntryForBaseURLLocked(baseURL)
	fireworksCatalogMu.Unlock()
	if cached {
		t.Fatalf("seed fallback was cached under %s; next live recovery would be blocked", baseURL)
	}

	fail.Store(false)
	live := fetchFireworksModels(compat)
	if findModelByID(live, testFireworksUltrafastShort) == nil {
		t.Fatalf("recovery fetch did not return live %s: %+v", testFireworksUltrafastShort, live)
	}
	if got := catalogHits.Load(); got != 2 {
		t.Fatalf("catalog hits = %d, want 2 (seed not cached)", got)
	}
}

// Translates TLA+ temporal property PopulatedSticky:
// Once populated with a live catalog, an empty HTTP 200 {"data":[]} must not clear or overwrite it.
func TestFireworksNexus_EmptyCatalogDoesNotClobberLiveCache(t *testing.T) {
	var empty atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/verifyApiKey":
			w.Header().Set("x-fireworks-account-id", "accounts/acct-empty")
			w.WriteHeader(http.StatusOK)
		case "/v1/accounts/acct-empty/nexusPlans":
			fireworksTestPlanHandler(w, "ENTERPRISE", true)
		case "/v1/serverless/models":
			w.Header().Set("Content-Type", "application/json")
			if empty.Load() {
				_, _ = w.Write([]byte(`{"object":"list","data":[]}`))
				return
			}
			_, _ = w.Write([]byte(fireworksTestCatalogRowJSON()))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	baseURL := srv.URL + "/inference/v1"
	resetFireworksCatalogForTest(t, srv, baseURL)

	compat := &config.OpenAICompatibility{
		Name:          "fireworks",
		Prefix:        "fireworks",
		BaseURL:       baseURL,
		APIKeyEntries: []config.OpenAICompatibilityAPIKey{{APIKey: testFireworksAPIKey}},
	}

	first := fetchFireworksModels(compat)
	if findModelByID(first, testFireworksUltrafastShort) == nil {
		t.Fatalf("initial live fetch missing %s: %+v", testFireworksUltrafastShort, first)
	}

	// Expire cache entry deterministically without time.Sleep.
	fireworksCatalogMu.Lock()
	key, entry, ok := fireworksCatalogEntryForBaseURLLocked(baseURL)
	if !ok {
		fireworksCatalogMu.Unlock()
		t.Fatalf("initial fetch did not cache a catalog entry for %s", baseURL)
	}
	entry.fetched = entry.fetched.Add(-2 * fireworksCatalogTTL)
	fireworksCatalogCache[key] = entry
	fireworksCatalogMu.Unlock()

	empty.Store(true)
	second := fetchFireworksModels(compat)
	if findModelByID(second, testFireworksUltrafastShort) == nil {
		t.Fatalf("empty upstream response clobbered live catalog: got %+v", second)
	}
	fireworksCatalogMu.Lock()
	_, cached, ok := fireworksCatalogEntryForBaseURLLocked(baseURL)
	fireworksCatalogMu.Unlock()
	if !ok {
		t.Fatalf("empty upstream response cleared cache entry for %s", baseURL)
	}
	if findModelByID(cached.models, testFireworksUltrafastShort) == nil {
		t.Fatalf("empty upstream response cleared cache entry: %+v", cached.models)
	}
}

// Translates TLA+ invariants MutualExclusionSingleFlight and BoundedFetchPerWave:
// Two concurrent callers on a cold cache must issue at most 1 upstream GET /v1/serverless/models.
func TestFireworksNexus_SingleFlightCoalescingRace(t *testing.T) {
	var catalogHits atomic.Int32
	firstEntered := make(chan struct{})
	secondEntered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/verifyApiKey":
			w.Header().Set("x-fireworks-account-id", "accounts/acct-sf")
			w.WriteHeader(http.StatusOK)
		case "/v1/accounts/acct-sf/nexusPlans":
			fireworksTestPlanHandler(w, "ENTERPRISE", true)
		case "/v1/serverless/models":
			n := catalogHits.Add(1)
			if n == 1 {
				close(firstEntered)
				<-release
			} else {
				select {
				case <-secondEntered:
				default:
					close(secondEntered)
				}
				unblock()
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(fireworksTestCatalogRowJSON()))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	baseURL := srv.URL + "/inference/v1"
	resetFireworksCatalogForTest(t, srv, baseURL)

	compat := &config.OpenAICompatibility{
		Name:          "fireworks",
		Prefix:        "fireworks",
		BaseURL:       baseURL,
		APIKeyEntries: []config.OpenAICompatibilityAPIKey{{APIKey: testFireworksAPIKey}},
	}

	var wg sync.WaitGroup
	results := make([][]*ModelInfo, 2)
	wg.Add(1)
	go func() {
		defer wg.Done()
		results[0] = fetchFireworksModels(compat)
	}()

	<-firstEntered
	wg.Add(1)
	go func() {
		defer wg.Done()
		results[1] = fetchFireworksModels(compat)
	}()

	timer := time.NewTimer(150 * time.Millisecond)
	select {
	case <-secondEntered:
		// Buggy stampede detected immediately; release leader so goroutines exit cleanly.
	case <-timer.C:
	}
	timer.Stop()
	unblock()
	wg.Wait()

	if got := catalogHits.Load(); got != 1 {
		t.Fatalf("concurrent cold-cache catalog hits = %d, want 1 (single-flight)", got)
	}
	for i := range results {
		if findModelByID(results[i], testFireworksUltrafastShort) == nil {
			t.Fatalf("caller %d missing %s: %+v", i, testFireworksUltrafastShort, results[i])
		}
	}
}

// Translates TLA+ temporal property NoStaleOverwrite:
// A slower fetch started earlier must not overwrite a fresher catalog entry written while it was in flight.
func TestFireworksNexus_NoStaleOverwrite(t *testing.T) {
	newerTime := time.Now().Add(time.Minute)
	newerModel := &ModelInfo{
		ID:              testFireworksUltrafastShort,
		MetadataModelID: testFireworksUltrafastUpstream,
	}

	var catalogRequests atomic.Int32
	var cacheKey atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/verifyApiKey":
			w.Header().Set("x-fireworks-account-id", "accounts/acct-stale")
			w.WriteHeader(http.StatusOK)
		case "/v1/accounts/acct-stale/nexusPlans":
			fireworksTestPlanHandler(w, "ENTERPRISE", true)
		case "/v1/serverless/models":
			if catalogRequests.Add(1) > 1 {
				if key, ok := cacheKey.Load().(string); ok && key != "" {
					fireworksCatalogMu.Lock()
					fireworksCatalogCache[key] = fireworksCatalogCacheEntry{
						models:  []*ModelInfo{newerModel},
						fetched: newerTime,
					}
					fireworksCatalogMu.Unlock()
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(fireworksTestCatalogRowJSON()))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	baseURL := srv.URL + "/inference/v1"
	resetFireworksCatalogForTest(t, srv, baseURL)

	compat := &config.OpenAICompatibility{
		Name:          "fireworks",
		Prefix:        "fireworks",
		BaseURL:       baseURL,
		APIKeyEntries: []config.OpenAICompatibilityAPIKey{{APIKey: testFireworksAPIKey}},
	}

	// Populate once to discover the account-scoped cache key, then clear it so the
	// next fetch starts cold and races against a fresher entry written mid-flight.
	_ = fetchFireworksModels(compat)
	fireworksCatalogMu.Lock()
	key, _, ok := fireworksCatalogEntryForBaseURLLocked(baseURL)
	if !ok {
		fireworksCatalogMu.Unlock()
		t.Fatalf("initial fetch did not cache a catalog entry for %s", baseURL)
	}
	delete(fireworksCatalogCache, key)
	fireworksCatalogMu.Unlock()
	cacheKey.Store(key)

	_ = fetchFireworksModels(compat)

	fireworksCatalogMu.Lock()
	_, cached, ok := fireworksCatalogEntryForBaseURLLocked(baseURL)
	fireworksCatalogMu.Unlock()
	if !ok {
		t.Fatalf("stale fetch did not leave a cache entry for %s", baseURL)
	}
	if cached.fetched.Before(newerTime) {
		t.Fatalf("stale fetch regressed cache timestamp: got %v, want >= %v", cached.fetched, newerTime)
	}
	if findModelByID(cached.models, newerModel.ID) == nil {
		t.Fatalf("stale fetch overwrote newer cached catalog: got %+v", cached.models)
	}
}

func TestFireworksNexus_CompatNameAndRegionalBaseURL(t *testing.T) {
	if !isFireworksCompat(&config.OpenAICompatibility{Name: "fireworks", BaseURL: "https://api.fireworks.ai/inference/v1"}) {
		t.Fatal("fireworks compat not recognized")
	}
	if !isFireworksCompat(&config.OpenAICompatibility{Name: "fireworks-nexus", BaseURL: "https://api.fireworks.ai/inference/v1"}) {
		t.Fatal("fireworks-nexus compat not recognized")
	}
	if !isFireworksCompat(&config.OpenAICompatibility{Name: "custom", BaseURL: "https://us.api.fireworks.ai/inference/v1"}) {
		t.Fatal("regional us.api.fireworks.ai base URL not recognized")
	}
	if !isFireworksProviderName("fireworks") || !isFireworksProviderName("fireworks-nexus") {
		t.Fatal("expected both fireworks and fireworks-nexus to match isFireworksProviderName")
	}
}

func TestFireworksNexus_ParseServerlessDeepSeekUltrafastAndAuto(t *testing.T) {
	rows := []fireworksServerlessRow{
		{Kind: "router", UsageIdentifier: "auto", DisplayName: "Nexus Auto"},
		{Kind: "router", UsageIdentifier: "accounts/fireworks/routers/auto", DisplayName: "Nexus Auto"},
		{ID: "accounts/fireworks/models/deepseek-v4p1-flash-1214", ServerlessMode: "ultrafast", UsageIdentifier: testFireworksUltrafastUpstream, UseCases: []string{"coding"}, ContextLength: 1048576, SupportsImageInput: true, SupportsTools: true},
		{ID: "accounts/fireworks/models/qwen3-embedding-8b", ServerlessMode: "standard", UseCases: []string{"coding"}, ContextLength: 40960},
	}
	models := parseFireworksServerlessModels(rows, "fireworks")
	if len(models) != 2 {
		t.Fatalf("parsed %d models, want 2 (auto + ultrafast): %v", len(models), modelIDs(models))
	}
	m := findModelByID(models, testFireworksUltrafastShort)
	if m == nil || m.MetadataModelID != testFireworksUltrafastUpstream {
		t.Fatalf("unexpected ultrafast mapping: %+v", m)
	}
	if m.Thinking == nil || !reflect.DeepEqual(m.Thinking.Levels, wantDeepSeekV41ThinkingLevels) {
		t.Fatalf("deepseek-v4p1 Thinking = %+v, want Levels=%v", m.Thinking, wantDeepSeekV41ThinkingLevels)
	}
	if m.Thinking.ZeroAllowed {
		t.Fatalf("expected ZeroAllowed=false for Fireworks ladders: %+v", m.Thinking)
	}
	auto := findModelByID(models, "auto")
	if auto == nil || auto.MetadataModelID != "auto" {
		t.Fatalf("auto = %+v, want MetadataModelID auto", auto)
	}
	if auto.Thinking == nil || !reflect.DeepEqual(auto.Thinking.Levels, []string{"low", "medium", "high", "xhigh", "max"}) {
		t.Fatalf("auto Thinking = %+v, want low,medium,high,xhigh,max", auto.Thinking)
	}
	if findModelByID(models, "qwen3-embedding-8b") != nil {
		t.Fatalf("embedding model must be skipped: %v", modelIDs(models))
	}
}
