// Command cliproxy-login signs a terminal in to a CLIProxyAPI hub.
//
// It runs the RFC 8628 device flow: opens a verification URL in the browser, waits
// for an authenticated approval on the hub dashboard, then writes the minted
// per-machine API key to ~/.config/cliproxy/api-key.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultHubURL = "https://cliproxy.risktozero.sh"
	deviceStart   = "/v1/auth/device/start"
	deviceToken   = "/v1/auth/device/token"
	pollTimeout   = 10 * time.Minute
	pollInterval  = 5 * time.Second
	keyFileName   = "api-key"
)

type startResponse struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval"`
}

type tokenResponse struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Hint  string `json:"hint"`
	Key   string `json:"key"`
	Error string `json:"error"`
}

func defaultOutputPath() string {
	configDir, errConfig := os.UserConfigDir()
	if errConfig != nil || strings.TrimSpace(configDir) == "" {
		home, errHome := os.UserHomeDir()
		if errHome != nil {
			return filepath.Join(".config", "cliproxy", keyFileName)
		}
		configDir = filepath.Join(home, ".config")
	}
	return filepath.Join(configDir, "cliproxy", keyFileName)
}

func defaultMachineName() string {
	host, errHost := os.Hostname()
	name := strings.ToLower(strings.TrimSpace(host))
	if errHost != nil || name == "" {
		return "machine"
	}
	var builder strings.Builder
	lastDash := false
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			builder.WriteRune(r)
			lastDash = false
		default:
			if !lastDash && builder.Len() > 0 {
				builder.WriteByte('-')
				lastDash = true
			}
		}
	}
	cleaned := strings.Trim(builder.String(), "-")
	if len(cleaned) > 24 {
		cleaned = strings.Trim(cleaned[:24], "-")
	}
	if cleaned == "" {
		return "machine"
	}
	return cleaned
}

func writeKeyAtomic(path, key string) error {
	dir := filepath.Dir(path)
	if errMkdir := os.MkdirAll(dir, 0o700); errMkdir != nil {
		return errMkdir
	}
	if errChmod := os.Chmod(dir, 0o700); errChmod != nil {
		return errChmod
	}
	tmp, errTemp := os.CreateTemp(dir, ".api-key-*")
	if errTemp != nil {
		return errTemp
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if errChmod := tmp.Chmod(0o600); errChmod != nil {
		cleanup()
		return errChmod
	}
	if _, errWrite := tmp.WriteString(strings.TrimSpace(key) + "\n"); errWrite != nil {
		cleanup()
		return errWrite
	}
	if errSync := tmp.Sync(); errSync != nil {
		cleanup()
		return errSync
	}
	if errClose := tmp.Close(); errClose != nil {
		_ = os.Remove(tmpPath)
		return errClose
	}
	if errRename := os.Rename(tmpPath, path); errRename != nil {
		_ = os.Remove(tmpPath)
		return errRename
	}
	return nil
}

func postJSON(client *http.Client, rawURL string, body any, out any) (int, error) {
	encoded, errMarshal := json.Marshal(body)
	if errMarshal != nil {
		return 0, errMarshal
	}
	req, errReq := http.NewRequest(http.MethodPost, rawURL, strings.NewReader(string(encoded)))
	if errReq != nil {
		return 0, errReq
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "cliproxy-login")
	resp, errDo := client.Do(req)
	if errDo != nil {
		return 0, errDo
	}
	defer func() {
		if resp.Body != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			_ = resp.Body.Close()
		}
	}()
	if errDecode := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out); errDecode != nil && !errors.Is(errDecode, io.EOF) {
		if resp.StatusCode/100 == 2 {
			return resp.StatusCode, errDecode
		}
	}
	return resp.StatusCode, nil
}

func openBrowser(rawURL string) {
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" && os.Getenv("SSH_CONNECTION") == "" {
		return
	}
	if errStart := exec.Command("xdg-open", rawURL).Start(); errStart != nil {
		// The URL is printed, so a missing opener is not fatal.
		_ = errStart
	}
}

func main() {
	hubFlag := flag.String("hub", envOrDefault("CLIPROXY_BASE_URL", defaultHubURL), "hub base URL")
	nameFlag := flag.String("name", defaultMachineName(), "machine name shown on the hub")
	outputFlag := flag.String("output", defaultOutputPath(), "where to write the API key")
	noBrowserFlag := flag.Bool("no-browser", false, "do not try to open a browser")
	flag.Parse()

	hubURL := strings.TrimRight(strings.TrimSpace(*hubFlag), "/")
	if hubURL == "" {
		fmt.Fprintln(os.Stderr, "hub URL is empty")
		os.Exit(2)
	}
	name := strings.ToLower(strings.TrimSpace(*nameFlag))
	client := &http.Client{Timeout: 30 * time.Second, Transport: http.DefaultTransport}

	var start startResponse
	status, errStart := postJSON(client, hubURL+deviceStart, map[string]string{"name": name}, &start)
	if errStart != nil {
		fmt.Fprintf(os.Stderr, "could not start device login: %v\n", errStart)
		os.Exit(1)
	}
	if status != http.StatusOK || start.DeviceCode == "" {
		fmt.Fprintf(os.Stderr, "could not start device login (HTTP %d)\n", status)
		os.Exit(1)
	}

	verifyURL := start.VerificationURIComplete
	if strings.HasPrefix(verifyURL, "/") {
		verifyURL = hubURL + verifyURL
	}
	interval := time.Duration(start.Interval) * time.Second
	if interval < pollInterval {
		interval = pollInterval
	}
	expiresIn := time.Duration(start.ExpiresIn) * time.Second
	if expiresIn <= 0 || expiresIn > pollTimeout {
		expiresIn = pollTimeout
	}

	fmt.Printf("Open this page and approve the sign-in for %s:\n\n  %s\n\n", name, verifyURL)
	fmt.Printf("Code: %s\n\n", start.UserCode)
	if !*noBrowserFlag {
		openBrowser(verifyURL)
	}

	deadline := time.Now().Add(expiresIn)
	for time.Now().Before(deadline) {
		time.Sleep(interval)
		var tok tokenResponse
		status, errPoll := postJSON(client, hubURL+deviceToken, map[string]string{"device_code": start.DeviceCode}, &tok)
		if errPoll != nil {
			fmt.Fprintf(os.Stderr, "poll failed (retrying): %v\n", errPoll)
			continue
		}
		if status == http.StatusOK && tok.Key != "" {
			if errWrite := writeKeyAtomic(*outputFlag, tok.Key); errWrite != nil {
				fmt.Fprintf(os.Stderr, "approved, but could not write %s: %v\n", *outputFlag, errWrite)
				os.Exit(1)
			}
			fmt.Printf("\nSigned in as %s. Key saved to %s\n", tok.Hint, *outputFlag)
			fmt.Println("Open a new shell (or run: source ~/.zshrc) to load CLIPROXY_API_KEY.")
			return
		}
		switch tok.Error {
		case "authorization_pending":
			continue
		case "slow_down":
			interval += 5 * time.Second
			continue
		case "access_denied":
			fmt.Fprintln(os.Stderr, "\nSign-in was denied on the hub.")
			os.Exit(1)
		case "expired_token", "invalid_grant":
			fmt.Fprintln(os.Stderr, "\nDevice code expired. Run cliproxy-login again.")
			os.Exit(1)
		default:
			fmt.Fprintf(os.Stderr, "\npoll returned HTTP %d (%s)\n", status, tok.Error)
			continue
		}
	}
	fmt.Fprintln(os.Stderr, "\nTimed out waiting for approval.")
	os.Exit(1)
}

func envOrDefault(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}
