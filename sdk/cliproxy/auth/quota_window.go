package auth

import (
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// QuotaWindow is one subscription usage window read from a credential's passive quota
// snapshot (Claude anthropic-ratelimit-unified-*, Codex x-codex-*).
type QuotaWindow struct {
	// Name is the upstream window label: "5h" or "7d" for Claude, "primary" or
	// "secondary" for Codex.
	Name string `json:"name"`
	// Weekly marks the long window that soonest-reset routing ranks by.
	Weekly bool `json:"weekly"`
	// UsedPercent is the reported usage from 0 to 100, when reported.
	UsedPercent *float64 `json:"used_percent,omitempty"`
	// ResetsAt is when the window resets, when reported.
	ResetsAt *time.Time `json:"resets_at,omitempty"`
	// Exhausted reports that the window is used up and has not reset yet.
	Exhausted bool `json:"exhausted"`
}

// ObservedQuotaWindows lists the usage windows known for a credential as of now, short
// window first. Providers without quota observation report none.
func ObservedQuotaWindows(provider string, quota QuotaState, now time.Time) []QuotaWindow {
	long, short := parseQuotaWindows(provider, quota)
	out := make([]QuotaWindow, 0, 2)
	for _, window := range []quotaWindow{short, long} {
		if !window.known {
			continue
		}
		view := QuotaWindow{
			Name:      window.name,
			Weekly:    window.name == long.name,
			Exhausted: window.exhaustedAt(quota.ObservedAt, now),
		}
		if window.hasUsed {
			used := window.usedPercent
			view.UsedPercent = &used
		}
		if !window.reset.IsZero() {
			reset := window.reset.UTC()
			view.ResetsAt = &reset
		}
		out = append(out, view)
	}
	return out
}

// quotaWindows summarizes a credential's subscription windows as of a point in time.
type quotaWindows struct {
	// weeklyReset is when the long window resets; zero when unknown or already passed.
	weeklyReset time.Time
	// exhausted reports that a window is used up and has not reset yet.
	exhausted bool
}

// quotaWindow is one usage window parsed from quota signals.
type quotaWindow struct {
	name        string
	known       bool
	usedUp      bool
	hasUsed     bool
	usedPercent float64
	reset       time.Time
	length      time.Duration
}

// exhaustedAt reports whether the window is used up at now. A used-up window without a
// reset holds for its length after the observation.
func (w quotaWindow) exhaustedAt(observedAt, now time.Time) bool {
	if !w.usedUp {
		return false
	}
	if !w.reset.IsZero() {
		return w.reset.After(now)
	}
	return observedAt.Add(w.length).After(now)
}

const (
	claudeFiveHourWindow = 5 * time.Hour
	claudeWeeklyWindow   = 7 * 24 * time.Hour
	// codexFallbackWindow is assumed for a used-up Codex window that reports no length.
	codexFallbackWindow = 5 * time.Hour
)

// observedQuotaWindows reads the passive quota snapshot recorded for a credential.
// Providers without quota observation report nothing known.
func observedQuotaWindows(provider string, quota QuotaState, now time.Time) quotaWindows {
	long, short := parseQuotaWindows(provider, quota)
	var out quotaWindows
	if long.reset.After(now) {
		out.weeklyReset = long.reset
	}
	out.exhausted = long.exhaustedAt(quota.ObservedAt, now) || short.exhaustedAt(quota.ObservedAt, now)
	return out
}

// parseQuotaWindows returns the long (weekly) and short windows of a quota snapshot.
func parseQuotaWindows(provider string, quota QuotaState) (long, short quotaWindow) {
	if len(quota.Signals) == 0 {
		return quotaWindow{}, quotaWindow{}
	}
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "claude":
		return claudeQuotaWindow(quota.Signals, "7d", claudeWeeklyWindow), claudeQuotaWindow(quota.Signals, "5h", claudeFiveHourWindow)
	case "codex":
		return codexQuotaWindows(quota.Signals, quota.ObservedAt)
	case "google-ai-ultra":
		return quotaWindow{}, googleAIUltraQuotaWindow(quota.Signals)
	default:
		return quotaWindow{}, quotaWindow{}
	}
}

