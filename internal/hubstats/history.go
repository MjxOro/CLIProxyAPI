package hubstats

import (
	"fmt"
	"sort"
	"strings"
	"time"

	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

// History retention: hourly buckets back the 24h and 7d views, daily buckets (UTC days)
// the 30d and 90d views. Both keep one bucket of slack for the partial current one.
const (
	hourlyRetention = 8 * 24 * time.Hour
	dailyRetention  = 92 * 24 * time.Hour
)

// Series kinds.
const (
	kindAccount = "account"
	kindMachine = "machine"
)

// Point is the usage within one history bucket.
type Point struct {
	Requests         int64 `json:"requests"`
	Failures         int64 `json:"failures"`
	InputTokens      int64 `json:"input_tokens"`
	OutputTokens     int64 `json:"output_tokens"`
	CacheReadTokens  int64 `json:"cache_read_tokens"`
	CacheWriteTokens int64 `json:"cache_write_tokens"`
}

func (p Point) tokens() int64 {
	return p.InputTokens + p.OutputTokens + p.CacheReadTokens + p.CacheWriteTokens
}

// historyKey identifies one bucket of one account or machine.
type historyKey struct {
	kind  string
	id    string
	start int64 // bucket start, unix seconds UTC
}

// historyEntry is a bucket as saved to disk.
type historyEntry struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	Start int64  `json:"start"`
	Point
}

// HistorySeries is one account's or machine's points, aligned with History.Buckets.
type HistorySeries struct {
	ID     string  `json:"id"`
	Points []Point `json:"points"`
}

// History is usage over a time range, bucketed by hour or UTC day.
type History struct {
	Range       string          `json:"range"`
	Granularity string          `json:"granularity"`
	Buckets     []time.Time     `json:"buckets"`
	Accounts    []HistorySeries `json:"accounts"`
	Machines    []HistorySeries `json:"machines"`
}

// historyRanges maps a range name to its bucket size and bucket count.
var historyRanges = map[string]struct {
	step  time.Duration
	count int
}{
	"24h": {time.Hour, 24},
	"7d":  {time.Hour, 7 * 24},
	"30d": {24 * time.Hour, 30},
	"90d": {24 * time.Hour, 90},
}

// recordHistoryLocked adds one usage record to the hourly and daily buckets of its
// account and machine. The caller holds t.mu.
func (t *Tracker) recordHistoryLocked(record coreusage.Record, at time.Time) {
	point := pointFromRecord(record)
	hour := at.UTC().Truncate(time.Hour).Unix()
	day := at.UTC().Truncate(24 * time.Hour).Unix()
	add := func(kind, id string) {
		addPoint(t.hourly, historyKey{kind: kind, id: id, start: hour}, point)
		addPoint(t.daily, historyKey{kind: kind, id: id, start: day}, point)
	}
	if authID := strings.TrimSpace(record.AuthID); authID != "" {
		add(kindAccount, authID)
	}
	if strings.TrimSpace(record.APIKey) != "" {
		add(kindMachine, KeyID(record.APIKey))
	}
	if now := t.now().UTC().Truncate(time.Hour); !now.Equal(t.prunedAt) {
		t.pruneHistoryLocked(now)
		t.prunedAt = now
	}
}

func (t *Tracker) pruneHistoryLocked(now time.Time) {
	hourlyCutoff := now.Add(-hourlyRetention).Unix()
	for key := range t.hourly {
		if key.start < hourlyCutoff {
			delete(t.hourly, key)
		}
	}
	dailyCutoff := now.Add(-dailyRetention).Unix()
	for key := range t.daily {
		if key.start < dailyCutoff {
			delete(t.daily, key)
		}
	}
}

