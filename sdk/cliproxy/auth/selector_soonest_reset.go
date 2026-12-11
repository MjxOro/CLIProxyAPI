package auth

import (
	"context"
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
