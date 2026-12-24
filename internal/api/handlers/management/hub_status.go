package management

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	googleaiauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth/googleai"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/hubstats"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// hubCompatProvider summarizes a configured non-built-in OpenAI-compatible provider
// and its aggregated token usage across active and historical credentials.
type hubCompatProvider struct {
	ID         string              `json:"id"`
	Name       string              `json:"name"`
	BaseURL    string              `json:"base_url,omitempty"`
	Keys       int                 `json:"keys"`
	AuthIDs    []string            `json:"auth_ids,omitempty"`
	TokenUsage hubstats.TokenUsage `json:"token_usage"`
}

// hubExpiringSoon is how far ahead a credential that cannot refresh itself is flagged.
const hubExpiringSoon = 7 * 24 * time.Hour

// hubAgyProvider is the provider id of the dashboard row for the host's agy sign-in.
const hubAgyProvider = "agy-host"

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
	planPrices := hubstats.Default().PlanPrices()
	savedQuotas := hubstats.Default().Quotas()
	quota := authFileQuotaContext{v8: true}

	auths := h.authManager.List()
	accounts := make([]gin.H, 0)
	for _, auth := range auths {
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
		if strings.EqualFold(strings.TrimSpace(auth.Provider), googleaiauth.ProviderID) && len(windows) == 0 {
			if fetched, observedAt := h.fetchGoogleAIUltraQuota(c.Request.Context(), auth); len(fetched) > 0 {
				windows = fetched
				entry["quota_observed_at"] = observedAt
			}
		}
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
		if planName := hubAccountPlanName(auth); planName != "" {
			entry["plan_name"] = planName
		}
		if price, ok := planPrices[auth.ID]; ok {
			p := price
			entry["plan_price_usd"] = &p
		}
		accounts = append(accounts, entry)
	}
	if entry := h.hubAgyAccount(c.Request.Context(), activity.Accounts[hubAgyProvider]); entry != nil {
		if price, ok := planPrices[hubAgyProvider]; ok {
			entry["plan_price_usd"] = &price
		}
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
	metaKeys := hubMetaKeys(h.cfg.MetaKey)
	vercelKeys := hubVercelKeys(h.cfg.OpenAICompatibility)
	fireworksKeys := hubFireworksKeys(h.cfg.OpenAICompatibility)
	recordHubFireworksPlanPresence(fireworksKeys)
	stencilKeys := hubStencilKeys(h.cfg.OpenAICompatibility)
	compatProviders := hubCompatProviders(h.cfg.OpenAICompatibility, auths, activity.Accounts)
	h.mu.Unlock()

	attachHubKeyUsage(geminiKeys, func(k *hubGeminiKey) string { return k.ID }, func(k *hubGeminiKey, authID string, usage hubstats.TokenUsage) {
		k.AuthID = authID
		k.TokenUsage = usage
	}, auths, func(auth *coreauth.Auth) bool {
		return auth.Provider == "gemini"
	}, activity.Accounts, "gemini:apikey:")
	attachHubKeyUsage(metaKeys, func(k *hubMetaKey) string { return k.ID }, func(k *hubMetaKey, authID string, usage hubstats.TokenUsage) {
		k.AuthID = authID
		k.TokenUsage = usage
	}, auths, func(auth *coreauth.Auth) bool {
		return auth.Provider == "meta"
	}, activity.Accounts, "meta:apikey:")
	attachHubKeyUsage(vercelKeys, func(k *hubVercelKey) string { return k.ID }, func(k *hubVercelKey, authID string, usage hubstats.TokenUsage) {
		k.AuthID = authID
		k.TokenUsage = usage
	}, auths, func(auth *coreauth.Auth) bool {
		return strings.EqualFold(strings.TrimSpace(auth.Attributes["compat_name"]), hubVercelCompatName)
	}, activity.Accounts, "openai-compatibility:vercel:")
	attachHubKeyUsageWithPrefixes(fireworksKeys, func(k *hubFireworksKey) string { return k.ID }, func(k *hubFireworksKey, authID string, usage hubstats.TokenUsage) {
		k.AuthID = authID
		k.TokenUsage = usage
	}, auths, func(auth *coreauth.Auth) bool {
		return isHubFireworksCompatName(auth.Attributes["compat_name"])
	}, activity.Accounts, func(k *hubFireworksKey) []string {
		if k.legacyPrefix == "" {
			return nil
		}
		prefixes := []string{k.legacyPrefix}
		if strings.EqualFold(strings.TrimSpace(k.compatName), hubFireworksNexusCompatName) {
			prefixes = append(prefixes, "openai-compatibility:"+hubFireworksNexusCompatName+":")
		}
		return prefixes
	})
	attachHubKeyUsage(stencilKeys, func(k *hubStencilKey) string { return k.ID }, func(k *hubStencilKey, authID string, usage hubstats.TokenUsage) {
		k.AuthID = authID
		k.TokenUsage = usage
	}, auths, func(auth *coreauth.Auth) bool {
		return strings.EqualFold(strings.TrimSpace(auth.Attributes["compat_name"]), hubStencilCompatName) || strings.EqualFold(strings.TrimSpace(auth.Provider), hubStencilCompatName)
	}, activity.Accounts, "openai-compatibility:stencil:")
	for i := range geminiKeys {
		attachModelPricing(&geminiKeys[i].TokenUsage, "gemini")
	}
	for i := range metaKeys {
		attachModelPricing(&metaKeys[i].TokenUsage, "meta")
	}
	for i := range vercelKeys {
		attachModelPricing(&vercelKeys[i].TokenUsage, hubVercelCompatName)
	}
	for i := range fireworksKeys {
		attachModelPricing(&fireworksKeys[i].TokenUsage, hubFireworksCompatName)
		attachHubFireworksPlan(c.Request.Context(), &fireworksKeys[i])
		if price, ok := planPrices[fireworksKeys[i].ID]; ok {
			p := price
			fireworksKeys[i].PlanPriceUSD = &p
		}
	}
	for i := range stencilKeys {
		attachModelPricing(&stencilKeys[i].TokenUsage, hubStencilCompatName)
		attachHubStencilQuota(c.Request.Context(), &stencilKeys[i])
		if price, ok := planPrices[stencilKeys[i].ID]; ok {
			p := price
			stencilKeys[i].PlanPriceUSD = &p
		}
	}
	for i := range compatProviders {
		attachModelPricing(&compatProviders[i].TokenUsage, compatProviders[i].Name)
	}
	totals := hubTotalUsage(activity.Accounts)

	payload := gin.H{
		"generated_at":     now,
		"accounts":         accounts,
		"machines":         machines,
		"gemini_keys":      geminiKeys,
		"meta_keys":        metaKeys,
		"vercel_keys":      vercelKeys,
		"fireworks_keys":   fireworksKeys,
		"stencil_keys":     stencilKeys,
		"compat_providers": compatProviders,
		"totals":           totals,
		"rejected":         activity.Rejected,
	}
	if !activity.TrackingStartedAt.IsZero() {
		payload["tracking_started_at"] = activity.TrackingStartedAt.UTC().Format(time.RFC3339Nano)
	}
	c.JSON(http.StatusOK, payload)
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

// fetchGoogleAIUltraQuota reads the plan's monthly allowance from Google's per-user quota
// endpoint. It returns nil when the token is unavailable or the call fails; the row then
// falls back to any passive quota snapshot or "no limit data yet".
func (h *Handler) fetchGoogleAIUltraQuota(ctx context.Context, auth *coreauth.Auth) ([]coreauth.QuotaWindow, time.Time) {
	if auth == nil || auth.Metadata == nil {
		return nil, time.Time{}
	}
	accessToken, _ := auth.Metadata["access_token"].(string)
	if strings.TrimSpace(accessToken) == "" {
		return nil, time.Time{}
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	proxyURL := strings.TrimSpace(auth.ProxyURL)
	httpClient := &http.Client{Timeout: 5 * time.Second}
	if proxyURL != "" {
		if parsed, errParse := url.Parse(proxyURL); errParse == nil {
			httpClient.Transport = &http.Transport{Proxy: http.ProxyURL(parsed)}
		}
	}
	client := googleaiauth.NewClient(httpClient)
	usage, errFetch := client.FetchUsage(fetchCtx, accessToken)
	if errFetch != nil || usage == nil {
		return nil, time.Time{}
	}
	state := coreauth.QuotaState{
		ObservedAt: time.Now().UTC(),
		Signals: map[string]string{
			http.CanonicalHeaderKey(googleaiauth.QuotaSignalRemainingPercentage): strconv.FormatFloat(usage.RemainingPercentage, 'f', -1, 64),
		},
	}
	if strings.TrimSpace(usage.ResetTime) != "" {
		state.Signals[http.CanonicalHeaderKey(googleaiauth.QuotaSignalResetTime)] = usage.ResetTime
	}
	windows := coreauth.ObservedQuotaWindows(googleaiauth.ProviderID, state, state.ObservedAt)
	return windows, state.ObservedAt
}

// hubAgyAccount returns the dashboard row for the Google account the host's agy is signed in
// with, carrying the quota agy last reported (read by the host helper at most every few
// minutes). It returns nil when the helper reports no signed-in account.
func (h *Handler) hubAgyAccount(ctx context.Context, usage hubstats.TokenUsage) gin.H {
	agyQuota := h.fetchAgyQuota(ctx)
	if agyQuota.Email == "" && len(agyQuota.Windows) == 0 {
		return nil
	}
	health, detail := hubHealthOK, ""
	planName := hubSanitizePlanName(agyQuota.PlanTier)
	if planName != "" {
		detail = "Plan: " + planName
	}
	for _, window := range agyQuota.Windows {
		if window.Exhausted {
			health, detail = hubHealthLimited, window.Label+" limit reached"
			break
		}
	}
	windows := agyQuota.Windows
	if windows == nil {
		windows = []agyQuotaWindow{}
	}
	entry := gin.H{
		"id":            hubAgyProvider,
		"name":          hubAgyProvider,
		"provider":      hubAgyProvider,
		"label":         "Google (agy)",
		"health":        health,
		"health_detail": detail,
		"can_refresh":   false,
		"quota_windows": windows,
		"token_usage":   usage,
	}
	if planName != "" {
		entry["plan_name"] = planName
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
	return entry
}

// hubAccountPlanName returns the sanitized subscription tier recorded on an auth record:
// codex's id_token plan_type claim, or a plan_name/plan_type/plan_tier field in metadata or
// attributes. Empty when the credential has no plan metadata.
func hubAccountPlanName(auth *coreauth.Auth) string {
	if auth == nil {
		return ""
	}
	if strings.EqualFold(strings.TrimSpace(auth.Provider), "codex") {
		if claims := extractCodexIDTokenClaims(auth); claims != nil {
			if planType, _ := claims["plan_type"].(string); planType != "" {
				if planName := hubSanitizePlanName(planType); planName != "" {
					return planName
				}
			}
		}
	}
	for _, key := range []string{"plan_name", "plan_type", "plan_tier"} {
		if auth.Metadata != nil {
			if raw, ok := auth.Metadata[key].(string); ok {
				if planName := hubSanitizePlanName(raw); planName != "" {
					return planName
				}
			}
		}
		if auth.Attributes != nil {
			if planName := hubSanitizePlanName(auth.Attributes[key]); planName != "" {
				return planName
			}
		}
	}
	return ""
}

// hubSanitizePlanName keeps a plan label safe for the dashboard: valid UTF-8, no control
// characters, trimmed, and bounded to 128 bytes.
func hubSanitizePlanName(raw string) string {
	cleaned := strings.ToValidUTF8(strings.TrimSpace(raw), "")
	var builder strings.Builder
	for _, r := range cleaned {
		if unicode.IsControl(r) {
			continue
		}
		if builder.Len()+utf8.RuneLen(r) > 128 {
			break
		}
		builder.WriteRune(r)
	}
	return strings.TrimSpace(builder.String())
}

// mergeTokenUsage sums counters across two TokenUsage snapshots and retains the latest
// non-zero LastRequestAt timestamp. Per-model totals are merged by model name.
func mergeTokenUsage(a, b hubstats.TokenUsage) hubstats.TokenUsage {
	out := hubstats.TokenUsage{
		Requests:         a.Requests + b.Requests,
		Failures:         a.Failures + b.Failures,
		InputTokens:      a.InputTokens + b.InputTokens,
		OutputTokens:     a.OutputTokens + b.OutputTokens,
		CacheReadTokens:  a.CacheReadTokens + b.CacheReadTokens,
		CacheWriteTokens: a.CacheWriteTokens + b.CacheWriteTokens,
		LastRequestAt:    a.LastRequestAt,
	}
	if !b.LastRequestAt.IsZero() && (out.LastRequestAt.IsZero() || b.LastRequestAt.After(out.LastRequestAt)) {
		out.LastRequestAt = b.LastRequestAt
	}
	out.Models = mergeModelUsage(a.Models, b.Models)
	return out
}

// mergeModelUsage sums per-model counters by model name, ordered by name for stable output.
func mergeModelUsage(a, b []hubstats.ModelUsage) []hubstats.ModelUsage {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	byModel := make(map[string]hubstats.ModelUsage, len(a)+len(b))
	add := func(entries []hubstats.ModelUsage) {
		for _, entry := range entries {
			merged := byModel[entry.Model]
			merged.Model = entry.Model
			merged.Requests += entry.Requests
			merged.Failures += entry.Failures
			merged.InputTokens += entry.InputTokens
			merged.OutputTokens += entry.OutputTokens
			merged.CacheReadTokens += entry.CacheReadTokens
			merged.CacheWriteTokens += entry.CacheWriteTokens
			byModel[entry.Model] = merged
		}
	}
	add(a)
	add(b)
	out := make([]hubstats.ModelUsage, 0, len(byModel))
	for _, entry := range byModel {
		out = append(out, entry)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Model < out[j].Model })
	return out
}

// attachHubKeyUsage matches configured API keys to runtime auth records and attaches
// their AuthID and TokenUsage. When a single key is configured, any unclaimed account
// usage matching legacyPrefix is also folded in so rotated-key history is preserved.
func attachHubKeyUsage[K any](
	keys []K,
	keyID func(*K) string,
	setUsage func(*K, string, hubstats.TokenUsage),
	auths []*coreauth.Auth,
	matchAuth func(*coreauth.Auth) bool,
	accounts map[string]hubstats.TokenUsage,
	legacyPrefix string,
) {
	attachHubKeyUsageWithPrefixes(keys, keyID, setUsage, auths, matchAuth, accounts, func(*K) []string {
		if legacyPrefix == "" {
			return nil
		}
		return []string{legacyPrefix}
	})
}

// attachHubKeyUsageWithPrefixes is attachHubKeyUsage with per-key legacy prefixes.
func attachHubKeyUsageWithPrefixes[K any](
	keys []K,
	keyID func(*K) string,
	setUsage func(*K, string, hubstats.TokenUsage),
	auths []*coreauth.Auth,
	matchAuth func(*coreauth.Auth) bool,
	accounts map[string]hubstats.TokenUsage,
	legacyPrefixes func(*K) []string,
) {
	if len(keys) == 0 {
		return
	}
	authIDsByKeyID := make(map[string][]string)
	for _, auth := range auths {
		if auth == nil || !matchAuth(auth) {
			continue
		}
		apiKey := strings.TrimSpace(auth.Attributes["api_key"])
		if apiKey == "" {
			continue
		}
		kID := hubstats.KeyID(apiKey)
		authIDsByKeyID[kID] = append(authIDsByKeyID[kID], auth.ID)
	}

	claimed := make(map[string]struct{})
	for i := range keys {
		kID := keyID(&keys[i])
		var primaryAuthID string
		var usage hubstats.TokenUsage
		for _, authID := range authIDsByKeyID[kID] {
			if primaryAuthID == "" {
				primaryAuthID = authID
			}
			if _, seen := claimed[authID]; seen {
				continue
			}
			claimed[authID] = struct{}{}
			usage = mergeTokenUsage(usage, accounts[authID])
		}
		if len(keys) == 1 && legacyPrefixes != nil {
			var prefixes []string
			for _, legacyPrefix := range legacyPrefixes(&keys[i]) {
				if trimmed := strings.ToLower(strings.TrimSpace(legacyPrefix)); trimmed != "" {
					prefixes = append(prefixes, trimmed)
				}
			}
			if len(prefixes) > 0 {
				for accountID, accountUsage := range accounts {
					if _, seen := claimed[accountID]; seen {
						continue
					}
					lowerID := strings.ToLower(accountID)
					for _, prefix := range prefixes {
						if strings.HasPrefix(lowerID, prefix) {
							claimed[accountID] = struct{}{}
							usage = mergeTokenUsage(usage, accountUsage)
							break
						}
					}
				}
			}
		}
		setUsage(&keys[i], primaryAuthID, usage)
	}
}

// hubCompatProviders aggregates non-built-in OpenAI-compatible providers (excluding
// vercel and fireworks) together with their matching auth IDs and token usage.
func hubCompatProviders(entries []config.OpenAICompatibility, auths []*coreauth.Auth, accounts map[string]hubstats.TokenUsage) []hubCompatProvider {
	grouped := make(map[string]*hubCompatProvider)
	for _, compat := range entries {
		if compat.Disabled {
			continue
		}
		name := strings.TrimSpace(compat.Name)
		lowerName := strings.ToLower(name)
		if lowerName == "" || lowerName == hubVercelCompatName || lowerName == hubFireworksCompatName || lowerName == hubFireworksNexusCompatName || lowerName == hubStencilCompatName {
			continue
		}
		keyCount := 0
		for _, entry := range compat.APIKeyEntries {
			if strings.TrimSpace(entry.APIKey) != "" {
				keyCount++
			}
		}
		baseURL := strings.TrimSpace(compat.BaseURL)
		group, exists := grouped[lowerName]
		if !exists {
			grouped[lowerName] = &hubCompatProvider{
				ID:      "compat:" + lowerName,
				Name:    name,
				BaseURL: baseURL,
				Keys:    keyCount,
			}
			continue
		}
		group.Keys += keyCount
		if group.BaseURL == "" {
			group.BaseURL = baseURL
		}
	}
	if len(grouped) == 0 {
		return make([]hubCompatProvider, 0)
	}

	providers := make([]hubCompatProvider, 0, len(grouped))
	for lowerName, group := range grouped {
		seenAuthIDs := make(map[string]struct{})
		for _, auth := range auths {
			if auth == nil || auth.ID == "" {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(auth.Attributes["compat_name"]), lowerName) {
				seenAuthIDs[auth.ID] = struct{}{}
			}
		}
		prefix := "openai-compatibility:" + lowerName + ":"
		for accountID := range accounts {
			if strings.HasPrefix(strings.ToLower(accountID), prefix) {
				seenAuthIDs[accountID] = struct{}{}
			}
		}
		if len(seenAuthIDs) > 0 {
			authIDs := make([]string, 0, len(seenAuthIDs))
			for authID := range seenAuthIDs {
				authIDs = append(authIDs, authID)
			}
			sort.Strings(authIDs)
			group.AuthIDs = authIDs
			for _, authID := range authIDs {
				group.TokenUsage = mergeTokenUsage(group.TokenUsage, accounts[authID])
			}
		}
		providers = append(providers, *group)
	}
	sort.Slice(providers, func(i, j int) bool {
		return strings.ToLower(providers[i].Name) < strings.ToLower(providers[j].Name)
	})
	return providers
}

// hubTotalUsage merges every recorded account's TokenUsage into one hub-wide total.
func hubTotalUsage(accounts map[string]hubstats.TokenUsage) hubstats.TokenUsage {
	var total hubstats.TokenUsage
	for _, usage := range accounts {
		total = mergeTokenUsage(total, usage)
	}
	return total
}
