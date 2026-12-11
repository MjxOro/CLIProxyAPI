package management

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestManagementGateHeaderAuthorizesOnlyWithExactSecret(t *testing.T) {
	gin.SetMode(gin.TestMode)
	secret := strings.Repeat("g", minGateSecretLength)
	h := &Handler{cfg: &config.Config{}, failedAttempts: map[string]*attemptInfo{}, gateSecret: secret}

	router := gin.New()
	router.GET("/v8/management/observability/hub", h.Middleware(), func(c *gin.Context) { c.Status(http.StatusNoContent) })
	request := func(gate string) int {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/v8/management/observability/hub", nil)
		req.RemoteAddr = "203.0.113.7:4242"
		if gate != "" {
			req.Header.Set(ManagementGateHeader, gate)
		}
		router.ServeHTTP(rec, req)
		return rec.Code
	}

	if got := request(secret); got != http.StatusNoContent {
		t.Fatalf("gated request status = %d, want %d", got, http.StatusNoContent)
	}
	for _, gate := range []string{"", secret[:len(secret)-1], secret + "x"} {
		if got := request(gate); got == http.StatusNoContent {
			t.Fatalf("gate %q was accepted", gate)
		}
	}
}

func TestGateSecretFromEnvRejectsShortSecrets(t *testing.T) {
	t.Setenv("MANAGEMENT_GATE_SECRET", "short")
	if got := gateSecretFromEnv(); got != "" {
		t.Fatalf("short secret accepted: %q", got)
	}
	long := strings.Repeat("s", minGateSecretLength)
	t.Setenv("MANAGEMENT_GATE_SECRET", " "+long+" ")
	if got := gateSecretFromEnv(); got != long {
		t.Fatalf("secret = %q, want %q", got, long)
	}
}
