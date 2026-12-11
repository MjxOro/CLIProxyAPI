package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/api/hubweb"
)

func TestHubDashboardRoutes(t *testing.T) {
	server := newTestServer(t)
	server.managementRoutesEnabled.Store(true)

	for _, old := range []string{"/hub.html", "/hub"} {
		rec := httptest.NewRecorder()
		server.engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, old, nil))
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != hubBasePath {
			t.Fatalf("GET %s = %d -> %q, want a redirect to %s", old, rec.Code, rec.Header().Get("Location"), hubBasePath)
		}
	}

	rec := httptest.NewRecorder()
	server.engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/hub/", nil))
	if !hubweb.Built() {
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("GET /hub/ without a build = %d, want 503", rec.Code)
		}
		return
	}
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Content-Security-Policy") != hubPageCSP {
		t.Fatalf("GET /hub/ = %d, headers %v", rec.Code, rec.Header())
	}
	rec = httptest.NewRecorder()
	server.engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/hub/../config.yaml", nil))
	if rec.Code == http.StatusOK {
		t.Fatal("path traversal served a file")
	}

	server.managementRoutesEnabled.Store(false)
	rec = httptest.NewRecorder()
	server.engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/hub/", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /hub/ with management off = %d, want 404", rec.Code)
	}
}
