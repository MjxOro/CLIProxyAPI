package management

import (
	"net/http"
	"os"
	"path/filepath"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/agentlogin"
)

// ProxyAgentLogin forwards /v8/management/agents/* to the host's agent helper
// (cmd/agent-login), which runs the host's own agent CLIs; the hub container cannot.
func (h *Handler) ProxyAgentLogin(c *gin.Context) {
	socket := filepath.Join(filepath.Dir(h.configFilePath), agentlogin.SocketName)
	if _, errStat := os.Stat(socket); errStat != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "the agent helper is not running on the host (systemctl --user start cliproxy-agent-login)"})
		return
	}
	agentlogin.Proxy(socket, c.Param("path")).ServeHTTP(c.Writer, c.Request)
}
