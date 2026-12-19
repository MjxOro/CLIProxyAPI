package auth

import (
	"math"
	"net/http"
	"testing"
	"time"
)

func TestObservedQuotaWindows_GoogleAIUltraMonthlyAllowance(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	resetStr := "2027-01-01T00:00:00Z"
	resetTime, _ := time.Parse(time.RFC3339, resetStr)

	t.Run("partial usage maps remainingPercentage to used_percent", func(t *testing.T) {
		state := QuotaState{
			ObservedAt: now,
			Signals: map[string]string{
				http.CanonicalHeaderKey("X-Google-Ai-Ultra-Remaining-Percentage"): "62.5",
				http.CanonicalHeaderKey("X-Google-Ai-Ultra-Reset-Time"):           resetStr,
			},
		}
		windows := ObservedQuotaWindows("google-ai-ultra", state, now)
		if len(windows) != 1 {
			t.Fatalf("len(windows) = %d, want 1", len(windows))
		}
		w := windows[0]
		if w.Name != "monthly" {
			t.Fatalf("Name = %q, want monthly", w.Name)
		}
		if w.Weekly {
			t.Fatalf("Weekly = true, want false")
		}
		if w.UsedPercent == nil || math.Abs(*w.UsedPercent-37.5) > 0.01 {
			t.Fatalf("UsedPercent = %v, want 37.5", w.UsedPercent)
		}
		if w.ResetsAt == nil || !w.ResetsAt.Equal(resetTime) {
			t.Fatalf("ResetsAt = %v, want %v", w.ResetsAt, resetTime)
		}
		if w.Exhausted {
			t.Fatalf("Exhausted = true, want false")
		}
	})

	t.Run("zero remaining marks monthly window exhausted", func(t *testing.T) {
		state := QuotaState{
			ObservedAt: now,
			Signals: map[string]string{
				http.CanonicalHeaderKey("X-Google-Ai-Ultra-Remaining-Percentage"): "0",
				http.CanonicalHeaderKey("X-Google-Ai-Ultra-Reset-Time"):           resetStr,
			},
		}
		windows := ObservedQuotaWindows("google-ai-ultra", state, now)
		if len(windows) != 1 {
			t.Fatalf("len(windows) = %d, want 1", len(windows))
		}
		if !windows[0].Exhausted {
			t.Fatalf("Exhausted = false for remaining=0, want true")
		}
		if windows[0].UsedPercent == nil || math.Abs(*windows[0].UsedPercent-100) > 0.01 {
			t.Fatalf("UsedPercent = %v, want 100", windows[0].UsedPercent)
		}
	})
}
