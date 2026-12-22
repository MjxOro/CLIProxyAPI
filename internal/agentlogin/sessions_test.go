package agentlogin

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const fakeSessionAgy = `#!/bin/sh
set -eu
if [ "${1:-}" = "models" ]; then
  printf 'Fetching available models...\n'
  printf 'gemini-4-hydrogen-low\tGemini 4 Hydrogen (Low)\n'
  printf 'gemini-4-hydrogen-high\tGemini 4 Hydrogen (High)\n'
  printf 'gemini-4-hydrogen-xhigh\tGemini 4 Hydrogen (XHigh)\n'
  printf 'gemini-4-carbon-low\tGemini 4 Carbon (Low)\n'
  printf 'gemini-4-carbon-high\tGemini 4 Carbon (High)\n'
  exit 0
fi

model=""
effort=""
conv=""
prompt=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --model) model="$2"; shift 2 ;;
    --effort) effort="$2"; shift 2 ;;
    --conversation) conv="$2"; shift 2 ;;
    --mode|--output-format) shift 2 ;;
    --dangerously-skip-permissions) shift ;;
    -p) prompt="$2"; shift 2 ;;
    *) shift ;;
  esac
done

case "$prompt" in
  SLEEP*)
    sleep 30
    exit 0
    ;;
  EDIT_FILE*)
    printf 'updated content\n' > hello.txt
    printf 'brand new\n' > added.txt
    ;;
esac

if [ -z "$conv" ]; then
  conv="conv-1111"
  step_idx=1
  step_in=1000
  step_out=10
  step_cache=0
  cum_in=1000
  cum_out=10
  cum_cache=0
  reply="TURN1:${model}:${effort}:${prompt}"
else
  step_idx=3
  step_in=240
  step_out=12
  step_cache=960
  # Real agy reports cumulative conversation usage in result.usage.
  cum_in=1240
  cum_out=22
  cum_cache=960
  reply="TURN2:${conv}:${model}:${effort}:${prompt}"
fi

printf '{"event":"init","conversation_id":"%s","init":{"model":"%s"}}\n' "$conv" "$model"
printf '{"event":"step_update","step_update":{"conversation_id":"%s","step_index":%d,"state":"ACTIVE","step_type":"agent_response","text_delta":"%s"}}\n' "$conv" "$step_idx" "$reply"
printf '{"event":"step_update","step_update":{"conversation_id":"%s","step_index":%d,"state":"DONE","step_type":"agent_response","usage":{"input_tokens":%d,"output_tokens":%d,"thinking_tokens":0,"cache_read_tokens":%d,"total_tokens":%d}}}\n' \
  "$conv" "$step_idx" "$step_in" "$step_out" "$step_cache" "$((step_in + step_out))"
printf '{"event":"result","result":{"conversation_id":"%s","status":"SUCCESS","response":"%s\\n","duration_seconds":0.42,"num_turns":1,"usage":{"input_tokens":%d,"output_tokens":%d,"thinking_tokens":0,"cache_read_tokens":%d,"total_tokens":%d}}}\n' \
  "$conv" "$reply" "$cum_in" "$cum_out" "$cum_cache" "$((cum_in + cum_out))"
`

