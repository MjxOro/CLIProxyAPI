package cliproxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/modelconfig"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	log "github.com/sirupsen/logrus"
)

const (
	openGatewayCompatName      = "opengateway"
	openGatewayDefaultBaseURL  = "https://apis.opengateway.ai/v1"
	openGatewayDefaultSiteURL  = "https://opengateway.ai"
	openGatewayCatalogCacheTTL = 30 * time.Minute
	openGatewayRefreshInterval = 30 * time.Minute
	openGatewayCatalogTimeout  = 10 * time.Second
	openGatewayMaxResponseSize = 8 << 20
	openGatewaySyncUserAgent   = "cli-proxy-opengateway-sync"
)

type openGatewayHistoricalAlias struct {
	aliasID    string
	upstreamID string
}

type openGatewayCatalogCacheEntry struct {
	models            []*ModelInfo
	badges            map[string]string
	historicalAliases map[string]openGatewayHistoricalAlias
	fingerprint       string
	fetched           time.Time
}

type openGatewayModelsPayload struct {
	Data []openGatewayModelItem `json:"data"`
}

type openGatewayModelPricingValues struct {
	Prompt          string `json:"prompt"`
	Completion      string `json:"completion"`
	InputCacheRead  string `json:"input_cache_read"`
	InputCacheWrite string `json:"input_cache_write"`
}

type openGatewayModelItem struct {
	ID              string `json:"id"`
	Created         int64  `json:"created"`
	OwnedBy         string `json:"owned_by"`
	Status          string `json:"status"`
	ContextWindow   int    `json:"context_window"`
	MaxOutputTokens int    `json:"max_output_tokens"`
	Modalities      *struct {
		Input  []string `json:"input"`
		Output []string `json:"output"`
	} `json:"modalities"`
	Pricing *struct {
		openGatewayModelPricingValues
		List *openGatewayModelPricingValues `json:"list"`
	} `json:"pricing"`
	Reasoning *struct {
		SupportedEfforts []string `json:"supported_efforts"`
		DefaultEffort    string   `json:"default_effort"`
	} `json:"reasoning"`
}

var (
	openGatewayCatalogMu       sync.Mutex
	openGatewayCatalogCache    = make(map[string]openGatewayCatalogCacheEntry)
	openGatewayCatalogClient   = &http.Client{Timeout: openGatewayCatalogTimeout}
	openGatewaySiteURLOverride string
	openGatewayNow             = time.Now

	openGatewayModelLinkRe    = regexp.MustCompile(`href="/models/([^"]+)"[^>]*>(?:<[^>]+>|\s)*([^<]+)`)
	openGatewayVersionBadgeRe = regexp.MustCompile(`\(([0-9A-Za-z._-]{2,16})\)\s*$`)

	openGatewayTierSuffixes = []string{
		"ultrafast",
		"fast",
		"eco",
		"turbo",
		"lite",
		"mini",
		"preview",
		"exp",
	}
)

func isOpenGatewayCompat(compat *config.OpenAICompatibility) bool {
	if compat == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(compat.Name), openGatewayCompatName) {
		return true
	}
	baseURL := strings.ToLower(strings.TrimSpace(compat.BaseURL))
	return strings.Contains(baseURL, "apis.opengateway.ai")
}

func openGatewayBaseURL(compat *config.OpenAICompatibility) string {
	if compat != nil {
		if trimmed := strings.TrimRight(strings.TrimSpace(compat.BaseURL), "/"); trimmed != "" {
			return trimmed
		}
	}
	return openGatewayDefaultBaseURL
}

func openGatewaySiteURLForBase(baseURL string) string {
	if override := strings.TrimRight(strings.TrimSpace(openGatewaySiteURLOverride), "/"); override != "" {
		return override
	}
	parsed, errParse := url.Parse(strings.TrimSpace(baseURL))
	if errParse != nil || parsed.Scheme == "" || parsed.Host == "" {
		return openGatewayDefaultSiteURL
	}
	if strings.EqualFold(parsed.Hostname(), "apis.opengateway.ai") {
		return openGatewayDefaultSiteURL
	}
	return parsed.Scheme + "://" + parsed.Host
}

