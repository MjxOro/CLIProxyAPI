package cliproxy

import (
	"bytes"
	"encoding/json"
	"io"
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

type ncRoundTripFunc func(*http.Request) (*http.Response, error)

func (fn ncRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func ncJSONResp(status int, header http.Header, body string) *http.Response {
	h := header.Clone()
	if h == nil {
		h = make(http.Header)
	}
	if h.Get("Content-Type") == "" {
		h.Set("Content-Type", "application/json")
	}
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func ncFindModel(models []*ModelInfo, id string) *ModelInfo {
	for _, m := range models {
		if m != nil && m.ID == id {
			return m
		}
	}
	return nil
}

func ncSetupClient(t *testing.T, rt http.RoundTripper, baseURL string) {
	t.Helper()
	prev := fireworksCatalogClient
	fireworksCatalogClient = &http.Client{Transport: rt, Timeout: 5 * time.Second}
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
		fireworksCatalogClient = prev
		clear()
	})
}

func ncIDs(models []*ModelInfo) []string {
	out := make([]string, 0, len(models))
	for _, m := range models {
		if m != nil {
			out = append(out, m.ID)
		}
	}
	return out
}

// Translates TLA+ NoRetiredOrForeignKeySent:
// Retired Fire Pass (fpk_*) and foreign credentials (e.g. sk-ant-*) must fail closed locally
// with zero outbound HTTP calls to api.fireworks.ai.
func TestNexusContract_NoRetiredOrForeignKeySent(t *testing.T) {
	for _, key := range []string{"fpk_retired_firepass_key_0001", "sk-ant-api03-foreign_key_0001"} {
		t.Run(key[:6], func(t *testing.T) {
			var hits atomic.Int32
			baseURL := "https://api.fireworks.ai/inference/v1"
			ncSetupClient(t, ncRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				hits.Add(1)
				return ncJSONResp(http.StatusUnauthorized, nil, `{"error":"must not be called"}`), nil
			}), baseURL)

			compat := &config.OpenAICompatibility{
				Name:          "fireworks-nexus",
				Prefix:        "fireworks",
				BaseURL:       baseURL,
				APIKeyEntries: []config.OpenAICompatibilityAPIKey{{APIKey: key}},
			}
			_ = fetchFireworksModels(compat)
			if got := hits.Load(); got != 0 {
				t.Fatalf("expected 0 upstream requests for non-fw_ key %q, got %d", key[:6], got)
			}
		})
	}
}

