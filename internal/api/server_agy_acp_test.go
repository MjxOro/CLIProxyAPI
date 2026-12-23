package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/acptunnel"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/agentlogin"
)

const fakeACPAgentEnv = "FAKE_ACP_AGENT"

// TestFakeACPAgent is not a test: the fake agy below re-runs this binary as an ACP agent
// that calls the MCP server named in session/new and answers with its response.
func TestFakeACPAgent(t *testing.T) {
	if os.Getenv(fakeACPAgentEnv) == "" {
		t.Skip("helper process")
	}
	input := bufio.NewScanner(os.Stdin)
	input.Buffer(nil, 4<<20)
	for input.Scan() {
		var message struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Cwd        string `json:"cwd"`
				MCPServers []struct {
					URL string `json:"url"`
				} `json:"mcpServers"`
			} `json:"params"`
		}
		if errDecode := json.Unmarshal(input.Bytes(), &message); errDecode != nil {
			fmt.Fprintln(os.Stderr, errDecode)
			os.Exit(1)
		}
		if message.Method == "crash" {
			fmt.Fprintln(os.Stderr, "agent crashed on purpose")
			os.Exit(3)
		}
		answer := message.Params.Cwd
		for _, server := range message.Params.MCPServers {
			response, errPost := http.Post(server.URL, "text/plain", strings.NewReader("from-agent"))
			if errPost != nil {
				fmt.Fprintln(os.Stderr, errPost)
				os.Exit(1)
			}
			body, _ := io.ReadAll(response.Body)
			_ = response.Body.Close()
			answer += "|" + string(body)
		}
		reply, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": message.ID, "result": answer})
		fmt.Printf("%s\n", reply)
	}
	os.Exit(0)
}

// newACPTestHub serves the public API in front of the host helper, as in production.
func newACPTestHub(t *testing.T) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	server := newAgyAuthTestServer(t, "secret-hub-key")
	// Unix socket paths are limited to about 100 bytes, which t.TempDir can exceed.
	dir, errDir := os.MkdirTemp("", "acp")
	if errDir != nil {
		t.Fatal(errDir)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	server.configFilePath = filepath.Join(dir, "config.yaml")

	agy := filepath.Join(dir, "agy")
	script := fmt.Sprintf("#!/bin/sh\n%s=1 exec %q -test.run='^TestFakeACPAgent$'\n", fakeACPAgentEnv, os.Args[0])
	if errWrite := os.WriteFile(agy, []byte(script), 0o755); errWrite != nil {
		t.Fatal(errWrite)
	}
	service := agentlogin.New(agentlogin.Config{Agy: agy, Script: "/bin/sh", StateDir: filepath.Join(dir, "state")})
	t.Cleanup(service.Close)
	listener, errListen := net.Listen("unix", server.agySocketPath())
	if errListen != nil {
		t.Fatal(errListen)
	}
	helper := &http.Server{Handler: service.Handler()}
	go func() { _ = helper.Serve(listener) }()
	t.Cleanup(func() { _ = helper.Close() })

	hub := httptest.NewServer(server.engine)
	t.Cleanup(hub.Close)
	return hub.URL
}

type acpTestClient struct {
	in     *io.PipeWriter
	out    *bufio.Reader
	result chan error
}

func startACPClient(t *testing.T, hubURL, key string) *acpTestClient {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	inReader, inWriter := io.Pipe()
	outReader, outWriter := io.Pipe()
	c := &acpTestClient{in: inWriter, out: bufio.NewReader(outReader), result: make(chan error, 1)}
	go func() {
		errRun := acptunnel.RunClient(ctx, acptunnel.ClientConfig{URL: hubURL, Key: key, Workspace: "ws"}, inReader, outWriter)
		_ = outWriter.CloseWithError(io.EOF)
		c.result <- errRun
	}()
	t.Cleanup(func() { _ = inWriter.Close() })
	return c
}

func (c *acpTestClient) call(t *testing.T, id int, method string, params any) string {
	t.Helper()
	line, errEncode := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if errEncode != nil {
		t.Fatal(errEncode)
	}
	if _, errWrite := c.in.Write(append(line, '\n')); errWrite != nil {
		t.Fatal(errWrite)
	}
	reply, errRead := c.out.ReadString('\n')
	if errRead != nil {
		t.Fatalf("read reply: %v", errRead)
	}
	return reply
}

func (c *acpTestClient) wait(t *testing.T) error {
	t.Helper()
	select {
	case errRun := <-c.result:
		return errRun
	case <-time.After(15 * time.Second):
		t.Fatal("client did not stop")
		return nil
	}
}

func TestAgyACPUsesClientTools(t *testing.T) {
	hubURL := newACPTestHub(t)
	large := strings.Repeat("x", 1<<20)
	tools := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_, _ = fmt.Fprintf(w, "%s:%s:%s", r.URL.Path, body, large)
	}))
	defer tools.Close()

	c := startACPClient(t, hubURL, "secret-hub-key")
	for id := 1; id <= 3; id++ {
		reply := c.call(t, id, "session/new", map[string]any{
			"cwd":        "/client/project",
			"mcpServers": []any{map[string]any{"type": "http", "name": "omp", "url": tools.URL + "/mcp", "headers": []any{}}},
		})
		if !strings.Contains(reply, "|/mcp:from-agent:"+large+`"`) {
			t.Fatalf("reply %d does not carry the client's tool result (%d bytes)", id, len(reply))
		}
		if strings.Contains(reply, "/client/project") || !strings.Contains(reply, "/acp/ws|") {
			t.Fatalf("the agent must run in its hub workspace: %.200s", reply)
		}
	}
	_ = c.in.Close()
	if errRun := c.wait(t); errRun != nil {
		t.Fatalf("closing input must end the session cleanly: %v", errRun)
	}
}

func TestAgyACPRefusesServersOutsideTheClient(t *testing.T) {
	c := startACPClient(t, newACPTestHub(t), "secret-hub-key")
	for _, address := range []string{"http://192.168.1.1/mcp", "http://example.com/mcp", "https://127.0.0.1/mcp"} {
		reply := c.call(t, 1, "session/new", map[string]any{"mcpServers": []any{map[string]any{"url": address}}})
		if !strings.Contains(reply, "loopback") || !strings.Contains(reply, `"error"`) {
			t.Fatalf("%s: reply = %s, want an error", address, reply)
		}
	}
}

func TestAgyACPReportsCrashAndBadKey(t *testing.T) {
	hubURL := newACPTestHub(t)
	c := startACPClient(t, hubURL, "secret-hub-key")
	if _, errWrite := c.in.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"crash"}` + "\n")); errWrite != nil {
		t.Fatal(errWrite)
	}
	if errRun := c.wait(t); errRun == nil || !strings.Contains(errRun.Error(), "agent crashed on purpose") {
		t.Fatalf("crash error = %v", errRun)
	}
	if errRun := startACPClient(t, hubURL, "wrong").wait(t); errRun == nil || !strings.Contains(errRun.Error(), "401") {
		t.Fatalf("bad key error = %v", errRun)
	}
}
