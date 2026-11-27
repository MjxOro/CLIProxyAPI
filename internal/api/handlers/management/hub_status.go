package management

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/hubstats"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// hubExpiringSoon is how far ahead a credential that cannot refresh itself is flagged.
const hubExpiringSoon = 7 * 24 * time.Hour

// Hub health values, most urgent first.
const (
	hubHealthSignIn   = "sign_in"
	hubHealthExpiring = "expiring"
	hubHealthLimited  = "limited"
	hubHealthOK       = "ok"
	hubHealthDisabled = "disabled"
)

// GetHubStatus returns one dashboard view: every credential with its health, parsed
// subscription windows and token usage, plus the client keys (machines) using the proxy.
// An account that has not served a request since the hub restarted shows the windows it
// last reported (quota_saved), so a restart does not blank the limits.
func (h *Handler) GetHubStatus(c *gin.Context) {
	if h == nil || h.authManager == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "auth manager is not available"})
		return
	}
	now := time.Now().UTC()
	activity := hubstats.Default().Snapshot()
	savedQuotas := hubstats.Default().Quotas()
	quota := authFileQuotaContext{v8: true}

	accounts := make([]gin.H, 0)
	for _, auth := range h.authManager.List() {
		if hubIsAgyAuth(auth) {
			// The host's agy, served through the "agy" openai-compatibility provider: one
			// subscription row for the Google account agy is signed in with, with the quota agy
			// last reported (read by the host helper at most every few minutes).
			agyQuota := h.fetchAgyQuota(c.Request.Context())
			health, detail := hubHealthOK, ""
			if agyQuota.PlanTier != "" {
				detail = "Plan: " + agyQuota.PlanTier
			}
			for _, window := range agyQuota.Windows {
				if window.Exhausted {
					health, detail = hubHealthLimited, window.Label+" limit reached"
					break
				}
			}
			if auth.Disabled || auth.Status == coreauth.StatusDisabled {
				health = hubHealthDisabled
			}
			windows := agyQuota.Windows
			if windows == nil {
				windows = []agyQuotaWindow{}
			}
			entry := gin.H{
				"id":            auth.ID,
				"name":          agyProvider,
				"provider":      agyProvider,
				"label":         "Google (agy)",
				"health":        health,
				"health_detail": detail,
				"can_refresh":   false,
				"quota_windows": windows,
				"token_usage":   activity.Accounts[auth.ID],
			}
			if agyQuota.Email != "" {
				entry["email"] = agyQuota.Email
			}
			if !agyQuota.ReadAt.IsZero() {
				entry["quota_observed_at"] = agyQuota.ReadAt
			}
			if agyQuota.Error != "" {
				entry["quota_error"] = agyQuota.Error
			}
			accounts = append(accounts, entry)
			continue
		}
		if !isAuthFileListable(auth) {
			continue
		}
		entry := h.buildAuthFileEntry(auth, quota)
		if entry == nil {
			continue
		}
		quotaState, saved := auth.Quota, false
		if quotaState.ObservedAt.IsZero() {
			if stored, ok := savedQuotas[auth.ID]; ok {
				var restored coreauth.QuotaState
				if errDecode := json.Unmarshal(stored.State, &restored); errDecode == nil {
					quotaState, saved = restored, true
				}
			}
		}
		windows := coreauth.ObservedQuotaWindows(auth.Provider, quotaState, now)
		health, detail := hubCredentialHealth(auth, windows, now)
		entry["health"] = health
		entry["health_detail"] = detail
		entry["can_refresh"] = hubHasRefreshToken(auth)
		entry["quota_windows"] = windows
		entry["quota_saved"] = saved
		if !quotaState.ObservedAt.IsZero() {
			entry["quota_observed_at"] = quotaState.ObservedAt
		}
		entry["token_usage"] = activity.Accounts[auth.ID]
		accounts = append(accounts, entry)
	}
	sort.SliceStable(accounts, func(i, j int) bool {
		pi, _ := accounts[i]["provider"].(string)
		pj, _ := accounts[j]["provider"].(string)
		if pi != pj {
			return pi < pj
		}
		ni, _ := accounts[i]["name"].(string)
		nj, _ := accounts[j]["name"].(string)
		return ni < nj
	})

	h.mu.Lock()
	machines := hubMachines(h.cfg.APIKeys, activity.Clients)
	geminiKeys := hubGeminiKeys(h.cfg.GeminiKey)
	h.mu.Unlock()

	c.JSON(http.StatusOK, gin.H{
		"generated_at": now,
		"accounts":     accounts,
		"machines":     machines,
		"gemini_keys":  geminiKeys,
		"rejected":     activity.Rejected,
	})
}

// GetHubHistory returns usage over time per account and machine for the dashboard charts.
// Query: range=24h|7d (hourly buckets) or 30d|90d (UTC daily buckets); default 7d.
func (h *Handler) GetHubHistory(c *gin.Context) {
	history, errHistory := hubstats.Default().History(c.DefaultQuery("range", "7d"), time.Now())
	if errHistory != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": errHistory.Error()})
		return
	}
	c.JSON(http.StatusOK, history)
}

// hubCredentialHealth classifies a credential for the dashboard.
func hubCredentialHealth(auth *coreauth.Auth, windows []coreauth.QuotaWindow, now time.Time) (string, string) {
	if auth.Disabled || auth.Status == coreauth.StatusDisabled {
		return hubHealthDisabled, "Disabled"
	}
	if auth.RequiresSignIn || coreauth.HasUnauthorizedAuthFailure(auth) {
		return hubHealthSignIn, "Sign in again: the login was rejected and cannot refresh itself"
	}
	if exp, ok := auth.AccessTokenExpirationTime(); ok && !exp.IsZero() && !hubHasRefreshToken(auth) {
		if !exp.After(now) {
			return hubHealthSignIn, "Token expired and has no refresh token"
		}
		if exp.Sub(now) < hubExpiringSoon {
			return hubHealthExpiring, "Token expires " + exp.UTC().Format(time.RFC3339) + " and cannot refresh itself"
		}
	}
	for _, window := range windows {
		if window.Exhausted {
			detail := window.Name + " limit reached"
			if window.ResetsAt != nil {
				detail += ", resets " + window.ResetsAt.Format(time.RFC3339)
			}
			return hubHealthLimited, detail
		}
	}
	if auth.NextRetryAfter.After(now) {
		return hubHealthLimited, "Cooling down until " + auth.NextRetryAfter.UTC().Format(time.RFC3339)
	}
	return hubHealthOK, ""
}

func hubHasRefreshToken(auth *coreauth.Auth) bool {
	for _, key := range []string{"refresh_token", "refreshToken"} {
		if value, ok := auth.Metadata[key].(string); ok && strings.TrimSpace(value) != "" {
			return true
		}
	}
	return false
}

// hubIsAgyAuth reports whether auth is the credential of the agy openai-compatibility provider.
func hubIsAgyAuth(auth *coreauth.Auth) bool {
	return auth != nil && strings.EqualFold(strings.TrimSpace(auth.Provider), "openai-compatible-"+agyProvider)
}