func newSessionTestServer(t *testing.T) (*Service, *httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	agyBin := filepath.Join(dir, "agy")
	if err := os.WriteFile(agyBin, []byte(fakeSessionAgy), 0o755); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(dir, "state")
	allowedRoot := filepath.Join(dir, "allowed")
	if err := os.MkdirAll(allowedRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	svc := New(Config{
		Agy:           agyBin,
		Script:        "/bin/sh",
		StateDir:      stateDir,
		AllowedRoots:  []string{allowedRoot},
		StatusTimeout: 5 * time.Second,
	})
	t.Cleanup(svc.Close)
	ts := httptest.NewServer(svc.Handler())
	t.Cleanup(ts.Close)
	return svc, ts, allowedRoot
}

func makeTarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for name, content := range files {
		hdr := &tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(content)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestAgyModelsAndInfo(t *testing.T) {
	_, ts, _ := newSessionTestServer(t)

	resp, err := http.Get(ts.URL + "/agy/models")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agy/models status = %d", resp.StatusCode)
	}
	var modelsResp struct {
		Models []ModelSpec `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&modelsResp); err != nil {
		t.Fatal(err)
	}
	if len(modelsResp.Models) != 2 {
		t.Fatalf("models count = %d, want 2: %+v", len(modelsResp.Models), modelsResp.Models)
	}
	if modelsResp.Models[0].ID != "gemini-4-hydrogen" || len(modelsResp.Models[0].Efforts) != 3 {
		t.Fatalf("unexpected hydrogen spec: %+v", modelsResp.Models[0])
	}

	infoResp, err := http.Get(ts.URL + "/agy/info")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = infoResp.Body.Close() }()
	var info struct {
		Available bool        `json:"available"`
		SignedIn  bool        `json:"signed_in"`
		Host      string      `json:"host"`
		Models    []ModelSpec `json:"models"`
	}
	if err := json.NewDecoder(infoResp.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	if !info.Available || !info.SignedIn || info.Host == "" || len(info.Models) != 2 {
		t.Fatalf("unexpected /agy/info: %+v", info)
	}
}

func TestAgyMultiTurnStreamingAndPersistence(t *testing.T) {
	svc, ts, _ := newSessionTestServer(t)

	// Turn 1: create managed session with prompt and xhigh on carbon (must clamp to high).
	createBody := `{"title":"demo","model":"gemini-4-carbon","effort":"xhigh","prompt":"hello world"}`
	resp, err := http.Post(ts.URL+"/agy/sessions", "application/json", strings.NewReader(createBody))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("create status = %d: %s", resp.StatusCode, b)
	}
	var turn1Resp struct {
		Session SessionDetail `json:"session"`
		Turn    TurnRecord    `json:"turn"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&turn1Resp); err != nil {
		t.Fatal(err)
	}
	sid := turn1Resp.Session.ID
	if sid == "" || turn1Resp.Session.ConversationID != "conv-1111" {
		t.Fatalf("unexpected session after turn 1: %+v", turn1Resp.Session)
	}
	if turn1Resp.Turn.Effort != "high" || !strings.Contains(turn1Resp.Turn.Response, "TURN1:gemini-4-carbon:high:hello world") {
		t.Fatalf("unexpected turn 1: %+v", turn1Resp.Turn)
	}
	if diff := turn1Resp.Turn.CostUSD - 0.0042; diff < -1e-9 || diff > 1e-9 {
		t.Fatalf("turn 1 cost_usd = %g, want 0.0042", turn1Resp.Turn.CostUSD)
	}

	// Turn 2: streaming follow-up must pass --conversation conv-1111 and report 80% cache hit.
	turn2Body := `{"prompt":"follow up","stream":true}`
	resp2, err := http.Post(ts.URL+"/agy/sessions/"+sid+"/turns", "application/json", strings.NewReader(turn2Body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp2.Body.Close() }()
	if resp2.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp2.Body)
		t.Fatalf("turn 2 status = %d: %s", resp2.StatusCode, b)
	}
	rawStream, err := io.ReadAll(resp2.Body)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawStream)), "\n")
	if len(lines) < 3 {
		t.Fatalf("expected >= 3 NDJSON lines, got %d:\n%s", len(lines), rawStream)
	}
	var complete struct {
		Event   string        `json:"event"`
		Session SessionDetail `json:"session"`
		Turn    TurnRecord    `json:"turn"`
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &complete); err != nil {
		t.Fatalf("decode turn_complete: %v", err)
	}
	if complete.Event != "turn_complete" || complete.Turn.Index != 2 || complete.Turn.CacheHitPercent != 80 {
		t.Fatalf("unexpected turn_complete: %+v", complete)
	}
	if complete.Turn.Usage.InputTokens != 240 || complete.Turn.Usage.OutputTokens != 12 || complete.Turn.Usage.CacheReadTokens != 960 {
		t.Fatalf("per-turn usage wrong (must not include turn 1 cumulative total): %+v", complete.Turn.Usage)
	}
	if !strings.Contains(complete.Turn.Response, "TURN2:conv-1111:") {
		t.Fatalf("turn 2 did not resume conversation: %q", complete.Turn.Response)
	}
	if complete.Session.Usage.InputTokens != 1240 || complete.Session.Usage.OutputTokens != 22 || complete.Session.Usage.CacheReadTokens != 960 {
		t.Fatalf("accumulated usage wrong (must not double-count turn 1): %+v", complete.Session.Usage)
	}
	if diff := complete.Turn.CostUSD - 0.001392; diff < -1e-9 || diff > 1e-9 {
		t.Fatalf("turn 2 cost_usd = %g, want 0.001392", complete.Turn.CostUSD)
	}
	if diff := complete.Session.CostUSD - 0.005592; diff < -1e-9 || diff > 1e-9 {
		t.Fatalf("session cost_usd = %g, want 0.005592", complete.Session.CostUSD)
	}

	// Restart service against same StateDir and confirm persistence.
	reloaded := New(svc.cfg)
	defer reloaded.Close()
	ts2 := httptest.NewServer(reloaded.Handler())
	defer ts2.Close()

	getResp, err := http.Get(ts2.URL + "/agy/sessions/" + sid)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = getResp.Body.Close() }()
	var detailResp struct {
		Session SessionDetail `json:"session"`
	}
	if err := json.NewDecoder(getResp.Body).Decode(&detailResp); err != nil {
		t.Fatal(err)
	}
	if detailResp.Session.TurnsCount != 2 || detailResp.Session.ConversationID != "conv-1111" {
		t.Fatalf("reloaded session mismatch: %+v", detailResp.Session)
	}
}

