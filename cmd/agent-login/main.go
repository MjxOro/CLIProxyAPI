// Command agent-login runs on the hub host as a user service. The hub container cannot
// start host programs, so this helper does it for the hub over a unix socket in the hub
// data directory (mounted in the container as /data):
//
//   - /agy, /agy/login, /agy/code: sign the host's Antigravity CLI (agy) in from the
//     dashboard (forwarded from /v8/management/agents/*).
//   - /v1/models, /v1/chat/completions: an OpenAI-compatible API answered by agy with all
//     tools denied (forwarded from the hub's loopback-only /agent-bridge/v1/*).
//
// Usage:
//
//	agent-login [--socket ~/.cli-proxy-api/agent-login.sock] [--agy ~/.local/bin/agy]
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/agentbridge"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/agentlogin"
	log "github.com/sirupsen/logrus"
)

func main() {
	home, errHome := os.UserHomeDir()
	if errHome != nil {
		log.Errorf("agent login: %v", errHome)
		os.Exit(1)
	}
	socket := flag.String("socket", filepath.Join(home, ".cli-proxy-api", "agent-login.sock"), "unix socket the hub reaches this helper on")
	agy := flag.String("agy", filepath.Join(home, ".local", "bin", "agy"), "Antigravity CLI binary")
	script := flag.String("script", "script", "util-linux script(1), which gives agy a terminal")
	workspace := flag.String("agy-workspace", filepath.Join(home, ".local", "state", "cliproxy-agent-login", "agy-workspace"), "empty directory agy answers bridge requests in")
	flag.Parse()

	scriptPath, errScript := exec.LookPath(*script)
	if errScript != nil {
		log.Errorf("agent login: %v (install util-linux)", errScript)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	service := agentlogin.New(agentlogin.Config{Agy: *agy, Script: scriptPath})
	defer service.Close()
	bridge, errBridge := agentbridge.New(agentbridge.Config{Agy: *agy, Workspace: *workspace})
	if errBridge != nil {
		log.Errorf("agent login: %v", errBridge)
		os.Exit(1)
	}
	mux := http.NewServeMux()
	mux.Handle("/v1/", bridge.Handler())
	mux.Handle("/", service.Handler())
	if errServe := serve(ctx, *socket, mux); errServe != nil {
		log.Errorf("agent login: %v", errServe)
		os.Exit(1)
	}
}

func serve(ctx context.Context, socket string, handler http.Handler) error {
	if info, errStat := os.Lstat(socket); errStat == nil {
		if info.Mode()&fs.ModeSocket == 0 {
			return fmt.Errorf("%s exists and is not a socket", socket)
		}
		if errRemove := os.Remove(socket); errRemove != nil {
			return fmt.Errorf("remove stale socket: %w", errRemove)
		}
	}
	listener, errListen := net.Listen("unix", socket)
	if errListen != nil {
		return fmt.Errorf("listen on %s: %w", socket, errListen)
	}
	// Only the hub's user (the container runs as the same user) may drive sign-ins.
	if errChmod := os.Chmod(socket, 0o600); errChmod != nil {
		if errClose := listener.Close(); errClose != nil {
			log.Debugf("agent login: close listener: %v", errClose)
		}
		return fmt.Errorf("restrict %s: %w", socket, errChmod)
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if errShutdown := server.Shutdown(shutdownCtx); errShutdown != nil {
			log.Debugf("agent login: shutdown: %v", errShutdown)
		}
	}()
	log.Infof("agent login: listening on %s", socket)
	if errServe := server.Serve(listener); errServe != nil && !errors.Is(errServe, http.ErrServerClosed) {
		return errServe
	}
	return nil
}
