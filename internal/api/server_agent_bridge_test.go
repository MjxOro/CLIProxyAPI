package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The agy bridge spends the hub owner's Google account and has no client-key check of
// its own, so only the hub itself (loopback) may reach it.
func TestAgentBridgeOnlyServesLoopback(t *testing.T) {
	server := newTestServer(t)
	for remote, want := range map[string]int{
		"172.26.0.1:51000": http.StatusNotFound, // host port mapping
		"172.20.0.5:40000": http.StatusNotFound, // Traefik on the edge network
		"[::1]:40000":      http.StatusServiceUnavailable,
		"127.0.0.1:40000":  http.StatusServiceUnavailable, // allowed; no helper socket in the test
	} {
		req := httptest.NewRequest(http.MethodPost, "/agent-bridge/v1/chat/completions", strings.NewReader(`{}`))
		req.RemoteAddr = remote
		req.Header.Set("X-Forwarded-For", "127.0.0.1")
		rec := httptest.NewRecorder()
		server.engine.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("from %s: status %d, want %d", remote, rec.Code, want)
		}
	}
}
