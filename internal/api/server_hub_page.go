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

// cleanHubSubpath validates a raw wildcard filepath and returns it relative to
// the embedded root. Traversal and invalid paths are rejected before cleaning.
func cleanHubSubpath(raw string) (string, bool) {
	if raw == "" {
		return "", true
	}
	if strings.Contains(raw, "..") ||
		strings.ContainsAny(raw, "\\\x00") ||
		strings.Contains(strings.ToLower(raw), "%2e") {
		return "", false
	}
	for _, segment := range strings.Split(raw, "/") {
		if segment == "." || segment == ".." {
			return "", false
		}
		for _, r := range segment {
			if r < 0x20 || r == 0x7f {
				return "", false
			}
		}
	}
	cleaned := strings.TrimPrefix(path.Clean("/"+raw), "/")
	if cleaned == "." {
		cleaned = ""
	}
	return cleaned, true
}

// openEmbeddedFile opens name from the embedded site, optionally resolving a
// directory to its index.html.
func openEmbeddedFile(fsys fs.FS, name string, allowDirIndex bool) (fs.File, string, error) {
	file, errOpen := fsys.Open(name)
	if errOpen != nil {
		return nil, "", errOpen
	}
	info, errStat := file.Stat()
	if errStat != nil {
		_ = file.Close()
		return nil, "", errStat
	}
	if !info.IsDir() {
		return file, name, nil
	}
	_ = file.Close()
	if !allowDirIndex {
		return nil, "", fs.ErrNotExist
	}
	name = path.Join(name, "index.html")
	file, errOpen = fsys.Open(name)
	if errOpen != nil {
		return nil, "", errOpen
	}
	info, errStat = file.Stat()
	if errStat != nil || info.IsDir() {
		_ = file.Close()
		return nil, "", fs.ErrNotExist
	}
	return file, name, nil
}

// serveEmbeddedFile serves an embedded file with the hub security headers.
func (s *Server) serveEmbeddedFile(c *gin.Context, name, cacheControl string, allowDirIndex bool) {
	file, resolvedName, errOpen := openEmbeddedFile(hubweb.FS(), name, allowDirIndex)
	if errors.Is(errOpen, fs.ErrNotExist) || errors.Is(errOpen, fs.ErrInvalid) {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	if errOpen != nil {
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}
	defer func() { _ = file.Close() }()
	content, ok := file.(io.ReadSeeker)
	if !ok {
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}

	header := c.Writer.Header()
	header.Set("Content-Security-Policy", hubPageCSP)
	header.Set("X-Content-Type-Options", "nosniff")
	contentType := mime.TypeByExtension(path.Ext(resolvedName))
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	header.Set("Content-Type", contentType)
	header.Set("Cache-Control", cacheControl)
	http.ServeContent(c.Writer, c.Request, resolvedName, time.Time{}, content)
}

// serveRoot serves the embedded public landing page when the hub is available
// and built; otherwise it keeps the JSON server-info response.
func (s *Server) serveRoot(c *gin.Context) {
	if s.hubPageAvailable() && hubweb.Built() {
		s.serveEmbeddedFile(c, "index.html", "no-store", false)
		return
	}
	if c.Request.Method == http.MethodHead {
		c.Header("Content-Type", "application/json; charset=utf-8")
		c.Status(http.StatusOK)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"message": "CLI Proxy API Server",
		"endpoints": []string{
			"POST /v1/chat/completions",
			"POST /v1/completions",
			"GET|POST /v1/spotlight",
			"GET /v1/models",
		},
	})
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
	raw := c.Param("filepath")
	rel, ok := cleanHubSubpath(raw)
	if !ok {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	if rel == "" || strings.HasSuffix(raw, "/") {
		if rel == "" {
			rel = "index.html"
		} else {
			rel = path.Join(rel, "index.html")
		}
	}
	s.serveEmbeddedFile(c, path.Join("hub", rel), "no-store", true)
}

// serveHubNextAsset serves Next.js static assets built at the app root.
func (s *Server) serveHubNextAsset(c *gin.Context) {
	if !s.hubPageAvailable() || !hubweb.Built() {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	rel, ok := cleanHubSubpath(c.Param("filepath"))
	if !ok || rel == "" {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	name := path.Join("_next", rel)
	cacheControl := "no-store"
	if strings.HasPrefix(name, "_next/static/") {
		// Build-hashed file names: safe to cache forever.
		cacheControl = "public, max-age=31536000, immutable"
	}
	s.serveEmbeddedFile(c, name, cacheControl, false)
}

// serveHubIcon serves the exported root icon.
func (s *Server) serveHubIcon(c *gin.Context) {
	if !s.hubPageAvailable() || !hubweb.Built() {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	s.serveEmbeddedFile(c, "icon.svg", "no-store", false)
}

// serveHubVersion serves the exported version manifest as a root fallback for /hub/version.json.
func (s *Server) serveHubVersion(c *gin.Context) {
	if !s.hubPageAvailable() || !hubweb.Built() {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	for _, name := range []string{"hub/version.json", "version.json"} {
		info, errStat := fs.Stat(hubweb.FS(), name)
		if errStat == nil && !info.IsDir() {
			s.serveEmbeddedFile(c, name, "no-store", false)
			return
		}
	}
	c.AbortWithStatus(http.StatusNotFound)
}