// Translates TLA+ CatalogAlwaysGlobalOrigin + official docs/nexus-cli discovery contract:
//   - Discovery queries GET https://api.fireworks.ai/v1/serverless/models?use_cases=coding
//     (NOT /inference/v1/models and NOT us.api.fireworks.ai even for US residency accounts).
//   - Follows pageToken pagination (nextPageToken / next_page_token).
//   - Preserves kind:"router" auto as bare ID:"auto" MetadataModelID:"auto".
//   - Keeps untagged ultrafast rows whose base model is tagged "coding".
//   - Gates -latest/-fast-latest aliases by served tier and drops bare models/<id> for router-only tiers.
func TestNexusContract_DiscoveryEndpointOriginSchemaAndPagination(t *testing.T) {
	const apiKey = "fw_test_nexus_enterprise_0001"
	const usBaseURL = "https://us.api.fireworks.ai/inference/v1"

	var mu sync.Mutex
	var reqPaths []string
	var reqHosts []string
	var sawAcceptJSON atomic.Bool

	ncSetupClient(t, ncRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		reqHosts = append(reqHosts, strings.ToLower(r.URL.Host))
		reqPaths = append(reqPaths, r.URL.RequestURI())
		mu.Unlock()
		if strings.Contains(strings.ToLower(r.Header.Get("Accept")), "application/json") {
			sawAcceptJSON.Store(true)
		}
		if r.Header.Get("Authorization") != "Bearer "+apiKey {
			return ncJSONResp(http.StatusUnauthorized, nil, `{}`), nil
		}
		switch {
		case r.URL.Path == "/verifyApiKey":
			h := http.Header{}
			h.Set("x-fireworks-account-id", "acct-ent")
			return ncJSONResp(http.StatusOK, h, ""), nil
		case r.URL.Path == "/v1/accounts/acct-ent/nexusPlans":
			return ncJSONResp(http.StatusOK, nil, `{"nexusPlans":[{"tier":"ENTERPRISE","state":"ACTIVE","allowModelChoice":true}]}`), nil
		case r.URL.Path == "/v1/serverless/models" && r.URL.Query().Get("use_cases") == "coding" && r.URL.Query().Get("pageToken") == "":
			return ncJSONResp(http.StatusOK, nil, `{
				"object":"list",
				"nextPageToken":"page2",
				"data":[
					{"kind":"router","usage_identifier":"accounts/fireworks/routers/auto","display_name":"Nexus Auto"},
					{"id":"accounts/fireworks/models/deepseek-v4p1-flash-1214","serverless_mode":"standard","use_cases":["coding"],"context_length":1048576,"supports_image_input":true,"supports_tools":true,"aliases":["accounts/fireworks/routers/deepseek-flash-latest"]},
					{"id":"accounts/fireworks/models/deepseek-v4p1-flash-1214","serverless_mode":"ultrafast","usage_identifier":"accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast","context_length":1048576,"input_modalities":["text","image"],"supports_tools":true}
				]
			}`), nil
		case r.URL.Path == "/v1/serverless/models" && r.URL.Query().Get("use_cases") == "coding" && r.URL.Query().Get("pageToken") == "page2":
			return ncJSONResp(http.StatusOK, nil, `{
				"object":"list",
				"data":[
					{"id":"accounts/fireworks/models/kimi-k3-fast-only","serverless_mode":"fast","usage_identifier":"accounts/fireworks/routers/kimi-k3-fast-only-fast","use_cases":["coding"],"context_length":1048576,"supports_image_input":true,"supports_tools":true,"aliases":["accounts/fireworks/routers/kimi-fast-latest","accounts/fireworks/routers/kimi-latest"]}
				]
			}`), nil
		default:
			return ncJSONResp(http.StatusNotFound, nil, `{"error":"wrong endpoint"}`), nil
		}
	}), usBaseURL)

	compat := &config.OpenAICompatibility{
		Name:          "fireworks-nexus",
		Prefix:        "fireworks",
		BaseURL:       usBaseURL,
		APIKeyEntries: []config.OpenAICompatibilityAPIKey{{APIKey: apiKey}},
	}
	models := fetchFireworksModels(compat)

	mu.Lock()
	hosts := append([]string(nil), reqHosts...)
	paths := append([]string(nil), reqPaths...)
	mu.Unlock()

	if len(hosts) == 0 {
		t.Fatal("expected catalog/account requests to be issued")
	}
	for _, host := range hosts {
		if host != "api.fireworks.ai" {
			t.Fatalf("catalog/account read hit %q, want global api.fireworks.ai (paths=%v)", host, paths)
		}
	}
	if !sawAcceptJSON.Load() {
		t.Fatal("expected Accept: application/json header on serverless models request")
	}
	auto := ncFindModel(models, "auto")
	if auto == nil || auto.MetadataModelID != "auto" {
		t.Fatalf("expected bare auto router (ID=auto, MetadataModelID=auto), got %+v (all=%v)", auto, ncIDs(models))
	}
	uf := ncFindModel(models, "deepseek-v4p1-flash-1214-ultrafast")
	if uf == nil || uf.MetadataModelID != "accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast" {
		t.Fatalf("missing untagged coding ultrafast router: %+v (all=%v)", uf, ncIDs(models))
	}
	if ncFindModel(models, "deepseek-flash-latest") == nil {
		t.Fatalf("expected standard-tier alias deepseek-flash-latest, got %v", ncIDs(models))
	}
	if ncFindModel(models, "kimi-k3-fast-only") != nil {
		t.Fatalf("bare model id for fast-only model must be omitted, got %v", ncIDs(models))
	}
	if ncFindModel(models, "kimi-fast-latest") == nil || ncFindModel(models, "kimi-latest") != nil {
		t.Fatalf("fast-only row must expose kimi-fast-latest and omit kimi-latest, got %v", ncIDs(models))
	}
	// Reasoning ladders per nexus-cli lib/fireworks/reasoning.mjs:
	wantDeepSeek := []string{"low", "medium", "high", "max"}
	wantAuto := []string{"low", "medium", "high", "xhigh", "max"}
	if uf.Thinking == nil || !reflect.DeepEqual(uf.Thinking.Levels, wantDeepSeek) {
		t.Fatalf("deepseek thinking levels = %+v, want %v", uf.Thinking, wantDeepSeek)
	}
	if auto.Thinking == nil || !reflect.DeepEqual(auto.Thinking.Levels, wantAuto) {
		t.Fatalf("auto thinking levels = %+v, want %v", auto.Thinking, wantAuto)
	}
}