func openGatewayVendorScope(compat *config.OpenAICompatibility) ([]string, map[string]struct{}) {
	if compat == nil || len(compat.Models) == 0 {
		return nil, nil
	}
	prefixSet := make(map[string]struct{})
	exactSet := make(map[string]struct{})
	addCandidate := func(raw string) {
		trimmed := strings.ToLower(strings.TrimSpace(raw))
		if trimmed == "" {
			return
		}
		exactSet[trimmed] = struct{}{}
		if idx := strings.Index(trimmed, "/"); idx > 0 {
			prefixSet[trimmed[:idx+1]] = struct{}{}
		}
	}
	for i := range compat.Models {
		addCandidate(compat.Models[i].Name)
		addCandidate(compat.Models[i].Alias)
	}
	prefixes := make([]string, 0, len(prefixSet))
	for p := range prefixSet {
		prefixes = append(prefixes, p)
	}
	sort.Strings(prefixes)
	return prefixes, exactSet
}

func openGatewayCacheKey(compat *config.OpenAICompatibility) string {
	baseURL := openGatewayBaseURL(compat)
	prefixes, exactSet := openGatewayVendorScope(compat)
	exact := make([]string, 0, len(exactSet))
	for id := range exactSet {
		exact = append(exact, id)
	}
	sort.Strings(exact)
	return baseURL + "|" + strings.Join(prefixes, ",") + "|" + strings.Join(exact, ",")
}

