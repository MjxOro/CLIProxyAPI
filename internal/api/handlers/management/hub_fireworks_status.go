package management

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	hubFireworksStatusCacheTTL    = 15 * time.Second
	hubFireworksStatusErrorTTL    = 5 * time.Second
	hubFireworksStatusTimeout     = 5 * time.Second
	hubFireworksStatusMaxBytes    = 1 << 20
	hubFireworksStatusRejectedMsg = "Fireworks Nexus rejected this key; replace it in Accounts"
	hubFireworksStatusInvalidMsg  = "Fireworks Nexus key is not a valid fw_ key; replace it in Accounts"
)

// hubFireworksPlanResult is the cached plan/health state for one Fireworks Nexus key.
type hubFireworksPlanResult struct {
	Health       string
	HealthDetail string
	PlanName     string
	PlanStatus   string
	Usage        *hubFireworksUsage
	Savings      *hubFireworksSavings
	transient    bool
}

type hubFireworksPlanCacheEntry struct {
	result  hubFireworksPlanResult
	epoch   uint64
	expires time.Time
}

// hubFireworksPlanState tracks cached plan metadata and the per-key delete epoch.
// Delete bumps the epoch so an in-flight status fetch cannot commit stale data.
var hubFireworksPlanState = struct {
	sync.Mutex
	cache map[string]hubFireworksPlanCacheEntry
	epoch map[string]uint64
	live  map[string]bool
}{
	cache: make(map[string]hubFireworksPlanCacheEntry),
	epoch: make(map[string]uint64),
	live:  make(map[string]bool),
}

func forgetHubFireworksPlan(id string) {
	if id == "" {
		return
	}
	hubFireworksPlanState.Lock()
	delete(hubFireworksPlanState.cache, id)
	hubFireworksPlanState.epoch[id]++
	delete(hubFireworksPlanState.live, id)
	hubFireworksPlanState.Unlock()
}

// attachHubFireworksPlan fills plan metadata and health for a configured Fireworks
// Nexus key. Disabled and invalid/retired keys are handled locally without any
// upstream request. Results are cached briefly because the dashboard polls status.
func attachHubFireworksPlan(ctx context.Context, key *hubFireworksKey) {
	if key == nil || key.ID == "" {
		return
	}
	if key.Disabled {
		key.Health = hubHealthDisabled
		key.HealthDetail = "Disabled"
		return
	}

	apiKey := strings.TrimSpace(key.apiKey)
	if apiKey == "" {
		return
	}

	// Retired fpk_ keys, foreign keys, and keys with shell/template characters fail
	// closed locally and are never sent upstream.
	if strings.HasPrefix(apiKey, "fpk_") || !strings.HasPrefix(apiKey, "fw_") || !isSafeHubFireworksKey(apiKey) {
		key.Health = hubHealthSignIn
		key.HealthDetail = hubFireworksStatusInvalidMsg
		return
	}

	now := time.Now()
	hubFireworksPlanState.Lock()
	epoch := hubFireworksPlanState.epoch[key.ID]
	entry, ok := hubFireworksPlanState.cache[key.ID]
	if ok && entry.epoch == epoch && now.Before(entry.expires) {
		hubFireworksPlanState.Unlock()
		applyHubFireworksPlanResult(key, entry.result)
		return
	}
	hubFireworksPlanState.Unlock()

	result := fetchHubFireworksPlan(ctx, key.BaseURL, apiKey)
	ttl := hubFireworksStatusCacheTTL
	if result.transient || result.Health == hubHealthSignIn {
		ttl = hubFireworksStatusErrorTTL
	}
	hubFireworksPlanState.Lock()
	if hubFireworksPlanState.live[key.ID] && hubFireworksPlanState.epoch[key.ID] == epoch {
		hubFireworksPlanState.cache[key.ID] = hubFireworksPlanCacheEntry{
			result:  result,
			epoch:   epoch,
			expires: time.Now().Add(ttl),
		}
	}
	hubFireworksPlanState.Unlock()
	applyHubFireworksPlanResult(key, result)
}

