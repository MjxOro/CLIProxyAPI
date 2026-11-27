package api

import (
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/api/hubweb"
)

// hubBasePath is where the dashboard (web/hub, a Next.js static export) is served.
const hubBasePath = "/hub/"

// hubPageCSP allows the export's own scripts (including Next's inline bootstrap), styles,
// fonts and images, and same-origin API calls; nothing is loaded from elsewhere.
const hubPageCSP = "default-src 'none'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data:; font-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// hubPageAvailable reports whether the dashboard may be served: exactly when the
// management API it calls is available. The pages carry no data themselves.
func (s *Server) hubPageAvailable() bool {
	cfg := s.getConfig()
	return cfg != nil && !cfg.Home.Enabled && s.managementRoutesEnabled.Load()
}

// redirectToHub sends the old /hub.html address and the bare /hub to the dashboard.
func (s *Server) redirectToHub(c *gin.Context) {
	if !s.hubPageAvailable() {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	c.Redirect(http.StatusFound, hubBasePath)
}

// serveHubPage serves the embedded dashboard files under /hub/.
func (s *Server) serveHubPage(c *gin.Context) {
	if !s.hubPageAvailable() {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	if !hubweb.Built() {
		c.String(http.StatusServiceUnavailable, "The hub dashboard was not built into this binary: run `bun install && bun run build` in web/hub, then rebuild.")
		return
	}
	name := strings.TrimPrefix(path.Clean("/"+c.Param("filepath")), "/")
	if name == "" || strings.HasSuffix(c.Param("filepath"), "/") {
		name = path.Join(name, "index.html")
	}
	file, errOpen := hubweb.FS().Open(name)
	if errors.Is(errOpen, fs.ErrNotExist) {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	if errOpen != nil {
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}
	defer func() { _ = file.Close() }()
	info, errStat := file.Stat()
	if errStat != nil || info.IsDir() {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	content, ok := file.(io.ReadSeeker)
	if !ok {
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}

	header := c.Writer.Header()
	header.Set("Content-Security-Policy", hubPageCSP)
	header.Set("X-Content-Type-Options", "nosniff")
	if contentType := mime.TypeByExtension(path.Ext(name)); contentType != "" {
		header.Set("Content-Type", contentType)
	}
	if strings.HasPrefix(name, "_next/static/") {
		// Build-hashed file names: safe to cache forever.
		header.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		header.Set("Cache-Control", "no-store")
	}
	http.ServeContent(c.Writer, c.Request, name, time.Time{}, content)
}
