package cliproxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/modelconfig"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	log "github.com/sirupsen/logrus"
	"golang.org/x/sync/singleflight"
)

const (
	fireworksCompatName        = "fireworks"
	fireworksNexusCompatName   = "fireworks-nexus"
	fireworksDefaultURL        = "https://api.fireworks.ai/inference/v1"
	fireworksNexusGateway      = "https://api.fireworks.ai"
	fireworksCatalogTTL        = 5 * time.Minute
	fireworksCatalogTimout     = 10 * time.Second
	fireworksUltrafastUpstream = "accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast"
	fireworksUltrafastShortID  = "deepseek-v4p1-flash-1214-ultrafast"
	fireworksAutoUpstream      = "auto"
	fireworksAutoShortID       = "auto"
)

type fireworksCatalogCacheEntry struct {
	models  []*ModelInfo
	fetched time.Time
}

var (
	fireworksCatalogMu     sync.Mutex
	fireworksCatalogCache  = make(map[string]fireworksCatalogCacheEntry)
	fireworksCatalogGroup  singleflight.Group
	fireworksCatalogClient = &http.Client{Timeout: fireworksCatalogTimout}
)

func isFireworksCompat(compat *config.OpenAICompatibility) bool {
	if compat == nil {
		return false
	}
	name := strings.TrimSpace(compat.Name)
	if strings.EqualFold(name, fireworksCompatName) || strings.EqualFold(name, fireworksNexusCompatName) {
		return true
	}
	return isFireworksBaseURL(compat.BaseURL)
}

// isFireworksBaseURL accepts only the documented Fireworks inference hosts over HTTPS
// (global and US-residency) with the OpenAI-compatible /inference/v1 base path.
func isFireworksBaseURL(raw string) bool {
	parsed, errParse := url.Parse(strings.TrimSpace(raw))
	if errParse != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	if host != "api.fireworks.ai" && host != "us.api.fireworks.ai" {
		return false
	}
	if port := parsed.Port(); port != "" && port != "443" {
		return false
	}
	return parsed.Path == "/inference/v1" || parsed.Path == "/inference/v1/"
}

func isFireworksProviderName(name string) bool {
	trimmed := strings.TrimSpace(name)
	return strings.EqualFold(trimmed, fireworksCompatName) || strings.EqualFold(trimmed, fireworksNexusCompatName)
}

// fetchFireworksModels discovers the Fireworks Nexus catalog. Only platform keys
// prefixed with fw_ are ever sent upstream; retired Fire Pass (fpk_) and foreign
// keys fail closed locally with the cold-start seed. Catalog and plan reads always
// use the global api.fireworks.ai origin except for loopback test servers.
func fetchFireworksModels(compat *config.OpenAICompatibility) []*ModelInfo {
	if compat == nil {
		return nil
	}
	apiKey := fireworksFirstAPIKey(compat)
	if !isSafeFireworksKey(apiKey) {
		return fireworksSeedModels(compat.Name)
	}
	baseURL := strings.TrimRight(strings.TrimSpace(compat.BaseURL), "/")
	if baseURL == "" {
		baseURL = fireworksDefaultURL
	}
	cacheKey := fireworksCatalogCacheKey(baseURL, compat)

	if models, ok := fireworksFreshCatalog(cacheKey); ok {
		return models
	}

	// Single-flight per account: concurrent cold/expired callers coalesce onto one
	// plan + catalog wave (MutualExclusionSingleFlight / BoundedFetchPerWave).
	value, _, _ := fireworksCatalogGroup.Do(cacheKey, func() (any, error) {
		if models, ok := fireworksFreshCatalog(cacheKey); ok {
			return models, nil
		}
		return fetchFireworksModelsOnce(compat, baseURL, cacheKey, apiKey), nil
	})
	if models, ok := value.([]*ModelInfo); ok {
		return cloneModelInfos(models)
	}
	return cachedFireworksModelsFallback(cacheKey, compat.Name)
}

// isSafeFireworksKey mirrors nexus-cli's isSafeMintedKey: an fw_ key of visible
// ASCII with no characters that config/template/header/shell expansion interprets.
func isSafeFireworksKey(key string) bool {
	if !strings.HasPrefix(key, "fw_") {
		return false
	}
	for i := range len(key) {
		c := key[i]
		if c < 0x21 || c > 0x7e {
			return false
		}
		switch c {
		case '"', '\'', '\\', '`', '{', '}', '$':
			return false
		}
	}
	return true
}

// fireworksCatalogCacheKey scopes cache and singleflight entries by account without
// storing raw API keys in map keys.
func fireworksCatalogCacheKey(baseURL string, compat *config.OpenAICompatibility) string {
	apiKey := fireworksFirstAPIKey(compat)
	sum := sha256.Sum256([]byte(apiKey))
	return baseURL + "|" + hex.EncodeToString(sum[:])
}

