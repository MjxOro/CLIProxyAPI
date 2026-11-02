package api

import (
	_ "embed"
	"net/http"

	"github.com/gin-gonic/gin"
)

//go:embed hub_page.html
var hubPageHTML []byte

// hubPageCSP allows only the page's own inline script and style and same-origin API calls.
const hubPageCSP = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; " +
	"base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// serveHubPage serves the read-only hub dashboard. The page carries no data; it calls the
// management API with the operator's management key, so it is available exactly when the
// management API is.
func (s *Server) serveHubPage(c *gin.Context) {
	cfg := s.getConfig()
	if cfg == nil || cfg.Home.Enabled || !s.managementRoutesEnabled.Load() {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Header("Content-Security-Policy", hubPageCSP)
	c.Header("X-Content-Type-Options", "nosniff")
	c.Data(http.StatusOK, "text/html; charset=utf-8", hubPageHTML)
}
