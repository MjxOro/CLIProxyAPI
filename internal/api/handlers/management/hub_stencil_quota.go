package management

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

const (
	hubStencilUsageCacheTTL    = 15 * time.Second
	hubStencilUsageErrorTTL    = 5 * time.Second
	hubStencilUsageTimeout     = 5 * time.Second
	hubStencilUsageMaxBytes    = 1 << 20
	hubStencilUsagePath        = "/v1/usage"
	hubStencilUsageClientName  = "omp"
	hubStencilUsageRejectedMsg = "OMP Pass key was rejected; replace it in Accounts"
)

// hubStencilUsageResult is what /v1/usage reports for one OMP Pass subscription.
type hubStencilUsageResult struct {
	Windows      []coreauth.QuotaWindow
	ObservedAt   time.Time
	PlanName     string
	PlanStatus   string
	PlanExempt   bool
	Health       string
	HealthDetail string
	QuotaError   string
}

type hubStencilUsageCacheEntry struct {
	result  hubStencilUsageResult
	expires time.Time
}

var hubStencilUsageCache = struct {
	sync.Mutex
	entries map[string]hubStencilUsageCacheEntry
}{entries: make(map[string]hubStencilUsageCacheEntry)}

func forgetHubStencilUsage(id string) {
	if id == "" {
		return
	}
	hubStencilUsageCache.Lock()
	delete(hubStencilUsageCache.entries, id)
	hubStencilUsageCache.Unlock()
}

// hubStencilUsageURL converts a configured compatibility base URL (for example
// https://cloud.stencil.so/v1) to the subscription usage endpoint.
func hubStencilUsageURL(baseURL string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if trimmed == "" {
		trimmed = hubStencilDefaultURL
	}
	if strings.HasSuffix(strings.ToLower(trimmed), "/v1") {
		trimmed = trimmed[:len(trimmed)-len("/v1")]
	}
	return trimmed + hubStencilUsagePath
}

// attachHubStencilQuota fills the plan usage windows and status for a configured
// OMP Pass key. Results are cached briefly because the dashboard polls status.
func attachHubStencilQuota(ctx context.Context, key *hubStencilKey) {
	if key == nil || key.apiKey == "" {
		return
	}
	now := time.Now()
	hubStencilUsageCache.Lock()
	entry, ok := hubStencilUsageCache.entries[key.ID]
	if ok && now.Before(entry.expires) {
		hubStencilUsageCache.Unlock()
		applyHubStencilUsage(key, entry.result)
		return
	}
	hubStencilUsageCache.Unlock()

	result := fetchHubStencilUsage(ctx, key.BaseURL, key.apiKey)
	ttl := hubStencilUsageCacheTTL
	if result.QuotaError != "" || result.Health == hubHealthSignIn {
		ttl = hubStencilUsageErrorTTL
	}
	hubStencilUsageCache.Lock()
	hubStencilUsageCache.entries[key.ID] = hubStencilUsageCacheEntry{
		result:  result,
		expires: time.Now().Add(ttl),
	}
	hubStencilUsageCache.Unlock()
	applyHubStencilUsage(key, result)
}

func applyHubStencilUsage(key *hubStencilKey, result hubStencilUsageResult) {
	key.QuotaWindows = append([]coreauth.QuotaWindow{}, result.Windows...)
	if !result.ObservedAt.IsZero() {
		observedAt := result.ObservedAt
		key.QuotaObservedAt = &observedAt
	}
	key.QuotaError = result.QuotaError
	key.PlanName = result.PlanName
	key.PlanStatus = result.PlanStatus
	key.PlanExempt = result.PlanExempt
	key.Health = result.Health
	if key.Health == "" {
		key.Health = hubHealthOK
	}
	key.HealthDetail = result.HealthDetail
}