func fireworksFirstAPIKey(compat *config.OpenAICompatibility) string {
	if compat == nil {
		return ""
	}
	for _, entry := range compat.APIKeyEntries {
		if k := strings.TrimSpace(entry.APIKey); k != "" {
			return k
		}
	}
	return ""
}

// fireworksGatewayOrigin returns the origin used for Nexus plan and catalog reads.
// Loopback origins are preserved for httptest servers; every real Fireworks host,
// including us.api.fireworks.ai, uses the global api.fireworks.ai gateway.
func fireworksGatewayOrigin(baseURL string) string {
	parsed, errParse := url.Parse(strings.TrimSpace(baseURL))
	if errParse == nil && parsed.Host != "" {
		host := strings.ToLower(parsed.Hostname())
		if host == "127.0.0.1" || host == "localhost" || host == "::1" {
			scheme := parsed.Scheme
			if scheme == "" {
				scheme = "http"
			}
			return scheme + "://" + parsed.Host
		}
	}
	return fireworksNexusGateway
}

func fireworksFreshCatalog(cacheKey string) ([]*ModelInfo, bool) {
	now := time.Now()
	fireworksCatalogMu.Lock()
	defer fireworksCatalogMu.Unlock()
	cached, ok := fireworksCatalogCache[cacheKey]
	if !ok || len(cached.models) == 0 || now.Sub(cached.fetched) >= fireworksCatalogTTL {
		return nil, false
	}
	return cloneModelInfos(cached.models), true
}

func fetchFireworksModelsOnce(compat *config.OpenAICompatibility, baseURL, cacheKey, apiKey string) []*ModelInfo {
	now := time.Now()
	gateway := fireworksGatewayOrigin(baseURL)
	ctx, cancel := context.WithTimeout(context.Background(), fireworksCatalogTimout)
	defer cancel()

	// Plan lookup is two sequential requests (verifyApiKey then nexusPlans) while
	// the catalog is one. Issue both concurrently so a slow plan endpoint cannot
	// delay the catalog past the single-flight wave.
	type fireworksCatalogResult struct {
		rows      []fireworksServerlessRow
		catalogOK bool
	}
	catalogCh := make(chan fireworksCatalogResult, 1)
	go func() {
		rows, catalogOK := fetchFireworksServerlessRows(ctx, gateway, apiKey, compat)
		catalogCh <- fireworksCatalogResult{rows: rows, catalogOK: catalogOK}
	}()
	allowDirect, planKnown := fetchFireworksNexusPlan(ctx, gateway, apiKey, compat)
	catalogRes := <-catalogCh

	var catalog []*ModelInfo
	if catalogRes.catalogOK {
		catalog = parseFireworksServerlessModels(catalogRes.rows, compat.Name)
	}
	catalogOK := catalogRes.catalogOK

	if planKnown && !allowDirect {
		// Confirmed PRO/TEAMS auto-only plan: stash only auto even when the catalog
		// advertises direct open models. If the catalog failed, clamp any cached
		// direct models to auto-only (DowngradeAlwaysClamps).
		if catalogOK && len(catalog) > 0 {
			autoOnly := fireworksAutoOnlyModels(catalog, compat.Name)
			return storeFireworksCatalog(cacheKey, autoOnly, now)
		}
		return clampFireworksCatalogToAutoOnly(cacheKey, compat.Name, now)
	}

	if !planKnown {
		// Unknown plan lookup fails closed. A previously verified full catalog may be
		// served sticky, but a cold start never caches an unverified full catalog.
		if existing, ok := fireworksCachedModels(cacheKey); ok {
			return existing
		}
		if catalogOK && len(catalog) > 0 {
			if autoOnly := fireworksAutoOnlyModels(catalog, compat.Name); len(autoOnly) > 0 {
				return autoOnly
			}
		}
		return []*ModelInfo{fireworksAutoModel(compat.Name, nil)}
	}

	if !catalogOK || len(catalog) == 0 {
		// Empty/non-200 catalog must never clear a populated cache (PopulatedSticky);
		// on a cold cache fall back to the seed (SeedNeverCachedAsLive).
		return cachedFireworksModelsFallback(cacheKey, compat.Name)
	}
	return storeFireworksCatalog(cacheKey, catalog, now)
}

func storeFireworksCatalog(cacheKey string, models []*ModelInfo, now time.Time) []*ModelInfo {
	fireworksCatalogMu.Lock()
	if existing, ok := fireworksCatalogCache[cacheKey]; ok && existing.fetched.After(now) {
		// A newer fetch landed while this one was in flight (NoStaleOverwrite).
		out := cloneModelInfos(existing.models)
		fireworksCatalogMu.Unlock()
		return out
	}
	stored := cloneModelInfos(models)
	fireworksCatalogCache[cacheKey] = fireworksCatalogCacheEntry{
		models:  stored,
		fetched: now,
	}
	fireworksCatalogMu.Unlock()
	return models
}

