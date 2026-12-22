package hubdeploy_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type deployHarness struct {
	root       string
	hubDir     string
	binDir     string
	dockerLog  string
	srcDir     string
	wantCommit string
}

func newDeployHarness(t *testing.T, opts map[string]string) *deployHarness {
	t.Helper()
	root := t.TempDir()
	hubDir := filepath.Join(root, "deploy", "hub")
	binDir := filepath.Join(root, "bin")
	srcDir := filepath.Join(root, "src")
	if err := os.MkdirAll(filepath.Join(hubDir, ".runtime"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Copy real deploy.sh into harness.
	deploySrc := readHubFile(t, "deploy.sh")
	if err := os.WriteFile(filepath.Join(hubDir, "deploy.sh"), []byte(deploySrc), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hubDir, ".env"), []byte("HUB_DATA_DIR="+filepath.Join(root, "data")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hubDir, "allowed-emails.txt"), []byte("user@example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, unit := range []string{"cliproxy-agent-login.service", "cliproxy-agent-update@.service", "cliproxy-agent-update@.timer"} {
		if err := os.WriteFile(filepath.Join(hubDir, unit), []byte("[Unit]\nDescription=stub\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(hubDir, ".runtime", "active-slot"), []byte("blue\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	initialUpstream := "upstream cliproxy_backend {\n    zone cliproxy_backend 64k;\n    resolver 127.0.0.11 valid=5s ipv6=off;\n    server cliproxy-blue:8317 resolve;\n    keepalive 32;\n}\n"
	if err := os.WriteFile(filepath.Join(hubDir, ".runtime", "upstream.conf"), []byte(initialUpstream), 0o644); err != nil {
		t.Fatal(err)
	}

	// Minimal git repo for HUB_VERSION / HUB_COMMIT resolution.
	runGit := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", srcDir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-q")
	if err := os.WriteFile(filepath.Join(srcDir, "README.md"), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-q", "-m", "init")
	wantCommit := runGit("rev-parse", "--short", "HEAD")

	dockerLog := filepath.Join(root, "docker.log")
	standbyState := opts["standby_state"]
	if standbyState == "" {
		standbyState = "running healthy"
	}
	standbyHubStatus := opts["standby_hub_status"]
	if standbyHubStatus == "" {
		standbyHubStatus = "HTTP/1.0 200 OK"
	}
	nginxTestExit := opts["nginx_test_exit"]
	if nginxTestExit == "" {
		nginxTestExit = "0"
	}
	nginxReloadExit := opts["nginx_reload_exit"]
	if nginxReloadExit == "" {
		nginxReloadExit = "0"
	}
	edgeHealthCommit := opts["edge_health_commit"]
	if edgeHealthCommit == "" {
		edgeHealthCommit = wantCommit
	}
	edgeHubCode := opts["edge_hub_code"]
	if edgeHubCode == "" {
		edgeHubCode = "200"
	}

	dockerStub := fmt.Sprintf(`#!/usr/bin/env bash
printf '%%s\n' "$*" >>%q
case "$1" in
  ps)
    # Two writes: a reader that quits on the first match must not turn a hit into a miss.
    printf 'cliproxy-hub\n'
    sleep 0.02
    printf 'cliproxy-hub-blue\n'
    exit 0
    ;;
  inspect)
    if [[ "$*" == *"Config.Image"* ]]; then
      printf 'nginx:1.27-alpine\n'
      exit 0
    fi
    if [[ "$*" == *"State.Health"* ]]; then
      printf '%%s\n' %q
      exit 0
    fi
    exit 0
    ;;
  exec)
    if [[ "$*" == *"nginx -t"* ]]; then
      exit %s
    fi
    if [[ "$*" == *"nginx -s reload"* ]]; then
      exit %s
    fi
    if [[ "$*" == *"/healthz"* ]]; then
      printf 'HTTP/1.0 200 OK\r\n\r\n{"commit":"%s","status":"ok"}\n'
      exit 0
    fi
    if [[ "$*" == *"/hub/"* ]]; then
      printf '%%s\r\n' %q
      exit 0
    fi
    exit 0
    ;;
  image)
    exit 0
    ;;
  *)
    exit 0
    ;;
esac
`, dockerLog, standbyState, nginxTestExit, nginxReloadExit, wantCommit, standbyHubStatus)
	if err := os.WriteFile(filepath.Join(binDir, "docker"), []byte(dockerStub), 0o755); err != nil {
		t.Fatal(err)
	}

	curlStub := fmt.Sprintf(`#!/usr/bin/env bash
if [[ "$*" == *"/healthz"* ]]; then
  printf '{"commit":"%s","status":"ok"}\n'
  exit 0
fi
if [[ "$*" == *"/hub/"* ]]; then
  printf '%%s' %q
  exit 0
fi
exit 0
`, edgeHealthCommit, edgeHubCode)
	if err := os.WriteFile(filepath.Join(binDir, "curl"), []byte(curlStub), 0o755); err != nil {
		t.Fatal(err)
	}

	// Stub systemctl and go so deploy.sh stays self-contained regardless of runner PATH.
	if err := os.WriteFile(filepath.Join(binDir, "systemctl"), []byte("#!/usr/bin/env bash\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	goStub := `#!/usr/bin/env bash
if [[ $1 == build && $2 == -o && -n ${3:-} ]]; then
  printf '#!/usr/bin/env bash\nexit 0\n' >"$3"
  chmod +x "$3"
  exit 0
fi
exit 0
`
	if err := os.WriteFile(filepath.Join(binDir, "go"), []byte(goStub), 0o755); err != nil {
		t.Fatal(err)
	}

	return &deployHarness{
		root:       root,
		hubDir:     hubDir,
		binDir:     binDir,
		dockerLog:  dockerLog,
		srcDir:     srcDir,
		wantCommit: wantCommit,
	}
}

func (h *deployHarness) run(t *testing.T) (string, error) {
	t.Helper()
	cmd := exec.Command("bash", filepath.Join(h.hubDir, "deploy.sh"))
	// Deliberately omit go from PATH so only the container cutover path runs.
	cmd.Env = []string{
		"PATH=" + h.binDir + ":/usr/bin:/bin",
		"HOME=" + h.root,
		"HUB_SOURCE_DIR=" + h.srcDir,
		"HUB_HEALTH_TIMEOUT=2",
		"HUB_DISABLE_AUTODEPLOY=1",
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (h *deployHarness) readDockerLog(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(h.dockerLog)
	if err != nil {
		t.Fatalf("read docker log: %v", err)
	}
	return string(b)
}

func (h *deployHarness) readUpstream(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(h.hubDir, ".runtime", "upstream.conf"))
	if err != nil {
		t.Fatalf("read upstream.conf: %v", err)
	}
	return string(b)
}

func (h *deployHarness) readActiveSlot(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(h.hubDir, ".runtime", "active-slot"))
	if err != nil {
		t.Fatalf("read active-slot: %v", err)
	}
	return strings.TrimSpace(string(b))
}

func TestDeployNeverPoisonsCurrentOrStopsActiveOnStandbyFailure(t *testing.T) {
	h := newDeployHarness(t, map[string]string{
		"standby_state": "running unhealthy",
	})
	out, err := h.run(t)
	if err == nil {
		t.Fatalf("deploy.sh unexpectedly succeeded with unhealthy standby:\n%s", out)
	}
	log := h.readDockerLog(t)
	if strings.Contains(log, "tag cliproxy-hub:"+h.wantCommit+" cliproxy-hub:current") {
		t.Fatalf("deploy.sh poisoned cliproxy-hub:current despite standby failure:\n%s", log)
	}
	if strings.Contains(log, "stop -t 60 cliproxy-hub-blue") {
		t.Fatalf("deploy.sh stopped active slot cliproxy-hub-blue despite standby failure:\n%s", log)
	}
	if !strings.Contains(log, "rm -f cliproxy-hub-green") {
		t.Fatalf("deploy.sh did not clean up failed standby cliproxy-hub-green:\n%s", log)
	}
	if got := h.readActiveSlot(t); got != "blue" {
		t.Fatalf("active-slot = %q, want blue", got)
	}
	assertValidDynamicUpstream(t, h.readUpstream(t), "blue")
}

func TestDeployRejectsStandbyWithBrokenHubDashboard(t *testing.T) {
	h := newDeployHarness(t, map[string]string{
		"standby_hub_status": "HTTP/1.0 503 Service Unavailable",
	})
	out, err := h.run(t)
	if err == nil {
		t.Fatalf("deploy.sh unexpectedly succeeded when standby /hub/ returned 503:\n%s", out)
	}
	log := h.readDockerLog(t)
	if strings.Contains(log, "nginx -s reload") {
		t.Fatalf("deploy.sh reloaded nginx even though standby /hub/ returned 503:\n%s", log)
	}
	if strings.Contains(log, "tag cliproxy-hub:"+h.wantCommit+" cliproxy-hub:current") {
		t.Fatalf("deploy.sh tagged :current even though standby /hub/ returned 503:\n%s", log)
	}
	assertValidDynamicUpstream(t, h.readUpstream(t), "blue")
}

func TestDeployRollsBackUpstreamOnNginxValidationFailure(t *testing.T) {
	h := newDeployHarness(t, map[string]string{
		"nginx_test_exit": "1",
	})
	out, err := h.run(t)
	if err == nil {
		t.Fatalf("deploy.sh unexpectedly succeeded when nginx -t failed:\n%s", out)
	}
	log := h.readDockerLog(t)
	if strings.Contains(log, "tag cliproxy-hub:"+h.wantCommit+" cliproxy-hub:current") {
		t.Fatalf("deploy.sh tagged :current after nginx -t failure:\n%s", log)
	}
	if strings.Contains(log, "stop -t 60 cliproxy-hub-blue") {
		t.Fatalf("deploy.sh stopped active slot after nginx -t failure:\n%s", log)
	}
	if !strings.Contains(log, "rm -f cliproxy-hub-green") {
		t.Fatalf("deploy.sh failed to clean up standby after nginx -t failure:\n%s", log)
	}
	if got := h.readActiveSlot(t); got != "blue" {
		t.Fatalf("active-slot = %q, want blue", got)
	}
	assertValidDynamicUpstream(t, h.readUpstream(t), "blue")
}

func TestDeployPromotesCurrentOnlyAfterEdgeVerification(t *testing.T) {
	h := newDeployHarness(t, nil)
	out, err := h.run(t)
	if err != nil {
		t.Fatalf("deploy.sh failed on healthy cutover: %v\n%s", err, out)
	}
	log := h.readDockerLog(t)
	reloadIdx := strings.Index(log, "nginx -s reload")
	tagCurrentIdx := strings.Index(log, "tag cliproxy-hub:"+h.wantCommit+" cliproxy-hub:current")
	stopOldIdx := strings.Index(log, "stop -t 60 cliproxy-hub-blue")
	if reloadIdx < 0 || tagCurrentIdx < 0 || stopOldIdx < 0 {
		t.Fatalf("expected reload, tag :current, and drain old slot in log:\n%s", log)
	}
	if tagCurrentIdx < reloadIdx {
		t.Fatalf("cliproxy-hub:current was tagged BEFORE nginx cutover:\n%s", log)
	}
	if stopOldIdx < tagCurrentIdx {
		t.Fatalf("old slot stopped before :current was promoted:\n%s", log)
	}
	if got := h.readActiveSlot(t); got != "green" {
		t.Fatalf("active-slot = %q, want green", got)
	}
	assertValidDynamicUpstream(t, h.readUpstream(t), "green")
}

func TestAutoDeployEnforcesCIGateForTimerAndFromCI(t *testing.T) {
	cases := []struct {
		name       string
		ghOutput   string
		ghExit     int
		extraArgs  []string
		wantExit   int
		wantDeploy bool
	}{
		{name: "timer_ci_in_progress", ghOutput: "in_progress ", wantExit: 0, wantDeploy: false},
		{name: "timer_ci_failed", ghOutput: "completed failure", wantExit: 0, wantDeploy: false},
		{name: "timer_ci_cancelled", ghOutput: "completed cancelled", wantExit: 0, wantDeploy: false},
		{name: "timer_ci_missing", ghOutput: "", wantExit: 0, wantDeploy: false},
		{name: "timer_gh_error", ghExit: 1, wantExit: 1, wantDeploy: false},
		{name: "from_ci_blocks_failed_ci", ghOutput: "completed failure", extraArgs: []string{"--from-ci"}, wantExit: 1, wantDeploy: false},
		{name: "from_ci_blocks_pending_ci", ghOutput: "in_progress ", extraArgs: []string{"--from-ci"}, wantExit: 1, wantDeploy: false},
		{name: "timer_deploys_on_ci_success", ghOutput: "completed success", wantExit: 0, wantDeploy: true},
		{name: "from_ci_deploys_on_ci_success", ghOutput: "completed success", extraArgs: []string{"--from-ci"}, wantExit: 0, wantDeploy: true},
		{name: "force_bypasses_ci_gate", ghOutput: "completed failure", extraArgs: []string{"--force"}, wantExit: 0, wantDeploy: true},
	}

	autoSrc := readHubFile(t, "auto-deploy.sh")

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			repo := filepath.Join(root, "repo")
			origin := filepath.Join(root, "origin.git")
			hubDir := filepath.Join(repo, "deploy", "hub")
			binDir := filepath.Join(root, "bin")
			stateDir := filepath.Join(root, "state")
			deployMarker := filepath.Join(root, "deployed.marker")

			for _, d := range []string{hubDir, binDir, stateDir} {
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}

			gitRun := func(dir string, args ...string) string {
				cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
				cmd.Env = append(os.Environ(),
					"GIT_AUTHOR_NAME=test",
					"GIT_AUTHOR_EMAIL=test@example.com",
					"GIT_COMMITTER_NAME=test",
					"GIT_COMMITTER_EMAIL=test@example.com",
				)
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("git -C %s %v: %v\n%s", dir, args, err, out)
				}
				return strings.TrimSpace(string(out))
			}

			if out, err := exec.Command("git", "init", "--bare", "-q", origin).CombinedOutput(); err != nil {
				t.Fatalf("git init --bare: %v\n%s", err, out)
			}
			gitRun(repo, "init", "-q", "-b", "main")
			gitRun(repo, "remote", "add", "origin", origin)
			if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("hello\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			gitRun(repo, "add", "README.md")
			gitRun(repo, "commit", "-q", "-m", "init")
			gitRun(repo, "push", "-q", "origin", "main")

			if err := os.WriteFile(filepath.Join(hubDir, "auto-deploy.sh"), []byte(autoSrc), 0o755); err != nil {
				t.Fatal(err)
			}
			deployStub := fmt.Sprintf("#!/usr/bin/env bash\nprintf 'ok\\n' >%q\n", deployMarker)
			if err := os.WriteFile(filepath.Join(hubDir, "deploy.sh"), []byte(deployStub), 0o755); err != nil {
				t.Fatal(err)
			}

			ghStub := fmt.Sprintf("#!/usr/bin/env bash\nprintf '%%s\\n' %q\nexit %d\n", tc.ghOutput, tc.ghExit)
			if err := os.WriteFile(filepath.Join(binDir, "gh"), []byte(ghStub), 0o755); err != nil {
				t.Fatal(err)
			}

			args := append([]string{filepath.Join(hubDir, "auto-deploy.sh"), "--branch", "main"}, tc.extraArgs...)
			cmd := exec.Command("bash", args...)
			cmd.Env = []string{
				"PATH=" + binDir + ":/usr/bin:/bin",
				"HOME=" + root,
				"XDG_STATE_HOME=" + stateDir,
				"HUB_GH_REPO=MjxOro/CLIProxyAPI",
			}
			out, err := cmd.CombinedOutput()
			exitCode := 0
			if err != nil {
				if ee, ok := err.(*exec.ExitError); ok {
					exitCode = ee.ExitCode()
				} else {
					t.Fatalf("run auto-deploy.sh: %v", err)
				}
			}
			if exitCode != tc.wantExit {
				t.Fatalf("exitCode = %d, want %d\noutput:\n%s", exitCode, tc.wantExit, out)
			}
			_, markerErr := os.Stat(deployMarker)
			deployed := markerErr == nil
			if deployed != tc.wantDeploy {
				t.Fatalf("deployed = %v, want %v\noutput:\n%s", deployed, tc.wantDeploy, out)
			}
		})
	}
}