func matchesOpenGatewayScope(id string, prefixes []string, exact map[string]struct{}) bool {
	if len(prefixes) == 0 && len(exact) == 0 {
		return true
	}
	lower := strings.ToLower(strings.TrimSpace(id))
	if lower == "" {
		return false
	}
	if _, ok := exact[lower]; ok {
		return true
	}
	for _, prefix := range prefixes {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

// buildOpenGatewayModels resolves the active OpenGateway catalog using the TTL cache,
// falling back to staticModels if OpenGateway cannot be reached on initial load.
func buildOpenGatewayModels(compat *config.OpenAICompatibility, staticModels []*ModelInfo) []*ModelInfo {
	ctx, cancel := context.WithTimeout(context.Background(), openGatewayCatalogTimeout)
	defer cancel()
	models, _, _ := fetchOpenGatewayModels(ctx, compat, staticModels, false)
	return models
}

// fetchOpenGatewayModels queries OpenGateway's /models JSON API plus web release badges,
// builds visible active models with OpenAI discovery metadata, adds hidden versioned and
// legacy routes for zero-breakage routing, and caches the result.
func fetchOpenGatewayModels(ctx context.Context, compat *config.OpenAICompatibility, staticModels []*ModelInfo, forceRefresh bool) ([]*ModelInfo, string, bool) {
	if compat == nil {
		return cloneModelInfos(staticModels), "", false
	}
	if ctx == nil {
		ctx = context.Background()
	}

	baseURL := openGatewayBaseURL(compat)
	cacheKey := openGatewayCacheKey(compat)
	now := openGatewayNow()

	var (
		prevBadges  map[string]string
		prevHistory map[string]openGatewayHistoricalAlias
		prevModels  []*ModelInfo
		prevFP      string
	)
	openGatewayCatalogMu.Lock()
	if cached, ok := openGatewayCatalogCache[cacheKey]; ok {
		prevBadges = cloneStringMap(cached.badges)
		prevHistory = cloneHistoricalAliasMap(cached.historicalAliases)
		prevModels = cloneModelInfos(cached.models)
		prevFP = cached.fingerprint
		if !forceRefresh && len(cached.models) > 0 && now.Sub(cached.fetched) < openGatewayCatalogCacheTTL {
			openGatewayCatalogMu.Unlock()
			return prevModels, prevFP, false
		}
	}
	openGatewayCatalogMu.Unlock()

	items, errJSON := fetchOpenGatewayModelsJSON(ctx, baseURL, compat)
	if errJSON != nil {
		log.Warnf("opengateway: fetch %s/models: %v", baseURL, errJSON)
		if len(prevModels) > 0 {
			return prevModels, prevFP, false
		}
		return cloneModelInfos(staticModels), openGatewayModelsFingerprint(staticModels), false
	}

	siteURL := openGatewaySiteURLForBase(baseURL)
	badges, errBadges := fetchOpenGatewayVersionBadges(ctx, siteURL)
	if errBadges != nil {
		log.Debugf("opengateway: fetch version badges from %s/models: %v", siteURL, errBadges)
		badges = prevBadges
	} else if len(badges) == 0 && len(prevBadges) > 0 {
		// Preserve previously seen badges if the HTML structure changed or returned empty.
		badges = prevBadges
	}

	models, nextHistory := assembleOpenGatewayModels(compat, items, badges, prevHistory, staticModels, now)
	if len(models) == 0 {
		if len(prevModels) > 0 {
			return prevModels, prevFP, false
		}
		return cloneModelInfos(staticModels), openGatewayModelsFingerprint(staticModels), false
	}

	fp := openGatewayModelsFingerprint(models)
	openGatewayCatalogMu.Lock()
	openGatewayCatalogCache[cacheKey] = openGatewayCatalogCacheEntry{
		models:            cloneModelInfos(models),
		badges:            cloneStringMap(badges),
		historicalAliases: cloneHistoricalAliasMap(nextHistory),
		fingerprint:       fp,
		fetched:           now,
	}
	openGatewayCatalogMu.Unlock()

	return models, fp, true
}

func fetchOpenGatewayModelsJSON(ctx context.Context, baseURL string, compat *config.OpenAICompatibility) ([]openGatewayModelItem, error) {
	apiKey := ""
	if compat != nil {
		for _, entry := range compat.APIKeyEntries {
			if k := strings.TrimSpace(entry.APIKey); k != "" {
				apiKey = k
				break
			}
		}
	}

	items, status, errFetch := requestOpenGatewayModelsJSON(ctx, baseURL, apiKey)
	if errFetch != nil && apiKey != "" && shouldRetryOpenGatewayModelsUnauthenticated(status) {
		// OpenGateway serves its public /v1/models catalog without auth, while
		// billing-suspended or rejected keys fail authenticated requests with 401/402/403.
		if fallbackItems, _, errFallback := requestOpenGatewayModelsJSON(ctx, baseURL, ""); errFallback == nil {
			return fallbackItems, nil
		}
	}
	return items, errFetch
}

func shouldRetryOpenGatewayModelsUnauthenticated(status int) bool {
	switch status {
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden:
		return true
	default:
		return false
	}
}

func requestOpenGatewayModelsJSON(ctx context.Context, baseURL, apiKey string) ([]openGatewayModelItem, int, error) {
	req, errReq := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/models", nil)
	if errReq != nil {
		return nil, 0, errReq
	}
	req.Header.Set("User-Agent", openGatewaySyncUserAgent)
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	resp, errDo := openGatewayCatalogClient.Do(req)
	if errDo != nil {
		return nil, 0, errDo
	}
	defer func() {
		if errClose := resp.Body.Close(); errClose != nil {
			log.Debugf("opengateway: close models response: %v", errClose)
		}
	}()
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, fmt.Errorf("unexpected status %d", resp.StatusCode)
	}

	body, errRead := io.ReadAll(io.LimitReader(resp.Body, openGatewayMaxResponseSize))
	if errRead != nil {
		return nil, resp.StatusCode, errRead
	}
	var payload openGatewayModelsPayload
	if errUnmarshal := json.Unmarshal(body, &payload); errUnmarshal != nil {
		return nil, resp.StatusCode, errUnmarshal
	}
	return payload.Data, resp.StatusCode, nil
}

func fetchOpenGatewayVersionBadges(ctx context.Context, siteURL string) (map[string]string, error) {
	req, errReq := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(siteURL, "/")+"/models", nil)
	if errReq != nil {
		return nil, errReq
	}
	req.Header.Set("User-Agent", openGatewaySyncUserAgent)

	resp, errDo := openGatewayCatalogClient.Do(req)
	if errDo != nil {
		return nil, errDo
	}
	defer func() {
		if errClose := resp.Body.Close(); errClose != nil {
			log.Debugf("opengateway: close web models response: %v", errClose)
		}
	}()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status %d", resp.StatusCode)
	}

	body, errRead := io.ReadAll(io.LimitReader(resp.Body, openGatewayMaxResponseSize))
	if errRead != nil {
		return nil, errRead
	}
	return extractOpenGatewayVersionBadges(string(body)), nil
}