func clampFireworksCatalogToAutoOnly(cacheKey, owner string, now time.Time) []*ModelInfo {
	fireworksCatalogMu.Lock()
	existing, ok := fireworksCatalogCache[cacheKey]
	var autoOnly []*ModelInfo
	if ok {
		autoOnly = fireworksAutoOnlyModels(existing.models, owner)
	}
	fireworksCatalogMu.Unlock()
	if len(autoOnly) == 0 {
		autoOnly = []*ModelInfo{fireworksAutoModel(owner, nil)}
	}
	fireworksCatalogMu.Lock()
	if existing, ok := fireworksCatalogCache[cacheKey]; ok && existing.fetched.After(now) {
		out := cloneModelInfos(existing.models)
		fireworksCatalogMu.Unlock()
		return out
	}
	fireworksCatalogCache[cacheKey] = fireworksCatalogCacheEntry{
		models:  cloneModelInfos(autoOnly),
		fetched: now,
	}
	fireworksCatalogMu.Unlock()
	return autoOnly
}

func fireworksAutoOnlyModels(models []*ModelInfo, owner string) []*ModelInfo {
	for _, m := range models {
		if m == nil || m.ID != fireworksAutoShortID {
			continue
		}
		cloned := *m
		cloned.MetadataModelID = fireworksAutoUpstream
		return []*ModelInfo{&cloned}
	}
	return []*ModelInfo{fireworksAutoModel(owner, nil)}
}

func fireworksCachedModels(cacheKey string) ([]*ModelInfo, bool) {
	fireworksCatalogMu.Lock()
	defer fireworksCatalogMu.Unlock()
	cached, ok := fireworksCatalogCache[cacheKey]
	if !ok || len(cached.models) == 0 {
		return nil, false
	}
	return cloneModelInfos(cached.models), true
}

func fireworksDoGET(ctx context.Context, rawURL, apiKey string) (*http.Response, error) {
	req, errReq := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if errReq != nil {
		return nil, errReq
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Accept", "application/json")
	return fireworksCatalogClient.Do(req)
}

func closeFireworksBody(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}
	if _, errCopy := io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10)); errCopy != nil {
		log.Debugf("fireworks: drain response body: %v", errCopy)
	}
	if errClose := resp.Body.Close(); errClose != nil {
		log.Debugf("fireworks: close response body: %v", errClose)
	}
}

func fetchFireworksNexusPlan(ctx context.Context, gateway, apiKey string, compat *config.OpenAICompatibility) (allowDirect bool, known bool) {
	verifyURL := gateway + "/verifyApiKey"
	resp, errDo := fireworksDoGET(ctx, verifyURL, apiKey)
	if errDo != nil {
		log.Warnf("fireworks: verifyApiKey request failed: %v", errDo)
		return false, false
	}
	if resp.StatusCode != http.StatusOK {
		diagnostic := readFireworksErrorDiagnostic(resp.Body, compat)
		closeFireworksBody(resp)
		log.Warnf("fireworks: verifyApiKey returned status %d: %s", resp.StatusCode, diagnostic)
		return false, false
	}
	accountID := strings.TrimSpace(resp.Header.Get("x-fireworks-account-id"))
	closeFireworksBody(resp)
	if len(accountID) >= len("accounts/") && strings.EqualFold(accountID[:len("accounts/")], "accounts/") {
		accountID = strings.TrimSpace(accountID[len("accounts/"):])
	}
	if accountID == "" {
		log.Warnf("fireworks: verifyApiKey response missing x-fireworks-account-id")
		return false, false
	}

	plansURL := gateway + "/v1/accounts/" + url.PathEscape(accountID) + "/nexusPlans"
	resp, errDo = fireworksDoGET(ctx, plansURL, apiKey)
	if errDo != nil {
		log.Warnf("fireworks: nexusPlans request failed: %v", errDo)
		return false, false
	}
	if resp.StatusCode != http.StatusOK {
		diagnostic := readFireworksErrorDiagnostic(resp.Body, compat)
		closeFireworksBody(resp)
		log.Warnf("fireworks: nexusPlans returned status %d: %s", resp.StatusCode, diagnostic)
		return false, false
	}
	body, errRead := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	if errRead != nil {
		log.Warnf("fireworks: read nexusPlans response: %v", errRead)
		return false, false
	}
	var parsed struct {
		NexusPlans []struct {
			Tier             string `json:"tier"`
			State            string `json:"state"`
			AllowModelChoice bool   `json:"allowModelChoice"`
		} `json:"nexusPlans"`
	}
	if errUnmarshal := json.Unmarshal(body, &parsed); errUnmarshal != nil {
		log.Warnf("fireworks: parse nexusPlans response: %v", errUnmarshal)
		return false, false
	}
	if len(parsed.NexusPlans) == 0 {
		log.Warnf("fireworks: nexusPlans response contained no plans")
		return false, false
	}
	// nexusPlans is newest-first. Gate on the current plan: the first non-ENDED
	// entry, else the newest entry. Historical ENDED ENTERPRISE plans and
	// superseded allowModelChoice flags must never unlock direct open models.
	plan := parsed.NexusPlans[0]
	for _, candidate := range parsed.NexusPlans {
		if strings.ToUpper(strings.TrimSpace(candidate.State)) != "ENDED" {
			plan = candidate
			break
		}
	}
	tier := strings.ToUpper(strings.TrimSpace(plan.Tier))
	state := strings.ToUpper(strings.TrimSpace(plan.State))
	if tier == "ENTERPRISE" {
		return true, true
	}
	if (state == "ACTIVE" || state == "CANCELING") && plan.AllowModelChoice {
		return true, true
	}
	return false, true
}

