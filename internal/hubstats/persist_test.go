package hubstats

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

func TestPersistToSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hubstats.json")
	const key = "laptop-0123456789abcdef0123456789abcdef"

	first := NewTracker()
	stop := first.PersistTo(path, time.Hour)
	first.ObserveClient(key, "100.64.0.2", "claude-cli/2.1")
	first.ObserveRejected("203.0.113.9", "scanner")
	first.HandleUsage(context.Background(), coreusage.Record{APIKey: key, AuthID: "claude-a.json", Detail: coreusage.Detail{InputTokens: 120, OutputTokens: 30, CacheReadTokens: 900}})
	stop() // the final save must happen even though the interval never elapsed
	stop() // a second call is harmless

	if info, errStat := os.Stat(path); errStat != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("saved file = %v, %v", info, errStat)
	}

	second := NewTracker()
	stopSecond := second.PersistTo(path, time.Hour)
	defer stopSecond()
	got := second.Snapshot()
	if len(got.Clients) != 1 || got.Clients[0].ID != KeyID(key) || got.Clients[0].Requests != 1 || got.Clients[0].Usage.InputTokens != 120 {
		t.Fatalf("clients after restart = %+v", got.Clients)
	}
	if len(got.Rejected) != 1 || got.Rejected[0].Attempts != 1 {
		t.Fatalf("rejected after restart = %+v", got.Rejected)
	}
	if usage := got.Accounts["claude-a.json"]; usage.Requests != 1 || usage.CacheReadTokens != 900 || usage.OutputTokens != 30 {
		t.Fatalf("account usage after restart = %+v", usage)
	}

	// New activity adds to the restored totals instead of starting over.
	second.HandleUsage(context.Background(), coreusage.Record{APIKey: key, AuthID: "claude-a.json", Detail: coreusage.Detail{InputTokens: 5}})
	if usage := second.Snapshot().Accounts["claude-a.json"]; usage.Requests != 2 || usage.InputTokens != 125 {
		t.Fatalf("account usage after new request = %+v", usage)
	}
}

func TestLoadRejectsCorruptFileAndStartsEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hubstats.json")
	if errWrite := os.WriteFile(path, []byte("{not json"), 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}
	tracker := NewTracker()
	if errLoad := tracker.Load(path); errLoad == nil {
		t.Fatal("Load accepted a corrupt file")
	}
	if snapshot := tracker.Snapshot(); len(snapshot.Clients) != 0 || len(snapshot.Accounts) != 0 {
		t.Fatalf("corrupt file leaked state: %+v", snapshot)
	}
}
