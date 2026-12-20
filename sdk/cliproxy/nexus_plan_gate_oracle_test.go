package cliproxy

import (
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// Translates TLA+ CurrentPlanGatesDirectModels and InactiveAllowChoiceBlocked from
// specs/nexus_key_plan_gate.tla and official nexus-cli lib/fireworks/account-plan.mjs:
//   - nexusPlans is ordered newest-first.
//   - currentPlan(plans) = first plan with state != "ENDED", else plans[0].
//   - allowModelChoice applies ONLY when currentPlan.state is ACTIVE or CANCELING.
//   - Scanning every historical plan wrongly lets ENDED ENTERPRISE or superseded
//     allowModelChoice entries unlock direct open models on PRO/TEAMS accounts.
func TestNexusPlanGate_UsesCurrentNonEndedPlanNotHistoricalEntries(t *testing.T) {
	fullCatalog := `{
		"object":"list",
		"data":[
			{"kind":"router","usage_identifier":"auto","display_name":"Nexus Auto"},
			{"id":"accounts/fireworks/models/deepseek-v4p1-flash-1214","serverless_mode":"ultrafast","usage_identifier":"accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast","use_cases":["coding"],"context_length":1048576,"supports_image_input":true,"supports_tools":true}
		]
	}`

	cases := []struct {
		name       string
		key        string
		planBody   string
		wantDirect bool
	}{
		{
			name:       "downgraded PRO ACTIVE after ENDED ENTERPRISE blocks direct models",
			key:        "fw_test_plangate_downgraded_001",
			planBody:   `{"nexusPlans":[{"tier":"PRO","state":"ACTIVE","allowModelChoice":false},{"tier":"ENTERPRISE","state":"ENDED","allowModelChoice":true}]}`,
			wantDirect: false,
		},
		{
			name:       "ENDED ENTERPRISE before PRO ACTIVE blocks direct models",
			key:        "fw_test_plangate_ended_first_02",
			planBody:   `{"nexusPlans":[{"tier":"ENTERPRISE","state":"ENDED","allowModelChoice":true},{"tier":"PRO","state":"ACTIVE","allowModelChoice":false}]}`,
			wantDirect: false,
		},
		{
			name:       "PRO PENDING_PAYMENT with allowModelChoice ignores non-in-force flag and ENDED ENTERPRISE",
			key:        "fw_test_plangate_pending_pay_03",
			planBody:   `{"nexusPlans":[{"tier":"PRO","state":"PENDING_PAYMENT","allowModelChoice":true},{"tier":"ENTERPRISE","state":"ENDED","allowModelChoice":false}]}`,
			wantDirect: false,
		},
		{
			name:       "all ENDED with newest PRO blocks direct despite older ENDED ENTERPRISE",
			key:        "fw_test_plangate_all_ended_0004",
			planBody:   `{"nexusPlans":[{"tier":"PRO","state":"ENDED","allowModelChoice":false},{"tier":"ENTERPRISE","state":"ENDED","allowModelChoice":true}]}`,
			wantDirect: false,
		},
		{
			name:       "ENDED PRO before ACTIVE ENTERPRISE allows direct models",
			key:        "fw_test_plangate_upgraded_ent_5",
			planBody:   `{"nexusPlans":[{"tier":"PRO","state":"ENDED","allowModelChoice":false},{"tier":"ENTERPRISE","state":"ACTIVE","allowModelChoice":false}]}`,
			wantDirect: true,
		},
		{
			name:       "TEAMS CANCELING with allowModelChoice true allows direct models",
			key:        "fw_test_plangate_teams_cancel_6",
			planBody:   `{"nexusPlans":[{"tier":"TEAMS","state":"CANCELING","allowModelChoice":true},{"tier":"PRO","state":"ENDED","allowModelChoice":false}]}`,
			wantDirect: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			baseURL := "https://api.fireworks.ai/inference/v1"
			ncSetupClient(t, ncRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/verifyApiKey":
					h := http.Header{}
					h.Set("x-fireworks-account-id", "acct-pg")
					return ncJSONResp(http.StatusOK, h, ""), nil
				case "/v1/accounts/acct-pg/nexusPlans":
					return ncJSONResp(http.StatusOK, nil, tc.planBody), nil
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
			if ncFindModel(models, "auto") == nil {
				t.Fatalf("expected bare auto in catalog, got %v", ncIDs(models))
			}
			gotDirect := ncFindModel(models, "deepseek-v4p1-flash-1214-ultrafast") != nil
			if gotDirect != tc.wantDirect {
				t.Fatalf("direct ultrafast allowed = %v, want %v (models=%v, plan=%s)", gotDirect, tc.wantDirect, ncIDs(models), tc.planBody)
			}
		})
	}
}

// Translates TLA+ UnsafeOrNonFwKeyNeverSent from specs/nexus_key_plan_gate.tla and
// official nexus-cli lib/keys/mint-api-key.mjs isSafeMintedKey():
// Keys matching fw_ must still fail closed with 0 upstream requests if they contain
// whitespace, control bytes, non-ASCII bytes, quotes, backslash, backtick, braces, or $.
func TestNexusPlanGate_UnsafeFwKeysFailClosedWithoutUpstreamHits(t *testing.T) {
	unsafeKeys := []struct {
		name string
		key  string
	}{
		{name: "brace template expansion", key: "fw_{env:OPENAI_API_KEY}"},
		{name: "dollar expansion", key: "fw_test$HOME_secret_0001"},
		{name: "double quote", key: `fw_test"injected_000001`},
		{name: "single quote", key: "fw_test'injected_000001"},
		{name: "backslash", key: `fw_test\injected_000001`},
		{name: "backtick", key: "fw_test`id`injected0001"},
		{name: "ascii bell control", key: "fw_test\x07control_00001"},
		{name: "del control byte", key: "fw_test\x7fcontrol_00001"},
		{name: "non-ascii byte", key: "fw_test_unicode_é_00001"},
	}

	for _, tc := range unsafeKeys {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			baseURL := "https://api.fireworks.ai/inference/v1"
			ncSetupClient(t, ncRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				hits.Add(1)
				return ncJSONResp(http.StatusUnauthorized, nil, `{"error":"unsafe key must never be sent"}`), nil
			}), baseURL)

			compat := &config.OpenAICompatibility{
				Name:          "fireworks-nexus",
				Prefix:        "fireworks",
				BaseURL:       baseURL,
				APIKeyEntries: []config.OpenAICompatibilityAPIKey{{APIKey: tc.key}},
			}
			_ = fetchFireworksModels(compat)
			if got := hits.Load(); got != 0 {
				t.Fatalf("unsafe fw_ key (%s) triggered %d upstream requests, want 0", tc.name, got)
			}
		})
	}
}