type fireworksServerlessRow struct {
	Kind                  string   `json:"kind"`
	ID                    string   `json:"id"`
	Name                  string   `json:"name"`
	UsageIdentifier       string   `json:"usage_identifier"`
	UsageIdentifierCamel  string   `json:"usageIdentifier"`
	ServerlessMode        string   `json:"serverless_mode"`
	UseCases              []string `json:"use_cases"`
	UseCasesCamel         []string `json:"useCases"`
	ContextLength         int      `json:"context_length"`
	ContextLengthCamel    int      `json:"contextLength"`
	InputModalities       []string `json:"input_modalities"`
	InputModalitiesCamel  []string `json:"inputModalities"`
	SupportsImageInput    bool     `json:"supports_image_input"`
	SupportsImageInputAlt bool     `json:"supportsImageInput"`
	SupportsTools         bool     `json:"supports_tools"`
	SupportsToolsAlt      bool     `json:"supportsTools"`
	Aliases               []string `json:"aliases"`
	DisplayName           string   `json:"display_name"`
}

func (r fireworksServerlessRow) usageID() string {
	if v := strings.TrimSpace(r.UsageIdentifier); v != "" {
		return v
	}
	return strings.TrimSpace(r.UsageIdentifierCamel)
}

func (r fireworksServerlessRow) modelID() string {
	if v := strings.TrimSpace(r.Name); v != "" {
		return v
	}
	return strings.TrimSpace(r.ID)
}

func (r fireworksServerlessRow) useCases() []string {
	if len(r.UseCases) > 0 {
		return r.UseCases
	}
	return r.UseCasesCamel
}

func (r fireworksServerlessRow) contextLength() int {
	if r.ContextLength > 0 {
		return r.ContextLength
	}
	return r.ContextLengthCamel
}

func (r fireworksServerlessRow) supportsImage() bool {
	return r.SupportsImageInput || r.SupportsImageInputAlt
}

func (r fireworksServerlessRow) supportsTools() bool {
	return r.SupportsTools || r.SupportsToolsAlt
}

func (r fireworksServerlessRow) inputModalities() []string {
	if len(r.InputModalities) > 0 {
		return r.InputModalities
	}
	return r.InputModalitiesCamel
}

func fetchFireworksServerlessRows(ctx context.Context, gateway, apiKey string, compat *config.OpenAICompatibility) ([]fireworksServerlessRow, bool) {
	var all []fireworksServerlessRow
	pageToken := ""
	seenTokens := make(map[string]struct{})
	for range 100 {
		parsedURL, errParse := url.Parse(gateway + "/v1/serverless/models")
		if errParse != nil {
			log.Warnf("fireworks: build serverless models URL: %v", errParse)
			return nil, false
		}
		query := parsedURL.Query()
		query.Set("use_cases", "coding")
		if pageToken != "" {
			query.Set("pageToken", pageToken)
		}
		parsedURL.RawQuery = query.Encode()

		resp, errDo := fireworksDoGET(ctx, parsedURL.String(), apiKey)
		if errDo != nil {
			log.Warnf("fireworks: serverless models request failed: %v", errDo)
			return nil, false
		}
		if resp.StatusCode != http.StatusOK {
			diagnostic := readFireworksErrorDiagnostic(resp.Body, compat)
			closeFireworksBody(resp)
			log.Warnf("fireworks: %s returned status %d: %s", parsedURL.Path, resp.StatusCode, diagnostic)
			return nil, false
		}
		body, errRead := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		_ = resp.Body.Close()
		if errRead != nil {
			log.Warnf("fireworks: read serverless models response: %v", errRead)
			return nil, false
		}
		var pageResp struct {
			Rows               []fireworksServerlessRow `json:"data"`
			NextPageToken      string                   `json:"nextPageToken"`
			NextPageTokenSnake string                   `json:"next_page_token"`
		}
		if errUnmarshal := json.Unmarshal(body, &pageResp); errUnmarshal != nil {
			log.Warnf("fireworks: parse serverless models response: %v", errUnmarshal)
			return nil, false
		}
		all = append(all, pageResp.Rows...)
		next := strings.TrimSpace(pageResp.NextPageToken)
		if next == "" {
			next = strings.TrimSpace(pageResp.NextPageTokenSnake)
		}
		if next == "" {
			break
		}
		if _, seen := seenTokens[next]; seen {
			break
		}
		seenTokens[next] = struct{}{}
		pageToken = next
	}
	return all, true
}

