package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/agentlogin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/api/handlers/management"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/hubstats"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"golang.org/x/crypto/bcrypt"
)

const (
	hubPlanMetaTestPassword  = "test-meta-password"
	hubPlanMetaStatusRoute   = "/v8/management/observability/hub"
	hubPlanMetaCodexID       = "codex-pro.json"
	hubPlanMetaClaudeID      = "claude-max.json"
	hubPlanMetaClaudeBadID   = "claude-bad-plan.json"
	hubPlanMetaClaudeLongID  = "claude-long-plan.json"
	hubPlanMetaUltraID       = "ultra-a.json"
	hubPlanMetaPlainID       = "kimi-plain.json"
	hubPlanMetaSecretAccess  = "secret-access-token-should-not-leak"
	hubPlanMetaSecretRefresh = "secret-refresh-token-should-not-leak"
)

var (
	hubPlanMetaHashOnce sync.Once
	hubPlanMetaHash     string
)

func hubPlanMetaSecretHash(t *testing.T) string {
	t.Helper()
	var errHash error
	hubPlanMetaHashOnce.Do(func() {
		hashed, err := bcrypt.GenerateFromPassword([]byte(hubPlanMetaTestPassword), bcrypt.MinCost)
		if err != nil {
			errHash = err
			return
		}
		hubPlanMetaHash = string(hashed)
	})
	if errHash != nil {
		t.Fatal(errHash)
	}
	return hubPlanMetaHash
}

func hubPlanMetaMakeCodexJWT(t *testing.T, planType string) string {
	t.Helper()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	claims, errMarshal := json.Marshal(map[string]any{
		"sub":   "user-fixture",
		"email": "codex@example.com",
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": "acct-fixture-1",
			"chatgpt_plan_type":  planType,
		},
	})
	if errMarshal != nil {
		t.Fatal(errMarshal)
	}
	payload := base64.RawURLEncoding.EncodeToString(claims)
	return header + "." + payload + ".sig-never-leak"
}

func startMockAgyQuotaSocket(t *testing.T, dir string, state agentlogin.QuotaState) {
	t.Helper()
	sockPath := filepath.Join(dir, agentlogin.SocketName)
	_ = os.Remove(sockPath)
	ln, errListen := net.Listen("unix", sockPath)
	if errListen != nil {
		t.Fatalf("listen unix %s: %v", sockPath, errListen)
	}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/agy/quota" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(state)
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = os.Remove(sockPath)
	})
}