// recordHubFireworksPlanPresence snapshots which key IDs are currently present and
// enabled in config. Callers hold h.mu so a concurrent delete is ordered either before
// (key absent) or after (live=false + bumped epoch) this snapshot.
func recordHubFireworksPlanPresence(keys []hubFireworksKey) {
	present := make(map[string]struct{}, len(keys))
	hubFireworksPlanState.Lock()
	for i := range keys {
		present[keys[i].ID] = struct{}{}
		hubFireworksPlanState.live[keys[i].ID] = !keys[i].Disabled
	}
	for id := range hubFireworksPlanState.live {
		if _, ok := present[id]; !ok {
			hubFireworksPlanState.live[id] = false
		}
	}
	hubFireworksPlanState.Unlock()
}

func applyHubFireworksPlanResult(key *hubFireworksKey, result hubFireworksPlanResult) {
	key.Health = result.Health
	if key.Health == "" {
		key.Health = hubHealthOK
	}
	key.HealthDetail = result.HealthDetail
	key.PlanName = result.PlanName
	key.PlanStatus = result.PlanStatus
	key.Usage = result.Usage
	key.Savings = result.Savings
}

// hubFireworksStatusOrigin picks the API origin for the status probe. Local
// loopback/http endpoints (used by tests) keep their scheme and host; real
// configured base URLs always probe https://api.fireworks.ai.
func hubFireworksStatusOrigin(baseURL string) string {
	parsed, errParse := url.Parse(strings.TrimSpace(baseURL))
	if errParse == nil && parsed.Host != "" {
		scheme := strings.ToLower(parsed.Scheme)
		if scheme == "http" || (scheme == "https" && isHubLoopbackHost(parsed.Hostname())) {
			return scheme + "://" + parsed.Host
		}
	}
	return "https://api.fireworks.ai"
}

func isHubLoopbackHost(host string) bool {
	trimmed := strings.TrimSpace(host)
	if strings.EqualFold(trimmed, "localhost") {
		return true
	}
	ip := net.ParseIP(trimmed)
	return ip != nil && ip.IsLoopback()
}