// extractOpenGatewayVersionBadges parses anchor labels on opengateway.ai/models
// and returns lowercase model slug -> numeric release badge (e.g. "1214").
func extractOpenGatewayVersionBadges(html string) map[string]string {
	matches := openGatewayModelLinkRe.FindAllStringSubmatch(html, -1)
	if len(matches) == 0 {
		return nil
	}
	badges := make(map[string]string)
	for _, match := range matches {
		if len(match) < 3 {
			continue
		}
		slug := strings.ToLower(strings.TrimSpace(match[1]))
		label := strings.TrimSpace(match[2])
		if slug == "" || label == "" {
			continue
		}
		badgeMatch := openGatewayVersionBadgeRe.FindStringSubmatch(label)
		if len(badgeMatch) < 2 {
			continue
		}
		tag := strings.TrimSpace(badgeMatch[1])
		if tag == "" || !containsASCIIDigit(tag) {
			continue
		}
		if _, exists := badges[slug]; !exists {
			badges[slug] = tag
		}
	}
	if len(badges) == 0 {
		return nil
	}
	return badges
}

func containsASCIIDigit(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			return true
		}
	}
	return false
}

func isOpenGatewayTierSuffix(token string) bool {
	lower := strings.ToLower(strings.TrimSpace(token))
	for _, suffix := range openGatewayTierSuffixes {
		if lower == suffix {
			return true
		}
	}
	return false
}

func formatOpenGatewayToken(token string) string {
	trimmed := strings.TrimSpace(token)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	switch lower {
	case "deepseek":
		return "DeepSeek"
	case "openai":
		return "OpenAI"
	case "gpt":
		return "GPT"
	case "glm":
		return "GLM"
	case "oss":
		return "OSS"
	case "moe":
		return "MoE"
	case "ai":
		return "AI"
	}
	if len(lower) >= 2 && (lower[0] == 'v' || lower[0] == 'r') && lower[1] >= '0' && lower[1] <= '9' {
		return strings.ToUpper(lower)
	}
	if lower[0] >= 'a' && lower[0] <= 'z' {
		return strings.ToUpper(lower[:1]) + lower[1:]
	}
	return trimmed
}

// formatOpenGatewayDisplayName builds a human-readable model label incorporating any
// active release badge (e.g. "deepseek/deepseek-v4.1-flash-ultrafast" + "1214" ->
// "DeepSeek V4.1 Flash 1214 Ultrafast").
func formatOpenGatewayDisplayName(id, versionTag string) string {
	trimmedID := strings.TrimSpace(id)
	if trimmedID == "" {
		return ""
	}
	base := trimmedID
	if idx := strings.Index(base, "/"); idx >= 0 && idx+1 < len(base) {
		base = base[idx+1:]
	}
	rawTokens := strings.Split(base, "-")
	tokens := make([]string, 0, len(rawTokens)+1)
	hasVersion := false
	tag := strings.TrimSpace(versionTag)
	for _, raw := range rawTokens {
		formatted := formatOpenGatewayToken(raw)
		if formatted == "" {
			continue
		}
		if tag != "" && strings.EqualFold(formatted, tag) {
			hasVersion = true
		}
		tokens = append(tokens, formatted)
	}
	if len(tokens) == 0 {
		return trimmedID
	}
	if tag != "" && !hasVersion {
		last := tokens[len(tokens)-1]
		if len(tokens) > 1 && isOpenGatewayTierSuffix(last) {
			tokens = append(tokens[:len(tokens)-1], tag, last)
		} else {
			tokens = append(tokens, tag)
		}
	}
	return strings.Join(tokens, " ")
}

