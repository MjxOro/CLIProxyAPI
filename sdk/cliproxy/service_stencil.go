package cliproxy

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/modelconfig"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	log "github.com/sirupsen/logrus"
)

const (
	stencilCompatName    = "stencil"
	stencilDefaultURL    = "https://cloud.stencil.so/v1"
	stencilCatalogTTL    = 5 * time.Minute
	stencilCatalogTimout = 10 * time.Second
)

type stencilCatalogCacheEntry struct {
	models  []*ModelInfo
	fetched time.Time
}

var (
	stencilCatalogMu     sync.Mutex
	stencilCatalogCache  = make(map[string]stencilCatalogCacheEntry)
	stencilCatalogClient = &http.Client{Timeout: stencilCatalogTimout}
)

func isStencilCompat(compat *config.OpenAICompatibility) bool {
	if compat == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(compat.Name), stencilCompatName) {
		return true
	}
	return strings.Contains(strings.ToLower(strings.TrimSpace(compat.BaseURL)), "cloud.stencil.so")
}

func isStencilProviderName(name string) bool {
	return strings.EqualFold(strings.TrimSpace(name), stencilCompatName)
}

// fetchStencilModels queries Stencil Cloud's curated GET /v1/models roster and maps
// each streaming row to a ModelInfo whose MetadataModelID keeps the vendor-prefixed
// upstream id (e.g. anthropic/claude-opus-5-5, google/gemini-4-neon).
func fetchStencilModels(compat *config.OpenAICompatibility) []*ModelInfo {
	if compat == nil {
		return nil
	}
	baseURL := strings.TrimRight(strings.TrimSpace(compat.BaseURL), "/")
	if baseURL == "" {
		baseURL = stencilDefaultURL
	}
	now := time.Now()
	stencilCatalogMu.Lock()
	if cached, ok := stencilCatalogCache[baseURL]; ok && len(cached.models) > 0 && now.Sub(cached.fetched) < stencilCatalogTTL {
		out := cloneModelInfos(cached.models)
		stencilCatalogMu.Unlock()
		return out
	}
	stencilCatalogMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), stencilCatalogTimout)
	defer cancel()
	req, errReq := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/models", nil)
	if errReq != nil {
		log.Warnf("stencil: build models request: %v", errReq)
		return cachedStencilModelsFallback(baseURL)
	}
	for _, entry := range compat.APIKeyEntries {
		if k := strings.TrimSpace(entry.APIKey); k != "" {
			req.Header.Set("Authorization", "Bearer "+k)
			req.Header.Set("X-Stencil-Client", "omp")
			break
		}
	}
	resp, errDo := stencilCatalogClient.Do(req)
	if errDo != nil {
		log.Warnf("stencil: fetch %s/models: %v", baseURL, errDo)
		return cachedStencilModelsFallback(baseURL)
	}
	defer func() {
		if errClose := resp.Body.Close(); errClose != nil {
			log.Debugf("stencil: close models response: %v", errClose)
		}
	}()
	if resp.StatusCode != http.StatusOK {
		log.Warnf("stencil: %s/models returned status %d", baseURL, resp.StatusCode)
		return cachedStencilModelsFallback(baseURL)
	}
	body, errRead := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if errRead != nil {
		log.Warnf("stencil: read models response: %v", errRead)
		return cachedStencilModelsFallback(baseURL)
	}
	models, errParse := parseStencilModels(body, compat.Name)
	if errParse != nil || len(models) == 0 {
		if errParse != nil {
			log.Warnf("stencil: parse models response: %v", errParse)
		}
		return cachedStencilModelsFallback(baseURL)
	}
	stencilCatalogMu.Lock()
	stencilCatalogCache[baseURL] = stencilCatalogCacheEntry{models: cloneModelInfos(models), fetched: now}
	stencilCatalogMu.Unlock()
	return models
}

func cachedStencilModelsFallback(baseURL string) []*ModelInfo {
	stencilCatalogMu.Lock()
	defer stencilCatalogMu.Unlock()
	if cached, ok := stencilCatalogCache[baseURL]; ok && len(cached.models) > 0 {
		return cloneModelInfos(cached.models)
	}
	return stencilSeedModels("stencil")
}

