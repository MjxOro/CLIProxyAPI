package auth

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	internallogging "github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func claudeWeeklySignals(observedAt, weeklyReset time.Time) QuotaState {
	return QuotaState{
		ObservedAt: observedAt,
		Signals: map[string]string{
			"Anthropic-Ratelimit-Unified-7d-Status":      "allowed",
			"Anthropic-Ratelimit-Unified-7d-Utilization": "0.4",
			"Anthropic-Ratelimit-Unified-7d-Reset":       strconv.FormatInt(weeklyReset.Unix(), 10),
			"Anthropic-Ratelimit-Unified-5h-Status":      "allowed",
			"Anthropic-Ratelimit-Unified-5h-Utilization": "0.1",
			"Anthropic-Ratelimit-Unified-5h-Reset":       strconv.FormatInt(observedAt.Add(3*time.Hour).Unix(), 10),
		},
	}
}

func pickIDs(t *testing.T, selector *SoonestResetSelector, auths []*Auth, count int) []string {
	t.Helper()
	ids := make([]string, 0, count)
	for i := range count {
		picked, errPick := selector.Pick(context.Background(), "claude", "", cliproxyexecutor.Options{}, auths)
		if errPick != nil {
			t.Fatalf("Pick() #%d error = %v", i, errPick)
		}
		ids = append(ids, picked.ID)
	}
	return ids
}

func TestSoonestResetSelectorSpendsEarliestWeeklyResetFirst(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	selector := &SoonestResetSelector{now: func() time.Time { return now }}
	auths := []*Auth{
		{ID: "a", Provider: "claude", Quota: claudeWeeklySignals(now, now.Add(5*24*time.Hour))},
		{ID: "b", Provider: "claude", Quota: claudeWeeklySignals(now, now.Add(24*time.Hour))},
		{ID: "c", Provider: "claude", Quota: claudeWeeklySignals(now, now.Add(3*24*time.Hour))},
	}
	if got := pickIDs(t, selector, auths, 3); got[0] != "b" || got[1] != "b" || got[2] != "b" {
		t.Fatalf("picks = %v, want b every time", got)
	}

	// b's 5h window is used up: it ranks last until that window resets, and the next
	// soonest weekly reset takes over.
	auths[1].Quota.Signals["Anthropic-Ratelimit-Unified-5h-Status"] = "rejected"
	auths[1].Quota.Signals["Anthropic-Ratelimit-Unified-5h-Utilization"] = "1.0"
	if got := pickIDs(t, selector, auths, 1); got[0] != "c" {
		t.Fatalf("pick with b exhausted = %v, want c", got)
	}

	now = now.Add(3*time.Hour + time.Minute)
	if got := pickIDs(t, selector, auths, 1); got[0] != "b" {
		t.Fatalf("pick after b's 5h reset = %v, want b", got)
	}
}

func TestSoonestResetSelectorProbesUnknownCredentialsOnce(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	selector := &SoonestResetSelector{now: func() time.Time { return now }}
	auths := []*Auth{
		{ID: "a", Provider: "claude", Quota: claudeWeeklySignals(now, now.Add(2*24*time.Hour))},
		{ID: "b", Provider: "claude"},
	}

	// b is probed once, then ranks behind the known reset while its windows stay unknown.
	if got := pickIDs(t, selector, auths, 3); got[0] != "b" || got[1] != "a" || got[2] != "a" {
		t.Fatalf("picks = %v, want [b a a]", got)
	}

	// The probe's answer arrives: b resets sooner than a and takes over.
	auths[1].Quota = claudeWeeklySignals(now, now.Add(12*time.Hour))
	if got := pickIDs(t, selector, auths, 1); got[0] != "b" {
		t.Fatalf("pick after probe answer = %v, want b", got)
	}

	// The weekly window rolls over: the stale reset is no longer known, so b is probed again
	// once the earlier probe is older than the probe interval.
	now = now.Add(13 * time.Hour)
	auths[0].Quota = claudeWeeklySignals(now, now.Add(2*24*time.Hour))
	if got := pickIDs(t, selector, auths, 2); got[0] != "b" || got[1] != "a" {
		t.Fatalf("picks after rollover = %v, want [b a]", got)
	}
}

func TestSoonestResetSelectorRotatesCredentialsWithoutQuotaSignals(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	selector := &SoonestResetSelector{now: func() time.Time { return now }}
	auths := []*Auth{{ID: "b", Provider: "kimi"}, {ID: "a", Provider: "kimi"}, {ID: "c", Provider: "kimi"}}

	want := []string{"a", "b", "c", "a", "b", "c"}
	got := pickIDs(t, selector, auths, len(want))
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("picks = %v, want %v", got, want)
		}
	}
}