const fireworksErrorSnippetLimit = 4 << 10

// readFireworksErrorDiagnostic extracts a bounded, API-key-redacted upstream error summary.
func readFireworksErrorDiagnostic(body io.Reader, compat *config.OpenAICompatibility) string {
	raw, _ := io.ReadAll(io.LimitReader(body, fireworksErrorSnippetLimit))
	diagnostic := extractFireworksErrorMessage(raw)
	if diagnostic == "" {
		diagnostic = "<empty upstream error body>"
	}
	if compat != nil {
		for _, entry := range compat.APIKeyEntries {
			if k := strings.TrimSpace(entry.APIKey); k != "" {
				diagnostic = strings.ReplaceAll(diagnostic, k, "[REDACTED]")
			}
		}
	}
	return diagnostic
}

func extractFireworksErrorMessage(raw []byte) string {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
			Code    string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &parsed); err == nil {
		message := strings.TrimSpace(parsed.Error.Message)
		code := strings.TrimSpace(parsed.Error.Code)
		switch {
		case message != "" && code != "":
			return code + ": " + message
		case message != "":
			return message
		case code != "":
			return code
		}
	}
	return strings.TrimSpace(string(raw))
}

func cachedFireworksModelsFallback(cacheKey, owner string) []*ModelInfo {
	if cached, ok := fireworksCachedModels(cacheKey); ok {
		return cached
	}
	// Cold-start seed is never cached as a live TTL entry (SeedNeverCachedAsLive).
	return fireworksSeedModels(owner)
}

func fireworksThinkingLevels(identifier string) []string {
	id := strings.ToLower(strings.TrimSpace(identifier))
	if idx := strings.LastIndex(id, "/"); idx >= 0 {
		id = id[idx+1:]
	}
	if id == fireworksAutoShortID {
		return []string{"low", "medium", "high", "xhigh", "max"}
	}
	base := id
	for {
		idx := strings.LastIndex(base, "-")
		if idx <= 0 {
			break
		}
		if !fireworksAllDigits(base[idx+1:]) {
			break
		}
		base = base[:idx]
	}
	switch {
	case base == "deepseek-v4p1-flash" || strings.HasPrefix(base, "deepseek-v4p1-flash-") || strings.HasPrefix(id, "deepseek-v4p1-flash"):
		return []string{"low", "medium", "high", "max"}
	case base == "glm-5p3" || strings.HasPrefix(base, "glm-5p3-") || strings.HasPrefix(id, "glm-5p3"):
		return []string{"low", "medium", "high", "max"}
	default:
		return []string{"low", "medium", "high"}
	}
}

func fireworksAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

type fireworksModelMeta struct {
	contextLength int
	modalities    []string
	supportTools  bool
	displayName   string
}

func fireworksNormalizeModalities(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, item := range raw {
		modality := strings.ToLower(strings.TrimSpace(item))
		if modality == "" {
			continue
		}
		if _, exists := seen[modality]; exists {
			continue
		}
		seen[modality] = struct{}{}
		out = append(out, modality)
	}
	return out
}

func fireworksMetaFromRow(row fireworksServerlessRow) fireworksModelMeta {
	meta := fireworksModelMeta{
		contextLength: row.contextLength(),
		supportTools:  row.supportsTools(),
		displayName:   strings.TrimSpace(row.DisplayName),
	}
	modalities := fireworksNormalizeModalities(row.inputModalities())
	if len(modalities) == 0 {
		if row.supportsImage() {
			modalities = []string{"text", "image"}
		} else {
			modalities = []string{"text"}
		}
	}
	meta.modalities = modalities
	return meta
}

func fireworksMergeMeta(dst *fireworksModelMeta, src fireworksModelMeta) {
	if src.contextLength > 0 {
		dst.contextLength = src.contextLength
	}
	if len(src.modalities) > len(dst.modalities) {
		dst.modalities = src.modalities
	}
	dst.supportTools = dst.supportTools || src.supportTools
	if dst.displayName == "" {
		dst.displayName = src.displayName
	}
}

func fireworksNewModelInfo(id, metadataID, owner string, meta fireworksModelMeta, levels []string, created int64) *ModelInfo {
	modalities := fireworksNormalizeModalities(meta.modalities)
	if len(modalities) == 0 {
		modalities = []string{"text"}
	}
	displayName := strings.TrimSpace(meta.displayName)
	if displayName == "" {
		displayName = id
	}
	return &ModelInfo{
		ID:                       id,
		MetadataModelID:          metadataID,
		Object:                   "model",
		Created:                  created,
		OwnedBy:                  owner,
		Type:                     "openai-compatibility",
		DisplayName:              displayName,
		ContextLength:            meta.contextLength,
		MaxContextLength:         meta.contextLength,
		SupportedInputModalities: modalities,
		ExplicitInputModalities:  true,
		ExplicitThinking:         true,
		Thinking: modelconfig.NormalizeThinkingSupport(&registry.ThinkingSupport{
			Levels: levels,
		}),
	}
}

