package api

import (
	"net"
	"net/http"
	"os"
	"path/filepath"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/agentlogin"
)

// serveAgentBridge forwards /agent-bridge/v1/* to the agy bridge in the host's agent helper
// (cmd/agent-login). Only the hub itself may call it: an openai-compatibility provider
// pointed at http://127.0.0.1:8317/agent-bridge/v1 turns agy into hub models behind the
// usual client keys. Requests from anywhere else (Traefik, the host's port mapping)
// arrive from a non-loopback address and get 404.
func (s *Server) serveAgentBridge(c *gin.Context) {
	host, _, errSplit := net.SplitHostPort(c.Request.RemoteAddr)
	if ip := net.ParseIP(host); errSplit != nil || ip == nil || !ip.IsLoopback() {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	socket := filepath.Join(filepath.Dir(s.configFilePath), agentlogin.SocketName)
	if _, errStat := os.Stat(socket); errStat != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": gin.H{"message": "the agent helper is not running on the host (systemctl --user start cliproxy-agent-login)", "type": "upstream_error"}})
		return
	}
	agentlogin.Proxy(socket, "/v1"+c.Param("path")).ServeHTTP(c.Writer, c.Request)
}