func fetchHubStencilUsage(ctx context.Context, baseURL, apiKey string) hubStencilUsageResult {
	result := hubStencilUsageResult{Windows: []coreauth.QuotaWindow{}, Health: hubHealthOK}
	fetchCtx, cancel := context.WithTimeout(ctx, hubStencilUsageTimeout)
	defer cancel()

	req, errReq := http.NewRequestWithContext(fetchCtx, http.MethodGet, hubStencilUsageURL(baseURL), nil)
	if errReq != nil {
		result.QuotaError = "could not build Stencil Cloud usage request"
		return result
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("X-Stencil-Client", hubStencilUsageClientName)

	client := &http.Client{Timeout: hubStencilUsageTimeout}
	resp, errDo := client.Do(req)
	if errDo != nil {
		result.QuotaError = "Stencil Cloud is unreachable"
		return result
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	body, errRead := io.ReadAll(io.LimitReader(resp.Body, hubStencilUsageMaxBytes+1))
	if errRead != nil {
		result.QuotaError = "could not read Stencil Cloud usage response"
		return result
	}
	if len(body) > hubStencilUsageMaxBytes {
		result.QuotaError = "Stencil Cloud usage response is too large"
		return result
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		result.Health = hubHealthSignIn
		result.HealthDetail = hubStencilUsageRejectedMsg
		return result
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		result.QuotaError = "Stencil Cloud usage returned HTTP " + strconv.Itoa(resp.StatusCode)
		return result
	}

	parsed, errParse := parseHubStencilUsage(body, resp.Header)
	if errParse != nil {
		result.QuotaError = "could not parse Stencil Cloud usage response"
		return result
	}
	parsed.ObservedAt = time.Now().UTC()
	parsed.Health = hubHealthOK
	for _, window := range parsed.Windows {
		if !window.Exhausted {
			continue
		}
		parsed.Health = hubHealthLimited
		parsed.HealthDetail = window.Name + " limit reached"
		if window.ResetsAt != nil {
			parsed.HealthDetail += ", resets " + window.ResetsAt.Format(time.RFC3339)
		}
		break
	}
	return parsed
}

// parseHubStencilUsage reads Stencil Cloud's usage body. OMP Pass reports rolling5h and
// weekly7d windows as usedFraction (0..1), resetsAt and state; rate-limit headers are a
// fallback when the body carries no windows.
func parseHubStencilUsage(body []byte, header http.Header) (hubStencilUsageResult, error) {
	result := hubStencilUsageResult{Windows: []coreauth.QuotaWindow{}}
	var payload struct {
		Windows map[string]struct {
			UsedFraction *float64        `json:"usedFraction"`
			ResetsAt     json.RawMessage `json:"resetsAt"`
			State        string          `json:"state"`
		} `json:"windows"`
		Plan *struct {
			Name   string `json:"name"`
			Status string `json:"status"`
			Exempt bool   `json:"exempt"`
		} `json:"plan"`
	}
	if errUnmarshal := json.Unmarshal(body, &payload); errUnmarshal != nil {
		return result, errUnmarshal
	}
	if payload.Plan != nil {
		result.PlanName = strings.TrimSpace(payload.Plan.Name)
		result.PlanStatus = strings.TrimSpace(payload.Plan.Status)
		result.PlanExempt = payload.Plan.Exempt
	}
	for _, def := range []struct {
		key    string
		name   string
		weekly bool
	}{
		{key: "rolling5h", name: "5h"},
		{key: "weekly7d", name: "7d", weekly: true},
	} {
		win, ok := payload.Windows[def.key]
		if !ok {
			continue
		}
		hasUsed := false
		used := 0.0
		if win.UsedFraction != nil && !math.IsNaN(*win.UsedFraction) && !math.IsInf(*win.UsedFraction, 0) {
			fraction := *win.UsedFraction
			if fraction < 0 {
				fraction = 0
			}
			if fraction > 1 {
				fraction = 1
			}
			used = fraction * 100
			hasUsed = true
		}
		state := strings.ToLower(strings.TrimSpace(win.State))
		if !hasUsed && state == "" {
			continue
		}
		exhausted := state == "exhausted" || (hasUsed && used >= 100)
		view := coreauth.QuotaWindow{Name: def.name, Weekly: def.weekly, Exhausted: exhausted}
		if hasUsed {
			value := used
			view.UsedPercent = &value
		}
		if reset, hasReset := parseStencilResetTime(win.ResetsAt); hasReset {
			value := reset
			view.ResetsAt = &value
		}
		result.Windows = append(result.Windows, view)
	}
	if len(result.Windows) == 0 {
		result.Windows = parseStencilLimitHeaders(header)
	}
	return result, nil
}

func parseStencilLimitHeaders(header http.Header) []coreauth.QuotaWindow {
	if header == nil {
		return []coreauth.QuotaWindow{}
	}
	out := make([]coreauth.QuotaWindow, 0, 2)
	for _, def := range []struct {
		name   string
		weekly bool
	}{
		{name: "5h"},
		{name: "7d", weekly: true},
	} {
		usedRaw := strings.TrimSpace(header.Get("stencil-limit-" + def.name + "-used"))
		resetRaw := strings.TrimSpace(header.Get("stencil-limit-" + def.name + "-reset"))
		if usedRaw == "" && resetRaw == "" {
			continue
		}
		view := coreauth.QuotaWindow{Name: def.name, Weekly: def.weekly}
		if usedRaw != "" {
			if value, errParse := strconv.ParseFloat(usedRaw, 64); errParse == nil && !math.IsNaN(value) && !math.IsInf(value, 0) {
				if value < 0 {
					value = 0
				}
				if value > 1 {
					value = 1
				}
				used := value * 100
				view.UsedPercent = &used
				view.Exhausted = used >= 100
			}
		}
		if resetRaw != "" {
			if value, errParse := strconv.ParseFloat(resetRaw, 64); errParse == nil {
				if reset, ok := parseStencilUnixTime(value); ok {
					view.ResetsAt = &reset
				}
			} else if reset, errTime := time.Parse(time.RFC3339Nano, resetRaw); errTime == nil {
				value := reset.UTC()
				view.ResetsAt = &value
			} else if reset, errTime := time.Parse(time.RFC3339, resetRaw); errTime == nil {
				value := reset.UTC()
				view.ResetsAt = &value
			}
		}
		if view.UsedPercent == nil && view.ResetsAt == nil {
			continue
		}
		out = append(out, view)
	}
	return out
}

func parseStencilResetTime(raw json.RawMessage) (time.Time, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return time.Time{}, false
	}
	var number float64
	if errNumber := json.Unmarshal(raw, &number); errNumber == nil {
		return parseStencilUnixTime(number)
	}
	var text string
	if errText := json.Unmarshal(raw, &text); errText == nil {
		text = strings.TrimSpace(text)
		if text == "" {
			return time.Time{}, false
		}
		if value, errParse := strconv.ParseFloat(text, 64); errParse == nil {
			return parseStencilUnixTime(value)
		}
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if parsed, errTime := time.Parse(layout, text); errTime == nil {
				return parsed.UTC(), true
			}
		}
	}
	return time.Time{}, false
}

func parseStencilUnixTime(value float64) (time.Time, bool) {
	if math.IsNaN(value) || math.IsInf(value, 0) || value <= 0 {
		return time.Time{}, false
	}
	if value > 1e12 {
		value /= 1000
	}
	parsed := time.Unix(int64(value), 0).UTC()
	if parsed.Year() < 2000 || parsed.Year() > 2200 {
		return time.Time{}, false
	}
	return parsed, true
}
