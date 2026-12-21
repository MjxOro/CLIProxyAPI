package management

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/hubstats"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Oracle fixtures mirror the live Fireworks Nexus responses observed for a PRO
// plan: verifyApiKey headers, users filter, nexusPlanUsage, account standing,
// and usageSavings:query totals.
type hubFireworksUsageFixture struct {
	accountID     string
	userID        string
	email         string
	planJSON      string
	usageJSON     string
	accountJSON   string
	savingsJSON   string
	savingsStatus int
}

func newHubFireworksUsageServer(t *testing.T, fixture *hubFireworksUsageFixture) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		mu.Lock()
		f := *fixture
		mu.Unlock()
		if r.Header.Get("Authorization") == "" {
			http.Error(w, "missing auth", http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/verifyApiKey":
			w.Header().Set("x-fireworks-account-id", "accounts/"+f.accountID)
			w.Header().Set("x-fireworks-developer-email", f.email)
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/v1/accounts/"+f.accountID+"/nexusPlans":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(f.planJSON))
		case r.URL.Path == "/v1/accounts/"+f.accountID+"/users":
			if got := r.URL.Query().Get("filter"); got != `email="`+f.email+`"` {
				http.Error(w, "bad filter "+got, http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"users":[{"name":"accounts/` + f.accountID + `/users/` + f.userID + `"}]}`))
		case r.URL.Path == "/v1/accounts/"+f.accountID+"/users/"+f.userID+"/nexusPlanUsage":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(f.usageJSON))
		case r.URL.Path == "/v1/accounts/"+f.accountID:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(f.accountJSON))
		case r.URL.Path == "/v1/accounts/"+f.accountID+"/usageSavings:query":
			if r.Method != http.MethodPost {
				http.Error(w, "method", http.StatusMethodNotAllowed)
				return
			}
			body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			var req struct {
				StartDate     map[string]int `json:"startDate"`
				EndDate       map[string]int `json:"endDate"`
				TimeDimension string         `json:"timeDimension"`
				GroupBy       []string       `json:"groupBy"`
			}
			if errUnmarshal := json.Unmarshal(body, &req); errUnmarshal != nil || len(req.GroupBy) == 0 || req.TimeDimension == "" {
				http.Error(w, "bad query body", http.StatusBadRequest)
				return
			}
			if req.StartDate["year"] == 0 || req.EndDate["year"] == 0 {
				http.Error(w, "missing date range", http.StatusBadRequest)
				return
			}
			if f.savingsStatus != 0 && f.savingsStatus != http.StatusOK {
				http.Error(w, "savings unavailable", f.savingsStatus)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(f.savingsJSON))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func defaultHubFireworksUsageFixture() *hubFireworksUsageFixture {
	return &hubFireworksUsageFixture{
		accountID: "acct-usage",
		userID:    "user-usage",
		email:     "owner@example.com",
		planJSON: `{"nexusPlans":[{"tier":"PRO","state":"ACTIVE",` +
			`"currentPeriodStartTime":"2026-12-20T00:00:00Z","currentPeriodEndTime":"2027-01-20T00:00:00Z"}]}`,
		usageJSON: `{"monthly":{"startTime":"2026-12-20T00:00:00Z","endTime":"2027-01-20T00:00:00Z","usedPercent":42.5},` +
			`"overageStatus":"OVERAGE_STATUS_ACTIVE","rollingWindow":null}`,
		accountJSON: `{"name":"accounts/acct-usage","suspendState":"UNSUSPENDED","productivityOnly":true}`,
		savingsJSON: `{"basis":{"baselineModelId":"claude-opus-5-5","baselineProvider":"PROVIDER_ANTHROPIC"},` +
			`"total":{"actualTotalCost":{"currencyCode":"USD","units":"0","nanos":283246296},` +
			`"baselineCost":{"currencyCode":"USD","units":"9","nanos":655688400},` +
			`"estimatedSavings":{"currencyCode":"USD","units":"9","nanos":372442104},` +
			`"estimatedSavingsFraction":0.970665344171628,"cacheHitRateFraction":0.9240055911128517}}`,
	}
}

func makeHubFireworksUsageHandler(t *testing.T, srv *httptest.Server, keys ...string) *Handler {
	t.Helper()
	entries := make([]config.OpenAICompatibilityAPIKey, 0, len(keys))
	for _, k := range keys {
		entries = append(entries, config.OpenAICompatibilityAPIKey{APIKey: k})
	}
	return &Handler{
		cfg: &config.Config{
			SDKConfig: config.SDKConfig{APIKeys: []string{"client-key"}},
			OpenAICompatibility: []config.OpenAICompatibility{
				{
					Name:          hubFireworksCompatName,
					Prefix:        hubFireworksDefaultPrefix,
					BaseURL:       srv.URL + "/inference/v1",
					APIKeyEntries: entries,
				},
			},
		},
		configFilePath: writeTestConfigFile(t),
		authManager:    coreauth.NewManager(nil, nil, nil),
	}
}

func usageMap(t *testing.T, row map[string]any) map[string]any {
	t.Helper()
	usage, ok := row["usage"].(map[string]any)
	if !ok {
		t.Fatalf("row missing usage object: %+v", row)
	}
	return usage
}

func savingsMap(t *testing.T, row map[string]any) map[string]any {
	t.Helper()
	savings, ok := row["savings"].(map[string]any)
	if !ok {
		t.Fatalf("row missing savings object: %+v", row)
	}
	return savings
}

func TestHubFireworksUsage_ReportsAllowanceAndSavingsWithoutLeakingKey(t *testing.T) {
	const key = "fw_test_usage_full_report_00000001"
	fixture := defaultHubFireworksUsageFixture()
	srv, _ := newHubFireworksUsageServer(t, fixture)
	h := makeHubFireworksUsageHandler(t, srv, key)

	rec := callHubStatusHandler(t, h)
	if strings.Contains(rec.Body.String(), key) {
		t.Fatalf("GetHubStatus leaked raw key")
	}
	row := findFireworksRowByID(decodeHubFireworksRows(t, rec), hubstats.KeyID(key))
	if row == nil {
		t.Fatalf("missing fireworks row")
	}
	if got, _ := row["health"].(string); got != hubHealthOK {
		t.Fatalf("health = %q, want %q (row=%+v)", got, hubHealthOK, row)
	}

	usage := usageMap(t, row)
	if got, _ := usage["monthly_used_percent"].(float64); got != 42.5 {
		t.Fatalf("monthly_used_percent = %#v, want 42.5", usage["monthly_used_percent"])
	}
	if got, _ := usage["period_start"].(string); got != "2026-12-20T00:00:00Z" {
		t.Fatalf("period_start = %q, want plan start", got)
	}
	if got, _ := usage["period_end"].(string); got != "2027-01-20T00:00:00Z" {
		t.Fatalf("period_end = %q, want plan end", got)
	}
	if got, _ := usage["overage_status"].(string); got != "OVERAGE_STATUS_ACTIVE" {
		t.Fatalf("overage_status = %q", got)
	}
	if got, _ := usage["suspend_state"].(string); got != "UNSUSPENDED" {
		t.Fatalf("suspend_state = %q", got)
	}
	if got, _ := usage["credit_standing"].(string); got != "available" {
		t.Fatalf("credit_standing = %q, want available", got)
	}

	savings := savingsMap(t, row)
	for field, want := range map[string]float64{
		"actual_cost_usd":            0.283246296,
		"baseline_cost_usd":          9.6556884,
		"estimated_savings_usd":      9.372442104,
		"estimated_savings_fraction": 0.970665344171628,
		"cache_hit_rate_fraction":    0.9240055911128517,
	} {
		got, ok := savings[field].(float64)
		if !ok || got < want-1e-9 || got > want+1e-9 {
			t.Fatalf("savings[%s] = %#v, want %v", field, savings[field], want)
		}
	}
	if got, _ := savings["baseline_model"].(string); got != "claude-opus-5-5" {
		t.Fatalf("baseline_model = %q, want claude-opus-5-5", got)
	}
	if got, _ := savings["start_date"].(string); got != "2026-12-20" {
		t.Fatalf("start_date = %q, want 2026-12-20", got)
	}
}

func TestHubFireworksUsage_CreditStandingMirrorsNexusCLI(t *testing.T) {
	cases := []struct {
		name        string
		overage     string
		suspend     string
		accountJSON string
		want        string
	}{
		{
			name:        "active own wallet depleted",
			overage:     "OVERAGE_STATUS_ACTIVE",
			accountJSON: `{"suspendState":"CREDIT_DEPLETED"}`,
			want:        "depleted",
		},
		{
			name:        "active own wallet unsuspended",
			overage:     "OVERAGE_STATUS_ACTIVE",
			accountJSON: `{"suspendState":"UNSUSPENDED"}`,
			want:        "available",
		},
		{
			name:        "active org wallet is unavailable",
			overage:     "OVERAGE_STATUS_ACTIVE",
			accountJSON: `{"suspendState":"UNSUSPENDED","organization":"organizations/org-1"}`,
			want:        "unavailable",
		},
		{
			name:        "active other suspension is unavailable",
			overage:     "OVERAGE_STATUS_ACTIVE",
			accountJSON: `{"suspendState":"SUSPENDED_FOR_ABUSE"}`,
			want:        "unavailable",
		},
		{
			name:        "overage disabled is unavailable",
			overage:     "OVERAGE_STATUS_DISABLED",
			accountJSON: `{"suspendState":"UNSUSPENDED"}`,
			want:        "unavailable",
		},
		{
			name:        "unspecified overage is unconfirmed",
			overage:     "OVERAGE_STATUS_UNSPECIFIED",
			accountJSON: `{"suspendState":"UNSUSPENDED"}`,
			want:        "unconfirmed",
		},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			key := "fw_test_usage_standing_" + strings.Repeat("x", 4) + string(rune('a'+i)) + "00001"
			fixture := defaultHubFireworksUsageFixture()
			fixture.accountID = "acct-standing-" + string(rune('a'+i))
			fixture.userID = "user-standing"
			fixture.usageJSON = `{"monthly":{"startTime":"2026-12-20T00:00:00Z","endTime":"2027-01-20T00:00:00Z","usedPercent":100},` +
				`"overageStatus":"` + tc.overage + `","rollingWindow":null}`
			fixture.accountJSON = tc.accountJSON
			srv, _ := newHubFireworksUsageServer(t, fixture)
			h := makeHubFireworksUsageHandler(t, srv, key)

			row := findFireworksRowByID(decodeHubFireworksRows(t, callHubStatusHandler(t, h)), hubstats.KeyID(key))
			if row == nil {
				t.Fatalf("missing row")
			}
			if got, _ := usageMap(t, row)["credit_standing"].(string); got != tc.want {
				t.Fatalf("credit_standing = %q, want %q (row=%+v)", got, tc.want, row)
			}
		})
	}
}

func TestHubFireworksUsage_OptionalLookupsFailOpen(t *testing.T) {
	const key = "fw_test_usage_fail_open_00000001"
	fixture := defaultHubFireworksUsageFixture()
	fixture.savingsStatus = http.StatusInternalServerError
	srv, _ := newHubFireworksUsageServer(t, fixture)
	h := makeHubFireworksUsageHandler(t, srv, key)

	row := findFireworksRowByID(decodeHubFireworksRows(t, callHubStatusHandler(t, h)), hubstats.KeyID(key))
	if row == nil {
		t.Fatalf("missing row")
	}
	if got, _ := row["health"].(string); got != hubHealthOK {
		t.Fatalf("health = %q, want %q; savings failure must not affect health", got, hubHealthOK)
	}
	if got, _ := row["plan_name"].(string); !strings.EqualFold(got, "pro") {
		t.Fatalf("plan_name = %q, want Pro", got)
	}
	if _, ok := row["savings"]; ok {
		t.Fatalf("savings should be absent when usageSavings:query fails: %+v", row["savings"])
	}
	if _, ok := row["usage"]; !ok {
		t.Fatalf("usage should still be present when savings fails")
	}
}

func TestHubFireworksUsage_MissingEndpointsLeaveUsageAndSavingsUnset(t *testing.T) {
	const key = "fw_test_usage_stub_only_00000001"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/verifyApiKey":
			w.Header().Set("x-fireworks-account-id", "accounts/acct-stub")
			w.WriteHeader(http.StatusOK)
		case "/v1/accounts/acct-stub/nexusPlans":
			_, _ = w.Write([]byte(`{"nexusPlans":[{"tier":"PRO","state":"ACTIVE"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	h := makeHubFireworksUsageHandler(t, srv, key)

	row := findFireworksRowByID(decodeHubFireworksRows(t, callHubStatusHandler(t, h)), hubstats.KeyID(key))
	if row == nil {
		t.Fatalf("missing row")
	}
	if got, _ := row["health"].(string); got != hubHealthOK {
		t.Fatalf("health = %q, want %q", got, hubHealthOK)
	}
	if _, ok := row["usage"]; ok {
		t.Fatalf("usage must stay unset when lookups 404: %+v", row["usage"])
	}
	if _, ok := row["savings"]; ok {
		t.Fatalf("savings must stay unset when lookups 404: %+v", row["savings"])
	}
}

func TestHubFireworksUsage_DisabledAndInvalidKeysSkipOptionalLookups(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "should not be called", http.StatusInternalServerError)
	}))
	defer srv.Close()

	const (
		disabledKey = "fw_test_usage_disabled_00000001"
		invalidKey  = "fpk_test_usage_invalid_00000001"
	)
	h := &Handler{
		cfg: &config.Config{
			SDKConfig: config.SDKConfig{APIKeys: []string{"client-key"}},
			OpenAICompatibility: []config.OpenAICompatibility{
				{
					Name:          hubFireworksCompatName,
					Prefix:        hubFireworksDefaultPrefix,
					BaseURL:       srv.URL + "/inference/v1",
					Disabled:      true,
					APIKeyEntries: []config.OpenAICompatibilityAPIKey{{APIKey: disabledKey}},
				},
				{
					Name:          hubFireworksNexusCompatName,
					Prefix:        hubFireworksDefaultPrefix,
					BaseURL:       srv.URL + "/inference/v1",
					APIKeyEntries: []config.OpenAICompatibilityAPIKey{{APIKey: invalidKey}},
				},
			},
		},
		configFilePath: writeTestConfigFile(t),
		authManager:    coreauth.NewManager(nil, nil, nil),
	}
	rows := decodeHubFireworksRows(t, callHubStatusHandler(t, h))
	for _, id := range []string{hubstats.KeyID(disabledKey), hubstats.KeyID(invalidKey)} {
		row := findFireworksRowByID(rows, id)
		if row == nil {
			t.Fatalf("missing row %s", id)
		}
		if _, ok := row["usage"]; ok {
			t.Fatalf("row %s must not carry usage for disabled/invalid key", id)
		}
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("disabled/invalid keys made %d upstream calls, want 0", got)
	}
}

func TestHubFireworksUsage_CachedStatusDoesNotRefetchOptionalLookups(t *testing.T) {
	const key = "fw_test_usage_cache_reuse_00000001"
	fixture := defaultHubFireworksUsageFixture()
	fixture.accountID = "acct-cache"
	fixture.userID = "user-cache"
	srv, hits := newHubFireworksUsageServer(t, fixture)
	h := makeHubFireworksUsageHandler(t, srv, key)

	_ = decodeHubFireworksRows(t, callHubStatusHandler(t, h))
	first := hits.Load()
	if first < 5 {
		t.Fatalf("expected verify, plan, users, usage, account, savings calls, got %d", first)
	}
	row := findFireworksRowByID(decodeHubFireworksRows(t, callHubStatusHandler(t, h)), hubstats.KeyID(key))
	if row == nil {
		t.Fatalf("missing row on cached read")
	}
	if got := hits.Load(); got != first {
		t.Fatalf("cached status refetched upstream: first=%d second=%d", first, got)
	}
	if _, ok := row["usage"]; !ok {
		t.Fatalf("cached row lost usage")
	}
}
