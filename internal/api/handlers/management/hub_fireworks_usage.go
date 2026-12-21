package management

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// hubFireworksUsage is the Nexus plan allowance state for one key, sourced from
// GET /v1/accounts/{account}/users/{user}/nexusPlanUsage and the account's
// suspend state. CreditStanding mirrors nexus-cli's resolveCreditStanding.
type hubFireworksUsage struct {
	PeriodStart        string   `json:"period_start,omitempty"`
	PeriodEnd          string   `json:"period_end,omitempty"`
	MonthlyUsedPercent *float64 `json:"monthly_used_percent,omitempty"`
	SessionUsedPercent *float64 `json:"session_used_percent,omitempty"`
	OverageStatus      string   `json:"overage_status,omitempty"`
	SuspendState       string   `json:"suspend_state,omitempty"`
	CreditStanding     string   `json:"credit_standing,omitempty"`
}

// hubFireworksSavings is the estimated API-cost savings summary for the current
// plan period, sourced from POST /v1/accounts/{account}/usageSavings:query.
// Values are Fireworks estimates, not invoices. EndDate is exclusive.
type hubFireworksSavings struct {
	StartDate                string   `json:"start_date,omitempty"`
	EndDate                  string   `json:"end_date,omitempty"`
	ActualCostUSD            *float64 `json:"actual_cost_usd,omitempty"`
	BaselineCostUSD          *float64 `json:"baseline_cost_usd,omitempty"`
	EstimatedSavingsUSD      *float64 `json:"estimated_savings_usd,omitempty"`
	EstimatedSavingsFraction *float64 `json:"estimated_savings_fraction,omitempty"`
	CacheHitRateFraction     *float64 `json:"cache_hit_rate_fraction,omitempty"`
	BaselineModel            string   `json:"baseline_model,omitempty"`
}

// enrichHubFireworksUsage fills optional usage and savings fields on result.
// Every lookup is best-effort: missing endpoints, 4xx/5xx responses, malformed
// payloads, and network errors leave the corresponding fields unset without
// changing the key's health.
func enrichHubFireworksUsage(ctx context.Context, client *http.Client, origin, accountID, email, apiKey string, planStart, planEnd time.Time, result *hubFireworksPlanResult) {
	if result == nil || strings.TrimSpace(accountID) == "" {
		return
	}
	userID, okUser := fetchHubFireworksUserID(ctx, client, origin, accountID, email, apiKey)
	savingsStart, savingsEnd, okSavingsRange := hubFireworksSavingsRange(planStart, planEnd, time.Now())

	var (
		usage      *hubFireworksUsage
		usageOK    bool
		suspend    string
		ownsWallet *bool
		accountOK  bool
		savings    *hubFireworksSavings
		wg         sync.WaitGroup
	)
	if okUser {
		wg.Add(2)
		go func() {
			defer wg.Done()
			usage, usageOK = fetchHubFireworksPlanUsage(ctx, client, origin, accountID, userID, apiKey)
		}()
		go func() {
			defer wg.Done()
			suspend, ownsWallet, accountOK = fetchHubFireworksAccountStanding(ctx, client, origin, accountID, apiKey)
		}()
	}
	if okSavingsRange {
		wg.Add(1)
		go func() {
			defer wg.Done()
			savings = fetchHubFireworksSavings(ctx, client, origin, accountID, apiKey, savingsStart, savingsEnd)
		}()
	}
	wg.Wait()

	if usageOK && usage != nil {
		if usage.PeriodStart == "" && !planStart.IsZero() {
			usage.PeriodStart = planStart.UTC().Format(time.RFC3339)
		}
		if usage.PeriodEnd == "" && !planEnd.IsZero() {
			usage.PeriodEnd = planEnd.UTC().Format(time.RFC3339)
		}
		if accountOK {
			usage.SuspendState = suspend
		} else {
			ownsWallet = nil
		}
		usage.CreditStanding = resolveHubFireworksCreditStanding(usage.OverageStatus, usage.SuspendState, ownsWallet)
		result.Usage = usage
	}

	if !okSavingsRange && usage != nil {
		start, _ := parseHubFireworksTime(usage.PeriodStart)
		end, _ := parseHubFireworksTime(usage.PeriodEnd)
		if rangeStart, rangeEnd, okRange := hubFireworksSavingsRange(start, end, time.Now()); okRange {
			savings = fetchHubFireworksSavings(ctx, client, origin, accountID, apiKey, rangeStart, rangeEnd)
		}
	}
	result.Savings = savings
}