// applyOpenGatewayVersionTag builds a versioned alias slug for an unversioned upstream ID
// (e.g. "deepseek/deepseek-v4.1-flash-ultrafast" + "1214" ->
// "deepseek/deepseek-v4.1-flash-1214-ultrafast"). Returns empty if no alias applies.
func applyOpenGatewayVersionTag(upstreamID, versionTag string) string {
	id := strings.TrimSpace(upstreamID)
	tag := strings.TrimSpace(versionTag)
	if id == "" || tag == "" {
		return ""
	}
	lowerID := strings.ToLower(id)
	lowerTag := strings.ToLower(tag)
	if strings.Contains(lowerID, "-"+lowerTag+"-") || strings.HasSuffix(lowerID, "-"+lowerTag) {
		return ""
	}

	prefix := ""
	base := id
	if idx := strings.Index(id, "/"); idx >= 0 {
		prefix = id[:idx+1]
		base = id[idx+1:]
	}
	if base == "" {
		return ""
	}
	lowerBase := strings.ToLower(base)
	for _, suffix := range openGatewayTierSuffixes {
		dashSuffix := "-" + suffix
		if strings.HasSuffix(lowerBase, dashSuffix) && len(base) > len(dashSuffix) {
			head := base[:len(base)-len(dashSuffix)]
			tail := base[len(base)-len(dashSuffix):]
			return prefix + head + "-" + tag + tail
		}
	}
	return prefix + base + "-" + tag
}

func extractOpenGatewayPricing(item openGatewayModelItem) *registry.OpenAIDiscoveryPricing {
	if item.Pricing == nil {
		return nil
	}
	src := item.Pricing.openGatewayModelPricingValues
	if item.Pricing.List != nil && (strings.TrimSpace(item.Pricing.List.Prompt) != "" || strings.TrimSpace(item.Pricing.List.Completion) != "") {
		src = *item.Pricing.List
	}
	pricing := &registry.OpenAIDiscoveryPricing{
		Prompt:          strings.TrimSpace(src.Prompt),
		Completion:      strings.TrimSpace(src.Completion),
		InputCacheRead:  strings.TrimSpace(src.InputCacheRead),
		InputCacheWrite: strings.TrimSpace(src.InputCacheWrite),
	}
	if pricing.Prompt == "" && pricing.Completion == "" && pricing.InputCacheRead == "" && pricing.InputCacheWrite == "" {
		return nil
	}
	return pricing
}

