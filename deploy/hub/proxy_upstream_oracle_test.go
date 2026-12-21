package hubdeploy_test

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
)

func stripNginxComments(src string) string {
	var out strings.Builder
	for _, line := range strings.Split(src, "\n") {
		if idx := strings.IndexByte(line, '#'); idx >= 0 {
			line = line[:idx]
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return out.String()
}

func readHubFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(b)
}

func extractWriteUpstream(t *testing.T, deployScript string) string {
	t.Helper()
	lines := strings.Split(deployScript, "\n")
	var out []string
	inFn := false
	heredocDelim := ""
	for _, line := range lines {
		if !inFn {
			if strings.HasPrefix(line, "write_upstream() {") {
				inFn = true
				out = append(out, line)
			}
			continue
		}
		out = append(out, line)
		if heredocDelim != "" {
			if strings.TrimSpace(line) == heredocDelim {
				heredocDelim = ""
			}
			continue
		}
		if m := regexp.MustCompile(`<<-?\s*['"]?([A-Za-z_][A-Za-z0-9_]*)['"]?`).FindStringSubmatch(line); m != nil {
			heredocDelim = m[1]
			continue
		}
		if line == "}" {
			return strings.Join(out, "\n") + "\n"
		}
	}
	t.Fatalf("write_upstream() function not found or unterminated in deploy.sh")
	return ""
}

func runWriteUpstream(t *testing.T, fn, runtimeDir, slot string) string {
	t.Helper()
	script := fmt.Sprintf("set -euo pipefail\nruntime_dir=%q\n%s\nwrite_upstream %q\n", runtimeDir, fn, slot)
	cmd := exec.Command("bash", "-c", script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("write_upstream %q failed: %v\n%s", slot, err, out)
	}
	b, err := os.ReadFile(filepath.Join(runtimeDir, "upstream.conf"))
	if err != nil {
		t.Fatalf("read generated upstream.conf for %q: %v", slot, err)
	}
	return string(b)
}

func assertValidDynamicUpstream(t *testing.T, conf, slot string) {
	t.Helper()
	cleaned := stripNginxComments(conf)

	if !regexp.MustCompile(`(?m)^\s*upstream\s+cliproxy_backend\s*\{`).MatchString(cleaned) {
		t.Fatalf("upstream.conf missing `upstream cliproxy_backend {` block:\n%s", conf)
	}
	zoneRe := regexp.MustCompile(`(?m)^\s*zone\s+cliproxy_backend\s+\d+[kKmM]\s*;`)
	zoneLoc := zoneRe.FindStringIndex(cleaned)
	if zoneLoc == nil {
		t.Fatalf("upstream.conf for slot %q missing shared memory `zone cliproxy_backend <size>;` required by nginx resolve:\n%s", slot, conf)
	}
	serverPattern := fmt.Sprintf(`(?m)^\s*server\s+cliproxy-%s:8317\b[^;\n]*\bresolve\b[^;\n]*;`, regexp.QuoteMeta(slot))
	serverRe := regexp.MustCompile(serverPattern)
	serverLoc := serverRe.FindStringIndex(cleaned)
	if serverLoc == nil {
		t.Fatalf("upstream.conf for slot %q missing dynamic `server cliproxy-%s:8317 resolve;`:\n%s", slot, slot, conf)
	}
	if zoneLoc[0] > serverLoc[0] {
		t.Fatalf("`zone cliproxy_backend` must appear before `server cliproxy-%s:8317 resolve;`:\n%s", slot, conf)
	}
	if !regexp.MustCompile(`(?m)^\s*keepalive\s+32\s*;`).MatchString(cleaned) {
		t.Fatalf("upstream.conf for slot %q must preserve `keepalive 32;`:\n%s", slot, conf)
	}
	if regexp.MustCompile(`\b(?:172\.(?:1[6-9]|2[0-9]|3[01])|10\.\d+|192\.168)\.\d+\.\d+\b`).MatchString(cleaned) {
		t.Fatalf("upstream.conf must not hardcode private container IPs:\n%s", conf)
	}
}

func TestEffectiveProxyHasDynamicDNSResolver(t *testing.T) {
	proxyConf := stripNginxComments(readHubFile(t, "proxy.conf"))
	fn := extractWriteUpstream(t, readHubFile(t, "deploy.sh"))
	upstreamConf := stripNginxComments(runWriteUpstream(t, fn, t.TempDir(), "blue"))

	includeRe := regexp.MustCompile(`(?m)^\s*include\s+/etc/nginx/upstream/upstream\.conf\s*;`)
	includeLoc := includeRe.FindStringIndex(proxyConf)
	if includeLoc == nil {
		t.Fatalf("proxy.conf missing `include /etc/nginx/upstream/upstream.conf;`:\n%s", proxyConf)
	}

	resolverRe := regexp.MustCompile(`(?m)^\s*resolver\s+127\.0\.0\.11\b[^;\n]*;`)
	var resolverLine string
	if loc := resolverRe.FindStringIndex(proxyConf); loc != nil {
		if loc[0] > includeLoc[0] {
			t.Fatalf("resolver in proxy.conf must appear before `include /etc/nginx/upstream/upstream.conf;`")
		}
		if serverLoc := regexp.MustCompile(`(?m)^\s*server\s*\{`).FindStringIndex(proxyConf); serverLoc != nil && loc[0] > serverLoc[0] {
			t.Fatalf("resolver in proxy.conf must be at http scope before `server {`, not inside server/location")
		}
		resolverLine = proxyConf[loc[0]:loc[1]]
	} else if loc := resolverRe.FindStringIndex(upstreamConf); loc != nil {
		serverLoc := regexp.MustCompile(`(?m)^\s*server\s+cliproxy-blue:8317\b`).FindStringIndex(upstreamConf)
		if serverLoc != nil && loc[0] > serverLoc[0] {
			t.Fatalf("resolver in upstream.conf must appear before `server cliproxy-blue:8317 resolve;`")
		}
		resolverLine = upstreamConf[loc[0]:loc[1]]
	} else {
		t.Fatalf("neither proxy.conf (http scope) nor upstream.conf (upstream scope) configures Docker embedded DNS `resolver 127.0.0.11 valid=5s ipv6=off;`")
	}

	if !regexp.MustCompile(`\bvalid=[1-5]s\b`).MatchString(resolverLine) {
		t.Fatalf("resolver directive must re-resolve within <=5s (e.g. valid=5s per deploy/hub/README.md), got: %q", resolverLine)
	}
	if !regexp.MustCompile(`\bipv6=off\b`).MatchString(resolverLine) {
		t.Fatalf("resolver directive must disable IPv6 lookups (ipv6=off) for IPv4-only Docker bridge nets, got: %q", resolverLine)
	}
}

func TestProxyConfigSecurityAndStreamingInvariants(t *testing.T) {
	proxyConf := stripNginxComments(readHubFile(t, "proxy.conf"))

	required := []string{
		`proxy_pass\s+http://cliproxy_backend\s*;`,
		`proxy_http_version\s+1\.1\s*;`,
		`proxy_set_header\s+Host\s+\$http_host\s*;`,
		`proxy_set_header\s+X-Real-IP\s+\$remote_addr\s*;`,
		`proxy_set_header\s+X-Forwarded-For\s+\$proxy_add_x_forwarded_for\s*;`,
		`proxy_set_header\s+X-Forwarded-Proto\s+\$scheme\s*;`,
		`proxy_set_header\s+Upgrade\s+\$http_upgrade\s*;`,
		`proxy_set_header\s+Connection\s+\$connection_upgrade\s*;`,
		`proxy_buffering\s+off\s*;`,
		`proxy_request_buffering\s+off\s*;`,
		`proxy_connect_timeout\s+5s\s*;`,
	}
	for _, pat := range required {
		if !regexp.MustCompile(pat).MatchString(proxyConf) {
			t.Errorf("proxy.conf missing required directive matching /%s/", pat)
		}
	}

	if regexp.MustCompile(`(?i)proxy_set_header\s+X-Management-Gate\b`).MatchString(proxyConf) {
		t.Fatal("security invariant violated: proxy.conf must never inject X-Management-Gate")
	}
	if regexp.MustCompile(`\b(?:172\.(?:1[6-9]|2[0-9]|3[01])|10\.\d+|192\.168)\.\d+\.\d+\b`).MatchString(proxyConf) {
		t.Fatal("proxy.conf must not hardcode private container IPs")
	}
	if !regexp.MustCompile(`(?m)^\s*listen\s+8317\s*;`).MatchString(proxyConf) {
		t.Fatal("proxy.conf must keep `listen 8317;`")
	}
}

func TestWriteUpstreamUsesZoneAndResolve(t *testing.T) {
	fn := extractWriteUpstream(t, readHubFile(t, "deploy.sh"))
	for _, slot := range []string{"blue", "green"} {
		t.Run(slot, func(t *testing.T) {
			conf := runWriteUpstream(t, fn, t.TempDir(), slot)
			assertValidDynamicUpstream(t, conf, slot)
		})
	}
}

func TestWriteUpstreamAtomicSwapUnderConcurrency(t *testing.T) {
	fn := extractWriteUpstream(t, readHubFile(t, "deploy.sh"))
	runtimeDir := t.TempDir()

	// Seed with a valid blue upstream before concurrent readers start.
	seed := runWriteUpstream(t, fn, runtimeDir, "blue")
	assertValidDynamicUpstream(t, seed, "blue")

	const (
		swaps   = 12
		readers = 6
	)
	done := make(chan struct{})
	errCh := make(chan error, readers)
	var wg sync.WaitGroup

	upstreamPath := filepath.Join(runtimeDir, "upstream.conf")
	for range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-done:
					return
				default:
					b, err := os.ReadFile(upstreamPath)
					if err != nil {
						errCh <- fmt.Errorf("read upstream.conf: %w", err)
						return
					}
					text := string(b)
					if !strings.Contains(text, "upstream cliproxy_backend {") ||
						!strings.Contains(text, "zone cliproxy_backend ") ||
						!strings.Contains(text, "resolve;") ||
						!strings.Contains(text, "keepalive 32;") ||
						!(strings.Contains(text, "cliproxy-blue:8317") || strings.Contains(text, "cliproxy-green:8317")) {
						errCh <- fmt.Errorf("observed partial or invalid upstream.conf: %q", text)
						return
					}
				}
			}
		}()
	}

	for i := range swaps {
		slot := "blue"
		if i%2 == 0 {
			slot = "green"
		}
		conf := runWriteUpstream(t, fn, runtimeDir, slot)
		assertValidDynamicUpstream(t, conf, slot)
	}
	close(done)
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(runtimeDir, "upstream.conf.tmp")); !os.IsNotExist(err) {
		t.Fatalf("leftover upstream.conf.tmp after writes: err=%v", err)
	}
}