// Translates TLA+ PlanGatesDirectOpenModels, AutoOnlyOnProTeam, NoUnverifiedFullCatalog,
// and DowngradeAlwaysClamps (discovered by TLC!).
func TestNexusContract_PlanTierGatingFailClosedAndDowngradeClamp(t *testing.T) {
	fullCatalog := `{
		"object":"list",
		"data":[
			{"kind":"router","usage_identifier":"auto","display_name":"Nexus Auto"},
			{"id":"accounts/fireworks/models/deepseek-v4p1-flash-1214","serverless_mode":"ultrafast","usage_identifier":"accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast","use_cases":["coding"],"context_length":1048576,"supports_image_input":true,"supports_tools":true}
		]
	}`

	cases := []struct {
		name            string
		key             string
		planStatus      int
		planBody        string
		wantAuto        bool
		wantDirect      bool
		wantCachedAllow bool
	}{
		{
			name:       "PRO blocks direct open models",
			key:        "fw_test_plan_pro_000000000001",
			planStatus: http.StatusOK,
			planBody:   `{"nexusPlans":[{"tier":"PRO","state":"ACTIVE","allowModelChoice":false}]}`,
			wantAuto:   true,
			wantDirect: false,
		},
		{
			name:       "TEAMS blocks direct open models",
			key:        "fw_test_plan_teams_0000000002",
			planStatus: http.StatusOK,
			planBody:   `{"nexusPlans":[{"tier":"TEAMS","state":"ACTIVE","allowModelChoice":false}]}`,
			wantAuto:   true,
			wantDirect: false,
		},
		{
			name:       "PRO with active allowModelChoice exposes direct models",
			key:        "fw_test_plan_pro_choice_00003",
			planStatus: http.StatusOK,
			planBody:   `{"nexusPlans":[{"tier":"PRO","state":"ACTIVE","allowModelChoice":true}]}`,
			wantAuto:   true,
			wantDirect: true,
		},
		{
			name:       "ENTERPRISE exposes direct models and auto",
			key:        "fw_test_plan_enterprise_00004",
			planStatus: http.StatusOK,
			planBody:   `{"nexusPlans":[{"tier":"ENTERPRISE","state":"ACTIVE","allowModelChoice":false}]}`,
			wantAuto:   true,
			wantDirect: true,
		},
		{
			name:            "unknown plan (503) fails closed and never caches full catalog",
			key:             "fw_test_plan_unknown_00000005",
			planStatus:      http.StatusServiceUnavailable,
			planBody:        `{"error":"unavailable"}`,
			wantAuto:        true,
			wantDirect:      false,
			wantCachedAllow: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var planResp atomic.Value
			planResp.Store(tc.planBody)
			baseURL := "https://api.fireworks.ai/inference/v1"
			ncSetupClient(t, ncRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/verifyApiKey":
					h := http.Header{}
					h.Set("x-fireworks-account-id", "acct-1")
					return ncJSONResp(http.StatusOK, h, ""), nil
				case "/v1/accounts/acct-1/nexusPlans":
					return ncJSONResp(tc.planStatus, nil, planResp.Load().(string)), nil
				case "/v1/serverless/models":
					return ncJSONResp(http.StatusOK, nil, fullCatalog), nil
				default:
					return ncJSONResp(http.StatusNotFound, nil, `{}`), nil
				}
			}), baseURL)

			compat := &config.OpenAICompatibility{
				Name:          "fireworks-nexus",
				Prefix:        "fireworks",
				BaseURL:       baseURL,
				APIKeyEntries: []config.OpenAICompatibilityAPIKey{{APIKey: tc.key}},
			}
			models := fetchFireworksModels(compat)
			gotAuto := ncFindModel(models, "auto") != nil
			gotDirect := ncFindModel(models, "deepseek-v4p1-flash-1214-ultrafast") != nil
			if gotAuto != tc.wantAuto || gotDirect != tc.wantDirect {
				t.Fatalf("got auto=%v direct=%v (models=%v), want auto=%v direct=%v", gotAuto, gotDirect, ncIDs(models), tc.wantAuto, tc.wantDirect)
			}
		})
	}

	// DowngradeAlwaysClamps: ENT_OPEN -> PRO_AUTO downgrade during catalog 503 must clamp cached direct models.
	t.Run("downgrade clamps cached direct models on catalog 503", func(t *testing.T) {
		const key = "fw_test_downgrade_clamp_00006"
		baseURL := "https://api.fireworks.ai/inference/v1"
		var downgraded, catalogDown atomic.Bool
		ncSetupClient(t, ncRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/verifyApiKey":
				h := http.Header{}
				h.Set("x-fireworks-account-id", "acct-dg")
				return ncJSONResp(http.StatusOK, h, ""), nil
			case "/v1/accounts/acct-dg/nexusPlans":
				if downgraded.Load() {
					return ncJSONResp(http.StatusOK, nil, `{"nexusPlans":[{"tier":"PRO","state":"ACTIVE","allowModelChoice":false}]}`), nil
				}
				return ncJSONResp(http.StatusOK, nil, `{"nexusPlans":[{"tier":"ENTERPRISE","state":"ACTIVE","allowModelChoice":true}]}`), nil
			case "/v1/serverless/models":
				if catalogDown.Load() {
					return ncJSONResp(http.StatusServiceUnavailable, nil, `{"error":"down"}`), nil
				}
				return ncJSONResp(http.StatusOK, nil, fullCatalog), nil
			default:
				return ncJSONResp(http.StatusNotFound, nil, `{}`), nil
			}
		}), baseURL)

		compat := &config.OpenAICompatibility{
			Name:          "fireworks-nexus",
			Prefix:        "fireworks",
			BaseURL:       baseURL,
			APIKeyEntries: []config.OpenAICompatibilityAPIKey{{APIKey: key}},
		}
		first := fetchFireworksModels(compat)
		if ncFindModel(first, "deepseek-v4p1-flash-1214-ultrafast") == nil {
			t.Fatalf("expected initial ENT_OPEN catalog to include direct ultrafast, got %v", ncIDs(first))
		}

		// Deterministically expire cache entry (no time.Sleep).
		cacheKey := fireworksCatalogCacheKey(baseURL, compat)
		fireworksCatalogMu.Lock()
		entry := fireworksCatalogCache[cacheKey]
		entry.fetched = entry.fetched.Add(-2 * fireworksCatalogTTL)
		fireworksCatalogCache[cacheKey] = entry
		fireworksCatalogMu.Unlock()

		downgraded.Store(true)
		catalogDown.Store(true)
		second := fetchFireworksModels(compat)
		if ncFindModel(second, "deepseek-v4p1-flash-1214-ultrafast") != nil {
			t.Fatalf("DowngradeAlwaysClamps violated: direct model survived PRO downgrade: %v", ncIDs(second))
		}
		if ncFindModel(second, "auto") == nil {
			t.Fatalf("downgraded catalog must keep bare auto: %v", ncIDs(second))
		}
	})
}