func assembleOpenGatewayModels(
	compat *config.OpenAICompatibility,
	items []openGatewayModelItem,
	badges map[string]string,
	prevHistory map[string]openGatewayHistoricalAlias,
	staticModels []*ModelInfo,
	now time.Time,
) ([]*ModelInfo, map[string]openGatewayHistoricalAlias) {
	prefixes, exact := openGatewayVendorScope(compat)
	owner := strings.TrimSpace(compat.Name)
	if owner == "" {
		owner = openGatewayCompatName
	}

	out := make([]*ModelInfo, 0, len(items)+len(staticModels))
	seen := make(map[string]struct{}, len(items)+len(staticModels))
	activeByLower := make(map[string]*ModelInfo, len(items))
	nextHistory := cloneHistoricalAliasMap(prevHistory)
	if nextHistory == nil {
		nextHistory = make(map[string]openGatewayHistoricalAlias)
	}

	nowUnix := now.Unix()
	for _, item := range items {
		id := strings.TrimSpace(item.ID)
		if id == "" {
			continue
		}
		if !matchesOpenGatewayScope(id, prefixes, exact) {
			continue
		}
		status := strings.ToLower(strings.TrimSpace(item.Status))
		if status != "" && status != "active" {
			continue
		}
		lowerID := strings.ToLower(id)
		if _, dup := seen[lowerID]; dup {
			continue
		}
		seen[lowerID] = struct{}{}

		created := item.Created
		if created <= 0 {
			created = nowUnix
		}
		badge := strings.TrimSpace(badges[lowerID])
		displayName := formatOpenGatewayDisplayName(id, badge)

		var inputModalities, outputModalities []string
		if item.Modalities != nil {
			inputModalities = normalizeCompatConfigModalities(item.Modalities.Input)
			outputModalities = normalizeCompatConfigModalities(item.Modalities.Output)
		}
		pricing := extractOpenGatewayPricing(item)

		info := &ModelInfo{
			ID:                        id,
			MetadataModelID:           id,
			Object:                    "model",
			Created:                   created,
			OwnedBy:                   owner,
			Type:                      "openai-compatibility",
			DisplayName:               displayName,
			Version:                   badge,
			ContextLength:             item.ContextWindow,
			MaxContextLength:          item.ContextWindow,
			MaxCompletionTokens:       item.MaxOutputTokens,
			SupportedInputModalities:  inputModalities,
			SupportedOutputModalities: outputModalities,
			ExplicitInputModalities:   len(inputModalities) > 0,
			Thinking:                  modelconfig.NormalizeThinkingSupport(&registry.ThinkingSupport{Levels: []string{"low", "medium", "high"}}),
			DiscoveryMetadata: &registry.OpenAIDiscoveryMetadata{
				DisplayName:     displayName,
				ContextWindow:   item.ContextWindow,
				MaxOutputTokens: item.MaxOutputTokens,
				InputModalities: append([]string(nil), inputModalities...),
				Pricing:         pricing,
			},
		}
		out = append(out, info)
		activeByLower[lowerID] = info

		if aliasID := applyOpenGatewayVersionTag(id, badge); aliasID != "" {
			lowerAlias := strings.ToLower(aliasID)
			nextHistory[lowerAlias] = openGatewayHistoricalAlias{
				aliasID:    aliasID,
				upstreamID: id,
			}
			if _, exists := seen[lowerAlias]; !exists {
				seen[lowerAlias] = struct{}{}
				aliasInfo := cloneModelInfoForCatalogRoute(info)
				aliasInfo.ID = aliasID
				aliasInfo.MetadataModelID = id
				aliasInfo.UpstreamModelID = id
				aliasInfo.Hidden = true
				aliasInfo.DiscoveryMetadata = nil
				out = append(out, &aliasInfo)
			}
		}
	}

	// Preserve prior versioned aliases observed in this process so live bumps never
	// interrupt in-flight sessions with 404s.
	histKeys := make([]string, 0, len(nextHistory))
	for aliasLower := range nextHistory {
		histKeys = append(histKeys, aliasLower)
	}
	sort.Strings(histKeys)
	for _, aliasLower := range histKeys {
		rec := nextHistory[aliasLower]
		if _, exists := seen[aliasLower]; exists {
			continue
		}
		primary, okActive := activeByLower[strings.ToLower(rec.upstreamID)]
		if !okActive || primary == nil {
			continue
		}
		seen[aliasLower] = struct{}{}
		aliasInfo := cloneModelInfoForCatalogRoute(primary)
		aliasInfo.ID = rec.aliasID
		aliasInfo.MetadataModelID = primary.ID
		aliasInfo.UpstreamModelID = primary.ID
		aliasInfo.Hidden = true
		aliasInfo.DiscoveryMetadata = nil
		out = append(out, &aliasInfo)
	}

	// Keep static configured models that are deprecated or absent from the active
	// catalog as hidden fallback routes so pinned callers continue routing cleanly.
	for _, staticModel := range staticModels {
		if staticModel == nil {
			continue
		}
		id := strings.TrimSpace(staticModel.ID)
		if id == "" {
			continue
		}
		lowerID := strings.ToLower(id)
		if _, exists := seen[lowerID]; exists {
			continue
		}
		seen[lowerID] = struct{}{}
		hiddenStatic := cloneModelInfoForCatalogRoute(staticModel)
		hiddenStatic.Hidden = true
		hiddenStatic.DiscoveryMetadata = nil
		out = append(out, &hiddenStatic)
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Hidden != out[j].Hidden {
			return !out[i].Hidden
		}
		return out[i].ID < out[j].ID
	})
	return out, nextHistory
}