func fireworksAutoModel(owner string, meta *fireworksModelMeta) *ModelInfo {
	owner = strings.TrimSpace(owner)
	if owner == "" {
		owner = fireworksCompatName
	}
	resolved := fireworksModelMeta{
		contextLength: 1048576,
		modalities:    []string{"text", "image"},
	}
	if meta != nil {
		if meta.contextLength > 0 {
			resolved.contextLength = meta.contextLength
		}
		if len(meta.modalities) > 0 {
			resolved.modalities = meta.modalities
		}
		resolved.supportTools = meta.supportTools
		resolved.displayName = meta.displayName
	}
	return fireworksNewModelInfo(fireworksAutoShortID, fireworksAutoUpstream, owner, resolved, fireworksThinkingLevels(fireworksAutoShortID), time.Now().Unix())
}

func fireworksSeedModels(owner string) []*ModelInfo {
	owner = strings.TrimSpace(owner)
	if owner == "" {
		owner = fireworksCompatName
	}
	now := time.Now().Unix()
	ultrafast := fireworksNewModelInfo(
		fireworksUltrafastShortID,
		fireworksUltrafastUpstream,
		owner,
		fireworksModelMeta{contextLength: 1048576, modalities: []string{"text", "image"}},
		fireworksThinkingLevels(fireworksUltrafastShortID),
		now,
	)
	autoInfo := fireworksAutoModel(owner, nil)
	return []*ModelInfo{ultrafast, autoInfo}
}

func fireworksLastSegment(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if idx := strings.LastIndex(trimmed, "/"); idx >= 0 {
		return trimmed[idx+1:]
	}
	return trimmed
}

func isFireworksEmbeddingOrReranker(rawID string) bool {
	lower := strings.ToLower(strings.TrimSpace(rawID))
	return strings.Contains(lower, "embedding") || strings.Contains(lower, "reranker")
}

func fireworksTaggedCoding(tags []string) bool {
	for _, tag := range tags {
		if strings.EqualFold(strings.TrimSpace(tag), "coding") {
			return true
		}
	}
	return false
}

func fireworksNormalizeTier(raw string) string {
	tier := strings.ToLower(strings.TrimSpace(raw))
	if tier == "" || tier == "standard" {
		return "standard"
	}
	return tier
}

type fireworksModelAggregate struct {
	tiers   map[string]struct{}
	meta    fireworksModelMeta
	aliases []string
}

type fireworksRouterCandidate struct {
	usageID string
	meta    fireworksModelMeta
}

