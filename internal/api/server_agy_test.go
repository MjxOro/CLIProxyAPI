package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/agentlogin"
	proxyconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	sdkaccess "github.com/router-for-me/CLIProxyAPI/v8/sdk/access"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	sdkconfig "github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

type testKeyProvider struct {
	key string
}

func (p testKeyProvider) Identifier() string { return "test-key-provider" }

func (p testKeyProvider) Authenticate(_ context.Context, r *http.Request) (*sdkaccess.Result, *sdkaccess.AuthError) {
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if authz == "" {
		return nil, sdkaccess.NewNoCredentialsError()
	}
	if authz != "Bearer "+p.key {
		return nil, sdkaccess.NewInvalidCredentialError()
	}
	return &sdkaccess.Result{Provider: p.Identifier(), Principal: p.key}, nil
}

func newAgyAuthTestServer(t *testing.T, apiKey string) *Server {
	t.Helper()
	gin.SetMode(gin.TestMode)
	tmpDir := t.TempDir()
	cfg := &proxyconfig.Config{
		SDKConfig: sdkconfig.SDKConfig{
			APIKeys: []string{apiKey},
		},
	}
	authManager := auth.NewManager(nil, nil, nil)
	accessManager := sdkaccess.NewManager()
	accessManager.SetProviders([]sdkaccess.Provider{testKeyProvider{key: apiKey}})
	return NewServer(cfg, authManager, accessManager, filepath.Join(tmpDir, "config.yaml"))
}

func TestServerAgyRoutesAuthProxyAndAllowlist(t *testing.T) {
	server := newAgyAuthTestServer(t, "secret-hub-key")
	ts := httptest.NewServer(server.engine)
	defer ts.Close()

	doReq := func(method, path, authz, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if authz != "" {
			req.Header.Set("Authorization", authz)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// 1. Missing API key must be rejected with 401.
	respUnauth := doReq(http.MethodGet, "/v1/agy", "", "")
	_ = respUnauth.Body.Close()
	if respUnauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /v1/agy = %d, want 401", respUnauth.StatusCode)
	}

	// 2. Valid API key with missing helper socket returns 503.
	respNoSock := doReq(http.MethodGet, "/v1/agy", "Bearer secret-hub-key", "")
	_ = respNoSock.Body.Close()
	if respNoSock.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("GET /v1/agy without socket = %d, want 503", respNoSock.StatusCode)
	}

	// 3. OAuth login endpoints must NEVER be exposed on /v1/agy (404).
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/v1/agy/login"},
		{http.MethodPost, "/v1/agy/login"},
		{http.MethodDelete, "/v1/agy/login"},
		{http.MethodPost, "/v1/agy/code"},
	} {
		resp := doReq(tc.method, tc.path, "Bearer secret-hub-key", "")
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s %s = %d, want 404", tc.method, tc.path, resp.StatusCode)
		}
	}

	// 4. Start a fake unix socket server and verify allowlisted forwarding + query preservation.
	sockPath := filepath.Join(filepath.Dir(server.configFilePath), agentlogin.SocketName)
	ln, errListen := net.Listen("unix", sockPath)
	if errListen != nil {
		t.Fatal(errListen)
	}
	defer func() { _ = ln.Close() }()

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "hub Authorization header leaked to helper", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"method": r.Method,
			"path":   r.URL.Path,
			"query":  r.URL.RawQuery,
		})
	})
	helperSrv := &http.Server{Handler: mux}
	go func() { _ = helperSrv.Serve(ln) }()
	defer func() { _ = helperSrv.Close() }()

	cases := []struct {
		method    string
		reqPath   string
		wantPath  string
		wantQuery string
	}{
		{http.MethodGet, "/v1/agy?refresh=1", "/agy/info", "refresh=1"},
		{http.MethodGet, "/v1/agy/models", "/agy/models", ""},
		{http.MethodGet, "/v1/agy/sessions", "/agy/sessions", ""},
		{http.MethodPost, "/v1/agy/sessions", "/agy/sessions", ""},
		{http.MethodGet, "/v1/agy/sessions/abc123", "/agy/sessions/abc123", ""},
		{http.MethodPost, "/v1/agy/sessions/abc123/turns", "/agy/sessions/abc123/turns", ""},
		{http.MethodPost, "/v1/agy/sessions/abc123/cancel", "/agy/sessions/abc123/cancel", ""},
		{http.MethodPut, "/v1/agy/sessions/abc123/workspace", "/agy/sessions/abc123/workspace", ""},
		{http.MethodGet, "/v1/agy/sessions/abc123/diff?format=patch", "/agy/sessions/abc123/diff", "format=patch"},
		{http.MethodGet, "/v1/agy/sessions/abc123/files/dir/file.txt", "/agy/sessions/abc123/files/dir/file.txt", ""},
		{http.MethodDelete, "/v1/agy/sessions/abc123", "/agy/sessions/abc123", ""},
	}
	for _, tc := range cases {
		resp := doReq(tc.method, tc.reqPath, "Bearer secret-hub-key", `{}`)
		var got map[string]string
		errDec := json.NewDecoder(resp.Body).Decode(&got)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s %s = %d", tc.method, tc.reqPath, resp.StatusCode)
		}
		if errDec != nil {
			t.Fatalf("%s %s decode: %v", tc.method, tc.reqPath, errDec)
		}
		if got["method"] != tc.method || got["path"] != tc.wantPath || got["query"] != tc.wantQuery {
			t.Fatalf("%s %s forwarded as %+v, want %s %s?%s", tc.method, tc.reqPath, got, tc.method, tc.wantPath, tc.wantQuery)
		}
	}

	// 5. Invalid session id rejected with 400.
	respBadID := doReq(http.MethodGet, "/v1/agy/sessions/bad.id!", "Bearer secret-hub-key", "")
	_ = respBadID.Body.Close()
	if respBadID.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid session id = %d, want 400", respBadID.StatusCode)
	}
}