func openGatewayModelsFingerprint(models []*ModelInfo) string {
	if len(models) == 0 {
		return ""
	}
	parts := make([]string, 0, len(models))
	for _, m := range models {
		if m == nil {
			continue
		}
		var b strings.Builder
		b.WriteString(m.ID)
		b.WriteByte('|')
		b.WriteString(m.DisplayName)
		b.WriteByte('|')
		b.WriteString(m.Version)
		b.WriteByte('|')
		b.WriteString(m.UpstreamModelID)
		b.WriteByte('|')
		b.WriteString(strconv.FormatBool(m.Hidden))
		b.WriteByte('|')
		b.WriteString(strconv.Itoa(m.ContextLength))
		b.WriteByte('|')
		b.WriteString(strconv.Itoa(m.MaxCompletionTokens))
		b.WriteByte('|')
		b.WriteString(strings.Join(m.SupportedInputModalities, ","))
		if m.DiscoveryMetadata != nil {
			b.WriteByte('|')
			b.WriteString(m.DiscoveryMetadata.DisplayName)
			if m.DiscoveryMetadata.Pricing != nil {
				b.WriteByte('|')
				b.WriteString(m.DiscoveryMetadata.Pricing.Prompt)
				b.WriteByte('/')
				b.WriteString(m.DiscoveryMetadata.Pricing.Completion)
				b.WriteByte('/')
				b.WriteString(m.DiscoveryMetadata.Pricing.InputCacheRead)
				b.WriteByte('/')
				b.WriteString(m.DiscoveryMetadata.Pricing.InputCacheWrite)
			}
		}
		parts = append(parts, b.String())
	}
	sort.Strings(parts)
	return strings.Join(parts, "\n")
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneHistoricalAliasMap(in map[string]openGatewayHistoricalAlias) map[string]openGatewayHistoricalAlias {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]openGatewayHistoricalAlias, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func authMatchesOpenAICompat(auth *coreauth.Auth, compat *config.OpenAICompatibility, compatIndex int) bool {
	if auth == nil || compat == nil || auth.Disabled {
		return false
	}
	compatName := strings.TrimSpace(compat.Name)
	if auth.AuthSourceKind() == coreauth.AuthSourceConfig && auth.Attributes != nil {
		if rawIdx := strings.TrimSpace(auth.Attributes[coreauth.AttributeConfigIndex]); rawIdx != "" {
			if idx, errIdx := strconv.Atoi(rawIdx); errIdx == nil && idx == compatIndex {
				if attrCompat := strings.TrimSpace(auth.Attributes["compat_name"]); attrCompat != "" && strings.EqualFold(attrCompat, compatName) {
					return true
				}
				if attrKey := strings.TrimSpace(auth.Attributes["provider_key"]); attrKey != "" && strings.EqualFold(attrKey, compatName) {
					return true
				}
				if strings.EqualFold(strings.TrimSpace(auth.Provider), compatName) || strings.EqualFold(strings.TrimSpace(auth.Provider), "openai-compatibility") {
					return true
				}
			}
		}
	}
	if auth.Attributes != nil {
		if attrCompat := strings.TrimSpace(auth.Attributes["compat_name"]); attrCompat != "" && strings.EqualFold(attrCompat, compatName) {
			return true
		}
		if attrKey := strings.TrimSpace(auth.Attributes["provider_key"]); attrKey != "" && strings.EqualFold(attrKey, compatName) {
			return true
		}
	}
	return compatName != "" && strings.EqualFold(strings.TrimSpace(auth.Provider), compatName)
}

// startOpenGatewaySync launches a background worker that periodically refreshes
// OpenGateway's model list and live release badges, updating the model registry
// whenever active models, version tags, or pricing change.
func (s *Service) startOpenGatewaySync(ctx context.Context) func() {
	if s == nil || s.coreManager == nil {
		return nil
	}
	lastApplied := make(map[string]string)
	if cfg := s.currentConfig(); cfg != nil {
		openGatewayCatalogMu.Lock()
		for i := range cfg.OpenAICompatibility {
			compat := &cfg.OpenAICompatibility[i]
			if compat.Disabled || !isOpenGatewayCompat(compat) {
				continue
			}
			key := openGatewayCacheKey(compat)
			if cached, ok := openGatewayCatalogCache[key]; ok && cached.fingerprint != "" {
				lastApplied[key] = cached.fingerprint
			}
		}
		openGatewayCatalogMu.Unlock()
	}

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(openGatewayRefreshInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				pollCtx, pollCancel := context.WithTimeout(ctx, openGatewayCatalogTimeout)
				s.syncOpenGatewayOnceWithState(pollCtx, lastApplied)
				pollCancel()
			}
		}
	}()

	return func() {
		close(stop)
		<-done
	}
}