func TestSoonestResetSelectorKeepsPriorityTiers(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	selector := &SoonestResetSelector{now: func() time.Time { return now }}
	auths := []*Auth{
		{ID: "high", Provider: "claude", Attributes: map[string]string{"priority": "1"}, Quota: claudeWeeklySignals(now, now.Add(6*24*time.Hour))},
		{ID: "low", Provider: "claude", Quota: claudeWeeklySignals(now, now.Add(time.Hour))},
	}
	if got := pickIDs(t, selector, auths, 1); got[0] != "high" {
		t.Fatalf("pick = %v, want the higher priority tier", got)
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

// soonestResetQuotaError mimics the Claude executor's credential-scoped 429.
type soonestResetQuotaError struct{ retryAfter time.Duration }

func (e soonestResetQuotaError) Error() string                  { return "weekly limit reached" }
func (e soonestResetQuotaError) StatusCode() int                { return http.StatusTooManyRequests }
func (e soonestResetQuotaError) RetryAfter() *time.Duration     { return &e.retryAfter }
func (e soonestResetQuotaError) IsCredentialScoped() bool       { return true }
func (e soonestResetQuotaError) UpstreamExecutionAttempt() bool { return true }

// soonestResetClaudeExecutor answers like a Claude subscription: every response carries the
// account's unified rate-limit headers, and an account whose weekly window is used up fails
// with a credential-scoped 429.
type soonestResetClaudeExecutor struct {
	mu          sync.Mutex
	weeklyReset map[string]time.Time
	exhausted   map[string]bool
	calls       []string
}

func (e *soonestResetClaudeExecutor) Identifier() string { return "claude" }

func (e *soonestResetClaudeExecutor) Execute(ctx context.Context, auth *Auth, _ cliproxyexecutor.Request, _ cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, auth.ID)
	status := "allowed"
	if e.exhausted[auth.ID] {
		status = "rejected"
	}
	internallogging.SetResponseHeaders(ctx, http.Header{
		"Anthropic-Ratelimit-Unified-7d-Status": []string{status},
		"Anthropic-Ratelimit-Unified-7d-Reset":  []string{strconv.FormatInt(e.weeklyReset[auth.ID].Unix(), 10)},
	})
	if e.exhausted[auth.ID] {
		return cliproxyexecutor.Response{}, soonestResetQuotaError{retryAfter: time.Until(e.weeklyReset[auth.ID])}
	}
	return cliproxyexecutor.Response{Payload: []byte(auth.ID)}, nil
}

func (e *soonestResetClaudeExecutor) ExecuteStream(context.Context, *Auth, cliproxyexecutor.Request, cliproxyexecutor.Options) (*cliproxyexecutor.StreamResult, error) {
	return nil, &Error{HTTPStatus: http.StatusNotImplemented, Message: "not implemented"}
}

func (e *soonestResetClaudeExecutor) Refresh(_ context.Context, auth *Auth) (*Auth, error) {
	return auth, nil
}

func (e *soonestResetClaudeExecutor) CountTokens(context.Context, *Auth, cliproxyexecutor.Request, cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	return cliproxyexecutor.Response{}, &Error{HTTPStatus: http.StatusNotImplemented, Message: "not implemented"}
}

func (e *soonestResetClaudeExecutor) HttpRequest(context.Context, *Auth, *http.Request) (*http.Response, error) {
	return nil, &Error{HTTPStatus: http.StatusNotImplemented, Message: "not implemented"}
}

func TestManagerSoonestResetBurnsEarliestAccountAndFailsOverWhenItRunsOut(t *testing.T) {
	ctx := context.Background()
	model := "claude-soonest-reset-model"
	lateID := "soonest-reset-claude-a"
	earlyID := "soonest-reset-claude-b"
	executor := &soonestResetClaudeExecutor{
		weeklyReset: map[string]time.Time{
			lateID:  time.Now().Add(6 * 24 * time.Hour),
			earlyID: time.Now().Add(2 * 24 * time.Hour),
		},
		exhausted: map[string]bool{},
	}
	manager := NewManager(nil, &SoonestResetSelector{}, nil)
	manager.RegisterExecutor(executor)
	for _, id := range []string{lateID, earlyID} {
		if _, errRegister := manager.Register(WithSkipPersist(ctx), &Auth{ID: id, Provider: "claude", Status: StatusActive}); errRegister != nil {
			t.Fatalf("Register(%s): %v", id, errRegister)
		}
		registry.GetGlobalRegistry().RegisterClient(id, "claude", []*registry.ModelInfo{{ID: model}})
		t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(id) })
	}

	execute := func() string {
		t.Helper()
		resp, errExec := manager.Execute(ctx, []string{"claude"}, cliproxyexecutor.Request{Model: model}, cliproxyexecutor.Options{})
		if errExec != nil {
			t.Fatalf("Execute: %v", errExec)
		}
		return string(resp.Payload)
	}

	// Both accounts are probed once, then the account whose week resets first is burned.
	served := []string{execute(), execute(), execute(), execute()}
	want := []string{lateID, earlyID, earlyID, earlyID}
	for i := range want {
		if served[i] != want[i] {
			t.Fatalf("served = %v, want %v", served, want)
		}
	}

	// The early account runs out: the request fails over to the other account, which
	// then keeps serving while the exhausted account cools down until its reset.
	executor.mu.Lock()
	executor.exhausted[earlyID] = true
	executor.calls = nil
	executor.mu.Unlock()
	if got := execute(); got != lateID {
		t.Fatalf("failover served by %q, want %q", got, lateID)
	}
	if got := execute(); got != lateID {
		t.Fatalf("after failover served by %q, want %q", got, lateID)
	}
	executor.mu.Lock()
	calls := append([]string(nil), executor.calls...)
	executor.mu.Unlock()
	if len(calls) != 3 || calls[0] != earlyID || calls[1] != lateID || calls[2] != lateID {
		t.Fatalf("upstream calls = %v, want one failed attempt on %q then %q", calls, earlyID, lateID)
	}
	early, _ := manager.GetByID(earlyID)
	if early == nil || !early.NextRetryAfter.After(time.Now().Add(24*time.Hour)) {
		t.Fatalf("exhausted account cooldown = %+v, want until its weekly reset", early)
	}
}
