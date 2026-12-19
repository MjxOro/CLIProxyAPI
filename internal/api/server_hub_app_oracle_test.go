package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/api/hubweb"
	"gopkg.in/yaml.v3"
)

var nextStaticAssetRe = regexp.MustCompile(`/_next/static/[^"'\s<>\\]+`)

func TestHubAppOracle_RootAndDashboardRoutes(t *testing.T) {
	server := newTestServer(t)
	server.managementRoutesEnabled.Store(true)

	if !hubweb.Built() {
		t.Fatal("hubweb.Built() = false; run `bun run build` in web/hub so internal/api/hubweb/dist contains the exported multi-route app")
	}

	// 1. Public landing page at /
	rootRec := httptest.NewRecorder()
	server.engine.ServeHTTP(rootRec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rootRec.Code != http.StatusOK {
		t.Fatalf("GET / = %d, want 200", rootRec.Code)
	}
	if ct := rootRec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("GET / Content-Type = %q, want text/html (landing page, not JSON)", ct)
	}
	if cc := rootRec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("GET / Cache-Control = %q, want no-store", cc)
	}
	if csp := rootRec.Header().Get("Content-Security-Policy"); csp != hubPageCSP {
		t.Fatalf("GET / Content-Security-Policy = %q, want %q", csp, hubPageCSP)
	}
	if xcto := rootRec.Header().Get("X-Content-Type-Options"); xcto != "nosniff" {
		t.Fatalf("GET / X-Content-Type-Options = %q, want nosniff", xcto)
	}
	rootBody := rootRec.Body.String()
	if !strings.Contains(rootBody, "/hub") {
		t.Fatalf("GET / landing page HTML does not link to /hub")
	}

	// 2. Legacy /hub.html and bare /hub redirects preserved
	for _, old := range []string{"/hub.html", "/hub"} {
		rec := httptest.NewRecorder()
		server.engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, old, nil))
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != hubBasePath {
			t.Fatalf("GET %s = %d -> %q, want 302 -> %s", old, rec.Code, rec.Header().Get("Location"), hubBasePath)
		}
	}

	// 3. Dashboard multi-route App Router pages under /hub/*
	dashboardRoutes := []string{
		"/hub/",
		"/hub/subscriptions/",
		"/hub/usage/",
		"/hub/keys/",
		"/hub/rejected/",
	}
	var hubOverviewBody string
	for _, route := range dashboardRoutes {
		rec := httptest.NewRecorder()
		server.engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, route, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", route, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Fatalf("GET %s Content-Type = %q, want text/html", route, ct)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("GET %s Cache-Control = %q, want no-store", route, cc)
		}
		if csp := rec.Header().Get("Content-Security-Policy"); csp != hubPageCSP {
			t.Fatalf("GET %s Content-Security-Policy = %q, want %q", route, csp, hubPageCSP)
		}
		if route == "/hub/" {
			hubOverviewBody = rec.Body.String()
		}
	}
	if rootBody == hubOverviewBody {
		t.Fatal("GET / and GET /hub/ returned identical HTML; / must serve the public landing page distinct from the /hub/ dashboard")
	}

	// Non-trailing-slash dashboard routes must resolve (200 or redirect to trailing slash), never 404.
	for _, route := range []string{"/hub/subscriptions", "/hub/usage", "/hub/keys", "/hub/rejected"} {
		rec := httptest.NewRecorder()
		server.engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, route, nil))
		if rec.Code != http.StatusOK && rec.Code != http.StatusMovedPermanently && rec.Code != http.StatusFound {
			t.Fatalf("GET %s = %d, want 200 or redirect", route, rec.Code)
		}
	}

	// 4. Next.js static assets under /_next/static/* must be served at root (no /hub basePath) with immutable cache.
	assetMatch := nextStaticAssetRe.FindString(rootBody)
	if assetMatch == "" {
		assetMatch = nextStaticAssetRe.FindString(hubOverviewBody)
	}
	if assetMatch == "" {
		t.Fatal("no /_next/static/... asset reference found in exported / or /hub/ HTML")
	}
	assetRec := httptest.NewRecorder()
	server.engine.ServeHTTP(assetRec, httptest.NewRequest(http.MethodGet, assetMatch, nil))
	if assetRec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200", assetMatch, assetRec.Code)
	}
	if cc := assetRec.Header().Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
		t.Fatalf("GET %s Cache-Control = %q, want immutable", assetMatch, cc)
	}
	if xcto := assetRec.Header().Get("X-Content-Type-Options"); xcto != "nosniff" {
		t.Fatalf("GET %s X-Content-Type-Options = %q, want nosniff", assetMatch, xcto)
	}

	// 5. Deployed version.json must be reachable at /hub/version.json (or /version.json) with no-store.
	verRec := httptest.NewRecorder()
	server.engine.ServeHTTP(verRec, httptest.NewRequest(http.MethodGet, "/hub/version.json", nil))
	if verRec.Code != http.StatusOK {
		verRec = httptest.NewRecorder()
		server.engine.ServeHTTP(verRec, httptest.NewRequest(http.MethodGet, "/version.json", nil))
	}
	if verRec.Code != http.StatusOK {
		t.Fatalf("GET /hub/version.json and /version.json both failed (last status=%d)", verRec.Code)
	}
	var ver struct {
		Build string `json:"build"`
	}
	if err := json.Unmarshal(verRec.Body.Bytes(), &ver); err != nil || ver.Build == "" {
		t.Fatalf("version.json invalid payload: %q (err=%v)", verRec.Body.String(), err)
	}
	if cc := verRec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("version.json Cache-Control = %q, want no-store", cc)
	}

	// 6. Management disabled: / falls back to JSON server info, /hub/* and /_next/* return 404.
	server.managementRoutesEnabled.Store(false)
	fallbackRec := httptest.NewRecorder()
	server.engine.ServeHTTP(fallbackRec, httptest.NewRequest(http.MethodGet, "/", nil))
	if fallbackRec.Code != http.StatusOK {
		t.Fatalf("GET / with management off = %d, want 200 JSON fallback", fallbackRec.Code)
	}
	if ct := fallbackRec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("GET / with management off Content-Type = %q, want application/json", ct)
	}
	for _, blocked := range []string{"/hub/", "/hub/usage/", "/hub.html", "/hub", assetMatch} {
		rec := httptest.NewRecorder()
		server.engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, blocked, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s with management off = %d, want 404", blocked, rec.Code)
		}
	}
}

