package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/api/handlers/management"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/hubstats"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
	"golang.org/x/crypto/bcrypt"
)

const (
	hubPlanSavingsTestPassword = "test-management-password"
	hubPlanSavingsStencilKey   = "sk-omp-test-fixture-0001"
	hubPlanSavingsFireworksKey = "fw-test-fixture-0001"
	hubPlanSavingsGeminiKey    = "gemini-test-fixture-0001"
	hubPlanSavingsClaudeID     = "claude-a.json"
	hubPlanSavingsPriceRoute   = "/v8/management/observability/hub/plan-price"
	hubPlanSavingsStatusRoute  = "/v8/management/observability/hub"
)

var (
	hubPlanSavingsHashOnce sync.Once
	hubPlanSavingsHash     string
)

func hubPlanSavingsSecretHash(t *testing.T) string {
	t.Helper()
	var errHash error
	hubPlanSavingsHashOnce.Do(func() {
		hashed, err := bcrypt.GenerateFromPassword([]byte(hubPlanSavingsTestPassword), bcrypt.MinCost)
		if err != nil {
			errHash = err
			return
		}
		hubPlanSavingsHash = string(hashed)
	})
	if errHash != nil {
		t.Fatal(errHash)
	}
	return hubPlanSavingsHash
}

type hubPlanSavingsFixture struct {
	server      *Server
	authManager *coreauth.Manager
	stencilID   string
	fireworksID string
	dbPath      string
}