// Translates TLA+ WinnerReadMatchesCache and MonotonicWinnerTS from specs/nexus_key_plan_gate.tla:
// When clampFireworksCatalogToAutoOnly loses a timestamp race to a strictly newer cache entry,
// it must preserve the newer cache entry AND return that winning entry (matching
// storeFireworksCatalog), with no data race under concurrent store/clamp calls.
func TestNexusPlanGate_ClampReturnsWinningNewerEntryAndIsRaceFree(t *testing.T) {
	baseURL := "https://api.fireworks.ai/inference/v1"
	compat := &config.OpenAICompatibility{
		Name:          "fireworks-nexus",
		Prefix:        "fireworks",
		BaseURL:       baseURL,
		APIKeyEntries: []config.OpenAICompatibilityAPIKey{{APIKey: "fw_test_clamp_winner_key_0001"}},
	}
	cacheKey := fireworksCatalogCacheKey(baseURL, compat)
	t.Cleanup(func() {
		fireworksCatalogMu.Lock()
		delete(fireworksCatalogCache, cacheKey)
		fireworksCatalogMu.Unlock()
	})

	olderTS := time.Unix(1_700_000_000, 0)
	newerTS := olderTS.Add(time.Minute)
	newerModels := []*ModelInfo{
		{ID: "auto", MetadataModelID: "auto"},
		{ID: "deepseek-v4p1-flash-1214-ultrafast", MetadataModelID: "accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast"},
	}

	fireworksCatalogMu.Lock()
	fireworksCatalogCache[cacheKey] = fireworksCatalogCacheEntry{
		models:  cloneModelInfos(newerModels),
		fetched: newerTS,
	}
	fireworksCatalogMu.Unlock()

	got := clampFireworksCatalogToAutoOnly(cacheKey, "fireworks-nexus", olderTS)
	if ncFindModel(got, "deepseek-v4p1-flash-1214-ultrafast") == nil {
		t.Fatalf("WinnerReadMatchesCache violated: stale clamp returned %v instead of winning newer entry %v", ncIDs(got), ncIDs(newerModels))
	}

	fireworksCatalogMu.Lock()
	cached := fireworksCatalogCache[cacheKey]
	fireworksCatalogMu.Unlock()
	if !cached.fetched.Equal(newerTS) || ncFindModel(cached.models, "deepseek-v4p1-flash-1214-ultrafast") == nil {
		t.Fatalf("MonotonicWinnerTS violated: cache = (%v, %v), want (%v, %v)", cached.fetched, ncIDs(cached.models), newerTS, ncIDs(newerModels))
	}

	// Deterministic -race stress across concurrent store and clamp calls.
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			ts := newerTS.Add(time.Duration(idx+1) * time.Second)
			if idx%2 == 0 {
				_ = storeFireworksCatalog(cacheKey, newerModels, ts)
			} else {
				_ = clampFireworksCatalogToAutoOnly(cacheKey, "fireworks-nexus", ts)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	fireworksCatalogMu.Lock()
	final := fireworksCatalogCache[cacheKey]
	fireworksCatalogMu.Unlock()
	if final.fetched.Before(newerTS) {
		t.Fatalf("MonotonicCacheTS violated: final timestamp %v < %v", final.fetched, newerTS)
	}
}
