package hubstats

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

func TestHistoryBucketsByHourAndUTCDay(t *testing.T) {
	now := time.Date(2026, 11, 27, 20, 30, 0, 0, time.UTC)
	tracker := NewTracker()
	tracker.now = func() time.Time { return now }
	const laptop, desktop = "laptop-0123456789abcdef0123456789abcdef", "desktop-0123456789abcdef0123456789abcdef"
	ctx := context.Background()
	record := func(key, auth string, at time.Time, input int64, failed bool) {
		tracker.HandleUsage(ctx, coreusage.Record{APIKey: key, AuthID: auth, RequestedAt: at, Failed: failed, Detail: coreusage.Detail{InputTokens: input, OutputTokens: 1}})
	}
	record(laptop, "claude-a.json", now.Add(-10*time.Minute), 100, false)                      // current hour
	record(laptop, "claude-a.json", now.Add(-25*time.Minute), 50, true)                        // same hour
	record(desktop, "claude-b.json", now.Add(-3*time.Hour), 7, false)                          // 17:00
	record(laptop, "claude-a.json", now.Add(-26*time.Hour), 1000, false)                       // outside 24h, inside 7d
	record(laptop, "claude-a.json", time.Date(2026, 11, 20, 23, 59, 0, 0, time.UTC), 5, false) // Nov 20 UTC

	day, errDay := tracker.History("24h", now)
	if errDay != nil {
		t.Fatal(errDay)
	}
	if day.Granularity != "hour" || len(day.Buckets) != 24 || !day.Buckets[23].Equal(time.Date(2026, 11, 27, 20, 0, 0, 0, time.UTC)) {
		t.Fatalf("24h buckets = %s, %d, last %v", day.Granularity, len(day.Buckets), day.Buckets[len(day.Buckets)-1])
	}
	if len(day.Accounts) != 2 || day.Accounts[0].ID != "claude-a.json" {
		t.Fatalf("24h accounts = %+v", day.Accounts)
	}
	if current := day.Accounts[0].Points[23]; current.Requests != 2 || current.Failures != 1 || current.InputTokens != 150 {
		t.Fatalf("current hour for claude-a = %+v", current)
	}
	if busy := day.Accounts[1].Points[20]; day.Accounts[1].ID != "claude-b.json" || busy.InputTokens != 7 {
		t.Fatalf("17:00 for claude-b = %+v", day.Accounts[1])
	}
	if len(day.Machines) != 2 || day.Machines[0].ID != KeyID(laptop) {
		t.Fatalf("24h machines = %+v", day.Machines)
	}

	month, errMonth := tracker.History("30d", now)
	if errMonth != nil {
		t.Fatal(errMonth)
	}
	if month.Granularity != "day" || len(month.Buckets) != 30 || !month.Buckets[29].Equal(time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("30d buckets = %s, %d, last %v", month.Granularity, len(month.Buckets), month.Buckets[29])
	}
	points := month.Accounts[0].Points
	if points[29].InputTokens != 150 || points[28].InputTokens != 1000 || points[22].InputTokens != 5 {
		t.Fatalf("30d claude-a days = today %+v, yesterday %+v, Nov 20 %+v", points[29], points[28], points[22])
	}

	if _, errRange := tracker.History("1y", now); errRange == nil {
		t.Fatal("unknown range accepted")
	}
}

func TestHistoryPrunesAndPersists(t *testing.T) {
	now := time.Date(2026, 11, 27, 20, 0, 0, 0, time.UTC)
	tracker := NewTracker()
	tracker.now = func() time.Time { return now }
	ctx := context.Background()
	tracker.HandleUsage(ctx, coreusage.Record{AuthID: "old.json", RequestedAt: now.Add(-100 * 24 * time.Hour), Detail: coreusage.Detail{InputTokens: 1}})
	tracker.HandleUsage(ctx, coreusage.Record{AuthID: "week.json", RequestedAt: now.Add(-9 * 24 * time.Hour), Detail: coreusage.Detail{InputTokens: 2}})
	now = now.Add(time.Hour) // the next hour's first record prunes expired buckets
	tracker.HandleUsage(ctx, coreusage.Record{AuthID: "new.json", RequestedAt: now, Detail: coreusage.Detail{InputTokens: 3}})

	for key := range tracker.hourly {
		if key.id != "new.json" {
			t.Fatalf("hourly bucket kept past 8 days: %+v", key)
		}
	}
	for key := range tracker.daily {
		if key.id == "old.json" {
			t.Fatalf("daily bucket kept past 92 days: %+v", key)
		}
	}

	path := filepath.Join(t.TempDir(), "hubstats.json")
	if errSave := tracker.Save(path); errSave != nil {
		t.Fatal(errSave)
	}
	restored := NewTracker()
	restored.now = func() time.Time { return now }
	if errLoad := restored.Load(path); errLoad != nil {
		t.Fatal(errLoad)
	}
	history, _ := restored.History("30d", now)
	ids := map[string]int64{}
	for _, series := range history.Accounts {
		for _, point := range series.Points {
			ids[series.ID] += point.InputTokens
		}
	}
	if len(ids) != 2 || ids["week.json"] != 2 || ids["new.json"] != 3 {
		t.Fatalf("restored 30d history = %v", ids)
	}
}