func parseHubFireworksTime(raw string) (time.Time, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, false
	}
	parsed, errParse := time.Parse(time.RFC3339, trimmed)
	if errParse != nil {
		return time.Time{}, false
	}
	return parsed.UTC(), true
}

func normalizeHubFireworksTime(raw string) string {
	parsed, ok := parseHubFireworksTime(raw)
	if !ok {
		return ""
	}
	return parsed.Format(time.RFC3339)
}

// parseHubFireworksUserResource parses "accounts/{account}/users/{user}",
// rejecting malformed values so untrusted strings never shape request paths.
func parseHubFireworksUserResource(name string) (accountID, userID string, ok bool) {
	parts := strings.Split(strings.TrimSpace(name), "/")
	if len(parts) != 4 || parts[0] != "accounts" || parts[2] != "users" {
		return "", "", false
	}
	if parts[1] == "" || parts[3] == "" {
		return "", "", false
	}
	if strings.ContainsAny(parts[1]+parts[3], " \t\r\n") {
		return "", "", false
	}
	return parts[1], parts[3], true
}

// resolveHubFireworksCreditStanding mirrors nexus-cli resolveCreditStanding:
//   - ACTIVE + own wallet + UNSUSPENDED -> available
//   - ACTIVE + own wallet + CREDIT_DEPLETED -> depleted
//   - ACTIVE + org wallet or non-credit suspension -> unavailable
//   - ACTIVE + unknown wallet or suspend state -> unconfirmed
//   - DISABLED -> unavailable
//   - UNSPECIFIED / unreadable -> unconfirmed
func resolveHubFireworksCreditStanding(overageStatus, suspendState string, ownsWallet *bool) string {
	switch strings.TrimSpace(overageStatus) {
	case "OVERAGE_STATUS_ACTIVE":
		if ownsWallet != nil && !*ownsWallet {
			return "unavailable"
		}
		if ownsWallet == nil || strings.TrimSpace(suspendState) == "" {
			return "unconfirmed"
		}
		switch strings.TrimSpace(suspendState) {
		case "CREDIT_DEPLETED":
			return "depleted"
		case "UNSUSPENDED":
			return "available"
		default:
			return "unavailable"
		}
	case "OVERAGE_STATUS_DISABLED":
		return "unavailable"
	default:
		return "unconfirmed"
	}
}

// hubFireworksSavingsRange computes the inclusive start / exclusive end dates
// for usageSavings:query. The API requires an endDate after today's UTC date,
// caps queries at 92 days, and rejects empty ranges.
func hubFireworksSavingsRange(planStart, planEnd, now time.Time) (time.Time, time.Time, bool) {
	if planStart.IsZero() {
		return time.Time{}, time.Time{}, false
	}
	start := planStart.UTC()
	end := planEnd.UTC()
	nowUTC := now.UTC()
	tomorrow := time.Date(nowUTC.Year(), nowUTC.Month(), nowUTC.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1)
	if end.IsZero() || end.After(tomorrow) {
		end = tomorrow
	}
	if maxEnd := start.AddDate(0, 0, 92); end.After(maxEnd) {
		end = maxEnd
	}
	if !end.After(start) {
		return time.Time{}, time.Time{}, false
	}
	return start, end, true
}

func fetchHubFireworksUserID(ctx context.Context, client *http.Client, origin, accountID, email, apiKey string) (string, bool) {
	email = strings.TrimSpace(email)
	if email == "" || strings.ContainsAny(email, "\r\n") {
		return "", false
	}
	query := url.Values{}
	query.Set("filter", "email="+strconv.Quote(email))
	query.Set("pageSize", "2")
	endpoint := origin + "/v1/accounts/" + url.PathEscape(accountID) + "/users?" + query.Encode()

	var payload struct {
		Users []struct {
			Name string `json:"name"`
		} `json:"users"`
	}
	if !hubFireworksGetJSON(ctx, client, endpoint, apiKey, &payload) {
		return "", false
	}
	for _, user := range payload.Users {
		acct, uid, ok := parseHubFireworksUserResource(user.Name)
		if ok && acct == accountID {
			return uid, true
		}
	}
	return "", false
}

