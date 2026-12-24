package hubstats

import (
	"context"
	"fmt"
	"math"
	"path/filepath"
	"sync"
	"testing"
	"time"

	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

func TestPlanPriceOracle_RejectsInvalidAccountIDAndAmounts(t *testing.T) {
	tracker := openTracker(t, filepath.Join(t.TempDir(), "hub.db"))

	valid := 20.0
	if errSeed := tracker.SetPlanPrice("claude-valid.json", &valid); errSeed != nil {
		t.Fatalf("seed valid plan price: %v", errSeed)
	}

	badIDs := []struct {
		name string
		id   string
	}{
		{"empty", ""},
		{"whitespace", "   "},
		{"newline", "claude\nfoo"},
		{"nul byte", "claude\x00bar"},
	}
	for _, tc := range badIDs {
		t.Run("bad_id/"+tc.name, func(t *testing.T) {
			if errSet := tracker.SetPlanPrice(tc.id, &valid); errSet == nil {
				t.Fatalf("SetPlanPrice(%q, 20) succeeded, want validation error", tc.id)
			}
			if errDel := tracker.SetPlanPrice(tc.id, nil); errDel == nil {
				t.Fatalf("SetPlanPrice(%q, nil) succeeded, want validation error", tc.id)
			}
		})
	}

	badAmounts := []struct {
		name string
		val  float64
	}{
		{"negative", -1},
		{"negative cent", -0.01},
		{"nan", math.NaN()},
		{"positive inf", math.Inf(1)},
		{"negative inf", math.Inf(-1)},
	}
	for _, tc := range badAmounts {
		t.Run("bad_amount/"+tc.name, func(t *testing.T) {
			v := tc.val
			if errSet := tracker.SetPlanPrice("claude-valid.json", &v); errSet == nil {
				t.Fatalf("SetPlanPrice(valid, %v) succeeded, want validation error", v)
			}
		})
	}

	prices := tracker.PlanPrices()
	if got, ok := prices["claude-valid.json"]; !ok || got != 20.0 {
		t.Fatalf("valid plan price clobbered: got=%v ok=%v prices=%+v", got, ok, prices)
	}
	if len(prices) != 1 {
		t.Fatalf("unexpected rows persisted in plan_prices: %+v", prices)
	}
}

func TestPlanPriceOracle_NormalizesNegativeZero(t *testing.T) {
	tracker := openTracker(t, filepath.Join(t.TempDir(), "hub.db"))
	negZero := math.Copysign(0, -1)
	if errSet := tracker.SetPlanPrice("free-tier.json", &negZero); errSet != nil {
		t.Fatalf("SetPlanPrice(-0.0): %v", errSet)
	}
	prices := tracker.PlanPrices()
	got, ok := prices["free-tier.json"]
	if !ok || got != 0 || math.Signbit(got) {
		t.Fatalf("PlanPrices()[free-tier.json] = %g (signbit=%v, ok=%v), want +0.0", got, math.Signbit(got), ok)
	}
}

func TestPlanPriceOracle_CorruptRowDoesNotPoisonOtherAccounts(t *testing.T) {
	tracker := openTracker(t, filepath.Join(t.TempDir(), "hub.db"))

	p1, p2 := 100.0, 200.0
	if err := tracker.SetPlanPrice("a-first.json", &p1); err != nil {
		t.Fatal(err)
	}
	if err := tracker.SetPlanPrice("z-last.json", &p2); err != nil {
		t.Fatal(err)
	}
	// Simulate legacy corrupt values in SQLite (no CHECK constraint on monthly_usd).
	if _, err := tracker.db.Exec(`INSERT INTO plan_prices (account_id, monthly_usd) VALUES ('c-neg.json', -5.0), ('d-inf.json', 9e999)`); err != nil {
		t.Fatal(err)
	}

	prices := tracker.PlanPrices()
	if prices["a-first.json"] != 100.0 || prices["z-last.json"] != 200.0 {
		t.Fatalf("valid plan prices lost after corrupt row: %+v", prices)
	}
	for _, corruptID := range []string{"c-neg.json", "d-inf.json"} {
		if val, exists := prices[corruptID]; exists {
			t.Fatalf("corrupt row %q leaked into PlanPrices: %v", corruptID, val)
		}
	}
}

func TestPlanPriceOracle_ConcurrentReadsWritesAndUsage(t *testing.T) {
	tracker := openTracker(t, filepath.Join(t.TempDir(), "hub.db"))
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	tracker.now = func() time.Time { return now }

	var wg sync.WaitGroup
	errCh := make(chan error, 32)
	validValues := []float64{0, 20, 100, 200}

	for w := range 4 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range 25 {
				id := fmt.Sprintf("acct-%d.json", worker)
				if i%5 == 0 {
					bad := math.NaN()
					if err := tracker.SetPlanPrice(id, &bad); err == nil {
						errCh <- fmt.Errorf("worker %d iter %d: NaN accepted", worker, i)
						return
					}
					continue
				}
				v := validValues[(worker+i)%len(validValues)]
				if err := tracker.SetPlanPrice(id, &v); err != nil {
					errCh <- fmt.Errorf("worker %d iter %d: SetPlanPrice(%v): %w", worker, i, v, err)
					return
				}
			}
		}(w)
	}

	for w := range 4 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range 25 {
				tracker.HandleUsage(context.Background(), coreusage.Record{
					AuthID:      fmt.Sprintf("acct-%d.json", worker),
					Provider:    "claude",
					Model:       "claude-opus-5-5",
					RequestedAt: now.Add(time.Duration(i) * time.Second),
					Detail:      coreusage.Detail{InputTokens: 100, OutputTokens: 10},
				})
				for id, price := range tracker.PlanPrices() {
					if math.IsNaN(price) || math.IsInf(price, 0) || price < 0 {
						errCh <- fmt.Errorf("invalid price observed for %s: %v", id, price)
						return
					}
				}
			}
		}(w)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}