func (s *Service) syncOpenGatewayOnce(ctx context.Context) bool {
	if s == nil || s.coreManager == nil {
		return false
	}
	cfg := s.currentConfig()
	if cfg == nil {
		return false
	}
	lastApplied := make(map[string]string)
	openGatewayCatalogMu.Lock()
	for i := range cfg.OpenAICompatibility {
		compat := &cfg.OpenAICompatibility[i]
		if compat.Disabled || !isOpenGatewayCompat(compat) {
			continue
		}
		key := openGatewayCacheKey(compat)
		if cached, ok := openGatewayCatalogCache[key]; ok && cached.fingerprint != "" {
			lastApplied[key] = cached.fingerprint
		}
	}
	openGatewayCatalogMu.Unlock()
	return s.syncOpenGatewayOnceWithState(ctx, lastApplied)
}

func (s *Service) syncOpenGatewayOnceWithState(ctx context.Context, lastApplied map[string]string) bool {
	if s == nil || s.coreManager == nil {
		return false
	}
	cfg := s.currentConfig()
	if cfg == nil || len(cfg.OpenAICompatibility) == 0 {
		return false
	}

	updatedAny := false
	auths := s.coreManager.List()
	for i := range cfg.OpenAICompatibility {
		compat := &cfg.OpenAICompatibility[i]
		if compat.Disabled || !isOpenGatewayCompat(compat) {
			continue
		}
		staticModels := buildOpenAICompatibilityStaticModels(compat)
		cacheKey := openGatewayCacheKey(compat)
		models, fp, fetched := fetchOpenGatewayModels(ctx, compat, staticModels, true)
		if !fetched || len(models) == 0 {
			continue
		}
		if prevFP, seen := lastApplied[cacheKey]; seen && prevFP == fp {
			continue
		}

		refreshedAuths := 0
		for _, auth := range auths {
			if !authMatchesOpenAICompat(auth, compat, i) {
				continue
			}
			if s.refreshModelRegistrationForAuthWithContext(ctx, auth, nil) {
				refreshedAuths++
			}
		}
		if refreshedAuths > 0 {
			lastApplied[cacheKey] = fp
			updatedAny = true
			visibleCount := 0
			for _, m := range models {
				if m != nil && !m.Hidden {
					visibleCount++
				}
			}
			log.Infof("opengateway: refreshed %d models (%d visible) for %s", len(models), visibleCount, compat.Name)
		}
	}
	return updatedAny
}