func fetchHubFireworksPlanUsage(ctx context.Context, client *http.Client, origin, accountID, userID, apiKey string) (*hubFireworksUsage, bool) {
	endpoint := origin + "/v1/accounts/" + url.PathEscape(accountID) + "/users/" + url.PathEscape(userID) + "/nexusPlanUsage"

	var payload struct {
		Monthly *struct {
			StartTime   string   `json:"startTime"`
			EndTime     string   `json:"endTime"`
			UsedPercent *float64 `json:"usedPercent"`
		} `json:"monthly"`
		RollingWindow *struct {
			UsedPercent *float64 `json:"usedPercent"`
		} `json:"rollingWindow"`
		OverageStatus string `json:"overageStatus"`
	}
	if !hubFireworksGetJSON(ctx, client, endpoint, apiKey, &payload) {
		return nil, false
	}

	usage := &hubFireworksUsage{
		OverageStatus: hubSanitizePlanName(payload.OverageStatus),
	}
	if payload.Monthly != nil {
		usage.PeriodStart = normalizeHubFireworksTime(payload.Monthly.StartTime)
		usage.PeriodEnd = normalizeHubFireworksTime(payload.Monthly.EndTime)
		if payload.Monthly.UsedPercent != nil && !math.IsNaN(*payload.Monthly.UsedPercent) && !math.IsInf(*payload.Monthly.UsedPercent, 0) {
			used := *payload.Monthly.UsedPercent
			usage.MonthlyUsedPercent = &used
		}
	}
	if payload.RollingWindow != nil && payload.RollingWindow.UsedPercent != nil {
		used := *payload.RollingWindow.UsedPercent
		if !math.IsNaN(used) && !math.IsInf(used, 0) {
			usage.SessionUsedPercent = &used
		}
	}
	return usage, true
}

func fetchHubFireworksAccountStanding(ctx context.Context, client *http.Client, origin, accountID, apiKey string) (string, *bool, bool) {
	endpoint := origin + "/v1/accounts/" + url.PathEscape(accountID)

	var payload struct {
		SuspendState string          `json:"suspendState"`
		Organization json.RawMessage `json:"organization"`
	}
	if !hubFireworksGetJSON(ctx, client, endpoint, apiKey, &payload) {
		return "", nil, false
	}

	var ownsWallet *bool
	rawOrg := strings.TrimSpace(string(payload.Organization))
	switch {
	case rawOrg == "":
		// Absent organization implies the account owns its wallet.
		own := true
		ownsWallet = &own
	case rawOrg == "null":
		ownsWallet = nil
	default:
		var org string
		if errUnmarshal := json.Unmarshal(payload.Organization, &org); errUnmarshal == nil {
			own := strings.TrimSpace(org) == ""
			ownsWallet = &own
		}
	}
	return hubSanitizePlanName(payload.SuspendState), ownsWallet, true
}

