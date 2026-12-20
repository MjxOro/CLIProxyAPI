package management

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/hubstats"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

func callHubStatusHandler(t *testing.T, h *Handler) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v8/management/observability/hub", nil)
	c.Set(ConfigV8ContextKey, true)
	h.GetHubStatus(c)
	return rec
}

func decodeHubFireworksRows(t *testing.T, rec *httptest.ResponseRecorder) []map[string]any {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("GetHubStatus status = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		FireworksKeys []map[string]any `json:"fireworks_keys"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode GetHubStatus JSON: %v; body = %s", err, rec.Body.String())
	}
	return payload.FireworksKeys
}

func findFireworksRowByID(rows []map[string]any, id string) map[string]any {
	for _, row := range rows {
		if got, _ := row["id"].(string); got == id {
			return row
		}
	}
	return nil
}

// Translates TLA+ NoDeadKeyAfterConnect, NoEmptyProviderEntry, and DisabledEntrySkipsUpstream
// from specs/hub_fireworks_subscription.tla.
func TestHubFireworksSubscription_ReenablesDisabledEntryAndReportsDisabled(t *testing.T) {
	const (
		existingKey = "fw_test_sub_disabled_existing_01"
		newKey      = "fw_test_sub_disabled_connect_002"
	)
	var upstreamHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	configFile := writeTestConfigFile(t)
	h := &Handler{
		cfg: &config.Config{
			SDKConfig: config.SDKConfig{APIKeys: []string{"client-key"}},
			OpenAICompatibility: []config.OpenAICompatibility{
				{
					Name:                  hubFireworksCompatName,
					BaseURL:               srv.URL + "/inference/v1",
					Disabled:              true,
					SupportPromptCacheKey: true,
					Models: []config.OpenAICompatibilityModel{
						{Name: "accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast", Alias: "fireworks/deepseek-v4.1-flash-ultrafast"},
					},
					APIKeyEntries: []config.OpenAICompatibilityAPIKey{{APIKey: existingKey}},
				},
			},
		},
		configFilePath: configFile,
		authManager:    coreauth.NewManager(nil, nil, nil),
	}

	// Disabled entry must report disabled=true and health="disabled" with 0 upstream requests.
	rec := callHubStatusHandler(t, h)
	if strings.Contains(rec.Body.String(), existingKey) {
		t.Fatalf("GetHubStatus leaked existing key")
	}
	row := findFireworksRowByID(decodeHubFireworksRows(t, rec), hubstats.KeyID(existingKey))
	if row == nil {
		t.Fatalf("missing disabled fireworks row in GetHubStatus")
	}
	if disabled, _ := row["disabled"].(bool); !disabled {
		t.Fatalf("disabled entry reported disabled=%#v, want true (row=%+v)", row["disabled"], row)
	}
	if health, _ := row["health"].(string); health != hubHealthDisabled {
		t.Fatalf("disabled entry reported health=%q, want %q (row=%+v)", health, hubHealthDisabled, row)
	}
	if got := upstreamHits.Load(); got != 0 {
		t.Fatalf("DisabledEntrySkipsUpstream violated: %d upstream hits for disabled entry", got)
	}

	// Connecting a valid key via AddHubFireworksKey must re-enable the entry without wiping static models.
	addRec := callFireworksKeyHandler(t, h.AddHubFireworksKey, http.MethodPost, `{"key":"`+newKey+`"}`, "")
	if addRec.Code != http.StatusCreated {
		t.Fatalf("AddHubFireworksKey status = %d, want 201; body = %s", addRec.Code, addRec.Body.String())
	}
	if strings.Contains(addRec.Body.String(), newKey) || strings.Contains(addRec.Body.String(), existingKey) {
		t.Fatalf("AddHubFireworksKey leaked API key: %s", addRec.Body.String())
	}
	if len(h.cfg.OpenAICompatibility) != 1 {
		t.Fatalf("compat count = %d, want 1", len(h.cfg.OpenAICompatibility))
	}
	if h.cfg.OpenAICompatibility[0].Disabled {
		t.Fatalf("NoDeadKeyAfterConnect violated: AddHubFireworksKey left compat.Disabled=true")
	}
	if len(h.cfg.OpenAICompatibility[0].Models) != 1 {
		t.Fatalf("AddHubFireworksKey unexpectedly wiped operator static models: %+v", h.cfg.OpenAICompatibility[0].Models)
	}

	// Removing the last key drops the empty provider entry (NoEmptyProviderEntry).
	for _, k := range []string{existingKey, newKey} {
		delRec := callFireworksKeyHandler(t, h.DeleteHubFireworksKey, http.MethodDelete, "", hubstats.KeyID(k))
		if delRec.Code != http.StatusOK {
			t.Fatalf("DeleteHubFireworksKey status = %d, want 200; body = %s", delRec.Code, delRec.Body.String())
		}
	}
	if len(h.cfg.OpenAICompatibility) != 0 {
		t.Fatalf("NoEmptyProviderEntry violated: remaining compat entries = %+v", h.cfg.OpenAICompatibility)
	}
}