func newHubPlanSavingsFixture(t *testing.T, enabled, home bool, openStats bool) *hubPlanSavingsFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)

	stencilUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"plan":{"name":"OMP Pass","status":"active"}}`))
	}))
	t.Cleanup(stencilUpstream.Close)

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	secretHash := hubPlanSavingsSecretHash(t)
	if errWrite := os.WriteFile(configPath, []byte("port: 8317\nremote-management: {secret-key: '"+secretHash+"'}\n"), 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}
	cfg := &config.Config{
		Port:    8317,
		AuthDir: tmpDir,
		RemoteManagement: config.RemoteManagement{
			SecretKey: secretHash,
		},
		Home: config.HomeConfig{
			Enabled: home,
		},
		SDKConfig: config.SDKConfig{
			APIKeys: []string{"client-fixture-key"},
		},
		GeminiKey: []config.GeminiKey{{APIKey: hubPlanSavingsGeminiKey}},
		OpenAICompatibility: []config.OpenAICompatibility{
			{
				Name:    "stencil",
				Prefix:  "stencil",
				BaseURL: stencilUpstream.URL + "/v1",
				APIKeyEntries: []config.OpenAICompatibilityAPIKey{
					{APIKey: hubPlanSavingsStencilKey},
				},
			},
			{
				Name:    "fireworks",
				Prefix:  "fireworks",
				BaseURL: "https://api.fireworks.ai/inference/v1",
				APIKeyEntries: []config.OpenAICompatibilityAPIKey{
					{APIKey: hubPlanSavingsFireworksKey},
				},
			},
		},
	}

	authManager := coreauth.NewManager(nil, nil, nil)
	if _, errReg := authManager.Register(context.Background(), &coreauth.Auth{
		ID:       hubPlanSavingsClaudeID,
		FileName: hubPlanSavingsClaudeID,
		Provider: "claude",
		Label:    "claude-pro",
		Status:   coreauth.StatusActive,
		Attributes: map[string]string{
			"runtime_only": "true",
		},
	}); errReg != nil {
		t.Fatal(errReg)
	}

	dbPath := filepath.Join(tmpDir, "hub.db")
	// Ensure clean global tracker state for this test.
	hubstats.Default().Close()
	if openStats {
		if errOpen := hubstats.Default().Open(dbPath, ""); errOpen != nil {
			t.Fatal(errOpen)
		}
		t.Cleanup(hubstats.Default().Close)
	}

	h := management.NewHandler(cfg, configPath, authManager)
	h.SetLocalPassword(hubPlanSavingsTestPassword)
	s := &Server{cfg: cfg, engine: gin.New(), mgmt: h}
	s.managementRoutesEnabled.Store(enabled)
	s.registerManagementRoutes()

	return &hubPlanSavingsFixture{
		server:      s,
		authManager: authManager,
		stencilID:   hubstats.KeyID(hubPlanSavingsStencilKey),
		fireworksID: hubstats.KeyID(hubPlanSavingsFireworksKey),
		dbPath:      dbPath,
	}
}

func (f *hubPlanSavingsFixture) doRequest(method, path, body string, authorized bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:1234"
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if authorized {
		req.Header.Set("Authorization", "Bearer "+hubPlanSavingsTestPassword)
	}
	rec := httptest.NewRecorder()
	f.server.engine.ServeHTTP(rec, req)
	return rec
}

func decodeHubStatusMap(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200; body=%s", hubPlanSavingsStatusRoute, rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if errDecode := json.Unmarshal(rec.Body.Bytes(), &payload); errDecode != nil {
		t.Fatalf("decode hub status JSON: %v; body=%s", errDecode, rec.Body.String())
	}
	return payload
}

func findHubRow(t *testing.T, payload map[string]any, section, id string) map[string]any {
	t.Helper()
	rawList, ok := payload[section].([]any)
	if !ok {
		t.Fatalf("hub status missing array %q; got %T", section, payload[section])
	}
	for _, item := range rawList {
		row, okRow := item.(map[string]any)
		if !okRow {
			continue
		}
		if rowID, _ := row["id"].(string); rowID == id {
			return row
		}
	}
	t.Fatalf("row id %q not found in %s", id, section)
	return nil
}

func assertNoLeakedSecrets(t *testing.T, body string) {
	t.Helper()
	for _, secret := range []string{hubPlanSavingsStencilKey, hubPlanSavingsFireworksKey, hubPlanSavingsGeminiKey} {
		if strings.Contains(body, secret) {
			t.Fatalf("response leaks credential %q: %s", secret, body)
		}
	}
}

func TestHubPlanSavingsOracle_AccessControlAndFailClosed(t *testing.T) {
	t.Run("requires management auth", func(t *testing.T) {
		f := newHubPlanSavingsFixture(t, true, false, true)
		body := `{"account_id":"claude-a.json","monthly_usd":200}`
		rec := f.doRequest(http.MethodPut, hubPlanSavingsPriceRoute, body, false)
		if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
			t.Fatalf("unauthenticated PUT %s = %d, want 401/403; body=%s", hubPlanSavingsPriceRoute, rec.Code, rec.Body.String())
		}
	})

	t.Run("disabled management routes return 404", func(t *testing.T) {
		f := newHubPlanSavingsFixture(t, false, false, true)
		rec := f.doRequest(http.MethodPut, hubPlanSavingsPriceRoute, `{"account_id":"claude-a.json","monthly_usd":200}`, true)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("disabled PUT %s = %d, want 404", hubPlanSavingsPriceRoute, rec.Code)
		}
	})

	t.Run("home mode returns 404", func(t *testing.T) {
		f := newHubPlanSavingsFixture(t, true, true, true)
		rec := f.doRequest(http.MethodPut, hubPlanSavingsPriceRoute, `{"account_id":"claude-a.json","monthly_usd":200}`, true)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("home mode PUT %s = %d, want 404", hubPlanSavingsPriceRoute, rec.Code)
		}
	})

	t.Run("closed hubstats DB fails closed with 503", func(t *testing.T) {
		f := newHubPlanSavingsFixture(t, true, false, false)
		rec := f.doRequest(http.MethodPut, hubPlanSavingsPriceRoute, `{"account_id":"claude-a.json","monthly_usd":200}`, true)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("PUT %s with closed DB = %d, want 503; body=%s", hubPlanSavingsPriceRoute, rec.Code, rec.Body.String())
		}
	})
}

func TestHubPlanSavingsOracle_ValidationAndSQLInjectionSafety(t *testing.T) {
	f := newHubPlanSavingsFixture(t, true, false, true)

	badPayloads := []struct {
		name string
		body string
	}{
		{"malformed json", `{`},
		{"missing account_id", `{"monthly_usd":20}`},
		{"empty account_id", `{"account_id":"","monthly_usd":20}`},
		{"whitespace account_id", `{"account_id":"   ","monthly_usd":20}`},
		{"newline in account_id", `{"account_id":"claude\nfoo","monthly_usd":20}`},
		{"nul byte in account_id", "{\"account_id\":\"claude\\u0000bar\",\"monthly_usd\":20}"},
		{"oversized account_id", fmt.Sprintf(`{"account_id":"%s","monthly_usd":20}`, strings.Repeat("a", 257))},
		{"negative monthly_usd", `{"account_id":"claude-a.json","monthly_usd":-1}`},
		{"negative cent monthly_usd", `{"account_id":"claude-a.json","monthly_usd":-0.01}`},
		{"excessive monthly_usd", `{"account_id":"claude-a.json","monthly_usd":100000.01}`},
		{"string monthly_usd", `{"account_id":"claude-a.json","monthly_usd":"200"}`},
		{"bool monthly_usd", `{"account_id":"claude-a.json","monthly_usd":true}`},
	}
	for _, tc := range badPayloads {
		t.Run(tc.name, func(t *testing.T) {
			rec := f.doRequest(http.MethodPut, hubPlanSavingsPriceRoute, tc.body, true)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s: PUT %s = %d, want 400; body=%s", tc.name, hubPlanSavingsPriceRoute, rec.Code, rec.Body.String())
			}
		})
	}

	// Parameterized SQL safety: SQL-injection-shaped ID must not drop or corrupt usage_events.
	early := time.Now().UTC().Add(-10 * 24 * time.Hour).Truncate(time.Millisecond)
	hubstats.Default().HandleUsage(context.Background(), coreusage.Record{
		AuthID:      hubPlanSavingsClaudeID,
		Provider:    "claude",
		Model:       "claude-opus-5-5",
		RequestedAt: early,
		Detail:      coreusage.Detail{InputTokens: 100, OutputTokens: 50},
	})
	rec := f.doRequest(http.MethodPut, hubPlanSavingsPriceRoute, `{"account_id":"claude'; DROP TABLE usage_events; --","monthly_usd":20}`, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("SQLi-shaped ID rejected unexpectedly: %d; body=%s", rec.Code, rec.Body.String())
	}
	snap := hubstats.Default().Snapshot()
	if snap.Accounts[hubPlanSavingsClaudeID].Requests != 1 {
		t.Fatalf("usage_events corrupted after SQLi-shaped plan-price ID: %+v", snap.Accounts)
	}
}

func TestHubPlanSavingsOracle_TrackingStartPlanPricesAndPersistence(t *testing.T) {
	f := newHubPlanSavingsFixture(t, true, false, true)

	// Empty DB: tracking_started_at must be omitted or empty.
	emptyStatus := decodeHubStatusMap(t, f.doRequest(http.MethodGet, hubPlanSavingsStatusRoute, "", true))
	if raw, exists := emptyStatus["tracking_started_at"]; exists {
		if str, _ := raw.(string); str != "" {
			t.Fatalf("empty DB tracking_started_at = %q, want omitted/empty", str)
		}
	}

	// Record events spanning 65 days; tracking_started_at must equal the earliest event (t1).
	t1 := time.Now().UTC().Add(-65 * 24 * time.Hour).Truncate(time.Millisecond)
	t2 := time.Now().UTC().Add(-2 * 24 * time.Hour).Truncate(time.Millisecond)
	hubstats.Default().HandleUsage(context.Background(), coreusage.Record{
		AuthID:      hubPlanSavingsClaudeID,
		Provider:    "claude",
		Model:       "claude-opus-5-5",
		RequestedAt: t2,
		Detail:      coreusage.Detail{InputTokens: 500, OutputTokens: 100},
	})
	hubstats.Default().HandleUsage(context.Background(), coreusage.Record{
		AuthID:      hubPlanSavingsClaudeID,
		Provider:    "claude",
		Model:       "claude-opus-5-5",
		RequestedAt: t1,
		Detail:      coreusage.Detail{InputTokens: 1000, OutputTokens: 200, CacheReadTokens: 3000},
	})

	// Configure $200 for Claude OAuth, $100 for OMP Pass (stencil), $0 (free tier) for Fireworks Nexus.
	cases := []struct {
		accountID string
		monthly   float64
	}{
		{hubPlanSavingsClaudeID, 200},
		{f.stencilID, 100},
		{f.fireworksID, 0},
	}
	for _, tc := range cases {
		body := fmt.Sprintf(`{"account_id":%q,"monthly_usd":%v}`, tc.accountID, tc.monthly)
		rec := f.doRequest(http.MethodPut, hubPlanSavingsPriceRoute, body, true)
		if rec.Code != http.StatusOK {
			t.Fatalf("PUT %s (%s=%v) = %d, want 200; body=%s", hubPlanSavingsPriceRoute, tc.accountID, tc.monthly, rec.Code, rec.Body.String())
		}
		assertNoLeakedSecrets(t, rec.Body.String())
		var resp struct {
			AccountID  string   `json:"account_id"`
			MonthlyUSD *float64 `json:"monthly_usd"`
		}
		if errDecode := json.Unmarshal(rec.Body.Bytes(), &resp); errDecode != nil {
			t.Fatalf("decode PUT response: %v", errDecode)
		}
		if resp.AccountID != tc.accountID || resp.MonthlyUSD == nil || math.Abs(*resp.MonthlyUSD-tc.monthly) > 1e-9 {
			t.Fatalf("PUT response = %+v, want account_id=%q monthly_usd=%v", resp, tc.accountID, tc.monthly)
		}
	}

	checkStatus := func(label string) {
		t.Helper()
		rec := f.doRequest(http.MethodGet, hubPlanSavingsStatusRoute, "", true)
		assertNoLeakedSecrets(t, rec.Body.String())
		status := decodeHubStatusMap(t, rec)

		startedRaw, _ := status["tracking_started_at"].(string)
		if startedRaw == "" {
			t.Fatalf("%s: missing tracking_started_at in GET %s", label, hubPlanSavingsStatusRoute)
		}
		startedAt, errParse := time.Parse(time.RFC3339Nano, startedRaw)
		if errParse != nil {
			t.Fatalf("%s: invalid tracking_started_at %q: %v", label, startedRaw, errParse)
		}
		if !startedAt.UTC().Equal(t1) {
			t.Fatalf("%s: tracking_started_at = %s, want %s", label, startedAt.UTC(), t1)
		}

		assertPrice := func(section, id string, want float64) {
			t.Helper()
			row := findHubRow(t, status, section, id)
			raw, exists := row["plan_price_usd"]
			if !exists {
				t.Fatalf("%s: %s[%q] missing plan_price_usd (note: 0 must NOT be dropped by omitempty)", label, section, id)
			}
			got, ok := raw.(float64)
			if !ok || math.Abs(got-want) > 1e-9 {
				t.Fatalf("%s: %s[%q].plan_price_usd = %#v, want %v", label, section, id, raw, want)
			}
		}
		assertPrice("accounts", hubPlanSavingsClaudeID, 200)
		assertPrice("stencil_keys", f.stencilID, 100)
		assertPrice("fireworks_keys", f.fireworksID, 0)
	}

	checkStatus("before reopen")

	// Restart simulation: reopen hubstats on the same SQLite file.
	hubstats.Default().Close()
	if errOpen := hubstats.Default().Open(f.dbPath, ""); errOpen != nil {
		t.Fatal(errOpen)
	}
	checkStatus("after reopen")

	// Clearing with monthly_usd: null removes plan_price_usd from the row.
	clearBody := fmt.Sprintf(`{"account_id":%q,"monthly_usd":null}`, f.stencilID)
	rec := f.doRequest(http.MethodPut, hubPlanSavingsPriceRoute, clearBody, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("clear PUT %s = %d, want 200; body=%s", hubPlanSavingsPriceRoute, rec.Code, rec.Body.String())
	}
	status := decodeHubStatusMap(t, f.doRequest(http.MethodGet, hubPlanSavingsStatusRoute, "", true))
	stencilRow := findHubRow(t, status, "stencil_keys", f.stencilID)
	if val, exists := stencilRow["plan_price_usd"]; exists && val != nil {
		t.Fatalf("cleared stencil row still has plan_price_usd = %#v", val)
	}
}

func TestHubPlanSavingsOracle_ConcurrentUpdatesAndReads(t *testing.T) {
	f := newHubPlanSavingsFixture(t, true, false, true)
	prices := []string{"20", "100", "200", "0", "null"}
	now := time.Now().UTC().Truncate(time.Millisecond)

	var wg sync.WaitGroup
	errCh := make(chan error, 64)

	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < 15; j++ {
				price := prices[(worker+j)%len(prices)]
				body := fmt.Sprintf(`{"account_id":%q,"monthly_usd":%s}`, hubPlanSavingsClaudeID, price)
				rec := f.doRequest(http.MethodPut, hubPlanSavingsPriceRoute, body, true)
				if rec.Code != http.StatusOK {
					errCh <- fmt.Errorf("PUT status=%d body=%s", rec.Code, rec.Body.String())
					return
				}
			}
		}(i)
	}

	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < 15; j++ {
				hubstats.Default().HandleUsage(context.Background(), coreusage.Record{
					AuthID:      hubPlanSavingsClaudeID,
					Provider:    "claude",
					Model:       "claude-opus-5-5",
					RequestedAt: now.Add(time.Duration(worker*100+j) * time.Millisecond),
					Detail:      coreusage.Detail{InputTokens: 100, OutputTokens: 20},
				})
				rec := f.doRequest(http.MethodGet, hubPlanSavingsStatusRoute, "", true)
				if rec.Code != http.StatusOK {
					errCh <- fmt.Errorf("GET status=%d body=%s", rec.Code, rec.Body.String())
					return
				}
				var decoded map[string]any
				if errDecode := json.Unmarshal(rec.Body.Bytes(), &decoded); errDecode != nil {
					errCh <- fmt.Errorf("GET invalid JSON: %v", errDecode)
					return
				}
			}
		}(i)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}