// googleAIUltraQuotaWindow maps the monthly plan allowance: the upstream reports the
// remaining percentage; the dashboard shows used percent.
func googleAIUltraQuotaWindow(signals map[string]string) quotaWindow {
	remaining, hasRemaining := quotaSignalFloat(signals, "X-Google-Ai-Ultra-Remaining-Percentage")
	reset, hasReset := quotaSignalTime(signals, "X-Google-Ai-Ultra-Reset-Time")
	if !hasRemaining && !hasReset {
		return quotaWindow{}
	}
	window := quotaWindow{
		name:   "monthly",
		known:  true,
		reset:  reset,
		length: 30 * 24 * time.Hour,
	}
	if hasRemaining {
		if remaining < 0 {
			remaining = 0
		}
		if remaining > 100 {
			remaining = 100
		}
		used := 100 - remaining
		window.usedPercent = used
		window.hasUsed = true
		window.usedUp = remaining <= 0
	}
	return window
}

func claudeQuotaWindow(signals map[string]string, label string, length time.Duration) quotaWindow {
	prefix := "Anthropic-Ratelimit-Unified-" + label + "-"
	status := quotaSignal(signals, prefix+"Status")
	utilization, hasUtilization := quotaSignalFloat(signals, prefix+"Utilization")
	reset, _ := quotaSignalTime(signals, prefix+"Reset")
	return quotaWindow{
		name:        label,
		known:       status != "" || hasUtilization || !reset.IsZero(),
		usedUp:      strings.EqualFold(status, "rejected") || (hasUtilization && utilization >= 1),
		hasUsed:     hasUtilization,
		usedPercent: utilization * 100,
		reset:       reset,
		length:      length,
	}
}

// codexQuotaWindows returns the long and short Codex windows. The window with the longer
// reported length is the weekly one; without lengths, secondary is weekly.
func codexQuotaWindows(signals map[string]string, observedAt time.Time) (long, short quotaWindow) {
	primary := codexQuotaWindow(signals, "primary", observedAt)
	secondary := codexQuotaWindow(signals, "secondary", observedAt)
	switch {
	case primary.known && secondary.known:
		if primary.length > 0 && secondary.length > 0 && primary.length > secondary.length {
			return primary, secondary
		}
		return secondary, primary
	case secondary.known:
		return secondary, quotaWindow{}
	case primary.known && primary.length >= 24*time.Hour:
		return primary, quotaWindow{}
	default:
		return quotaWindow{}, primary
	}
}

func codexQuotaWindow(signals map[string]string, label string, observedAt time.Time) quotaWindow {
	prefix := "X-Codex-" + label + "-"
	used, hasUsed := quotaSignalFloat(signals, prefix+"Used-Percent")
	reset, hasReset := quotaSignalTime(signals, prefix+"Reset-At")
	if !hasReset {
		if after, ok := quotaSignalFloat(signals, prefix+"Reset-After-Seconds"); ok && after >= 0 && !observedAt.IsZero() {
			reset = observedAt.Add(time.Duration(after * float64(time.Second)))
			hasReset = true
		}
	}
	window := quotaWindow{
		name:        label,
		known:       hasUsed || hasReset,
		usedUp:      hasUsed && used >= 100,
		hasUsed:     hasUsed,
		usedPercent: used,
		reset:       reset,
		length:      codexFallbackWindow,
	}
	if minutes, ok := quotaSignalFloat(signals, prefix+"Window-Minutes"); ok && minutes > 0 {
		window.known = true
		window.length = time.Duration(minutes * float64(time.Minute))
	}
	return window
}

// quotaSignal looks up a signal by header name. Signals are stored under canonical keys.
func quotaSignal(signals map[string]string, name string) string {
	return strings.TrimSpace(signals[http.CanonicalHeaderKey(name)])
}

// quotaSignalFloat parses a finite numeric signal.
func quotaSignalFloat(signals map[string]string, name string) (float64, bool) {
	raw := quotaSignal(signals, name)
	if raw == "" {
		return 0, false
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, false
	}
	return value, true
}

// quotaSignalTime parses an epoch-seconds or RFC 3339 timestamp signal.
func quotaSignalTime(signals map[string]string, name string) (time.Time, bool) {
	raw := quotaSignal(signals, name)
	if raw == "" {
		return time.Time{}, false
	}
	if seconds, err := strconv.ParseFloat(raw, 64); err == nil {
		if seconds <= 0 || math.IsNaN(seconds) || math.IsInf(seconds, 0) {
			return time.Time{}, false
		}
		whole := int64(seconds)
		return time.Unix(whole, int64((seconds-float64(whole))*float64(time.Second))), true
	}
	if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
		return parsed, true
	}
	return time.Time{}, false
}