// Translates TLA+ CachedHealthMatchesPlan, NoStalePlanAfterDelete, and
// BadKeysNeverPersistedOrSent from specs/hub_fireworks_subscription.tla.
func TestHubFireworksSubscription_StatusPopulatesCurrentPlanEvictsOnDeleteAndFailsClosed(t *testing.T) {
	const (
		planKey     = "fw_test_sub_plan_evict_00000001"
		rejectedKey = "fw_test_sub_rejected_401_000002"
		fpkKey      = "fpk_test_sub_status_retired_003"
		unsafeKey   = "fw_test$HOME_status_unsafe_0004"
	)

	var (
		mu          sync.Mutex
		currentPlan = `{"nexusPlans":[{"tier":"PRO","state":"ACTIVE","allowModelChoice":false},{"tier":"ENTERPRISE","state":"ENDED","allowModelChoice":true}]}`
		badHits     atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if auth == "Bearer "+fpkKey || auth == "Bearer "+unsafeKey {
			badHits.Add(1)
			http.Error(w, "bad key must never be sent", http.StatusBadRequest)
			return
		}
		if auth == "Bearer "+rejectedKey {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid api key ` + rejectedKey + `"}}`))
			return
		}
		switch r.URL.Path {
		case "/verifyApiKey":
			w.Header().Set("x-fireworks-account-id", "accounts/acct-sub")
			w.WriteHeader(http.StatusOK)
		case "/v1/accounts/acct-sub/nexusPlans":
			mu.Lock()
			body := currentPlan
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	makeHandler := func(keys ...string) *Handler {
		entries := make([]config.OpenAICompatibilityAPIKey, 0, len(keys))
		for _, k := range keys {
			entries = append(entries, config.OpenAICompatibilityAPIKey{APIKey: k})
		}
		return &Handler{
			cfg: &config.Config{
				SDKConfig: config.SDKConfig{APIKeys: []string{"client-key"}},
				OpenAICompatibility: []config.OpenAICompatibility{
					{
						Name:          hubFireworksNexusCompatName,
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

	// 1. Current non-ENDED plan (PRO ACTIVE) wins over historical ENDED ENTERPRISE.
	h := makeHandler(planKey, rejectedKey, fpkKey, unsafeKey)
	rec := callHubStatusHandler(t, h)
	body := rec.Body.String()
	for _, secret := range []string{planKey, rejectedKey, fpkKey, unsafeKey} {
		if strings.Contains(body, secret) {
			t.Fatalf("GetHubStatus leaked raw key prefix %q", secret[:6])
		}
	}
	rows := decodeHubFireworksRows(t, rec)

	proRow := findFireworksRowByID(rows, hubstats.KeyID(planKey))
	if proRow == nil {
		t.Fatalf("missing planKey row")
	}
	if gotPlan, _ := proRow["plan_name"].(string); !strings.EqualFold(gotPlan, "pro") {
		t.Fatalf("plan_name = %q, want Pro (must ignore ENDED ENTERPRISE); row=%+v", gotPlan, proRow)
	}
	if gotStatus, _ := proRow["plan_status"].(string); !strings.EqualFold(gotStatus, "active") {
		t.Fatalf("plan_status = %q, want active; row=%+v", gotStatus, proRow)
	}
	if gotHealth, _ := proRow["health"].(string); gotHealth != hubHealthOK {
		t.Fatalf("health = %q, want %q; row=%+v", gotHealth, hubHealthOK, proRow)
	}

	// 2. 401 rejected key surfaces health="sign_in" and non-empty health_detail without leaking key.
	rejRow := findFireworksRowByID(rows, hubstats.KeyID(rejectedKey))
	if rejRow == nil {
		t.Fatalf("missing rejectedKey row")
	}
	if gotHealth, _ := rejRow["health"].(string); gotHealth != hubHealthSignIn {
		t.Fatalf("401 key health = %q, want %q; row=%+v", gotHealth, hubHealthSignIn, rejRow)
	}
	if detail, _ := rejRow["health_detail"].(string); strings.TrimSpace(detail) == "" {
		t.Fatalf("401 key missing health_detail; row=%+v", rejRow)
	}

	// 3. Retired fpk_ and unsafe fw_ keys never trigger upstream plan/verify requests.
	if got := badHits.Load(); got != 0 {
		t.Fatalf("BadKeysNeverPersistedOrSent violated: %d upstream hits for fpk_/unsafe keys", got)
	}

	// 4. DeleteHubFireworksKey evicts cached plan metadata (NoStalePlanAfterDelete).
	delRec := callFireworksKeyHandler(t, h.DeleteHubFireworksKey, http.MethodDelete, "", hubstats.KeyID(planKey))
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete planKey status = %d, want 200; body = %s", delRec.Code, delRec.Body.String())
	}
	mu.Lock()
	currentPlan = `{"nexusPlans":[{"tier":"ENTERPRISE","state":"ACTIVE","allowModelChoice":true}]}`
	mu.Unlock()
	h.cfg.OpenAICompatibility[0].APIKeyEntries = append(h.cfg.OpenAICompatibility[0].APIKeyEntries, config.OpenAICompatibilityAPIKey{APIKey: planKey})
	rowsAfter := decodeHubFireworksRows(t, callHubStatusHandler(t, h))
	readdedRow := findFireworksRowByID(rowsAfter, hubstats.KeyID(planKey))
	if readdedRow == nil {
		t.Fatalf("missing re-added planKey row")
	}
	if gotPlan, _ := readdedRow["plan_name"].(string); !strings.EqualFold(gotPlan, "enterprise") {
		t.Fatalf("NoStalePlanAfterDelete violated: after delete+re-add got plan_name=%q, want Enterprise (stale cache not evicted)", gotPlan)
	}
}

func TestHubFireworksSubscription_LegacyUsageMatchesFireworksNexusPrefix(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "hub.db")
	hubstats.Default().Close()
	if err := hubstats.Default().Open(dbPath, ""); err != nil {
		t.Fatalf("open hubstats: %v", err)
	}
	t.Cleanup(func() { hubstats.Default().Close() })

	const key = "fw_test_sub_legacy_nexus_usage_1"
	hubstats.Default().HandleUsage(context.Background(), coreusage.Record{
		AuthID:   "openai-compatibility:fireworks-nexus:old",
		Provider: "openai-compatibility",
		Model:    "auto",
		Detail:   coreusage.Detail{InputTokens: 120, OutputTokens: 30},
	})

	h := &Handler{
		cfg: &config.Config{
			SDKConfig: config.SDKConfig{APIKeys: []string{"client-key"}},
			OpenAICompatibility: []config.OpenAICompatibility{
				{
					Name:          hubFireworksNexusCompatName,
					Prefix:        hubFireworksDefaultPrefix,
					Disabled:      true,
					BaseURL:       hubFireworksDefaultURL,
					APIKeyEntries: []config.OpenAICompatibilityAPIKey{{APIKey: key}},
				},
			},
		},
		configFilePath: writeTestConfigFile(t),
		authManager:    coreauth.NewManager(nil, nil, nil),
	}
	row := findFireworksRowByID(decodeHubFireworksRows(t, callHubStatusHandler(t, h)), hubstats.KeyID(key))
	if row == nil {
		t.Fatalf("missing fireworks-nexus row")
	}
	usage, _ := row["token_usage"].(map[string]any)
	if reqs, _ := usage["requests"].(float64); reqs != 1 {
		t.Fatalf("fireworks-nexus legacy usage requests = %#v, want 1 (row=%+v)", usage["requests"], row)
	}
}

// Race check across concurrent connect (on Disabled entry), delete, and GetHubStatus reads.
func TestHubFireworksSubscription_ConcurrentConnectDeleteStatusRaceFree(t *testing.T) {
	const (
		k1 = "fw_test_sub_race_key_0000000001"
		k2 = "fw_test_sub_race_key_0000000002"
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/verifyApiKey":
			w.Header().Set("x-fireworks-account-id", "acct-race")
			w.WriteHeader(http.StatusOK)
		case "/v1/accounts/acct-race/nexusPlans":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"nexusPlans":[{"tier":"TEAMS","state":"ACTIVE","allowModelChoice":false}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	h := &Handler{
		cfg: &config.Config{
			SDKConfig: config.SDKConfig{APIKeys: []string{"client-key"}},
			OpenAICompatibility: []config.OpenAICompatibility{
				{
					Name:          hubFireworksCompatName,
					Prefix:        hubFireworksDefaultPrefix,
					BaseURL:       srv.URL + "/inference/v1",
					Disabled:      true,
					APIKeyEntries: []config.OpenAICompatibilityAPIKey{{APIKey: k1}},
				},
			},
		},
		configFilePath: writeTestConfigFile(t),
		authManager:    coreauth.NewManager(nil, nil, nil),
	}

	start := make(chan struct{})
	var (
		wg      sync.WaitGroup
		addCode atomic.Int32
	)
	wg.Add(4)
	go func() {
		defer wg.Done()
		<-start
		rec := callFireworksKeyHandler(t, h.AddHubFireworksKey, http.MethodPost, `{"key":"`+k2+`"}`, "")
		addCode.Store(int32(rec.Code))
		if strings.Contains(rec.Body.String(), k2) {
			t.Errorf("add leaked k2")
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		_ = callFireworksKeyHandler(t, h.DeleteHubFireworksKey, http.MethodDelete, "", hubstats.KeyID(k1))
	}()
	go func() {
		defer wg.Done()
		<-start
		rec := callHubStatusHandler(t, h)
		if strings.Contains(rec.Body.String(), k1) || strings.Contains(rec.Body.String(), k2) {
			t.Errorf("status leaked raw key")
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		rec := callHubStatusHandler(t, h)
		if strings.Contains(rec.Body.String(), k1) || strings.Contains(rec.Body.String(), k2) {
			t.Errorf("status leaked raw key")
		}
	}()
	close(start)
	wg.Wait()

	h.mu.Lock()
	compats := cloneOpenAICompatList(h.cfg.OpenAICompatibility)
	h.mu.Unlock()
	if len(compats) == 0 {
		return
	}
	if len(compats[0].APIKeyEntries) == 0 {
		t.Fatalf("NoEmptyProviderEntry violated: empty compat entry retained: %+v", compats)
	}
	if addCode.Load() == http.StatusCreated && compats[0].Disabled {
		t.Fatalf("NoDeadKeyAfterConnect violated: compat remained disabled after 201 add: %+v", compats)
	}
}