func fetchHubFireworksPlan(ctx context.Context, baseURL, apiKey string) (result hubFireworksPlanResult) {
	result = hubFireworksPlanResult{Health: hubHealthOK}
	defer func() {
		result.HealthDetail = redactHubFireworksKey(result.HealthDetail, apiKey)
		result.PlanName = hubSanitizePlanName(result.PlanName)
	}()

	origin := hubFireworksStatusOrigin(baseURL)
	fetchCtx, cancel := context.WithTimeout(ctx, hubFireworksStatusTimeout)
	defer cancel()
	client := &http.Client{Timeout: hubFireworksStatusTimeout}

	verifyReq, errReq := http.NewRequestWithContext(fetchCtx, http.MethodGet, origin+"/verifyApiKey", nil)
	if errReq != nil {
		result.HealthDetail = "could not build Fireworks Nexus verification request"
		result.transient = true
		return result
	}
	verifyReq.Header.Set("Accept", "application/json")
	verifyReq.Header.Set("Authorization", "Bearer "+apiKey)
	verifyResp, errDo := client.Do(verifyReq)
	if errDo != nil {
		result.HealthDetail = "Fireworks Nexus is unreachable"
		result.transient = true
		return result
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(verifyResp.Body, hubFireworksStatusMaxBytes))
	_ = verifyResp.Body.Close()

	if verifyResp.StatusCode == http.StatusUnauthorized || verifyResp.StatusCode == http.StatusForbidden {
		result.Health = hubHealthSignIn
		result.HealthDetail = hubFireworksStatusRejectedMsg
		result.transient = true
		return result
	}
	if verifyResp.StatusCode < http.StatusOK || verifyResp.StatusCode >= http.StatusMultipleChoices {
		result.HealthDetail = "Fireworks Nexus verification returned HTTP " + strconv.Itoa(verifyResp.StatusCode)
		result.transient = true
		return result
	}

	developerEmail := strings.TrimSpace(verifyResp.Header.Get("x-fireworks-developer-email"))
	accountID := strings.TrimSpace(verifyResp.Header.Get("x-fireworks-account-id"))
	accountID = strings.TrimPrefix(accountID, "accounts/")
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		result.HealthDetail = "Fireworks Nexus verification did not return an account id"
		result.transient = true
		return result
	}

	planReq, errPlanReq := http.NewRequestWithContext(fetchCtx, http.MethodGet, origin+"/v1/accounts/"+url.PathEscape(accountID)+"/nexusPlans", nil)
	if errPlanReq != nil {
		result.HealthDetail = "could not build Fireworks Nexus plan request"
		result.transient = true
		return result
	}
	planReq.Header.Set("Accept", "application/json")
	planReq.Header.Set("Authorization", "Bearer "+apiKey)
	planResp, errPlanDo := client.Do(planReq)
	if errPlanDo != nil {
		result.HealthDetail = "Fireworks Nexus plan lookup is unreachable"
		result.transient = true
		return result
	}
	body, errRead := io.ReadAll(io.LimitReader(planResp.Body, hubFireworksStatusMaxBytes+1))
	_ = planResp.Body.Close()
	if errRead != nil {
		result.HealthDetail = "could not read Fireworks Nexus plan response"
		result.transient = true
		return result
	}
	if len(body) > hubFireworksStatusMaxBytes {
		result.HealthDetail = "Fireworks Nexus plan response is too large"
		result.transient = true
		return result
	}
	if planResp.StatusCode == http.StatusUnauthorized || planResp.StatusCode == http.StatusForbidden {
		result.Health = hubHealthSignIn
		result.HealthDetail = hubFireworksStatusRejectedMsg
		result.transient = true
		return result
	}
	if planResp.StatusCode < http.StatusOK || planResp.StatusCode >= http.StatusMultipleChoices {
		result.HealthDetail = "Fireworks Nexus plan lookup returned HTTP " + strconv.Itoa(planResp.StatusCode)
		result.transient = true
		return result
	}

	var payload struct {
		NexusPlans []struct {
			Tier                   string `json:"tier"`
			State                  string `json:"state"`
			CurrentPeriodStartTime string `json:"currentPeriodStartTime"`
			CurrentPeriodEndTime   string `json:"currentPeriodEndTime"`
		} `json:"nexusPlans"`
	}
	if errUnmarshal := json.Unmarshal(body, &payload); errUnmarshal != nil {
		result.HealthDetail = "could not parse Fireworks Nexus plan response"
		result.transient = true
		return result
	}
	selected := -1
	for i, plan := range payload.NexusPlans {
		if !strings.EqualFold(strings.TrimSpace(plan.State), "ENDED") {
			selected = i
			break
		}
	}
	if selected < 0 && len(payload.NexusPlans) > 0 {
		selected = 0
	}
	var planStart, planEnd time.Time
	if selected >= 0 {
		plan := payload.NexusPlans[selected]
		result.PlanName = hubFireworksTierLabel(plan.Tier)
		result.PlanStatus = strings.ToLower(strings.TrimSpace(plan.State))
		planStart, _ = parseHubFireworksTime(plan.CurrentPeriodStartTime)
		planEnd, _ = parseHubFireworksTime(plan.CurrentPeriodEndTime)
	}
	enrichHubFireworksUsage(fetchCtx, client, origin, accountID, developerEmail, apiKey, planStart, planEnd, &result)
	result.Health = hubHealthOK
	return result
}

func hubFireworksTierLabel(tier string) string {
	trimmed := strings.TrimSpace(tier)
	switch strings.ToUpper(trimmed) {
	case "ENTERPRISE":
		return "Enterprise"
	case "PRO":
		return "Pro"
	case "TEAMS", "TEAM":
		return "Teams"
	}
	lowered := strings.ToLower(trimmed)
	if lowered == "" {
		return ""
	}
	runes := []rune(lowered)
	runes[0] = unicode.ToUpper(runes[0])
	return hubSanitizePlanName(string(runes))
}

func redactHubFireworksKey(detail, apiKey string) string {
	if detail == "" {
		return ""
	}
	key := strings.TrimSpace(apiKey)
	if key == "" {
		return detail
	}
	return strings.ReplaceAll(detail, key, "[redacted]")
}
