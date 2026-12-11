package auth

import (
	"strconv"
	"testing"
	"time"
)

func TestObservedQuotaWindowsClaudeView(t *testing.T) {
	observedAt := time.Unix(1_800_000_000, 0)
	quota := QuotaState{ObservedAt: observedAt, Signals: map[string]string{
		"Anthropic-Ratelimit-Unified-5h-Status":      "rejected",
		"Anthropic-Ratelimit-Unified-5h-Utilization": "1.02",
		"Anthropic-Ratelimit-Unified-5h-Reset":       strconv.FormatInt(observedAt.Add(2*time.Hour).Unix(), 10),
		"Anthropic-Ratelimit-Unified-7d-Status":      "allowed",
		"Anthropic-Ratelimit-Unified-7d-Utilization": "0.35",
		"Anthropic-Ratelimit-Unified-7d-Reset":       strconv.FormatInt(observedAt.Add(3*24*time.Hour).Unix(), 10),
	}}

	windows := ObservedQuotaWindows("claude", quota, observedAt.Add(time.Minute))
	if len(windows) != 2 {
		t.Fatalf("windows = %+v, want 5h and 7d", windows)
	}
	short, long := windows[0], windows[1]
	if short.Name != "5h" || short.Weekly || !short.Exhausted || short.UsedPercent == nil || *short.UsedPercent != 102 {
		t.Fatalf("5h window = %+v", short)
	}
	if long.Name != "7d" || !long.Weekly || long.Exhausted || long.UsedPercent == nil || *long.UsedPercent != 35 ||
		long.ResetsAt == nil || !long.ResetsAt.Equal(observedAt.Add(3*24*time.Hour)) {
		t.Fatalf("7d window = %+v", long)
	}

	// After the 5h reset the window is no longer reported as exhausted.
	windows = ObservedQuotaWindows("claude", quota, observedAt.Add(3*time.Hour))
	if windows[0].Exhausted {
		t.Fatalf("5h window after reset = %+v", windows[0])
	}
	if got := ObservedQuotaWindows("kimi", quota, observedAt); len(got) != 0 {
		t.Fatalf("provider without quota observation = %+v", got)
	}
}

func TestObservedQuotaWindowsCodex(t *testing.T) {
	observedAt := time.Unix(1_800_000_000, 0)
	now := observedAt.Add(time.Minute)

	tests := []struct {
		name          string
		signals       map[string]string
		wantReset     time.Time
		wantExhausted bool
	}{
		{
			name: "secondary is the weekly window by length",
			signals: map[string]string{
				"X-Codex-Primary-Used-Percent":          "20",
				"X-Codex-Primary-Window-Minutes":        "300",
				"X-Codex-Primary-Reset-After-Seconds":   "3600",
				"X-Codex-Secondary-Used-Percent":        "40",
				"X-Codex-Secondary-Window-Minutes":      "10080",
				"X-Codex-Secondary-Reset-After-Seconds": "86400",
			},
			wantReset: observedAt.Add(24 * time.Hour),
		},
		{
			name: "primary carrying the longer window is weekly",
			signals: map[string]string{
				"X-Codex-Primary-Window-Minutes":   "10080",
				"X-Codex-Primary-Reset-At":         strconv.FormatInt(observedAt.Add(48*time.Hour).Unix(), 10),
				"X-Codex-Secondary-Window-Minutes": "300",
				"X-Codex-Secondary-Used-Percent":   "100",
				"X-Codex-Secondary-Reset-At":       strconv.FormatInt(observedAt.Add(2*time.Hour).Unix(), 10),
			},
			wantReset:     observedAt.Add(48 * time.Hour),
			wantExhausted: true,
		},
		{
			name: "used-up window that already reset is not exhausted",
			signals: map[string]string{
				"X-Codex-Primary-Used-Percent":        "100",
				"X-Codex-Primary-Window-Minutes":      "300",
				"X-Codex-Primary-Reset-After-Seconds": "30",
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := observedQuotaWindows("codex", QuotaState{ObservedAt: observedAt, Signals: test.signals}, now)
			if !got.weeklyReset.Equal(test.wantReset) || got.exhausted != test.wantExhausted {
				t.Fatalf("windows = %+v, want reset %v exhausted %v", got, test.wantReset, test.wantExhausted)
			}
		})
	}
}