func TestAgyWorkspaceSyncDiffFileReadAndDelete(t *testing.T) {
	_, ts, allowedRoot := newSessionTestServer(t)

	// Create empty managed session.
	resp, err := http.Post(ts.URL+"/agy/sessions", "application/json", strings.NewReader(`{"title":"ws"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("empty create status = %d, want 201", resp.StatusCode)
	}
	var created struct {
		Session SessionDetail `json:"session"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	sid := created.Session.ID
	wsPath := created.Session.CWD

	// Tar-slip upload must be rejected.
	badArchive := makeTarGz(t, map[string]string{"../escape.txt": "nope"})
	reqBad, _ := http.NewRequest(http.MethodPut, ts.URL+"/agy/sessions/"+sid+"/workspace", bytes.NewReader(badArchive))
	respBad, err := http.DefaultClient.Do(reqBad)
	if err != nil {
		t.Fatal(err)
	}
	_ = respBad.Body.Close()
	if respBad.StatusCode != http.StatusBadRequest {
		t.Fatalf("tar-slip status = %d, want 400", respBad.StatusCode)
	}

	// Valid upload seeds workspace.
	goodArchive := makeTarGz(t, map[string]string{"hello.txt": "initial\n"})
	reqGood, _ := http.NewRequest(http.MethodPut, ts.URL+"/agy/sessions/"+sid+"/workspace", bytes.NewReader(goodArchive))
	respGood, err := http.DefaultClient.Do(reqGood)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = respGood.Body.Close() }()
	if respGood.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(respGood.Body)
		t.Fatalf("workspace upload status = %d: %s", respGood.StatusCode, b)
	}

	// Turn edits hello.txt and creates untracked added.txt.
	turnResp, err := http.Post(ts.URL+"/agy/sessions/"+sid+"/turns", "application/json", strings.NewReader(`{"prompt":"EDIT_FILE"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = turnResp.Body.Close()
	if turnResp.StatusCode != http.StatusOK {
		t.Fatalf("edit turn status = %d", turnResp.StatusCode)
	}

	// Diff must contain both modified hello.txt and untracked added.txt.
	diffResp, err := http.Get(ts.URL + "/agy/sessions/" + sid + "/diff")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = diffResp.Body.Close() }()
	var diffData struct {
		ChangedFiles []string `json:"changed_files"`
		Patch        string   `json:"patch"`
	}
	if err := json.NewDecoder(diffResp.Body).Decode(&diffData); err != nil {
		t.Fatal(err)
	}
	if len(diffData.ChangedFiles) != 2 || !strings.Contains(diffData.Patch, "updated content") || !strings.Contains(diffData.Patch, "brand new") {
		t.Fatalf("unexpected diff: %+v", diffData)
	}

	// File read returns raw bytes.
	fileResp, err := http.Get(ts.URL + "/agy/sessions/" + sid + "/files/added.txt")
	if err != nil {
		t.Fatal(err)
	}
	fileBytes, _ := io.ReadAll(fileResp.Body)
	_ = fileResp.Body.Close()
	if fileResp.StatusCode != http.StatusOK || string(fileBytes) != "brand new\n" {
		t.Fatalf("file read = %d %q", fileResp.StatusCode, fileBytes)
	}

	// Delete removes managed workspace.
	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/agy/sessions/"+sid, nil)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("delete status = %d", delResp.StatusCode)
	}
	if _, errStat := os.Stat(wsPath); !os.IsNotExist(errStat) {
		t.Fatalf("managed workspace %s still exists after delete", wsPath)
	}

	// Host session: delete must NOT remove host directory; outside allowed roots rejected.
	hostDir := filepath.Join(allowedRoot, "proj")
	if err := os.MkdirAll(hostDir, 0o755); err != nil {
		t.Fatal(err)
	}
	hostResp, err := http.Post(ts.URL+"/agy/sessions", "application/json", strings.NewReader(`{"cwd":"`+hostDir+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	var hostCreated struct {
		Session SessionDetail `json:"session"`
	}
	_ = json.NewDecoder(hostResp.Body).Decode(&hostCreated)
	_ = hostResp.Body.Close()
	if hostResp.StatusCode != http.StatusCreated || hostCreated.Session.WorkspaceKind != "host" {
		t.Fatalf("host session create = %d %+v", hostResp.StatusCode, hostCreated.Session)
	}
	delHostReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/agy/sessions/"+hostCreated.Session.ID, nil)
	delHostResp, _ := http.DefaultClient.Do(delHostReq)
	_ = delHostResp.Body.Close()
	if _, errStat := os.Stat(hostDir); errStat != nil {
		t.Fatalf("host dir was deleted or damaged: %v", errStat)
	}
}

func TestAgyBusyGuardAndCancel(t *testing.T) {
	_, ts, _ := newSessionTestServer(t)

	resp, err := http.Post(ts.URL+"/agy/sessions", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var created struct {
		Session SessionDetail `json:"session"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&created)
	_ = resp.Body.Close()
	sid := created.Session.ID

	done := make(chan *http.Response, 1)
	go func() {
		r, _ := http.Post(ts.URL+"/agy/sessions/"+sid+"/turns", "application/json", strings.NewReader(`{"prompt":"SLEEP_LONG"}`))
		done <- r
	}()

	// Wait until session shows running.
	deadline := time.Now().Add(5 * time.Second)
	for {
		r, _ := http.Get(ts.URL + "/agy/sessions/" + sid)
		var d struct {
			Session SessionDetail `json:"session"`
		}
		_ = json.NewDecoder(r.Body).Decode(&d)
		_ = r.Body.Close()
		if d.Session.Status == "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("session never transitioned to running")
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Second concurrent turn must return 409 Conflict.
	busyResp, err := http.Post(ts.URL+"/agy/sessions/"+sid+"/turns", "application/json", strings.NewReader(`{"prompt":"second"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = busyResp.Body.Close()
	if busyResp.StatusCode != http.StatusConflict {
		t.Fatalf("concurrent turn status = %d, want 409", busyResp.StatusCode)
	}

	// Cancel stops the sleeping turn cleanly.
	cancelResp, err := http.Post(ts.URL+"/agy/sessions/"+sid+"/cancel", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = cancelResp.Body.Close()
	if cancelResp.StatusCode != http.StatusOK {
		t.Fatalf("cancel status = %d", cancelResp.StatusCode)
	}

	select {
	case firstResp := <-done:
		if firstResp == nil {
			t.Fatal("first turn returned nil response")
		}
		var out struct {
			Turn TurnRecord `json:"turn"`
		}
		_ = json.NewDecoder(firstResp.Body).Decode(&out)
		_ = firstResp.Body.Close()
		if out.Turn.Status != "CANCELLED" {
			t.Fatalf("cancelled turn status = %q, want CANCELLED", out.Turn.Status)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cancelled turn did not finish in time")
	}
}

func TestAgyTurnLastStepUsageTracksFinalStepContext(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "agy")
	script := `#!/bin/sh
printf '{"event":"init","conversation_id":"conv-multi","init":{"model":"gemini-4-neon"}}\n'
printf '{"event":"step_update","step_update":{"conversation_id":"conv-multi","step_index":0,"state":"DONE","step_type":"tool_call","usage":{"input_tokens":40000,"output_tokens":500,"thinking_tokens":100,"cache_read_tokens":80000,"total_tokens":40500}}}\n'
printf '{"event":"step_update","step_update":{"conversation_id":"conv-multi","step_index":1,"state":"DONE","step_type":"tool_call","usage":{"input_tokens":50000,"output_tokens":600,"thinking_tokens":150,"cache_read_tokens":90000,"total_tokens":50600}}}\n'
printf '{"event":"step_update","step_update":{"conversation_id":"conv-multi","step_index":2,"state":"DONE","step_type":"agent_response","text_delta":"done","usage":{"input_tokens":15000,"output_tokens":400,"thinking_tokens":50,"cache_read_tokens":125000,"total_tokens":15400}}}\n'
printf '{"event":"result","result":{"conversation_id":"conv-multi","status":"SUCCESS","response":"done","duration_seconds":1.2,"num_turns":3,"usage":{"input_tokens":105000,"output_tokens":1500,"thinking_tokens":300,"cache_read_tokens":295000,"total_tokens":106500}}}\n'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	svc := New(Config{
		Agy:           bin,
		StateDir:      filepath.Join(dir, "state"),
		AllowedRoots:  []string{dir},
		PruneInterval: time.Hour,
	})
	t.Cleanup(svc.Close)
	ts := httptest.NewServer(svc.Handler())
	t.Cleanup(ts.Close)

	resp, err := http.Post(ts.URL+"/agy/sessions", "application/json", strings.NewReader(`{"model":"gemini-4-neon","prompt":"multi-step"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var body struct {
		Turn TurnRecord `json:"turn"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	// Cumulative turn usage sums every internal step for hubstats/cost accounting.
	if body.Turn.Usage.InputTokens != 105000 || body.Turn.Usage.CacheReadTokens != 295000 {
		t.Fatalf("cumulative Turn.Usage = %+v, want input=105000 cache=295000", body.Turn.Usage)
	}
	// LastStepUsage carries the final single-call context occupancy.
	if body.Turn.LastStepUsage.InputTokens != 15000 || body.Turn.LastStepUsage.CacheReadTokens != 125000 || body.Turn.LastStepUsage.OutputTokens != 400 {
		t.Fatalf("Turn.LastStepUsage = %+v, want input=15000 cache=125000 out=400", body.Turn.LastStepUsage)
	}
}

func TestAgySessionPruneTTLMaxAndDedupe(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	svc := New(Config{
		Agy:                filepath.Join(dir, "agy"),
		StateDir:           stateDir,
		AllowedRoots:       []string{dir},
		HubSessionIdleTTL:  time.Hour,
		SessionIdleTTL:     24 * time.Hour,
		MaxIdleHubSessions: 2,
		PruneInterval:      time.Hour,
	})
	t.Cleanup(svc.Close)
	ts := httptest.NewServer(svc.Handler())
	t.Cleanup(ts.Close)

	now := time.Now().UTC()
	wsOld, err := createManagedWorkspace(stateDir, "oldhub")
	if err != nil {
		t.Fatal(err)
	}
	wsCap, err := createManagedWorkspace(stateDir, "caphub")
	if err != nil {
		t.Fatal(err)
	}
	wsOrphan, err := createManagedWorkspace(stateDir, "orphan")
	if err != nil {
		t.Fatal(err)
	}

	svc.sessions.mu.Lock()
	svc.sessions.sessions["oldhub"] = &agySession{SessionDetail: SessionDetail{SessionSummary: SessionSummary{
		ID: "oldhub", Title: "hub-sess:expired", Status: "idle", WorkspaceKind: "managed", CWD: wsOld,
		UpdatedAt: now.Add(-2 * time.Hour).Format(time.RFC3339),
	}}}
	svc.sessions.sessions["caphub"] = &agySession{SessionDetail: SessionDetail{SessionSummary: SessionSummary{
		ID: "caphub", Title: "hub-sess:cap1", Status: "idle", WorkspaceKind: "managed", CWD: wsCap,
		UpdatedAt: now.Add(-30 * time.Minute).Format(time.RFC3339),
	}}}
	svc.sessions.sessions["keep1"] = &agySession{SessionDetail: SessionDetail{SessionSummary: SessionSummary{
		ID: "keep1", Title: "hub-sess:keep1", Status: "idle",
		UpdatedAt: now.Add(-10 * time.Minute).Format(time.RFC3339),
	}}}
	svc.sessions.sessions["keep2"] = &agySession{SessionDetail: SessionDetail{SessionSummary: SessionSummary{
		ID: "keep2", Title: "hub-sess:keep2", Status: "idle",
		UpdatedAt: now.Add(-5 * time.Minute).Format(time.RFC3339),
	}}}
	svc.sessions.sessions["running1"] = &agySession{SessionDetail: SessionDetail{SessionSummary: SessionSummary{
		ID: "running1", Title: "hub-sess:running", Status: "running",
		UpdatedAt: now.Add(-48 * time.Hour).Format(time.RFC3339),
	}}}
	svc.sessions.sessions["manual1"] = &agySession{SessionDetail: SessionDetail{SessionSummary: SessionSummary{
		ID: "manual1", Title: "my-named-session", Status: "idle",
		UpdatedAt: now.Add(-3 * time.Hour).Format(time.RFC3339),
	}}}
	svc.sessions.mu.Unlock()

	pruneResp, err := http.Post(ts.URL+"/agy/sessions/prune", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pruneResp.Body.Close() }()
	var pruneOut struct {
		Pruned    int `json:"pruned"`
		Remaining int `json:"remaining"`
	}
	if err := json.NewDecoder(pruneResp.Body).Decode(&pruneOut); err != nil {
		t.Fatal(err)
	}
	if pruneOut.Pruned != 2 || pruneOut.Remaining != 4 {
		t.Fatalf("prune result = %+v, want pruned=2 remaining=4", pruneOut)
	}
	for _, gone := range []string{wsOld, wsCap, wsOrphan} {
		if _, errStat := os.Stat(gone); !os.IsNotExist(errStat) {
			t.Fatalf("workspace %s should have been removed", gone)
		}
	}

	// Creating a new session with the same hub-sess:* title replaces the older idle duplicate.
	createResp, err := http.Post(ts.URL+"/agy/sessions", "application/json", strings.NewReader(`{"title":"hub-sess:keep1"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = createResp.Body.Close()
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("create duplicate title status = %d", createResp.StatusCode)
	}
	svc.sessions.mu.Lock()
	_, oldStillThere := svc.sessions.sessions["keep1"]
	svc.sessions.mu.Unlock()
	if oldStillThere {
		t.Fatalf("older idle duplicate session keep1 should have been replaced")
	}
}

func TestAgyPlanModeDeniesWritesAndCommands(t *testing.T) {
	dir := t.TempDir()
	captureLog := filepath.Join(dir, "settings.log")
	agyBin := filepath.Join(dir, "agy")
	agyScript := `#!/bin/sh
set -eu
if [ "${1:-}" = "models" ]; then
  printf 'gemini-helium-high\tGemini Helium (High)\n'
  exit 0
fi
settings="none"
while [ "$#" -gt 0 ]; do
  case "$1" in
    --settings) settings="$2"; shift 2 ;;
    *) shift ;;
  esac
done
printf '%s\n' "$settings" >> '` + captureLog + `'
printf '{"event":"init","conversation_id":"conv-plan"}\n'
printf '{"event":"result","result":{"conversation_id":"conv-plan","status":"SUCCESS","response":"ok","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}\n'
`
	if err := os.WriteFile(agyBin, []byte(agyScript), 0o755); err != nil {
		t.Fatal(err)
	}
	svc := New(Config{
		Agy:           agyBin,
		Script:        "/bin/sh",
		StateDir:      filepath.Join(dir, "state"),
		AllowedRoots:  []string{dir},
		StatusTimeout: 5 * time.Second,
	})
	t.Cleanup(svc.Close)
	ts := httptest.NewServer(svc.Handler())
	t.Cleanup(ts.Close)

	post := func(path, body string) SessionDetail {
		t.Helper()
		resp, err := http.Post(ts.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("POST %s status = %d: %s", path, resp.StatusCode, b)
		}
		var out struct {
			Session SessionDetail `json:"session"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out.Session
	}
	planned := post("/agy/sessions", `{"model":"gemini-helium","effort":"high","mode":"plan","prompt":"plan it"}`)
	// A follow-up that omits the mode must stay read-only.
	post("/agy/sessions/"+planned.ID+"/turns", `{"prompt":"refine it"}`)
	post("/agy/sessions", `{"model":"gemini-helium","effort":"high","mode":"auto","prompt":"do it"}`)

	raw, err := os.ReadFile(captureLog)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(got) != 3 {
		t.Fatalf("captured %d turns, want 3: %q", len(got), got)
	}
	for i, settings := range got[:2] {
		var parsed struct {
			Permissions struct {
				Deny []string `json:"deny"`
			} `json:"permissions"`
		}
		if err := json.Unmarshal([]byte(settings), &parsed); err != nil {
			t.Fatalf("plan turn %d settings %q: %v", i+1, settings, err)
		}
		denied := strings.Join(parsed.Permissions.Deny, " ")
		if !strings.Contains(denied, "write_file(*)") || !strings.Contains(denied, "command(*)") {
			t.Fatalf("plan turn %d denies %q, want writes and commands blocked", i+1, denied)
		}
	}
	if got[2] != "none" {
		t.Fatalf("auto session settings = %q, want none", got[2])
	}
}

func TestAgyTurnAttachmentsStagePassAddDirAndCleanup(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	captureLog := filepath.Join(dir, "agy_args.log")

	agyScript := `#!/bin/sh
set -eu
if [ "${1:-}" = "models" ]; then
  printf 'gemini-4-neon-high\tGemini 4 Neon (High)\n'
  exit 0
fi
add_dir=""
prompt=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --add-dir) add_dir="$2"; shift 2 ;;
    -p) prompt="$2"; shift 2 ;;
    --model|--effort|--mode|--output-format|--conversation) shift 2 ;;
    --dangerously-skip-permissions) shift ;;
    *) shift ;;
  esac
done
printf 'ADD_DIR=%s\nPROMPT=%s\n---\n' "$add_dir" "$prompt" >> ` + captureLog + `
printf '{"event":"init","conversation_id":"conv-media"}\n'
printf '{"event":"result","result":{"conversation_id":"conv-media","status":"SUCCESS","response":"ok\\n","usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}\n'
`
	agyBin := filepath.Join(dir, "agy")
	if err := os.WriteFile(agyBin, []byte(agyScript), 0o755); err != nil {
		t.Fatal(err)
	}
	svc := New(Config{
		Agy:           agyBin,
		Script:        "/bin/sh",
		StateDir:      stateDir,
		AllowedRoots:  []string{dir},
		StatusTimeout: 5 * time.Second,
	})
	t.Cleanup(svc.Close)
	ts := httptest.NewServer(svc.Handler())
	t.Cleanup(ts.Close)

	// Minimal valid PNG and PDF headers.
	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00, 0x00, 0x00, 0x0d}
	pdfBytes := []byte("%PDF-1.4\n%%EOF\n")
	pngB64 := base64.StdEncoding.EncodeToString(pngBytes)
	pdfB64 := base64.StdEncoding.EncodeToString(pdfBytes)

	// Invalid base64 must be rejected with 400 before creating a session.
	badResp, err := http.Post(ts.URL+"/agy/sessions", "application/json", strings.NewReader(`{
		"model":"gemini-4-neon",
		"prompt":"bad photo",
		"attachments":[{"id":"att_1","media_type":"image/png","data_base64":"!!!not-base64!!!"}]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid base64 status = %d, want 400", badResp.StatusCode)
	}
	if svc.sessions.count() != 0 {
		t.Fatalf("invalid create must not leak session, count = %d", svc.sessions.count())
	}

	// Turn 1: create session with PNG (sanitized traversal filename) + PDF (sniffs type) + placeholder.
	createReq := map[string]any{
		"title":  "media-test",
		"model":  "gemini-4-neon",
		"effort": "high",
		"prompt": "Check this receipt:\n" + AttachmentPlaceholder("att_1") + "\nand PDF:\n" + AttachmentPlaceholder("att_2"),
		"attachments": []TurnAttachment{
			{ID: "att_1", Filename: "../../evil/receipt photo.png", MediaType: "image/png", DataBase64: pngB64},
			{ID: "att_2", DataBase64: pdfB64},
		},
	}
	rawCreate, _ := json.Marshal(createReq)
	resp1, err := http.Post(ts.URL+"/agy/sessions", "application/json", bytes.NewReader(rawCreate))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp1.Body.Close() }()
	if resp1.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp1.Body)
		t.Fatalf("turn 1 status = %d: %s", resp1.StatusCode, b)
	}
	var out1 struct {
		Session SessionDetail `json:"session"`
		Turn    TurnRecord    `json:"turn"`
	}
	if err := json.NewDecoder(resp1.Body).Decode(&out1); err != nil {
		t.Fatal(err)
	}
	sid := out1.Session.ID
	if len(out1.Turn.Attachments) != 2 {
		t.Fatalf("turn 1 attachment summaries = %+v, want 2", out1.Turn.Attachments)
	}
	if out1.Turn.Attachments[0].Filename != "01_receipt_photo.png" || out1.Turn.Attachments[0].MediaType != "image/png" {
		t.Fatalf("unexpected attachment 0 summary: %+v", out1.Turn.Attachments[0])
	}
	if out1.Turn.Attachments[1].Filename != "02_document.pdf" || out1.Turn.Attachments[1].MediaType != "application/pdf" {
		t.Fatalf("unexpected attachment 1 summary: %+v", out1.Turn.Attachments[1])
	}
	if len(out1.Turn.ChangedFiles) != 0 {
		t.Fatalf("attachments must not pollute workspace git diff, got changed_files=%v", out1.Turn.ChangedFiles)
	}

	// Verify files were written under StateDir/attachments/<sid>/turn-001 with exact bytes.
	attDir := filepath.Join(stateDir, "attachments", sid)
	gotPNG, err := os.ReadFile(filepath.Join(attDir, "turn-001", "01_receipt_photo.png"))
	if err != nil || !bytes.Equal(gotPNG, pngBytes) {
		t.Fatalf("staged PNG mismatch: err=%v len=%d", err, len(gotPNG))
	}
	gotPDF, err := os.ReadFile(filepath.Join(attDir, "turn-001", "02_document.pdf"))
	if err != nil || !bytes.Equal(gotPDF, pdfBytes) {
		t.Fatalf("staged PDF mismatch: err=%v len=%d", err, len(gotPDF))
	}

	// Verify sessions.json does not persist raw base64 payloads.
	stateBytes, err := os.ReadFile(filepath.Join(stateDir, "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(stateBytes), pngB64) {
		t.Fatalf("sessions.json must not persist raw base64 attachment data")
	}

	// Turn 2: text-only follow-up must still receive --add-dir so agy can revisit Turn 1 media.
	resp2, err := http.Post(ts.URL+"/agy/sessions/"+sid+"/turns", "application/json", strings.NewReader(`{"prompt":"re-check the receipt total"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("turn 2 status = %d", resp2.StatusCode)
	}

	// Turn 3: attachment-only turn (no text prompt) must succeed.
	turn3Req, _ := json.Marshal(map[string]any{
		"attachments": []TurnAttachment{{MediaType: "image/png", DataBase64: pngB64}},
	})
	resp3, err := http.Post(ts.URL+"/agy/sessions/"+sid+"/turns", "application/json", bytes.NewReader(turn3Req))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp3.Body.Close()
	if resp3.StatusCode != http.StatusOK {
		t.Fatalf("attachment-only turn 3 status = %d, want 200", resp3.StatusCode)
	}

	logBytes, err := os.ReadFile(captureLog)
	if err != nil {
		t.Fatal(err)
	}
	logged := string(logBytes)
	if strings.Count(logged, "ADD_DIR="+attDir) != 3 {
		t.Fatalf("expected --add-dir %s on all 3 turns, log:\n%s", attDir, logged)
	}
	if strings.Contains(logged, "<<AGY_ATTACHMENT:") {
		t.Fatalf("raw attachment placeholders leaked into agy prompt:\n%s", logged)
	}
	if !strings.Contains(logged, "<attached-media>") || !strings.Contains(logged, "01_receipt_photo.png") {
		t.Fatalf("expected <attached-media> block with staged filename, log:\n%s", logged)
	}

	// Deleting session must remove its staged attachments directory.
	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/agy/sessions/"+sid, nil)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = delResp.Body.Close()
	if _, errStat := os.Stat(attDir); !os.IsNotExist(errStat) {
		t.Fatalf("attachments dir %s should have been deleted with session", attDir)
	}

	// Orphaned attachments directory must be cleaned up by prune.
	orphanAtt := filepath.Join(stateDir, "attachments", "orphaned-session")
	if err := os.MkdirAll(orphanAtt, 0o700); err != nil {
		t.Fatal(err)
	}
	pruneResp, err := http.Post(ts.URL+"/agy/sessions/prune", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = pruneResp.Body.Close()
	if _, errStat := os.Stat(orphanAtt); !os.IsNotExist(errStat) {
		t.Fatalf("orphaned attachments dir %s should have been pruned", orphanAtt)
	}
}

func TestAgyStagedAttachmentDigestsPersistenceAndCap(t *testing.T) {
	svc, ts, _ := newSessionTestServer(t)

	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x01, 0x02}
	pdfBytes := []byte("%PDF-1.4\n%%EOF\n")
	jpgBytes := []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10}
	wantPNG := AttachmentDigest(pngBytes)
	wantPDF := AttachmentDigest(pdfBytes)
	wantJPG := AttachmentDigest(jpgBytes)

	// Verify TurnAttachmentDigest matches AttachmentDigest for raw bytes (even with whitespace/unpadded base64).
	gotDigest, errDigest := TurnAttachmentDigest(TurnAttachment{
		DataBase64: " " + base64.RawStdEncoding.EncodeToString(pngBytes) + "\n",
	})
	if errDigest != nil || gotDigest != wantPNG {
		t.Fatalf("TurnAttachmentDigest = (%q, %v), want %q", gotDigest, errDigest, wantPNG)
	}

	// Turn 1: stage PNG + PDF via POST /agy/sessions.
	createPayload, _ := json.Marshal(map[string]any{
		"title":  "hub-sess:digest-test",
		"model":  "gemini-4-hydrogen",
		"effort": "high",
		"prompt": "inspect " + AttachmentPlaceholder("att_1") + " and " + AttachmentPlaceholder("att_2"),
		"attachments": []TurnAttachment{
			{ID: "att_1", Filename: "receipt.png", MediaType: "image/png", DataBase64: base64.StdEncoding.EncodeToString(pngBytes)},
			{ID: "att_2", Filename: "doc.pdf", MediaType: "application/pdf", DataBase64: base64.StdEncoding.EncodeToString(pdfBytes)},
		},
	})
	resp1, err := http.Post(ts.URL+"/agy/sessions", "application/json", bytes.NewReader(createPayload))
	if err != nil {
		t.Fatal(err)
	}
	var out1 struct {
		Session SessionDetail `json:"session"`
		Turn    TurnRecord    `json:"turn"`
	}
	if err := json.NewDecoder(resp1.Body).Decode(&out1); err != nil {
		t.Fatal(err)
	}
	_ = resp1.Body.Close()
	if resp1.StatusCode != http.StatusOK {
		t.Fatalf("turn 1 status = %d", resp1.StatusCode)
	}
	sid := out1.Session.ID
	if len(out1.Session.StagedAttachmentDigests) != 2 ||
		out1.Session.StagedAttachmentDigests[0] != wantPNG ||
		out1.Session.StagedAttachmentDigests[1] != wantPDF {
		t.Fatalf("turn 1 staged_attachment_digests = %v, want [%s %s]", out1.Session.StagedAttachmentDigests, wantPNG, wantPDF)
	}

	// Turn 2 (streaming): re-stage PNG + new JPG -> deduplicated with 3 unique digests.
	turn2Payload, _ := json.Marshal(map[string]any{
		"prompt": "follow up " + AttachmentPlaceholder("att_3"),
		"stream": true,
		"attachments": []TurnAttachment{
			{ID: "att_1", Filename: "receipt.png", MediaType: "image/png", DataBase64: base64.StdEncoding.EncodeToString(pngBytes)},
			{ID: "att_3", Filename: "photo.jpg", MediaType: "image/jpeg", DataBase64: base64.StdEncoding.EncodeToString(jpgBytes)},
		},
	})
	resp2, err := http.Post(ts.URL+"/agy/sessions/"+sid+"/turns", "application/json", bytes.NewReader(turn2Payload))
	if err != nil {
		t.Fatal(err)
	}
	rawStream, err := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawStream)), "\n")
	var complete struct {
		Event   string        `json:"event"`
		Session SessionDetail `json:"session"`
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &complete); err != nil {
		t.Fatalf("decode turn_complete: %v", err)
	}
	if complete.Event != "turn_complete" {
		t.Fatalf("final event = %q, want turn_complete", complete.Event)
	}
	if len(complete.Session.StagedAttachmentDigests) != 3 ||
		complete.Session.StagedAttachmentDigests[0] != wantPDF ||
		complete.Session.StagedAttachmentDigests[1] != wantPNG ||
		complete.Session.StagedAttachmentDigests[2] != wantJPG {
		t.Fatalf("turn 2 staged_attachment_digests = %v, want [%s %s %s]", complete.Session.StagedAttachmentDigests, wantPDF, wantPNG, wantJPG)
	}

	// Reload fresh service from persisted sessions.json and verify both GET /agy/sessions and GET /agy/sessions/{id}.
	reloaded := New(svc.cfg)
	defer reloaded.Close()
	ts2 := httptest.NewServer(reloaded.Handler())
	defer ts2.Close()

	listResp, err := http.Get(ts2.URL + "/agy/sessions")
	if err != nil {
		t.Fatal(err)
	}
	var listOut struct {
		Sessions []SessionSummary `json:"sessions"`
	}
	if err := json.NewDecoder(listResp.Body).Decode(&listOut); err != nil {
		t.Fatal(err)
	}
	_ = listResp.Body.Close()
	if len(listOut.Sessions) != 1 || len(listOut.Sessions[0].StagedAttachmentDigests) != 3 {
		t.Fatalf("reloaded GET /agy/sessions staged digests = %+v", listOut.Sessions)
	}

	getResp, err := http.Get(ts2.URL + "/agy/sessions/" + sid)
	if err != nil {
		t.Fatal(err)
	}
	var detailOut struct {
		Session SessionDetail `json:"session"`
	}
	if err := json.NewDecoder(getResp.Body).Decode(&detailOut); err != nil {
		t.Fatal(err)
	}
	_ = getResp.Body.Close()
	if len(detailOut.Session.StagedAttachmentDigests) != 3 || detailOut.Session.StagedAttachmentDigests[2] != wantJPG {
		t.Fatalf("reloaded GET /agy/sessions/{id} staged digests = %v", detailOut.Session.StagedAttachmentDigests)
	}

	// Verify mergeStagedAttachmentDigests caps to the most recent N digests.
	var existing []string
	for i := 0; i < 205; i++ {
		existing = mergeStagedAttachmentDigests(existing, []string{AttachmentDigest([]byte{byte(i), byte(i >> 8)})}, maxStagedAttachmentDigest)
	}
	if len(existing) != maxStagedAttachmentDigest {
		t.Fatalf("merged digest cap length = %d, want %d", len(existing), maxStagedAttachmentDigest)
	}
	wantLast := AttachmentDigest([]byte{byte(204), 0})
	if existing[len(existing)-1] != wantLast {
		t.Fatalf("most recent digest = %q, want %q", existing[len(existing)-1], wantLast)
	}
}