// parseFireworksServerlessModels converts flat Nexus /v1/serverless/models rows
// into short-ID entries following the official nexus-cli models.mjs contract.
func parseFireworksServerlessModels(rows []fireworksServerlessRow, ownedBy string) []*ModelInfo {
	if len(rows) == 0 {
		return nil
	}
	owner := strings.TrimSpace(ownedBy)
	if owner == "" {
		owner = fireworksCompatName
	}
	now := time.Now().Unix()

	hasAnyTags := false
	codingModels := make(map[string]struct{})
	for _, row := range rows {
		tags := row.useCases()
		if len(tags) > 0 {
			hasAnyTags = true
		}
		if fireworksTaggedCoding(tags) {
			if modelID := row.modelID(); modelID != "" {
				codingModels[modelID] = struct{}{}
			}
		}
	}

	aggregates := make(map[string]*fireworksModelAggregate)
	routerCandidates := make([]fireworksRouterCandidate, 0)
	var autoMeta fireworksModelMeta
	haveAuto := false

	for _, row := range rows {
		routerUsage := row.usageID()
		shortRouter := fireworksLastSegment(routerUsage)
		if strings.EqualFold(strings.TrimSpace(row.Kind), "router") && shortRouter == fireworksAutoShortID {
			meta := fireworksMetaFromRow(row)
			if !haveAuto {
				autoMeta = meta
				haveAuto = true
			} else {
				fireworksMergeMeta(&autoMeta, meta)
			}
			continue
		}

		kindRouter := strings.EqualFold(strings.TrimSpace(row.Kind), "router")
		modelID := row.modelID()
		if kindRouter {
			if routerUsage == "" {
				routerUsage = modelID
			}
			modelID = ""
			shortRouter = fireworksLastSegment(routerUsage)
		} else if modelID != "" && strings.Contains(strings.ToLower(modelID), "/routers/") {
			if routerUsage == "" {
				routerUsage = modelID
			}
			modelID = ""
			shortRouter = fireworksLastSegment(routerUsage)
		}
		if modelID != "" && isFireworksEmbeddingOrReranker(modelID) {
			continue
		}

		tier := fireworksNormalizeTier(row.ServerlessMode)
		tags := row.useCases()
		if hasAnyTags {
			coding := fireworksTaggedCoding(tags)
			untaggedUltrafast := len(tags) == 0 && tier == "ultrafast" && modelID != ""
			if untaggedUltrafast {
				_, untaggedUltrafast = codingModels[modelID]
			}
			if !coding && !untaggedUltrafast {
				continue
			}
		}

		meta := fireworksMetaFromRow(row)
		shortUsage := fireworksLastSegment(routerUsage)
		recordedTier := tier
		if strings.HasSuffix(strings.ToLower(shortUsage), "-us") {
			recordedTier = "us"
		}

		if modelID != "" {
			agg, ok := aggregates[modelID]
			if !ok {
				agg = &fireworksModelAggregate{
					tiers: make(map[string]struct{}),
					meta:  meta,
				}
				aggregates[modelID] = agg
			} else {
				fireworksMergeMeta(&agg.meta, meta)
			}
			agg.tiers[recordedTier] = struct{}{}
			for _, alias := range row.Aliases {
				if trimmed := strings.TrimSpace(alias); trimmed != "" {
					agg.aliases = append(agg.aliases, trimmed)
				}
			}
		}

		if strings.Contains(strings.ToLower(routerUsage), "/routers/") {
			if shortRouter != "" && shortRouter != fireworksAutoShortID {
				routerCandidates = append(routerCandidates, fireworksRouterCandidate{usageID: routerUsage, meta: meta})
			}
		}
	}

	entries := make(map[string]*ModelInfo)
	modelIDs := make([]string, 0, len(aggregates))
	for modelID := range aggregates {
		modelIDs = append(modelIDs, modelID)
	}
	sort.Strings(modelIDs)

	addEntry := func(info *ModelInfo) {
		if info == nil || info.ID == "" {
			return
		}
		if _, exists := entries[info.ID]; exists {
			return
		}
		entries[info.ID] = info
	}

	// Bare model entries first so model slugs claim clean short IDs ahead of routers.
	for _, modelID := range modelIDs {
		agg := aggregates[modelID]
		if len(agg.tiers) > 0 && onlyFastTiers(agg.tiers) {
			continue
		}
		fullModelID := modelID
		if !strings.Contains(fullModelID, "/") {
			fullModelID = "accounts/fireworks/models/" + fullModelID
		}
		shortID := fireworksLastSegment(modelID)
		if shortID == "" || shortID == fireworksAutoShortID {
			continue
		}
		info := fireworksNewModelInfo(shortID, fullModelID, owner, agg.meta, fireworksThinkingLevels(modelID), now)
		addEntry(info)
	}

	// Alias router entries gated by the base model's served tiers.
	for _, modelID := range modelIDs {
		agg := aggregates[modelID]
		for _, alias := range agg.aliases {
			shortAlias := fireworksLastSegment(alias)
			if shortAlias == "" || shortAlias == fireworksAutoShortID {
				continue
			}
			if required := fireworksAliasRequiredTier(shortAlias); required != "" {
				if _, served := agg.tiers[required]; !served {
					continue
				}
			}
			meta := agg.meta
			meta.displayName = shortAlias
			info := fireworksNewModelInfo(shortAlias, alias, owner, meta, fireworksThinkingLevels(modelID), now)
			addEntry(info)
		}
	}

	// Router entries derived from usage_identifier router paths.
	seenRouters := make(map[string]struct{}, len(routerCandidates))
	for _, candidate := range routerCandidates {
		usageID := strings.TrimSpace(candidate.usageID)
		if usageID == "" {
			continue
		}
		key := strings.ToLower(usageID)
		if _, dup := seenRouters[key]; dup {
			continue
		}
		seenRouters[key] = struct{}{}
		shortID := fireworksLastSegment(usageID)
		if shortID == "" || shortID == fireworksAutoShortID {
			continue
		}
		entryID := shortID
		if _, exists := entries[entryID]; exists {
			entryID = "routers/" + shortID
			if _, routerExists := entries[entryID]; routerExists {
				continue
			}
		}
		meta := candidate.meta
		if meta.displayName == "" {
			meta.displayName = shortID
		}
		info := fireworksNewModelInfo(entryID, usageID, owner, meta, fireworksThinkingLevels(usageID), now)
		entries[entryID] = info
	}

	// Canonical auto entry is always present for any non-empty catalog.
	autoMetaResolved := autoMeta
	if !haveAuto {
		autoMetaResolved = fireworksModelMeta{
			contextLength: 1048576,
			modalities:    []string{"text", "image"},
		}
	}
	if autoMetaResolved.contextLength <= 0 {
		autoMetaResolved.contextLength = 1048576
	}
	if len(autoMetaResolved.modalities) == 0 {
		autoMetaResolved.modalities = []string{"text", "image"}
	}
	autoInfo := fireworksNewModelInfo(
		fireworksAutoShortID,
		fireworksAutoUpstream,
		owner,
		autoMetaResolved,
		fireworksThinkingLevels(fireworksAutoShortID),
		now,
	)
	entries[fireworksAutoShortID] = autoInfo

	out := make([]*ModelInfo, 0, len(entries))
	for _, info := range entries {
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func onlyFastTiers(tiers map[string]struct{}) bool {
	if len(tiers) == 0 {
		return false
	}
	for tier := range tiers {
		switch tier {
		case "fast", "ultrafast", "us":
		default:
			return false
		}
	}
	return true
}

func fireworksAliasRequiredTier(shortAlias string) string {
	lower := strings.ToLower(shortAlias)
	switch {
	case strings.HasSuffix(lower, "-fast-latest"):
		return "fast"
	case strings.HasSuffix(lower, "-latest"):
		return "standard"
	default:
		return ""
	}
}

// Legacy inference catalog helpers retained for compatibility; Nexus discovery
// uses parseFireworksServerlessModels.
func fireworksShortID(rawID string) (shortID string, isRouter bool) {
	trimmed := strings.TrimSpace(rawID)
	lower := strings.ToLower(trimmed)
	const modelsPrefix = "accounts/fireworks/models/"
	const routersPrefix = "accounts/fireworks/routers/"
	switch {
	case strings.HasPrefix(lower, modelsPrefix):
		return trimmed[len(modelsPrefix):], false
	case strings.HasPrefix(lower, routersPrefix):
		return trimmed[len(routersPrefix):], true
	default:
		return trimmed, false
	}
}

func isFireworksSkippedModel(rawID string) bool {
	lower := strings.ToLower(strings.TrimSpace(rawID))
	if lower == "" || lower == "auto" || lower == "firerouter/auto" {
		return true
	}
	if isFireworksEmbeddingOrReranker(lower) {
		return true
	}
	return false
}

func parseFireworksModels(raw []byte, ownedBy string) ([]*ModelInfo, error) {
	var parsed struct {
		Data []struct {
			ID                 string `json:"id"`
			Created            int64  `json:"created"`
			ContextLength      int    `json:"context_length"`
			SupportsImageInput bool   `json:"supports_image_input"`
			SupportsTools      bool   `json:"supports_tools"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}

	owner := strings.TrimSpace(ownedBy)
	if owner == "" {
		owner = fireworksCompatName
	}
	now := time.Now().Unix()

	// Sort models/ entries before routers/ entries so base model slugs claim the clean
	// short ID first; a router with the exact same slug (e.g. rune) falls back to routers/<slug>.
	items := append([]struct {
		ID                 string `json:"id"`
		Created            int64  `json:"created"`
		ContextLength      int    `json:"context_length"`
		SupportsImageInput bool   `json:"supports_image_input"`
		SupportsTools      bool   `json:"supports_tools"`
	}(nil), parsed.Data...)
	sort.SliceStable(items, func(i, j int) bool {
		_, ri := fireworksShortID(items[i].ID)
		_, rj := fireworksShortID(items[j].ID)
		if ri != rj {
			return !ri && rj
		}
		return items[i].ID < items[j].ID
	})

	out := make([]*ModelInfo, 0, len(items))
	seen := make(map[string]struct{}, len(items))

	for _, item := range items {
		upstreamID := strings.TrimSpace(item.ID)
		if isFireworksSkippedModel(upstreamID) {
			continue
		}
		shortID, isRouter := fireworksShortID(upstreamID)
		if shortID == "" {
			continue
		}
		key := strings.ToLower(shortID)
		if _, dup := seen[key]; dup {
			if isRouter {
				shortID = "routers/" + shortID
				key = strings.ToLower(shortID)
				if _, dupRouter := seen[key]; dupRouter {
					continue
				}
			} else {
				continue
			}
		}
		seen[key] = struct{}{}

		created := item.Created
		if created <= 0 {
			created = now
		}
		modalities := []string{"text"}
		if item.SupportsImageInput {
			modalities = []string{"text", "image"}
		}
		info := &ModelInfo{
			ID:                       shortID,
			MetadataModelID:          upstreamID,
			Object:                   "model",
			Created:                  created,
			OwnedBy:                  owner,
			Type:                     "openai-compatibility",
			DisplayName:              shortID,
			ContextLength:            item.ContextLength,
			MaxContextLength:         item.ContextLength,
			SupportedInputModalities: modalities,
			ExplicitInputModalities:  true,
			ExplicitThinking:         true,
			Thinking: modelconfig.NormalizeThinkingSupport(&registry.ThinkingSupport{
				Levels: []string{"none", "low", "medium", "high", "max"},
			}),
		}
		out = append(out, info)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}