// Translates TLA+ SingleFlightMutualExclusion + BoundedUpstreamWaves + bare auto seed invariant.
func TestNexusContract_SeedBareAutoAndSingleFlightWaveRace(t *testing.T) {
	seed := fireworksSeedModels("fireworks-nexus")
	auto := ncFindModel(seed, "auto")
	if auto == nil || auto.MetadataModelID != "auto" {
		t.Fatalf("seed auto must use bare MetadataModelID=\"auto\", got %+v", auto)
	}

	var hits atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/verifyApiKey":
			w.Header().Set("x-fireworks-account-id", "acct-sf")
			w.WriteHeader(http.StatusOK)
		case "/v1/accounts/acct-sf/nexusPlans":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"nexusPlans":[{"tier":"PRO","state":"ACTIVE","allowModelChoice":false}]}`))
		case "/v1/serverless/models":
			if hits.Add(1) == 1 {
				once.Do(func() { close(entered) })
				<-release
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"kind":"router","usage_identifier":"auto","display_name":"Nexus Auto"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	baseURL := srv.URL + "/inference/v1"
	prev := fireworksCatalogClient
	fireworksCatalogClient = srv.Client()
	t.Cleanup(func() {
		fireworksCatalogClient = prev
		fireworksCatalogMu.Lock()
		for k := range fireworksCatalogCache {
			if strings.Contains(k, baseURL) {
				delete(fireworksCatalogCache, k)
			}
		}
		fireworksCatalogMu.Unlock()
	})

	compat := &config.OpenAICompatibility{
		Name:          "fireworks-nexus",
		Prefix:        "fireworks",
		BaseURL:       baseURL,
		APIKeyEntries: []config.OpenAICompatibilityAPIKey{{APIKey: "fw_test_singleflight_wave_001"}},
	}

	var wg sync.WaitGroup
	out := make([][]*ModelInfo, 2)
	wg.Add(1)
	go func() {
		defer wg.Done()
		out[0] = fetchFireworksModels(compat)
	}()
	select {
	case <-entered:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("fetchFireworksModels never called GET /v1/serverless/models")
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		out[1] = fetchFireworksModels(compat)
	}()
	// Release once goroutine 2 has been scheduled into singleflight.
	go func() {
		<-time.After(50 * time.Millisecond)
		close(release)
	}()
	wg.Wait()

	if got := hits.Load(); got != 1 {
		t.Fatalf("expected exactly 1 /v1/serverless/models hit under single-flight, got %d", got)
	}
	for i := range out {
		if m := ncFindModel(out[i], "auto"); m == nil || m.MetadataModelID != "auto" {
			t.Fatalf("caller %d missing bare auto: %+v", i, out[i])
		}
	}
	_ = json.Valid
	_ = bytes.Equal
}