func TestProxyAndUpstreamPassNginxConfigCheck(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker not available; skipping nginx -t validation")
	}
	stateOut, err := exec.Command("docker", "inspect", "-f", "{{.State.Running}}", "cliproxy-hub").Output()
	if err != nil || strings.TrimSpace(string(stateOut)) != "true" {
		t.Skip("cliproxy-hub container not running; skipping nginx -t validation")
	}

	proxyConf := readHubFile(t, "proxy.conf")
	fn := extractWriteUpstream(t, readHubFile(t, "deploy.sh"))
	upstreamConf := runWriteUpstream(t, fn, t.TempDir(), "blue")
	assertValidDynamicUpstream(t, upstreamConf, "blue")

	// Inline the generated upstream.conf in place of the container mount path so nginx -t
	// validates the candidate repository files without touching live container state.
	combined := strings.Replace(proxyConf, "include /etc/nginx/upstream/upstream.conf;", upstreamConf, 1)
	combined = strings.Replace(combined, "listen 8317;", "listen 18317;", 1)
	wrapped := "events {}\nhttp {\n" + combined + "\n}\n"

	cmd := exec.Command("docker", "exec", "-i", "cliproxy-hub", "sh", "-c",
		`f=$(mktemp /tmp/cpa-oracle-XXXXXX) && trap 'rm -f "$f"' EXIT && cat >"$f" && nginx -t -c "$f"`)
	cmd.Stdin = bytes.NewBufferString(wrapped)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("nginx -t rejected combined proxy.conf + upstream.conf: %v\n%s", err, out)
	}
}