func newHubPlanMetaFixture(t *testing.T, withAgy bool) (*Server, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	secretHash := hubPlanMetaSecretHash(t)
	if errWrite := os.WriteFile(configPath, []byte("port: 8317\nremote-management: {secret-key: '"+secretHash+"'}\n"), 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}

	rawJWT := hubPlanMetaMakeCodexJWT(t, "pro")
	cfg := &config.Config{
		Port:    8317,
		AuthDir: tmpDir,
		RemoteManagement: config.RemoteManagement{
			SecretKey: secretHash,
		},
	}

	authManager := coreauth.NewManager(nil, nil, nil)
	register := func(a *coreauth.Auth) {
		t.Helper()
		if _, errReg := authManager.Register(context.Background(), a); errReg != nil {
			t.Fatal(errReg)
		}
	}

	register(&coreauth.Auth{
		ID:       hubPlanMetaCodexID,
		FileName: hubPlanMetaCodexID,
		Provider: "codex",
		Label:    "codex-work",
		Status:   coreauth.StatusActive,
		Metadata: map[string]any{
			"id_token":      rawJWT,
			"access_token":  hubPlanMetaSecretAccess,
			"refresh_token": hubPlanMetaSecretRefresh,
		},
		Attributes: map[string]string{
			"runtime_only": "true",
		},
	})

	register(&coreauth.Auth{
		ID:       hubPlanMetaClaudeID,
		FileName: hubPlanMetaClaudeID,
		Provider: "claude",
		Label:    "claude-work",
		Status:   coreauth.StatusActive,
		Metadata: map[string]any{
			"plan_type":     "max",
			"access_token":  hubPlanMetaSecretAccess,
			"refresh_token": hubPlanMetaSecretRefresh,
		},
		Attributes: map[string]string{
			"runtime_only": "true",
		},
	})

	register(&coreauth.Auth{
		ID:       hubPlanMetaClaudeBadID,
		FileName: hubPlanMetaClaudeBadID,
		Provider: "claude",
		Label:    "claude-control-chars",
		Status:   coreauth.StatusActive,
		Metadata: map[string]any{
			"plan_name": "Max\nINJECT\x00",
		},
		Attributes: map[string]string{
			"runtime_only": "true",
		},
	})

	register(&coreauth.Auth{
		ID:       hubPlanMetaClaudeLongID,
		FileName: hubPlanMetaClaudeLongID,
		Provider: "claude",
		Label:    "claude-oversized",
		Status:   coreauth.StatusActive,
		Metadata: map[string]any{
			"plan_name": strings.Repeat("Z", 300),
		},
		Attributes: map[string]string{
			"runtime_only": "true",
		},
	})

	register(&coreauth.Auth{
		ID:       hubPlanMetaUltraID,
		FileName: hubPlanMetaUltraID,
		Provider: "google-ai-ultra",
		Label:    "ultra-personal",
		Status:   coreauth.StatusActive,
		Metadata: map[string]any{
			"plan_tier": "Google AI Ultra",
		},
		Attributes: map[string]string{
			"runtime_only": "true",
		},
	})

	register(&coreauth.Auth{
		ID:       hubPlanMetaPlainID,
		FileName: hubPlanMetaPlainID,
		Provider: "kimi",
		Label:    "kimi-main",
		Status:   coreauth.StatusActive,
		Attributes: map[string]string{
			"runtime_only": "true",
		},
	})

	if withAgy {
		zero := 0.0
		startMockAgyQuotaSocket(t, tmpDir, agentlogin.QuotaState{
			Quota: &agentlogin.Quota{
				PlanTier: "Google AI Ultra",
				Email:    "agy@example.com",
				ReadAt:   time.Now().UTC(),
				Buckets: map[string]agentlogin.QuotaBucket{
					// Exhausted 5h bucket overwrites health_detail; plan_name must still survive!
					"gemini-5h": {RemainingFraction: &zero, ResetTime: "2030-01-01T00:00:00Z"},
				},
			},
		})
	}

	dbPath := filepath.Join(tmpDir, "hub.db")
	hubstats.Default().Close()
	if errOpen := hubstats.Default().Open(dbPath, ""); errOpen != nil {
		t.Fatal(errOpen)
	}
	t.Cleanup(hubstats.Default().Close)

	h := management.NewHandler(cfg, configPath, authManager)
	h.SetLocalPassword(hubPlanMetaTestPassword)
	s := &Server{cfg: cfg, engine: gin.New(), mgmt: h}
	s.managementRoutesEnabled.Store(true)
	s.registerManagementRoutes()
	return s, rawJWT
}

func hubPlanMetaGetStatus(t *testing.T, s *Server) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, hubPlanMetaStatusRoute, nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Authorization", "Bearer "+hubPlanMetaTestPassword)
	rec := httptest.NewRecorder()
	s.engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200; body=%s", hubPlanMetaStatusRoute, rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if errDecode := json.Unmarshal(rec.Body.Bytes(), &payload); errDecode != nil {
		t.Fatalf("decode hub status JSON: %v", errDecode)
	}
	return rec, payload
}

