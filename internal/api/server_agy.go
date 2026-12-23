package api

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/agentlogin"
)

var agySessionIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// registerAgyRoutes exposes the allowlisted /v1/agy terminal-agent bridge behind API-key auth.
// Google OAuth login endpoints (/agy/login, /agy/code) stay strictly on /v8/management/agents/*.
func (s *Server) registerAgyRoutes(v1 *gin.RouterGroup) {
	v1.GET("/agy", s.proxyAgyStatic("/agy/info"))
	v1.GET("/agy/models", s.proxyAgyStatic("/agy/models"))
	v1.GET("/agy/acp", s.proxyAgyStatic("/agy/acp"))
	v1.GET("/agy/sessions", s.proxyAgyStatic("/agy/sessions"))
	v1.POST("/agy/sessions", s.proxyAgyStatic("/agy/sessions"))
	v1.GET("/agy/sessions/:id", s.proxyAgySession(""))
	v1.DELETE("/agy/sessions/:id", s.proxyAgySession(""))
	v1.POST("/agy/sessions/:id/turns", s.proxyAgySession("/turns"))
	v1.POST("/agy/sessions/:id/cancel", s.proxyAgySession("/cancel"))
	v1.PUT("/agy/sessions/:id/workspace", s.proxyAgySession("/workspace"))
	v1.GET("/agy/sessions/:id/diff", s.proxyAgySession("/diff"))
	v1.GET("/agy/sessions/:id/files/*filepath", s.proxyAgySessionFile)
}

func (s *Server) agySocketPath() string {
	return filepath.Join(filepath.Dir(s.configFilePath), agentlogin.SocketName)
}

func (s *Server) forwardToAgyHelper(c *gin.Context, targetPath string) {
	socket := s.agySocketPath()
	if _, errStat := os.Stat(socket); errStat != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"error": "the host agy helper is not running (systemctl --user start cliproxy-agent-login)",
		})
		return
	}
	agentlogin.Proxy(socket, targetPath).ServeHTTP(c.Writer, c.Request)
}

func (s *Server) proxyAgyStatic(targetPath string) gin.HandlerFunc {
	return func(c *gin.Context) {
		s.forwardToAgyHelper(c, targetPath)
	}
}

func (s *Server) proxyAgySession(suffix string) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.Param("id")
		if !agySessionIDRe.MatchString(id) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid session id"})
			return
		}
		s.forwardToAgyHelper(c, "/agy/sessions/"+id+suffix)
	}
}

func (s *Server) proxyAgySessionFile(c *gin.Context) {
	id := c.Param("id")
	if !agySessionIDRe.MatchString(id) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid session id"})
		return
	}
	rel := strings.TrimPrefix(c.Param("filepath"), "/")
	if rel == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "file path is required"})
		return
	}
	s.forwardToAgyHelper(c, "/agy/sessions/"+id+"/files/"+rel)
}
