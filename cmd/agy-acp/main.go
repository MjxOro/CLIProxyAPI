// Command agy-acp is an Agent Client Protocol agent on stdio that runs agy on the hub.
//
// Point any ACP client at it in place of `agy acp`. The hub holds the Google sign-in, and
// agy uses the tools the client offers over MCP, so work happens on the client's machine.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/acptunnel"
)

const defaultBaseURL = "https://cliproxy.risktozero.sh"

func main() {
	if errRun := run(); errRun != nil {
		fmt.Fprintln(os.Stderr, "agy-acp:", errRun)
		os.Exit(1)
	}
}

func run() error {
	key, errKey := hubKey()
	if errKey != nil {
		return errKey
	}
	workspace, errWorkspace := workspaceName()
	if errWorkspace != nil {
		return errWorkspace
	}
	baseURL := os.Getenv("CLIPROXY_BASE_URL")
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	return acptunnel.RunClient(context.Background(), acptunnel.ClientConfig{
		URL:       baseURL,
		Key:       key,
		Workspace: workspace,
	}, os.Stdin, os.Stdout)
}

func hubKey() (string, error) {
	if key := strings.TrimSpace(os.Getenv("CLIPROXY_API_KEY")); key != "" {
		return key, nil
	}
	home, errHome := os.UserHomeDir()
	if errHome != nil {
		return "", errHome
	}
	data, errRead := os.ReadFile(filepath.Join(home, ".config", "cliproxy", "api-key"))
	if errRead != nil {
		return "", fmt.Errorf("no hub key in CLIPROXY_API_KEY or the key file: %w", errRead)
	}
	key := strings.TrimSpace(string(data))
	if key == "" {
		return "", errors.New("the hub key file is empty")
	}
	return key, nil
}

// workspaceName is stable per machine and directory, so a saved session can be resumed.
func workspaceName() (string, error) {
	cwd, errCwd := os.Getwd()
	if errCwd != nil {
		return "", errCwd
	}
	host, errHost := os.Hostname()
	if errHost != nil {
		return "", errHost
	}
	sum := sha256.Sum256([]byte(host + "\x00" + cwd))
	return hex.EncodeToString(sum[:8]), nil
}