func stencilSeedModels(owner string) []*ModelInfo {
	type seed struct {
		id         string
		name       string
		context    int
		maxTokens  int
		modalities []string
		reasoning  bool
		input      float64
		output     float64
		cacheRead  float64
		cacheWrite float64
	}
	seeds := []seed{
		{id: "google/gemini-4-neon", name: "Gemini 4 Neon", context: 1048576, maxTokens: 262144, modalities: []string{"text", "image"}, reasoning: true, input: 3, output: 15, cacheRead: 0.15, cacheWrite: 3.75},
		{id: "google/gemini-4-carbon", name: "Gemini 4 Carbon", context: 1048576, maxTokens: 262144, modalities: []string{"text", "image"}, reasoning: true, input: 4, output: 20, cacheRead: 0.2, cacheWrite: 5},
		{id: "google/gemini-4-hydrogen", name: "Gemini 4 Hydrogen", context: 1048576, maxTokens: 262144, modalities: []string{"text", "image"}, reasoning: true, input: 1.5, output: 7.5, cacheRead: 0.075, cacheWrite: 1.875},
		{id: "deepseek/deepseek-v4.1-flash", name: "DeepSeek V4.1 Flash", context: 1048576, maxTokens: 384000, modalities: []string{"text", "image"}, reasoning: true, input: 0.15, output: 0.6, cacheRead: 0.003, cacheWrite: 0},
		{id: "anthropic/claude-opus-5-5", name: "Claude Opus 5.5", context: 1000000, maxTokens: 128000, modalities: []string{"text", "image"}, reasoning: true, input: 4, output: 20, cacheRead: 0.2, cacheWrite: 5},
		{id: "anthropic/claude-sonnet-5-5", name: "Claude Sonnet 5.5", context: 1000000, maxTokens: 128000, modalities: []string{"text", "image"}, reasoning: true, input: 2, output: 10, cacheRead: 0.1, cacheWrite: 2.5},
		{id: "anthropic/claude-haiku-5-5", name: "Claude Haiku 5.5", context: 1000000, maxTokens: 128000, modalities: []string{"text", "image"}, reasoning: true, input: 0.1, output: 0.5, cacheRead: 0.01, cacheWrite: 0.125},
	}
	now := time.Now().Unix()
	out := make([]*ModelInfo, 0, len(seeds))
	for _, s := range seeds {
		info := &ModelInfo{
			ID:                       s.id,
			MetadataModelID:          s.id,
			Object:                   "model",
			Created:                  now,
			OwnedBy:                  owner,
			Type:                     "openai-compatibility",
			DisplayName:              s.name,
			ContextLength:            s.context,
			MaxContextLength:         s.context,
			MaxCompletionTokens:      s.maxTokens,
			SupportedInputModalities: s.modalities,
			ExplicitInputModalities:  true,
			ExplicitThinking:         s.reasoning,
		}
		if s.reasoning {
			info.Thinking = modelconfig.NormalizeThinkingSupport(&registry.ThinkingSupport{Levels: []string{"low", "medium", "high", "xhigh", "max"}})
		}
		info.DiscoveryMetadata = &registry.OpenAIDiscoveryMetadata{
			DisplayName: s.name,
			Pricing: &registry.OpenAIDiscoveryPricing{
				Prompt:          formatStencilPrice(s.input),
				Completion:      formatStencilPrice(s.output),
				InputCacheRead:  formatStencilPrice(s.cacheRead),
				InputCacheWrite: formatStencilPrice(s.cacheWrite),
			},
		}
		out = append(out, info)
	}
	return out
}

func formatStencilPrice(perMillion float64) string {
	// Registry discovery prices are decimal USD per token.
	return strconv.FormatFloat(perMillion/1_000_000, 'f', -1, 64)
}

func parseStencilModels(raw []byte, ownedBy string) ([]*ModelInfo, error) {
	var parsed struct {
		Data []struct {
			ID            string   `json:"id"`
			Name          string   `json:"name"`
			ContextWindow int      `json:"contextWindow"`
			Capabilities  []string `json:"capabilities"`
			PoolTier      string   `json:"poolTier"`
			Available     *bool    `json:"available"`
			ListPrice     *struct {
				Input      float64 `json:"input"`
				Output     float64 `json:"output"`
				CacheRead  float64 `json:"cacheRead"`
				CacheWrite float64 `json:"cacheWrite"`
			} `json:"listPrice"`
		} `json:"data"`
		Models []json.RawMessage `json:"models"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	owner := strings.TrimSpace(ownedBy)
	if owner == "" {
		owner = stencilCompatName
	}
	now := time.Now().Unix()
	out := make([]*ModelInfo, 0, len(parsed.Data))
	seen := make(map[string]struct{}, len(parsed.Data))
	for _, item := range parsed.Data {
		id := strings.TrimSpace(item.ID)
		if id == "" {
			continue
		}
		if item.Available != nil && !*item.Available {
			continue
		}
		if len(item.Capabilities) > 0 {
			streams := false
			for _, c := range item.Capabilities {
				if strings.EqualFold(strings.TrimSpace(c), "streaming") {
					streams = true
					break
				}
			}
			if !streams {
				continue
			}
		}
		key := strings.ToLower(id)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		display := strings.TrimSpace(item.Name)
		if display == "" {
			display = id
		}
		modalities := []string{"text"}
		reasoning := false
		hasCap := func(name string) bool {
			for _, c := range item.Capabilities {
				if strings.EqualFold(strings.TrimSpace(c), name) {
					return true
				}
			}
			return false
		}
		if hasCap("vision") {
			modalities = append(modalities, "image")
		}
		if hasCap("audio") {
			modalities = append(modalities, "audio")
		}
		reasoning = hasCap("reasoning")
		info := &ModelInfo{
			ID:                       id,
			MetadataModelID:          id,
			Object:                   "model",
			Created:                  now,
			OwnedBy:                  owner,
			Type:                     "openai-compatibility",
			DisplayName:              display,
			ContextLength:            item.ContextWindow,
			MaxContextLength:         item.ContextWindow,
			SupportedInputModalities: modalities,
			ExplicitInputModalities:  true,
			ExplicitThinking:         reasoning,
		}
		if reasoning {
			info.Thinking = modelconfig.NormalizeThinkingSupport(&registry.ThinkingSupport{Levels: []string{"low", "medium", "high", "xhigh", "max"}})
		}
		pricing := &registry.OpenAIDiscoveryPricing{}
		hasPrice := false
		if item.ListPrice != nil {
			if item.ListPrice.Input > 0 || item.ListPrice.Output > 0 {
				pricing.Prompt = formatStencilPrice(item.ListPrice.Input)
				pricing.Completion = formatStencilPrice(item.ListPrice.Output)
				pricing.InputCacheRead = formatStencilPrice(item.ListPrice.CacheRead)
				pricing.InputCacheWrite = formatStencilPrice(item.ListPrice.CacheWrite)
				hasPrice = true
			}
		}
		if hasPrice {
			info.DiscoveryMetadata = &registry.OpenAIDiscoveryMetadata{DisplayName: display, Pricing: pricing}
		} else if display != "" {
			info.DiscoveryMetadata = &registry.OpenAIDiscoveryMetadata{DisplayName: display}
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}
