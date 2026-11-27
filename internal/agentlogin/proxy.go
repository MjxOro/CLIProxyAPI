package agentlogin

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httputil"

	log "github.com/sirupsen/logrus"
)

// SocketName is the helper's unix socket (cmd/agent-login) in the hub data directory,
// which the hub container mounts next to its config.
const SocketName = "agent-login.sock"

// Proxy forwards a request to the helper on socket, at path. Credentials meant for the
// hub (Authorization, cookies, the management gate) are not passed on.
func Proxy(socket, path string) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme = "http"
			r.Out.URL.Host = "agent-login"
			r.Out.URL.Path = path
			r.Out.URL.RawPath = ""
			r.Out.Host = "agent-login"
			r.Out.Header.Del("Authorization")
			r.Out.Header.Del("Cookie")
			r.Out.Header.Del("X-Management-Gate")
		},
		Transport: transport(socket),
		// Stream answers through as they arrive.
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, errProxy error) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			body := map[string]any{"error": map[string]string{"message": "agent helper on the host: " + errProxy.Error(), "type": "upstream_error"}}
			if errEncode := json.NewEncoder(w).Encode(body); errEncode != nil {
				log.Debugf("agent helper proxy: write error: %v", errEncode)
			}
		},
	}
}

// Client returns an HTTP client that reaches the helper on socket; use any http://agent-login URL.
func Client(socket string) *http.Client {
	return &http.Client{Transport: transport(socket)}
}

func transport(socket string) *http.Transport {
	return &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", socket)
		},
		DisableKeepAlives: true,
	}
}
