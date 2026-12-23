package acptunnel

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// ClientConfig locates the hub endpoint.
type ClientConfig struct {
	// URL is the hub base URL, for example https://hub.example.com.
	URL string
	// Key is the hub API key.
	Key string
	// Workspace names the agent's working directory on the hub.
	Workspace string
}

// client is a local ACP agent on stdio whose real agent runs behind the hub.
type client struct {
	link   *Link
	cwd    string
	tunnel string

	outMu sync.Mutex
	out   io.Writer

	routeMu sync.Mutex
	routes  []*url.URL
}

// RunClient speaks ACP on in and out until either side ends the session. The MCP servers
// the ACP client offers must listen on this machine's loopback; the agent reaches them
// through the tunnel.
func RunClient(ctx context.Context, cfg ClientConfig, in io.Reader, out io.Writer) error {
	endpoint, errURL := url.Parse(strings.TrimRight(cfg.URL, "/") + "/v1/agy/acp")
	if errURL != nil {
		return fmt.Errorf("hub URL: %w", errURL)
	}
	switch endpoint.Scheme {
	case "https":
		endpoint.Scheme = "wss"
	case "http":
		endpoint.Scheme = "ws"
	default:
		return fmt.Errorf("hub URL must start with http:// or https://")
	}
	endpoint.RawQuery = url.Values{"workspace": {cfg.Workspace}}.Encode()

	ws, response, errDial := websocket.DefaultDialer.DialContext(ctx, endpoint.String(), http.Header{
		"Authorization": {"Bearer " + cfg.Key},
	})
	if errDial != nil {
		return dialError(errDial, response)
	}
	c := &client{
		link:   New(ws, true),
		cwd:    response.Header.Get(HeaderCwd),
		tunnel: response.Header.Get(HeaderTunnel),
		out:    out,
	}
	defer c.link.Close()
	if c.cwd == "" || c.tunnel == "" {
		return errors.New("the hub did not describe the agy session; update the hub")
	}

	server := &http.Server{Handler: http.HandlerFunc(c.serveMCP), ReadHeaderTimeout: 30 * time.Second}
	defer func() { _ = server.Close() }()
	go func() { _ = server.Serve(c.link.Listener()) }()

	inputDone := make(chan error, 1)
	go func() {
		errInput := c.forwardInput(in)
		inputDone <- errInput
		c.link.CloseWith(websocket.CloseNormalClosure, "")
	}()
	errRun := c.link.Run(c.write)
	select {
	case errInput := <-inputDone:
		return errInput
	default:
	}
	var closed *websocket.CloseError
	if errors.As(errRun, &closed) && closed.Text != "" {
		return errors.New(closed.Text)
	}
	return fmt.Errorf("hub connection ended: %w", errRun)
}

func dialError(errDial error, response *http.Response) error {
	if response == nil {
		return fmt.Errorf("connect to the hub: %w", errDial)
	}
	// gorilla keeps the start of a rejected handshake's body for the caller.
	body, _ := io.ReadAll(response.Body)
	return fmt.Errorf("connect to the hub: %s: %s", response.Status, bytes.TrimSpace(body))
}

func (c *client) write(message []byte) error {
	c.outMu.Lock()
	defer c.outMu.Unlock()
	_, errWrite := c.out.Write(append(message, '\n'))
	return errWrite
}

func (c *client) forwardInput(in io.Reader) error {
	reader := bufio.NewReader(in)
	for {
		line, errRead := reader.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 {
			if errForward := c.forward(line); errForward != nil {
				return errForward
			}
		}
		if errors.Is(errRead, io.EOF) {
			return nil
		}
		if errRead != nil {
			return errRead
		}
	}
}

// forward sends one message, pointing session setup at the hub's directory and tunnel.
func (c *client) forward(line []byte) error {
	var head struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if errDecode := json.Unmarshal(line, &head); errDecode != nil {
		return fmt.Errorf("read ACP message: %w", errDecode)
	}
	switch head.Method {
	case "session/new", "session/load", "session/resume", "session/fork":
		rewritten, errRewrite := c.rewriteSession(line)
		if errRewrite != nil {
			reply, errEncode := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      head.ID,
				"error":   map[string]any{"code": -32602, "message": errRewrite.Error()},
			})
			if errEncode != nil {
				return errEncode
			}
			return c.write(reply)
		}
		line = rewritten
	}
	return c.link.Send(line)
}

func (c *client) rewriteSession(line []byte) ([]byte, error) {
	var message, params map[string]json.RawMessage
	if errDecode := json.Unmarshal(line, &message); errDecode != nil {
		return nil, errDecode
	}
	if errDecode := json.Unmarshal(message["params"], &params); errDecode != nil {
		return nil, fmt.Errorf("session params: %w", errDecode)
	}
	var servers []map[string]json.RawMessage
	if raw := params["mcpServers"]; len(raw) > 0 {
		if errDecode := json.Unmarshal(raw, &servers); errDecode != nil {
			return nil, fmt.Errorf("mcpServers: %w", errDecode)
		}
	}
	for _, server := range servers {
		var address string
		if errDecode := json.Unmarshal(server["url"], &address); errDecode != nil {
			return nil, errors.New("only HTTP MCP servers work through the hub")
		}
		routed, errRoute := c.route(address)
		if errRoute != nil {
			return nil, errRoute
		}
		server["url"] = mustJSON(routed)
	}
	if servers != nil {
		params["mcpServers"] = mustJSON(servers)
	}
	params["cwd"] = mustJSON(c.cwd)
	// These name directories on this machine, which the agent cannot open.
	delete(params, "additionalDirectories")
	message["params"] = mustJSON(params)
	return mustJSON(message), nil
}

// route maps a loopback URL to the tunnel. Only origins registered here are reachable.
func (c *client) route(address string) (string, error) {
	target, errParse := url.Parse(address)
	if errParse != nil {
		return "", fmt.Errorf("MCP server URL: %w", errParse)
	}
	host := target.Hostname()
	if ip := net.ParseIP(host); target.Scheme != "http" || (host != "localhost" && (ip == nil || !ip.IsLoopback())) {
		return "", fmt.Errorf("MCP server %s is not on this machine's loopback", target.Host)
	}
	c.routeMu.Lock()
	defer c.routeMu.Unlock()
	index := -1
	for i, known := range c.routes {
		if known.Host == target.Host {
			index = i
		}
	}
	if index < 0 {
		index = len(c.routes)
		c.routes = append(c.routes, &url.URL{Scheme: "http", Host: target.Host})
	}
	return c.tunnel + "/" + strconv.Itoa(index) + target.RequestURI(), nil
}

func (c *client) serveMCP(w http.ResponseWriter, r *http.Request) {
	prefix, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	index, errIndex := strconv.Atoi(prefix)
	c.routeMu.Lock()
	var target *url.URL
	if errIndex == nil && index >= 0 && index < len(c.routes) {
		target = c.routes[index]
	}
	c.routeMu.Unlock()
	if target == nil {
		http.NotFound(w, r)
		return
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL.Path = strings.TrimPrefix(p.In.URL.Path, "/"+prefix)
			p.Out.URL.RawPath = ""
			p.SetURL(target)
		},
		// MCP streams results as server-sent events.
		FlushInterval: -1,
	}
	proxy.ServeHTTP(w, r)
}

// mustJSON encodes values built from already decoded JSON, which cannot fail.
func mustJSON(value any) json.RawMessage {
	data, errEncode := json.Marshal(value)
	if errEncode != nil {
		panic(errEncode)
	}
	return data
}