func hubPlanMetaFindAccount(t *testing.T, payload map[string]any, id string) map[string]any {
	t.Helper()
	rawList, ok := payload["accounts"].([]any)
	if !ok {
		t.Fatalf("hub status missing accounts array; got %T", payload["accounts"])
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
	t.Fatalf("account id %q not found in hub status", id)
	return nil
}

func TestHubPlanMetadataOracle_ExposesSanitizedPlanNamesWithoutLeakingTokens(t *testing.T) {
	s, rawJWT := newHubPlanMetaFixture(t, true)
	rec, payload := hubPlanMetaGetStatus(t, s)

	// Security invariant: raw JWT and OAuth tokens must never appear in the hub response.
	body := rec.Body.String()
	for _, secret := range []string{rawJWT, hubPlanMetaSecretAccess, hubPlanMetaSecretRefresh, "sig-never-leak"} {
		if strings.Contains(body, secret) {
			t.Fatalf("hub status leaked secret material %q", secret)
		}
	}

	// Codex extracts top-level plan_name from parsed id_token claim.
	codexRow := hubPlanMetaFindAccount(t, payload, hubPlanMetaCodexID)
	if got, _ := codexRow["plan_name"].(string); got != "pro" {
		t.Fatalf("codex account plan_name = %#v, want %q", codexRow["plan_name"], "pro")
	}

	// Claude extracts top-level plan_name from metadata plan_type.
	claudeRow := hubPlanMetaFindAccount(t, payload, hubPlanMetaClaudeID)
	if got, _ := claudeRow["plan_name"].(string); got != "max" {
		t.Fatalf("claude account plan_name = %#v, want %q", claudeRow["plan_name"], "max")
	}

	// Google AI Ultra extracts top-level plan_name from metadata plan_tier.
	ultraRow := hubPlanMetaFindAccount(t, payload, hubPlanMetaUltraID)
	if got, _ := ultraRow["plan_name"].(string); got != "Google AI Ultra" {
		t.Fatalf("ultra account plan_name = %#v, want %q", ultraRow["plan_name"], "Google AI Ultra")
	}

	// agy-host preserves plan_name from agyQuota.PlanTier even when health_detail is overwritten by exhausted window.
	agyRow := hubPlanMetaFindAccount(t, payload, "agy-host")
	if got, _ := agyRow["plan_name"].(string); got != "Google AI Ultra" {
		t.Fatalf("agy-host account plan_name = %#v, want %q (health_detail=%#v)", agyRow["plan_name"], "Google AI Ultra", agyRow["health_detail"])
	}

	// Accounts without plan metadata must omit plan_name rather than fabricating a tier.
	plainRow := hubPlanMetaFindAccount(t, payload, hubPlanMetaPlainID)
	if got, exists := plainRow["plan_name"]; exists && got != nil && got != "" {
		t.Fatalf("plain account unexpectedly fabricated plan_name = %#v", got)
	}

	// Sanitization invariant: control characters and oversized strings must never pass through as plan_name.
	for _, id := range []string{hubPlanMetaClaudeBadID, hubPlanMetaClaudeLongID} {
		row := hubPlanMetaFindAccount(t, payload, id)
		if raw, exists := row["plan_name"]; exists && raw != nil {
			str, ok := raw.(string)
			if !ok {
				t.Fatalf("%s plan_name has unexpected type %T", id, raw)
			}
			if len(str) > 128 || !utf8.ValidString(str) {
				t.Fatalf("%s plan_name exceeds safety bounds: len=%d", id, len(str))
			}
			for _, r := range str {
				if unicode.IsControl(r) {
					t.Fatalf("%s plan_name leaked control character %q in %q", id, r, str)
				}
			}
		}
	}
}

func TestHubPlanMetadataOracle_ConcurrentReadsAreRaceFree(t *testing.T) {
	s, rawJWT := newHubPlanMetaFixture(t, true)
	var wg sync.WaitGroup
	errCh := make(chan error, 32)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 8; j++ {
				req := httptest.NewRequest(http.MethodGet, hubPlanMetaStatusRoute, nil)
				req.RemoteAddr = "127.0.0.1:1234"
				req.Header.Set("Authorization", "Bearer "+hubPlanMetaTestPassword)
				rec := httptest.NewRecorder()
				s.engine.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					errCh <- fmt.Errorf("GET status=%d", rec.Code)
					return
				}
				if strings.Contains(rec.Body.String(), rawJWT) {
					errCh <- fmt.Errorf("GET leaked raw JWT")
					return
				}
				var decoded map[string]any
				if errDecode := json.Unmarshal(rec.Body.Bytes(), &decoded); errDecode != nil {
					errCh <- fmt.Errorf("invalid JSON: %v", errDecode)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}
