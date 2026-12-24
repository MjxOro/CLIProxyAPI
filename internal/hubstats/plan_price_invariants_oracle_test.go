package hubstats

import (
	"fmt"
	"math"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

// Translates TLA+ invariants NoNegativeZeroExposed and ClearPrice from
// specs/hub_plan_price_state.tla.
func TestPlanPriceInvariantsOracle_SetNegZeroAndClearExisting(t *testing.T) {
	tracker := openTracker(t, filepath.Join(t.TempDir(), "hub.db"))

	seed := 20.0
	if err := tracker.SetPlanPrice("claude-a.json", &seed); err != nil {
		t.Fatalf("seed plan price: %v", err)
	}
	if got, ok := tracker.PlanPrices()["claude-a.json"]; !ok || got != 20.0 {
		t.Fatalf("seeded plan price = (%v, ok=%v), want (20, true)", got, ok)
	}

	if err := tracker.SetPlanPrice("claude-a.json", nil); err != nil {
		t.Fatalf("clear plan price: %v", err)
	}
	if got, ok := tracker.PlanPrices()["claude-a.json"]; ok {
		t.Fatalf("cleared plan price still present: %v", got)
	}

	negZero := math.Copysign(0, -1)
	if err := tracker.SetPlanPrice("claude-a.json", &negZero); err != nil {
		t.Fatalf("set -0.0 plan price: %v", err)
	}
	got, ok := tracker.PlanPrices()["claude-a.json"]
	if !ok || got != 0 || math.Signbit(got) {
		t.Fatalf("PlanPrices()[claude-a.json] = %g (signbit=%v, ok=%v), want +0.0", got, math.Signbit(got), ok)
	}
}

// Translates TLA+ invariants ReadSkipsInvalidAccountID, ReadNeverExposesBadAmount,
// and ValidRowsSurviveCorruptRows from specs/hub_plan_price_state.tla.
func TestPlanPriceInvariantsOracle_ReadSkipsInvalidAccountIDsAndPreservesValid(t *testing.T) {
	tracker := openTracker(t, filepath.Join(t.TempDir(), "hub.db"))
	p1, p2 := 20.0, 100.0
	if err := tracker.SetPlanPrice("a-valid.json", &p1); err != nil {
		t.Fatal(err)
	}
	if err := tracker.SetPlanPrice("z-valid.json", &p2); err != nil {
		t.Fatal(err)
	}

	badIDs := []string{"", "   ", "bad\nid", "nul\x00id"}
	for _, badID := range badIDs {
		if _, err := tracker.db.Exec(`INSERT INTO plan_prices (account_id, monthly_usd) VALUES (?, 50.0)`, badID); err != nil {
			t.Fatalf("seed corrupt account_id %q: %v", badID, err)
		}
	}
	if _, err := tracker.db.Exec(`INSERT INTO plan_prices (account_id, monthly_usd) VALUES ('c-neg.json', -1.0), ('d-inf.json', 9e999)`); err != nil {
		t.Fatalf("seed corrupt amounts: %v", err)
	}

	prices := tracker.PlanPrices()
	if prices["a-valid.json"] != 20.0 || prices["z-valid.json"] != 100.0 {
		t.Fatalf("valid rows lost after corrupt rows: %+v", prices)
	}
	for _, badID := range badIDs {
		if val, exists := prices[badID]; exists {
			t.Fatalf("corrupt account_id %q leaked into PlanPrices(): %v", badID, val)
		}
	}
	for _, badAmtID := range []string{"c-neg.json", "d-inf.json"} {
		if val, exists := prices[badAmtID]; exists {
			t.Fatalf("corrupt amount row %q leaked into PlanPrices(): %v", badAmtID, val)
		}
	}
}

// Translates TLA+ invariants CloseLinearizable and CloserBoundedWhenNotClosing
// from specs/hub_plan_price_state.tla.
// A concurrent second Close() must block until the first Close() finishes closing db.
func TestPlanPriceInvariantsOracle_ConcurrentCloseIsLinearizable(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "hub.db")
	tracker := NewTracker()
	if errOpen := tracker.Open(dbPath, ""); errOpen != nil {
		t.Fatal(errOpen)
	}
	t.Cleanup(tracker.Close)

	// Hold flushMu so the first Close() stops writeLoop and parks inside flush().
	tracker.flushMu.Lock()
	close1Done := make(chan struct{})
	go func() {
		defer close(close1Done)
		tracker.Close()
	}()

	// Wait deterministically until the first Close() has claimed shutdown (t.stop == nil).
	for {
		tracker.mu.Lock()
		claimed := tracker.stop == nil
		tracker.mu.Unlock()
		if claimed {
			break
		}
		runtime.Gosched()
	}

	close2Done := make(chan struct{})
	go func() {
		defer close(close2Done)
		tracker.Close()
	}()

	select {
	case <-close2Done:
		stillOpen := tracker.open()
		tracker.flushMu.Unlock()
		<-close1Done
		if stillOpen {
			t.Fatalf("second Close() returned while first Close() was still closing the database")
		}
	case <-time.After(100 * time.Millisecond):
		tracker.flushMu.Unlock()
		<-close1Done
		<-close2Done
	}

	if tracker.open() {
		t.Fatal("tracker still reports open after both Close() calls returned")
	}
	if errReopen := tracker.Open(dbPath, ""); errReopen != nil {
		t.Fatalf("Open after synchronized Close() failed: %v", errReopen)
	}
}

// Translates TLA+ invariants NoInvalidWritePersisted, NoNegativeZeroExposed,
// ReadNeverExposesBadAmount, and ReadSkipsInvalidAccountID under -race concurrency.
func TestPlanPriceInvariantsOracle_ConcurrentSetClearAndRead(t *testing.T) {
	tracker := openTracker(t, filepath.Join(t.TempDir(), "hub.db"))
	valid := []float64{math.Copysign(0, -1), 0, 20, 100}

	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	for w := range 3 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			id := fmt.Sprintf("acct-%d.json", worker)
			for i := range 20 {
				switch i % 4 {
				case 0:
					v := valid[(worker+i)%len(valid)]
					if err := tracker.SetPlanPrice(id, &v); err != nil {
						errCh <- fmt.Errorf("SetPlanPrice(%s, %g): %w", id, v, err)
						return
					}
				case 1:
					if err := tracker.SetPlanPrice(id, nil); err != nil {
						errCh <- fmt.Errorf("clear SetPlanPrice(%s, nil): %w", id, err)
						return
					}
				case 2:
					bad := math.NaN()
					if err := tracker.SetPlanPrice("bad\nid", &bad); err == nil {
						errCh <- fmt.Errorf("invalid account/amount write unexpectedly succeeded")
						return
					}
				case 3:
					for k, p := range tracker.PlanPrices() {
						if k == "" || k == "bad\nid" || math.IsNaN(p) || math.IsInf(p, 0) || p < 0 || math.Signbit(p) {
							errCh <- fmt.Errorf("invariant violated for %q: %g (signbit=%v)", k, p, math.Signbit(p))
							return
						}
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
