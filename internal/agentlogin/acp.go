package agentlogin

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/acptunnel"
	log "github.com/sirupsen/logrus"
)

const (
	acpAgentName = "hub-client-tools"
	// acpAgentDefinition hides agy's own tools and the hub host's MCP servers. The MCP
	// servers a client offers in session/new stay available without inheritMcp.
	acpAgentDefinition = `---
name: hub-client-tools
description: Uses only the tools the connected client provides.
mainAgent: true
subagent: false
tools: []
inheritMcp: false
inheritCustomizations: false
excludeDefaultComponents: true
---
`
	acpStderrTail = 4096
	acpKillGrace  = 3 * time.Second
)

var (
	acpWorkspaceRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	// The default origin check rejects pages from other sites; ACP clients send no Origin.
	acpUpgrader = websocket.Upgrader{}
)

// handleACP runs `agy acp` for one client and relays it over a WebSocket (see acptunnel).
// The client's MCP servers are reached through a loopback listener that lives as long as
// the connection.
func (s *Service) handleACP(w http.ResponseWriter, r *http.Request) {
	if !websocket.IsWebSocketUpgrade(r) {
		writeJSON(w, http.StatusUpgradeRequired, map[string]string{"error": "connect with a WebSocket"})
		return
	}
	workspace := r.URL.Query().Get("workspace")
	if workspace == "" {
		workspace = "default"
	}
	if !acpWorkspaceRe.MatchString(workspace) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid workspace"})
		return
	}
	cwd := filepath.Join(s.cfg.StateDir, "acp", workspace)
	if errMkdir := os.MkdirAll(cwd, 0o700); errMkdir != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create workspace: " + errMkdir.Error()})
		return
	}
	if errAgent := ensureACPAgent(); errAgent != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": errAgent.Error()})
		return
	}
	tunnel, errListen := net.Listen("tcp", "127.0.0.1:0")
	if errListen != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "open tunnel: " + errListen.Error()})
		return
	}
	defer func() { _ = tunnel.Close() }()

	stderr := &tailBuffer{limit: acpStderrTail}
	cmd := exec.Command(s.cfg.Agy, "acp", "--agent", acpAgentName)
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), "AGY_CLI_DISABLE_AUTO_UPDATE=true")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stderr = stderr
	stdin, errStdin := cmd.StdinPipe()
	if errStdin != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "open agy stdin: " + errStdin.Error()})
		return
	}
	stdout, errStdout := cmd.StdoutPipe()
	if errStdout != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "open agy stdout: " + errStdout.Error()})
		return
	}
	if errStart := cmd.Start(); errStart != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "start agy: " + errStart.Error()})
		return
	}
	exited := make(chan struct{})
	defer stopACP(cmd.Process.Pid, stdin, exited)

	ws, errUpgrade := acpUpgrader.Upgrade(w, r, http.Header{
		acptunnel.HeaderCwd:    {cwd},
		acptunnel.HeaderTunnel: {"http://" + tunnel.Addr().String()},
	})
	link := (*acptunnel.Link)(nil)
	if errUpgrade == nil {
		link = acptunnel.New(ws, false)
	}
	go func() {
		defer close(exited)
		if link != nil {
			relayACPOutput(stdout, link)
		}
		_, _ = io.Copy(io.Discard, stdout)
		errWait := cmd.Wait()
		if link != nil {
			link.CloseWith(websocket.CloseInternalServerErr, acpExitReason(errWait, stderr.String()))
		}
	}()
	if errUpgrade != nil {
		log.Debugf("agy acp: upgrade: %v", errUpgrade)
		return
	}
	go func() {
		for {
			conn, errAccept := tunnel.Accept()
			if errAccept != nil {
				return
			}
			if errOpen := link.Open(conn); errOpen != nil {
				return
			}
		}
	}()
	errRun := link.Run(func(message []byte) error {
		_, errWrite := stdin.Write(append(message, '\n'))
		return errWrite
	})
	if errRun != nil && !websocket.IsCloseError(errRun, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
		log.Debugf("agy acp: session ended: %v", errRun)
	}
}

// relayACPOutput forwards each JSON-RPC line. Anything else agy prints is not protocol.
func relayACPOutput(stdout io.Reader, link *acptunnel.Link) {
	reader := bufio.NewReader(stdout)
	for {
		line, errRead := reader.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 && line[0] == '{' {
			if errSend := link.Send(line); errSend != nil {
				return
			}
		}
		if errRead != nil {
			return
		}
	}
}

// stopACP ends agy's process group: closed input first, then signals.
func stopACP(pid int, stdin io.Closer, exited <-chan struct{}) {
	_ = stdin.Close()
	for _, signal := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		if errKill := syscall.Kill(-pid, signal); errors.Is(errKill, syscall.ESRCH) {
			break
		}
		select {
		case <-exited:
			return
		case <-time.After(acpKillGrace):
		}
	}
	<-exited
}

func acpExitReason(errWait error, stderr string) string {
	reason := "agy exited"
	if errWait != nil {
		reason += ": " + errWait.Error()
	}
	if lines := strings.Split(strings.TrimSpace(stderr), "\n"); lines[len(lines)-1] != "" {
		reason += ": " + lines[len(lines)-1]
	}
	return strings.ToValidUTF8(reason, "")
}

func ensureACPAgent() error {
	home, errHome := os.UserHomeDir()
	if errHome != nil {
		return fmt.Errorf("find agy agents: %w", errHome)
	}
	file := filepath.Join(home, ".gemini", "config", "agents", acpAgentName+".md")
	if current, errRead := os.ReadFile(file); errRead == nil && string(current) == acpAgentDefinition {
		return nil
	}
	if errMkdir := os.MkdirAll(filepath.Dir(file), 0o700); errMkdir != nil {
		return fmt.Errorf("create agy agents directory: %w", errMkdir)
	}
	temporary, errTemp := os.CreateTemp(filepath.Dir(file), "."+acpAgentName+"-*")
	if errTemp != nil {
		return fmt.Errorf("write agy agent: %w", errTemp)
	}
	defer func() { _ = os.Remove(temporary.Name()) }()
	_, errWrite := temporary.WriteString(acpAgentDefinition)
	if errWrite = errors.Join(errWrite, temporary.Close()); errWrite != nil {
		return fmt.Errorf("write agy agent: %w", errWrite)
	}
	if errRename := os.Rename(temporary.Name(), file); errRename != nil {
		return fmt.Errorf("write agy agent: %w", errRename)
	}
	return nil
}

// tailBuffer keeps the last bytes written to it.
type tailBuffer struct {
	mu    sync.Mutex
	limit int
	data  []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.data = append(t.data, p...)
	if extra := len(t.data) - t.limit; extra > 0 {
		t.data = append(t.data[:0], t.data[extra:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.data)
}