func TestHubAppOracle_PathTraversalAndSecurity(t *testing.T) {
	server := newTestServer(t)
	server.managementRoutesEnabled.Store(true)

	traversals := []string{
		"/hub/../index.html",
		"/hub/../config.yaml",
		"/hub/%2e%2e/index.html",
		"/_next/../index.html",
		"/_next/../hub/index.html",
		"/_next/../../etc/passwd",
		"/hub/does-not-exist/",
	}
	for _, target := range traversals {
		rec := httptest.NewRecorder()
		server.engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code == http.StatusOK {
			t.Fatalf("security violation: GET %s returned 200 OK", target)
		}
	}
}

func TestHubAppOracle_ConcurrentAccessRace(t *testing.T) {
	server := newTestServer(t)
	server.managementRoutesEnabled.Store(true)
	if !hubweb.Built() {
		t.Fatal("hubweb.Built() = false")
	}

	paths := []string{"/", "/hub/", "/hub/subscriptions/", "/hub/usage/", "/hub/keys/", "/hub/rejected/"}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				p := paths[(id+j)%len(paths)]
				rec := httptest.NewRecorder()
				server.engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
				if rec.Code != http.StatusOK {
					t.Errorf("concurrent GET %s = %d, want 200", p, rec.Code)
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestHubAppOracle_TraefikRouteTemplate(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "deploy", "hub", "traefik-route.yml"))
	if err != nil {
		t.Fatalf("read deploy/hub/traefik-route.yml: %v", err)
	}
	var cfg struct {
		HTTP struct {
			Routers map[string]struct {
				Rule        string   `yaml:"rule"`
				Priority    int      `yaml:"priority"`
				Middlewares []string `yaml:"middlewares"`
				Service     string   `yaml:"service"`
			} `yaml:"routers"`
			Middlewares map[string]map[string]any `yaml:"middlewares"`
		} `yaml:"http"`
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("parse deploy/hub/traefik-route.yml: %v", err)
	}

	if _, hasOldRedirect := cfg.HTTP.Middlewares["cliproxy-home-redirect"]; hasOldRedirect {
		t.Fatal("traefik-route.yml still defines cliproxy-home-redirect; / must serve the public landing page instead of redirecting to /hub.html")
	}

	uiRouter, ok := cfg.HTTP.Routers["cliproxy-ui"]
	if !ok {
		t.Fatal("traefik-route.yml missing cliproxy-ui router")
	}
	if uiRouter.Service != "cliproxy-auth" {
		t.Fatalf("cliproxy-ui service = %q, want cliproxy-auth (oauth2-proxy)", uiRouter.Service)
	}
	if !containsString(uiRouter.Middlewares, "cliproxy-add-gate") {
		t.Fatalf("cliproxy-ui middlewares = %v, must include cliproxy-add-gate", uiRouter.Middlewares)
	}

	// Find public landing/assets router: must match Path(`/`) and /_next/, go to cliproxy-api, strip gate, and beat cliproxy-ui priority.
	foundPublicLanding := false
	for name, r := range cfg.HTTP.Routers {
		if strings.Contains(r.Rule, "Path(`/`)") {
			foundPublicLanding = true
			if r.Service != "cliproxy-api" {
				t.Fatalf("public router %q routes to %q, want cliproxy-api (public, bypassing oauth2-proxy)", name, r.Service)
			}
			if r.Priority <= uiRouter.Priority {
				t.Fatalf("public router %q priority = %d, must exceed cliproxy-ui priority (%d)", name, r.Priority, uiRouter.Priority)
			}
			if containsString(r.Middlewares, "cliproxy-add-gate") {
				t.Fatalf("security violation: public router %q includes cliproxy-add-gate", name)
			}
			if !containsString(r.Middlewares, "cliproxy-strip-gate") {
				t.Fatalf("security violation: public router %q must include cliproxy-strip-gate", name)
			}
			if !strings.Contains(r.Rule, "/_next/") && !strings.Contains(r.Rule, "/_next/static/") {
				t.Fatalf("public router %q rule %q must also allow public Next.js static assets (/_next/static/ or /_next/)", name, r.Rule)
			}
			if strings.Contains(r.Rule, "/hub") || strings.Contains(r.Rule, "/v8/management") {
				t.Fatalf("security violation: public router %q rule %q must not expose /hub or /v8/management publicly", name, r.Rule)
			}
		}
	}
	if !foundPublicLanding {
		t.Fatal("traefik-route.yml missing public router matching Path(`/`) for the landing page")
	}
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}