func fetchHubFireworksSavings(ctx context.Context, client *http.Client, origin, accountID, apiKey string, start, end time.Time) *hubFireworksSavings {
	endpoint := origin + "/v1/accounts/" + url.PathEscape(accountID) + "/usageSavings:query"

	body, errMarshal := json.Marshal(map[string]any{
		"startDate":     map[string]int{"year": start.Year(), "month": int(start.Month()), "day": start.Day()},
		"endDate":       map[string]int{"year": end.Year(), "month": int(end.Month()), "day": end.Day()},
		"timeDimension": "DAY",
		"groupBy":       []string{"MODEL"},
		"pageSize":      20,
	})
	if errMarshal != nil {
		return nil
	}

	req, errReq := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(body)))
	if errReq != nil {
		return nil
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	resp, errDo := client.Do(req)
	if errDo != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, hubFireworksStatusMaxBytes))
		return nil
	}
	respBody, errRead := io.ReadAll(io.LimitReader(resp.Body, hubFireworksStatusMaxBytes+1))
	if errRead != nil || len(respBody) > hubFireworksStatusMaxBytes {
		return nil
	}

	var payload struct {
		Total *struct {
			ActualTotalCost          *hubFireworksMoney `json:"actualTotalCost"`
			BaselineCost             *hubFireworksMoney `json:"baselineCost"`
			EstimatedSavings         *hubFireworksMoney `json:"estimatedSavings"`
			EstimatedSavingsFraction *float64           `json:"estimatedSavingsFraction"`
			CacheHitRateFraction     *float64           `json:"cacheHitRateFraction"`
		} `json:"total"`
		Basis *struct {
			BaselineModelID string `json:"baselineModelId"`
		} `json:"basis"`
	}
	if errUnmarshal := json.Unmarshal(respBody, &payload); errUnmarshal != nil || payload.Total == nil {
		return nil
	}

	savings := &hubFireworksSavings{
		StartDate: start.UTC().Format("2006-01-02"),
		EndDate:   end.UTC().Format("2006-01-02"),
	}
	if value, ok := payload.Total.ActualTotalCost.value(); ok {
		savings.ActualCostUSD = &value
	}
	if value, ok := payload.Total.BaselineCost.value(); ok {
		savings.BaselineCostUSD = &value
	}
	if value, ok := payload.Total.EstimatedSavings.value(); ok {
		savings.EstimatedSavingsUSD = &value
	}
	if payload.Total.EstimatedSavingsFraction != nil {
		if fraction := *payload.Total.EstimatedSavingsFraction; !math.IsNaN(fraction) && !math.IsInf(fraction, 0) {
			savings.EstimatedSavingsFraction = &fraction
		}
	}
	if payload.Total.CacheHitRateFraction != nil {
		if fraction := *payload.Total.CacheHitRateFraction; !math.IsNaN(fraction) && !math.IsInf(fraction, 0) {
			savings.CacheHitRateFraction = &fraction
		}
	}
	if payload.Basis != nil {
		savings.BaselineModel = hubSanitizePlanName(payload.Basis.BaselineModelID)
	}
	if savings.ActualCostUSD == nil && savings.BaselineCostUSD == nil && savings.EstimatedSavingsUSD == nil {
		return nil
	}
	return savings
}

// hubFireworksMoney decodes a protobuf-style money object whose units may be
// encoded as a JSON string or number.
type hubFireworksMoney struct {
	Units json.RawMessage `json:"units"`
	Nanos json.RawMessage `json:"nanos"`
}

func (m *hubFireworksMoney) value() (float64, bool) {
	if m == nil {
		return 0, false
	}
	units, okUnits := decodeHubFireworksNumber(m.Units)
	nanos, okNanos := decodeHubFireworksNumber(m.Nanos)
	if !okUnits && !okNanos {
		return 0, false
	}
	value := units + nanos/1e9
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, false
	}
	return value, true
}

func decodeHubFireworksNumber(raw json.RawMessage) (float64, bool) {
	text := strings.TrimSpace(string(raw))
	if text == "" || text == "null" {
		return 0, false
	}
	if strings.HasPrefix(text, `"`) {
		var decoded string
		if errUnmarshal := json.Unmarshal(raw, &decoded); errUnmarshal != nil {
			return 0, false
		}
		text = strings.TrimSpace(decoded)
	}
	value, errParse := strconv.ParseFloat(text, 64)
	if errParse != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, false
	}
	return value, true
}

func hubFireworksGetJSON(ctx context.Context, client *http.Client, endpoint, apiKey string, out any) bool {
	req, errReq := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if errReq != nil {
		return false
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	resp, errDo := client.Do(req)
	if errDo != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, hubFireworksStatusMaxBytes))
		return false
	}
	body, errRead := io.ReadAll(io.LimitReader(resp.Body, hubFireworksStatusMaxBytes+1))
	if errRead != nil || len(body) > hubFireworksStatusMaxBytes {
		return false
	}
	return json.Unmarshal(body, out) == nil
}