// History returns usage for rangeName ("24h", "7d", "30d" or "90d") ending with the
// bucket that contains now. Series without activity in the range are left out; the rest
// are ordered by total tokens, busiest first.
func (t *Tracker) History(rangeName string, now time.Time) (History, error) {
	spec, ok := historyRanges[rangeName]
	if !ok {
		return History{}, fmt.Errorf("unknown range %q (use 24h, 7d, 30d or 90d)", rangeName)
	}
	last := now.UTC().Truncate(spec.step)
	first := last.Add(-time.Duration(spec.count-1) * spec.step)
	history := History{Range: rangeName, Granularity: "hour", Buckets: make([]time.Time, spec.count)}
	if spec.step == 24*time.Hour {
		history.Granularity = "day"
	}
	for i := range history.Buckets {
		history.Buckets[i] = first.Add(time.Duration(i) * spec.step)
	}

	series := map[string]map[string][]Point{kindAccount: {}, kindMachine: {}}
	t.mu.Lock()
	buckets := t.hourly
	if spec.step == 24*time.Hour {
		buckets = t.daily
	}
	firstUnix, lastUnix, stepSeconds := first.Unix(), last.Unix(), int64(spec.step/time.Second)
	for key, point := range buckets {
		if key.start < firstUnix || key.start > lastUnix {
			continue
		}
		byID := series[key.kind]
		if byID == nil {
			continue
		}
		points := byID[key.id]
		if points == nil {
			points = make([]Point, spec.count)
			byID[key.id] = points
		}
		points[(key.start-firstUnix)/stepSeconds] = *point
	}
	t.mu.Unlock()

	history.Accounts = sortedSeries(series[kindAccount])
	history.Machines = sortedSeries(series[kindMachine])
	return history, nil
}

func sortedSeries(byID map[string][]Point) []HistorySeries {
	out := make([]HistorySeries, 0, len(byID))
	totals := make(map[string]int64, len(byID))
	for id, points := range byID {
		var total int64
		for _, point := range points {
			total += point.tokens() + point.Requests
		}
		totals[id] = total
		out = append(out, HistorySeries{ID: id, Points: points})
	}
	sort.Slice(out, func(i, j int) bool {
		if totals[out[i].ID] != totals[out[j].ID] {
			return totals[out[i].ID] > totals[out[j].ID]
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func pointFromRecord(record coreusage.Record) Point {
	cacheRead := record.Detail.CacheReadTokens
	if cacheRead == 0 {
		cacheRead = record.Detail.CachedTokens
	}
	point := Point{
		Requests:         1,
		InputTokens:      record.Detail.InputTokens,
		OutputTokens:     record.Detail.OutputTokens,
		CacheReadTokens:  cacheRead,
		CacheWriteTokens: record.Detail.CacheCreationTokens,
	}
	if record.Failed {
		point.Failures = 1
	}
	return point
}

func addPoint(buckets map[historyKey]*Point, key historyKey, add Point) {
	point := buckets[key]
	if point == nil {
		point = &Point{}
		buckets[key] = point
	}
	point.Requests += add.Requests
	point.Failures += add.Failures
	point.InputTokens += add.InputTokens
	point.OutputTokens += add.OutputTokens
	point.CacheReadTokens += add.CacheReadTokens
	point.CacheWriteTokens += add.CacheWriteTokens
}

func historyEntries(buckets map[historyKey]*Point) []historyEntry {
	entries := make([]historyEntry, 0, len(buckets))
	for key, point := range buckets {
		entries = append(entries, historyEntry{Kind: key.kind, ID: key.id, Start: key.start, Point: *point})
	}
	return entries
}

func historyBuckets(entries []historyEntry) map[historyKey]*Point {
	buckets := make(map[historyKey]*Point, len(entries))
	for _, entry := range entries {
		if entry.ID == "" || (entry.Kind != kindAccount && entry.Kind != kindMachine) {
			continue
		}
		point := entry.Point
		buckets[historyKey{kind: entry.Kind, id: entry.ID, start: entry.Start}] = &point
	}
	return buckets
}