func TestLiveRuntimeUpstreamHasDynamicResolve(t *testing.T) {
	livePath := filepath.Join(".runtime", "upstream.conf")
	b, err := os.ReadFile(livePath)
	if os.IsNotExist(err) {
		t.Skip("deploy/hub/.runtime/upstream.conf not present (CI/non-host checkout)")
	}
	if err != nil {
		t.Fatalf("read %s: %v", livePath, err)
	}

	slot := "blue"
	if sb, errSlot := os.ReadFile(filepath.Join(".runtime", "active-slot")); errSlot == nil {
		if s := strings.TrimSpace(string(sb)); s == "blue" || s == "green" {
			slot = s
		}
	}

	liveConf := string(b)
	assertValidDynamicUpstream(t, liveConf, slot)

	proxyConf := stripNginxComments(readHubFile(t, "proxy.conf"))
	cleanedLive := stripNginxComments(liveConf)
	resolverRe := regexp.MustCompile(`(?m)^\s*resolver\s+127\.0\.0\.11\b[^;\n]*;`)
	hasValidResolver := func(cfg string) bool {
		loc := resolverRe.FindStringIndex(cfg)
		if loc == nil {
			return false
		}
		line := cfg[loc[0]:loc[1]]
		return regexp.MustCompile(`\bvalid=[1-5]s\b`).MatchString(line) &&
			regexp.MustCompile(`\bipv6=off\b`).MatchString(line)
	}
	if !hasValidResolver(proxyConf) && !hasValidResolver(cleanedLive) {
		t.Fatalf("live runtime %s (and proxy.conf) lacks `resolver 127.0.0.11 valid=5s ipv6=off;`; reload nginx after regenerating upstream.conf:\n%s", livePath, liveConf)
	}
}
