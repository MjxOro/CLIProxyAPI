package management

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/agentlogin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/hubstats"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func makeCodexJWT(t *testing.T, planType string) string {
	t.Helper()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	payloadBytes, errMarshal := json.Marshal(map[string]any{
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_plan_type": planType,
		},
	})
	if errMarshal != nil {
		t.Fatal(errMarshal)
	}
	payload := base64.RawURLEncoding.EncodeToString(payloadBytes)
	return header + "." + payload + ".sig"
}

func TestHubStatusPlanOracle_CodexSanitizedEmptyClaimFallsThrough(t *testing.T) {
	auth := &coreauth.Auth{
		Provider: "codex",
		Metadata: map[string]any{
			"id_token":  makeCodexJWT(t, "\x07\x1b"),
			"plan_name": "plus",
		},
	}
	if got := hubAccountPlanName(auth); got != "plus" {
		t.Fatalf("hubAccountPlanName(codex with control-only claim) = %q, want %q", got, "plus")
	}
}

func TestHubStatusPlanOracle_AgyHealthDetailSanitizesPlanTier(t *testing.T) {
	dir := t.TempDir()
	sockPath := filepath.Join(dir, agentlogin.SocketName)
	listener, errListen := net.Listen("unix", sockPath)
	if errListen != nil {
		t.Fatalf("listen unix %s: %v", sockPath, errListen)
	}
	rawTier := "Google AI Ultra\x00\x1b[31m\n" + strings.Repeat("x", 200)
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(agentlogin.QuotaState{
				Quota: &agentlogin.Quota{
					PlanTier: rawTier,
					Email:    "user@example.com",
					ReadAt:   time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC),
				},
			})
		}),
	}
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = listener.Close()
	})

	h := &Handler{configFilePath: filepath.Join(dir, "config.yaml")}
	entry := h.hubAgyAccount(context.Background(), hubstats.TokenUsage{})
	if entry == nil {
		t.Fatal("hubAgyAccount returned nil")
	}
	planName, _ := entry["plan_name"].(string)
	detail, _ := entry["health_detail"].(string)
	wantDetail := "Plan: " + planName
	if planName == "" {
		t.Fatalf("expected sanitized plan_name, got empty; entry=%+v", entry)
	}
	if detail != wantDetail {
		t.Fatalf("health_detail = %q (len=%d), want %q (len=%d)", detail, len(detail), wantDetail, len(wantDetail))
	}
}

func TestHubStatusPlanOracle_SetHubPlanPriceWhitespaceNullAndNegZero(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dbPath := filepath.Join(t.TempDir(), "hub.db")
	hubstats.Default().Close()
	if errOpen := hubstats.Default().Open(dbPath, ""); errOpen != nil {
		t.Fatal(errOpen)
	}
	t.Cleanup(hubstats.Default().Close)

	h := &Handler{}
	doPut := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPut, "/v8/management/observability/hub/plan-price", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		h.SetHubPlanPrice(c)
		return rec
	}

	// Whitespace around null must clear the plan price cleanly (200 OK).
	recNull := doPut(`{"account_id":"claude-a.json","monthly_usd": null }`)
	if recNull.Code != http.StatusOK {
		t.Fatalf("PUT with spaced null = %d, want 200; body=%s", recNull.Code, recNull.Body.String())
	}

	// -0 must normalize to +0.0 without a negative sign bit.
	recZero := doPut(`{"account_id":"claude-a.json","monthly_usd":-0}`)
	if recZero.Code != http.StatusOK {
		t.Fatalf("PUT with -0 = %d, want 200; body=%s", recZero.Code, recZero.Body.String())
	}
	var resp struct {
		AccountID  string   `json:"account_id"`
		MonthlyUSD *float64 `json:"monthly_usd"`
	}
	if errDecode := json.Unmarshal(recZero.Body.Bytes(), &resp); errDecode != nil {
		t.Fatalf("decode response: %v", errDecode)
	}
	if resp.MonthlyUSD == nil || *resp.MonthlyUSD != 0 || math.Signbit(*resp.MonthlyUSD) {
		t.Fatalf("response monthly_usd = %v (signbit=%v), want +0.0", resp.MonthlyUSD, resp.MonthlyUSD != nil && math.Signbit(*resp.MonthlyUSD))
	}
	if got := hubstats.Default().PlanPrices()["claude-a.json"]; math.Signbit(got) {
		t.Fatalf("stored plan price for claude-a.json has negative sign bit: %g", got)
	}
}
