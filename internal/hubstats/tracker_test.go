package hubstats

import (
	"context"
	"strings"
	"testing"
	"time"

	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

func TestKeyHintKeepsNameAndHidesSecret(t *testing.T) {
	for key, want := range map[string]string{
		"laptop-4f1c9a0e2b7d5c3a": "laptop-…5c3a",
		"0123456789abcdef0123":    "0123…0123",
		"short":                   "…rt",
		"":                        "(no key)",
	} {
		if got := KeyHint(key); got != want {
			t.Fatalf("KeyHint(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestTrackerAttributesUsageToClientAndCredential(t *testing.T) {
	tracker := NewTracker()
	now := time.Unix(1_800_000_000, 0)
	tracker.now = func() time.Time { return now }

	tracker.ObserveClient("laptop-4f1c9a0e2b7d5c3a", "100.64.0.7", "claude-cli/2.1.300 (external, cli)")
	tracker.ObserveClient("desktop-9a8b7c6d5e4f3a2b", "100.64.0.9", "codex_cli_rs/0.50.0")
	now = now.Add(time.Minute)
	tracker.ObserveClient("laptop-4f1c9a0e2b7d5c3a", "100.64.0.8", "claude-cli/2.1.301 (external, cli)")
	tracker.ObserveRejected("100.64.0.42", "curl/8.5.0")

	ctx := context.Background()
	tracker.HandleUsage(ctx, coreusage.Record{APIKey: "laptop-4f1c9a0e2b7d5c3a", AuthID: "claude-a.json", RequestedAt: now,
		Detail: coreusage.Detail{InputTokens: 10, OutputTokens: 5, CacheReadTokens: 1000, CacheCreationTokens: 200}})
	tracker.HandleUsage(ctx, coreusage.Record{APIKey: "laptop-4f1c9a0e2b7d5c3a", AuthID: "claude-b.json", RequestedAt: now, Failed: true})

	snapshot := tracker.Snapshot()
	if len(snapshot.Clients) != 2 {
		t.Fatalf("clients = %+v, want 2", snapshot.Clients)
	}
	laptop := snapshot.Clients[0]
	if laptop.Key != "laptop-…5c3a" || laptop.LastIP != "100.64.0.8" || laptop.Requests != 2 || !strings.Contains(laptop.UserAgent, "2.1.301") {
		t.Fatalf("most recent client = %+v", laptop)
	}
	if laptop.Usage.Requests != 2 || laptop.Usage.Failures != 1 || laptop.Usage.CacheReadTokens != 1000 || laptop.Usage.CacheWriteTokens != 200 {
		t.Fatalf("client usage = %+v", laptop.Usage)
	}
	if a := snapshot.Accounts["claude-a.json"]; a.Requests != 1 || a.InputTokens != 10 || a.OutputTokens != 5 {
		t.Fatalf("credential usage = %+v", a)
	}
	if len(snapshot.Rejected) != 1 || snapshot.Rejected[0].IP != "100.64.0.42" || snapshot.Rejected[0].Attempts != 1 {
		t.Fatalf("rejected = %+v", snapshot.Rejected)
	}
	for _, client := range snapshot.Clients {
		if strings.Contains(client.Key, "4f1c9a0e2b7d") || strings.Contains(client.Key, "9a8b7c6d5e4f") {
			t.Fatalf("snapshot leaks the client key: %q", client.Key)
		}
	}
}

func TestTrackerEvictsLeastRecentlySeenClient(t *testing.T) {
	tracker := NewTracker()
	now := time.Unix(1_800_000_000, 0)
	tracker.now = func() time.Time { return now }
	for i := range maxEntries + 1 {
		now = now.Add(time.Second)
		tracker.ObserveClient("machine-"+strings.Repeat("x", 8)+string(rune('a'+i%26))+time.Duration(i).String(), "100.64.0.1", "")
	}
	snapshot := tracker.Snapshot()
	if len(snapshot.Clients) != maxEntries {
		t.Fatalf("clients = %d, want %d", len(snapshot.Clients), maxEntries)
	}
	if first := snapshot.Clients[len(snapshot.Clients)-1]; !first.LastSeen.Equal(time.Unix(1_800_000_002, 0)) {
		t.Fatalf("oldest retained client seen at %v, want the first one evicted", first.LastSeen)
	}
}
