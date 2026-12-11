package hubstats

import (
	"database/sql"
	"fmt"
	"sort"
	"time"
)

// Series kinds (usage_totals.kind).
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

// History returns usage for rangeName ("24h", "7d", "30d" or "90d") ending with the
// bucket that contains now. Series without activity in the range are left out; the rest
// are ordered by activity, busiest first.
func (t *Tracker) History(rangeName string, now time.Time) (History, error) {
	spec, ok := historyRanges[rangeName]
	if !ok {
		return History{}, fmt.Errorf("unknown range %q (use 24h, 7d, 30d or 90d)", rangeName)
	}
	last := now.UTC().Truncate(spec.step)
	first := last.Add(-time.Duration(spec.count-1) * spec.step)
	history := History{
		Range:       rangeName,
		Granularity: "hour",
		Buckets:     make([]time.Time, spec.count),
		Accounts:    []HistorySeries{},
		Machines:    []HistorySeries{},
	}
	if spec.step == 24*time.Hour {
		history.Granularity = "day"
	}
	for i := range history.Buckets {
		history.Buckets[i] = first.Add(time.Duration(i) * spec.step)
	}

	db := t.flushForRead()
	if db == nil {
		return history, nil
	}
	end := last.Add(spec.step)
	var errQuery error
	if history.Accounts, errQuery = querySeries(db, "auth_id", first, end, spec.step, spec.count); errQuery != nil {
		return History{}, fmt.Errorf("read account history: %w", errQuery)
	}
	if history.Machines, errQuery = querySeries(db, "key_id", first, end, spec.step, spec.count); errQuery != nil {
		return History{}, fmt.Errorf("read machine history: %w", errQuery)
	}
	return history, nil
}

// querySeries sums usage_events per id and bucket. column is "auth_id" or "key_id".
func querySeries(db *sql.DB, column string, first, end time.Time, step time.Duration, count int) ([]HistorySeries, error) {
	if column != "auth_id" && column != "key_id" {
		return nil, fmt.Errorf("unknown series column %q", column)
	}
	rows, errQuery := db.Query(`SELECT `+column+`, (at / 1000 - ?) / ?, SUM(requests), SUM(failures), SUM(input_tokens),
		SUM(output_tokens), SUM(cache_read_tokens), SUM(cache_write_tokens)
		FROM usage_events WHERE `+column+` <> '' AND at >= ? AND at < ? GROUP BY 1, 2`,
		first.Unix(), int64(step/time.Second), first.UnixMilli(), end.UnixMilli())
	if errQuery != nil {
		return nil, errQuery
	}
	byID := map[string][]Point{}
	for rows.Next() {
		var id string
		var index int
		var point Point
		if errScan := rows.Scan(&id, &index, &point.Requests, &point.Failures, &point.InputTokens, &point.OutputTokens,
			&point.CacheReadTokens, &point.CacheWriteTokens); errScan != nil {
			closeRows(rows)
			return nil, errScan
		}
		if index < 0 || index >= count {
			continue
		}
		points := byID[id]
		if points == nil {
			points = make([]Point, count)
			byID[id] = points
		}
		points[index] = point
	}
	if errRows := closeRowsErr(rows); errRows != nil {
		return nil, errRows
	}
	return sortedSeries(byID), nil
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
