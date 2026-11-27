package management

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"path/filepath"

	"github.com/gin-gonic/gin"
	log "github.com/sirupsen/logrus"
)

// agentLoginSocketName is the host helper's socket (cmd/agent-login) in the hub data
// directory, which the container mounts where its config lives.
const agentLoginSocketName = "agent-login.sock"

// ProxyAgentLogin forwards /v8/management/agents/* to the host's agent sign-in helper.
// The helper runs the host's own agent CLIs; the hub container cannot start them itself.
func (h *Handler) ProxyAgentLogin(c *gin.Context) {
	socket := filepath.Join(filepath.Dir(h.configFilePath), agentLoginSocketName)
	if _, errStat := os.Stat(socket); errStat != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "the agent sign-in helper is not running on the host (systemctl --user start cliproxy-agent-login)"})
		return
	}
	path := c.Param("path")
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme = "http"
			r.Out.URL.Host = "agent-login"
			r.Out.URL.Path = path
			r.Out.URL.RawPath = ""
			r.Out.Host = "agent-login"
			// The helper needs none of the dashboard's credentials.
			r.Out.Header.Del("Authorization")
			r.Out.Header.Del("Cookie")
			r.Out.Header.Del("X-Management-Gate")
		},
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var dialer net.Dialer
				return dialer.DialContext(ctx, "unix", socket)
			},
			DisableKeepAlives: true,
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, errProxy error) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			if errEncode := json.NewEncoder(w).Encode(gin.H{"error": "agent sign-in helper: " + errProxy.Error()}); errEncode != nil {
				log.Debugf("agent login proxy: write error: %v", errEncode)
			}
		},
	}
	proxy.ServeHTTP(c.Writer, c.Request)
}
