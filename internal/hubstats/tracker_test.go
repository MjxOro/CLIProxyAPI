package hubstats

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

// openTracker returns a tracker on a fresh database file, closed when the test ends.
func openTracker(t *testing.T, path string) *Tracker {
	t.Helper()
	tracker := NewTracker()
	if errOpen := tracker.Open(path, ""); errOpen != nil {
		t.Fatal(errOpen)
	}
	t.Cleanup(tracker.Close)
	return tracker
}

func TestKeyHintKeepsNameAndHidesSecret(t *testing.T) {
	for key, want := range map[string]string{
		"laptop-example00005c3a": "laptop-…5c3a",
		"0123456789abcdef0123":   "0123…0123",
		"short":                  "…rt",
		"":                       "(no key)",
	} {
		if got := KeyHint(key); got != want {
			t.Fatalf("KeyHint(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestTrackerAttributesUsageToClientAndCredential(t *testing.T) {
	tracker := openTracker(t, filepath.Join(t.TempDir(), "hub.db"))
	now := time.Unix(1_800_000_000, 0).UTC()
	tracker.now = func() time.Time { return now }

	tracker.ObserveClient("laptop-example00005c3a", "100.64.0.7", "claude-cli/2.1.300 (external, cli)")
	tracker.ObserveClient("desktop-fixture00003a2b", "100.64.0.9", "codex_cli_rs/0.50.0")
	now = now.Add(time.Minute)
	tracker.ObserveClient("laptop-example00005c3a", "100.64.0.8", "claude-cli/2.1.301 (external, cli)")
	tracker.ObserveRejected("100.64.0.42", "curl/8.5.0")

	ctx := context.Background()
	tracker.HandleUsage(ctx, coreusage.Record{APIKey: "laptop-example00005c3a", AuthID: "claude-a.json", RequestedAt: now,
		Detail: coreusage.Detail{InputTokens: 10, OutputTokens: 5, CacheReadTokens: 1000, CacheCreationTokens: 200}})
	tracker.HandleUsage(ctx, coreusage.Record{APIKey: "laptop-example00005c3a", AuthID: "claude-b.json", RequestedAt: now, Failed: true})

	snapshot := tracker.Snapshot()
	if len(snapshot.Clients) != 2 {
		t.Fatalf("clients = %+v, want 2", snapshot.Clients)
	}
	laptop := snapshot.Clients[0]
	if laptop.Key != "laptop-…5c3a" || laptop.LastIP != "100.64.0.8" || laptop.Requests != 2 || !strings.Contains(laptop.UserAgent, "2.1.301") || !laptop.LastSeen.Equal(now) {
		t.Fatalf("most recent client = %+v", laptop)
	}
	if laptop.Usage.Requests != 2 || laptop.Usage.Failures != 1 || laptop.Usage.CacheReadTokens != 1000 || laptop.Usage.CacheWriteTokens != 200 {
		t.Fatalf("client usage = %+v", laptop.Usage)
	}
	if a := snapshot.Accounts["claude-a.json"]; a.Requests != 1 || a.InputTokens != 10 || a.OutputTokens != 5 || !a.LastRequestAt.Equal(now) {
		t.Fatalf("credential usage = %+v", a)
	}
	if len(snapshot.Rejected) != 1 || snapshot.Rejected[0].IP != "100.64.0.42" || snapshot.Rejected[0].Attempts != 1 {
		t.Fatalf("rejected = %+v", snapshot.Rejected)
	}
	for _, client := range snapshot.Clients {
		if strings.Contains(client.Key, "example0000") || strings.Contains(client.Key, "fixture0000") {
			t.Fatalf("snapshot leaks the client key: %q", client.Key)
		}
	}

	// A later batch adds to the saved counts instead of replacing them.
	tracker.ObserveClient("laptop-example00005c3a", "100.64.0.8", "claude-cli/2.1.301 (external, cli)")
	tracker.HandleUsage(ctx, coreusage.Record{APIKey: "laptop-example00005c3a", AuthID: "claude-a.json", RequestedAt: now, Detail: coreusage.Detail{InputTokens: 5}})
	snapshot = tracker.Snapshot()
	if snapshot.Clients[0].Requests != 3 || snapshot.Accounts["claude-a.json"].InputTokens != 15 {
		t.Fatalf("after a second batch: client %+v, account %+v", snapshot.Clients[0], snapshot.Accounts["claude-a.json"])
	}
}

func TestTrackerCountsCachedInputOnceForEveryProvider(t *testing.T) {
	tracker := openTracker(t, filepath.Join(t.TempDir(), "hub.db"))
	now := time.Unix(1_800_000_000, 0).UTC()
	tracker.now = func() time.Time { return now }
	ctx := context.Background()
	// agy through cliproxy-antigravity reports OpenAI usage: prompt_tokens 9568 include 7174 cached.
	tracker.HandleUsage(ctx, coreusage.Record{Provider: "agy", AuthID: "antigravity-a.json", RequestedAt: now,
		Detail: coreusage.Detail{InputTokens: 9568, OutputTokens: 25, CachedTokens: 7174}})
	// agy-host (native /v1/agy session executor) uses the same OpenAI subset semantics.
	tracker.HandleUsage(ctx, coreusage.Record{Provider: "agy-host", AuthID: "agy-host", RequestedAt: now,
		Detail: coreusage.Detail{InputTokens: 10000, OutputTokens: 120, CachedTokens: 9500}})
	// Claude reports input_tokens without the cache.
	tracker.HandleUsage(ctx, coreusage.Record{Provider: "claude", AuthID: "claude-a.json", RequestedAt: now,
		Detail: coreusage.Detail{InputTokens: 10, OutputTokens: 5, CacheReadTokens: 1000, CacheCreationTokens: 200}})

	snapshot := tracker.Snapshot()
	if a := snapshot.Accounts["antigravity-a.json"]; a.InputTokens != 9568-7174 || a.CacheReadTokens != 7174 || a.OutputTokens != 25 {
		t.Fatalf("agy usage = %+v, want 2394 uncached input and 7174 cache reads", a)
	}
	if a := snapshot.Accounts["agy-host"]; a.InputTokens != 500 || a.CacheReadTokens != 9500 || a.OutputTokens != 120 {
		t.Fatalf("agy-host usage = %+v, want 500 uncached input and 9500 cache reads", a)
	}
	if a := snapshot.Accounts["claude-a.json"]; a.InputTokens != 10 || a.CacheReadTokens != 1000 || a.CacheWriteTokens != 200 {
		t.Fatalf("claude usage = %+v", a)
	}
}

func TestModelTotalsPersistAndBackfill(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	now := time.Unix(1_800_000_000, 0).UTC()
	ctx := context.Background()
	first := openTracker(t, path)
	first.now = func() time.Time { return now }
	first.HandleUsage(ctx, coreusage.Record{APIKey: "k1", AuthID: "openai-compatibility:opengateway:1", Provider: "openai-compatible-opengateway",
		Model: "deepseek/deepseek-v4-pro", RequestedAt: now, Detail: coreusage.Detail{InputTokens: 100, OutputTokens: 20, CacheReadTokens: 5}})
	first.HandleUsage(ctx, coreusage.Record{APIKey: "k1", AuthID: "openai-compatibility:opengateway:1", Provider: "openai-compatible-opengateway",
		Model: "deepseek/deepseek-v4-pro", RequestedAt: now, Failed: true, Detail: coreusage.Detail{InputTokens: 10}})
	first.HandleUsage(ctx, coreusage.Record{APIKey: "k1", AuthID: "openai-compatibility:opengateway:1", Provider: "openai-compatible-opengateway",
		Model: "deepseek/deepseek-flash", RequestedAt: now, Detail: coreusage.Detail{InputTokens: 7, OutputTokens: 3}})

	snapshot := first.Snapshot()
	models := snapshot.Accounts["openai-compatibility:opengateway:1"].Models
	if len(models) != 2 || models[0].Model != "deepseek/deepseek-flash" || models[1].Model != "deepseek/deepseek-v4-pro" {
		t.Fatalf("models = %+v", models)
	}
	// OpenAI-style input includes cached tokens: 100 (of which 5 cached) + 10 failed = 105 uncached.
	pro := models[1]
	if pro.Requests != 2 || pro.Failures != 1 || pro.InputTokens != 105 || pro.OutputTokens != 20 || pro.CacheReadTokens != 5 {
		t.Fatalf("deepseek-v4-pro model usage = %+v", pro)
	}

	// A database whose model_totals table is missing or stale is backfilled from usage_events once.
	if _, errExec := first.db.Exec(`DELETE FROM model_totals`); errExec != nil {
		t.Fatal(errExec)
	}
	if _, errExec := first.db.Exec(`DELETE FROM meta WHERE key = 'model_totals_backfilled'`); errExec != nil {
		t.Fatal(errExec)
	}
	first.Close()

	second := openTracker(t, path)
	reloaded := second.Snapshot().Accounts["openai-compatibility:opengateway:1"].Models
	if len(reloaded) != 2 || reloaded[1].Requests != 2 || reloaded[1].InputTokens != 105 || reloaded[1].CacheReadTokens != 5 {
		t.Fatalf("backfilled models = %+v", reloaded)
	}
}

func TestActivityAndQuotaSurviveRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	first := NewTracker()
	if errOpen := first.Open(path, ""); errOpen != nil {
		t.Fatal(errOpen)
	}
	observed := time.Date(2026, 11, 27, 20, 0, 0, 0, time.UTC)
	first.ObserveClient("laptop-0123456789abcdef0123456789abcdef", "100.64.0.2", "claude-cli/2.1")
	first.HandleUsage(context.Background(), coreusage.Record{APIKey: "laptop-0123456789abcdef0123456789abcdef", AuthID: "claude-a.json",
		Model: "claude-opus-5-5", Detail: coreusage.Detail{InputTokens: 120, OutputTokens: 30}})
	first.SaveQuota("claude-a.json", SavedQuota{Provider: "claude", ObservedAt: observed, State: []byte(`{"signals":{"x":"1"}}`)})
	first.SaveQuota("claude-a.json", SavedQuota{Provider: "claude", ObservedAt: observed.Add(-time.Hour), State: []byte(`{"old":true}`)})
	first.Snapshot() // flushes, so SQLite has written its -wal and -shm files
	// The database and its -wal/-shm files hold request history: owner-only.
	for _, file := range []string{path, path + "-wal", path + "-shm"} {
		info, errStat := os.Stat(file)
		if errStat != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s = %v, %v; want an owner-only file", file, info, errStat)
		}
	}
	first.Close() // saves what is still buffered
	second := openTracker(t, path)
	snapshot := second.Snapshot()
	if len(snapshot.Clients) != 1 || snapshot.Clients[0].Usage.InputTokens != 120 || snapshot.Accounts["claude-a.json"].OutputTokens != 30 {
		t.Fatalf("after restart: %+v", snapshot)
	}
	quota, ok := second.Quotas()["claude-a.json"]
	if !ok || !quota.ObservedAt.Equal(observed) || string(quota.State) != `{"signals":{"x":"1"}}` || quota.Provider != "claude" {
		t.Fatalf("saved quota after restart = %+v, %v", quota, ok)
	}
}

func TestOpenImportsLegacyJSONOnce(t *testing.T) {
	dir := t.TempDir()
	legacyPath := filepath.Join(dir, "hubstats.json")
	day := time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC).Unix()
	legacy := map[string]any{
		"clients":  []map[string]any{{"id": "k1", "key": "laptop-…44ee", "last_seen": "2026-11-27T20:00:00Z", "requests": 7, "usage": map[string]any{"requests": 5, "input_tokens": 500}}},
		"rejected": []map[string]any{{"ip": "203.0.113.9", "attempts": 3, "last_seen": "2026-11-26T01:00:00Z"}},
		"accounts": map[string]any{"claude-a.json": map[string]any{"requests": 9, "input_tokens": 900}},
		// Today: two hours kept hourly, and the day total also holds an hour no longer kept.
		"hourly": []map[string]any{
			{"kind": "account", "id": "claude-a.json", "start": day + 19*3600, "requests": 2, "input_tokens": 20},
			{"kind": "account", "id": "claude-a.json", "start": day + 20*3600, "requests": 1, "input_tokens": 10},
		},
		"daily": []map[string]any{
			{"kind": "account", "id": "claude-a.json", "start": day, "requests": 4, "input_tokens": 70},
			{"kind": "machine", "id": "k1", "start": day - 86400, "requests": 5, "input_tokens": 500},
		},
	}
	data, _ := json.Marshal(legacy)
	if errWrite := os.WriteFile(legacyPath, data, 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}
	tracker := NewTracker()
	if errOpen := tracker.Open(filepath.Join(dir, "hub.db"), legacyPath); errOpen != nil {
		t.Fatal(errOpen)
	}
	t.Cleanup(tracker.Close)

	if _, errStat := os.Stat(legacyPath + ".imported"); errStat != nil {
		t.Fatalf("legacy file not renamed: %v", errStat)
	}
	snapshot := tracker.Snapshot()
	if len(snapshot.Clients) != 1 || snapshot.Clients[0].Requests != 7 || snapshot.Clients[0].Usage.InputTokens != 500 ||
		snapshot.Accounts["claude-a.json"].InputTokens != 900 || len(snapshot.Rejected) != 1 || snapshot.Rejected[0].Attempts != 3 {
		t.Fatalf("imported snapshot = %+v", snapshot)
	}
	now := time.Unix(day+20*3600+600, 0)
	month, _ := tracker.History("30d", now)
	if len(month.Accounts) != 1 || month.Accounts[0].Points[29].Requests != 4 || month.Accounts[0].Points[29].InputTokens != 70 {
		t.Fatalf("imported daily account history = %+v", month.Accounts)
	}
	if len(month.Machines) != 1 || month.Machines[0].Points[28].InputTokens != 500 {
		t.Fatalf("imported daily machine history = %+v", month.Machines)
	}
	day24, _ := tracker.History("24h", now)
	if points := day24.Accounts[0].Points; points[22].Requests != 2 || points[23].Requests != 1 {
		t.Fatalf("imported hourly history = %+v", points[20:])
	}
}
