package management

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestGoogleAIUltraOAuthProviderNormalizationAndStartFlow(t *testing.T) {
	got, err := NormalizeOAuthProvider("google-ai-ultra")
	if err != nil {
		t.Fatalf("NormalizeOAuthProvider(google-ai-ultra) error = %v", err)
	}
	if got != "google-ai-ultra" {
		t.Fatalf("NormalizeOAuthProvider(google-ai-ultra) = %q, want google-ai-ultra", got)
	}

	gin.SetMode(gin.TestMode)
	h := NewHandler(&config.Config{AuthDir: t.TempDir()}, "", nil)
	r := gin.New()
	r.GET("/v8/management/oauth/auth-url", h.StartOAuthV8)

	req := httptest.NewRequest(http.MethodGet, "/v8/management/oauth/auth-url?provider=google-ai-ultra", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("StartOAuthV8(google-ai-ultra) status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Status string `json:"status"`
		URL    string `json:"url"`
		State  string `json:"state"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body.State == "" || body.URL == "" {
		t.Fatalf("missing url/state in response: %+v", body)
	}
	defer CancelOAuthSession(body.State)

	u, err := url.Parse(body.URL)
	if err != nil {
		t.Fatalf("invalid auth URL %q: %v", body.URL, err)
	}
	q := u.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
		t.Fatalf("missing PKCE S256 challenge in %q", body.URL)
	}
	if !strings.Contains(q.Get("scope"), "generative-language.peruserquota") {
		t.Fatalf("scope missing peruserquota in %q", q.Get("scope"))
	}
	redir, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || redir.Hostname() != "127.0.0.1" || redir.Port() == "" || redir.Path != "/oauth2callback" {
		t.Fatalf("redirect_uri = %q, want http://127.0.0.1:<port>/oauth2callback", q.Get("redirect_uri"))
	}
}
