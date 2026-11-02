package auth

import (
	"context"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// SoonestResetStrategy is the routing.strategy value selecting SoonestResetSelector.
const SoonestResetStrategy = "soonest-reset"

// soonestResetProbeInterval bounds how long a credential whose quota windows are unknown
// ranks behind credentials with a known reset after it was picked to learn them. Once it
// passes, the credential is probed again, which also covers a weekly window rolling over.
const soonestResetProbeInterval = 30 * time.Minute

// soonestResetMaxKeys bounds the per provider/model rotation cursors.
const soonestResetMaxKeys = 4096

// SoonestResetSelector spends the credential whose long (weekly) subscription window
// resets soonest. Quota left in a window when it resets is lost, so burning the account
// that resets first keeps the most total quota usable across a pool.
//
// Reset times come from the passive quota snapshot the manager records from upstream
// response headers (Claude anthropic-ratelimit-unified-*, Codex x-codex-*). Ranking:
//
//  1. Credentials with a used-up window (5h or weekly) rank last until that window resets.
//  2. A credential with no known weekly reset that has not been probed recently is picked
//     once so its response reveals its windows.
//  3. Credentials with a known weekly reset, earliest first.
//  4. Credentials whose windows are still unknown after a probe (including providers that
//     report no quota headers).
//
// Equal ranks rotate in ID order, so pools without quota signals behave like round-robin.
// Cooldown, priority tiers, and session affinity are applied exactly as for the other
// built-in strategies.
type SoonestResetSelector struct {
	mu         sync.Mutex
	probedAt   map[string]time.Time
	lastPicked map[string]string
	// now overrides the clock in tests.
	now func() time.Time
}

type soonestResetClass int

const (
	soonestResetClassProbe soonestResetClass = iota
	soonestResetClassKnown
	soonestResetClassUnknown
)

type soonestResetRank struct {
	exhausted bool
	class     soonestResetClass
	reset     time.Time
}

func (r soonestResetRank) less(other soonestResetRank) bool {
	if r.exhausted != other.exhausted {
		return !r.exhausted
	}
	if r.class != other.class {
		return r.class < other.class
	}
	return r.class == soonestResetClassKnown && r.reset.Before(other.reset)
}

func (r soonestResetRank) equal(other soonestResetRank) bool {
	return r.exhausted == other.exhausted && r.class == other.class && r.reset.Equal(other.reset)
}

// Pick selects the available credential whose weekly window resets soonest.
func (s *SoonestResetSelector) Pick(ctx context.Context, provider, model string, opts cliproxyexecutor.Options, auths []*Auth) (*Auth, error) {
	_ = opts
	now := time.Now()
	if s.now != nil {
		now = s.now()
	}
	available, err := getSelectorAvailableAuths(ctx, auths, provider, model, now)
	if err != nil {
		return nil, err
	}
	available = preferCodexWebsocketAuths(ctx, provider, available)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.probedAt == nil {
		s.probedAt = make(map[string]time.Time)
	}
	if s.lastPicked == nil || len(s.lastPicked) >= soonestResetMaxKeys {
		s.lastPicked = make(map[string]string)
	}
	if len(s.probedAt) >= soonestResetMaxKeys {
		s.probedAt = make(map[string]time.Time)
	}

	var best soonestResetRank
	tied := make([]*Auth, 0, len(available))
	for i, candidate := range available {
		rank := s.rankLocked(candidate, now)
		switch {
		case i == 0 || rank.less(best):
			best = rank
			tied = append(tied[:0], candidate)
		case rank.equal(best):
			tied = append(tied, candidate)
		}
	}

	key := provider + ":" + canonicalModelKey(model)
	picked := tied[successorIndex(tied, s.lastPicked[key])]
	s.lastPicked[key] = picked.ID
	if best.class == soonestResetClassProbe {
		s.probedAt[picked.ID] = now
	}
	return picked, nil
}

func (s *SoonestResetSelector) rankLocked(auth *Auth, now time.Time) soonestResetRank {
	windows := observedQuotaWindows(auth.Provider, auth.Quota, now)
	rank := soonestResetRank{exhausted: windows.exhausted}
	switch {
	case !windows.weeklyReset.IsZero():
		rank.class = soonestResetClassKnown
		rank.reset = windows.weeklyReset
	case now.Sub(s.probedAt[auth.ID]) < soonestResetProbeInterval:
		rank.class = soonestResetClassUnknown
	default:
		rank.class = soonestResetClassProbe
	}
	return rank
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
	known  bool
	usedUp bool
	reset  time.Time
	length time.Duration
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
	if len(quota.Signals) == 0 {
		return quotaWindows{}
	}
	var long, short quotaWindow
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "claude":
		long = claudeQuotaWindow(quota.Signals, "7d", claudeWeeklyWindow)
		short = claudeQuotaWindow(quota.Signals, "5h", claudeFiveHourWindow)
	case "codex":
		long, short = codexQuotaWindows(quota.Signals, quota.ObservedAt)
	default:
		return quotaWindows{}
	}
	var out quotaWindows
	if long.reset.After(now) {
		out.weeklyReset = long.reset
	}
	out.exhausted = long.exhaustedAt(quota.ObservedAt, now) || short.exhaustedAt(quota.ObservedAt, now)
	return out
}

func claudeQuotaWindow(signals map[string]string, label string, length time.Duration) quotaWindow {
	prefix := "Anthropic-Ratelimit-Unified-" + label + "-"
	status := quotaSignal(signals, prefix+"Status")
	utilization, hasUtilization := quotaSignalFloat(signals, prefix+"Utilization")
	reset, _ := quotaSignalTime(signals, prefix+"Reset")
	return quotaWindow{
		known:  status != "" || hasUtilization || !reset.IsZero(),
		usedUp: strings.EqualFold(status, "rejected") || (hasUtilization && utilization >= 1),
		reset:  reset,
		length: length,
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
		known:  hasUsed || hasReset,
		usedUp: hasUsed && used >= 100,
		reset:  reset,
		length: codexFallbackWindow,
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
