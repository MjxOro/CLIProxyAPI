package cliproxy

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/modelconfig"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	log "github.com/sirupsen/logrus"
)

const (
	vercelGatewayCompatName = "vercel"
	vercelGatewayDefaultURL = "https://ai-gateway.vercel.sh/v1"
	vercelCatalogCacheTTL   = 5 * time.Minute
	vercelCatalogTimeout    = 10 * time.Second
)

type vercelCatalogCacheEntry struct {
	models  []*ModelInfo
	fetched time.Time
}

var (
	vercelCatalogMu     sync.Mutex
	vercelCatalogCache  = make(map[string]vercelCatalogCacheEntry)
	vercelCatalogClient = &http.Client{Timeout: vercelCatalogTimeout}
)

func isVercelGatewayCompat(compat *config.OpenAICompatibility) bool {
	if compat == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(compat.Name), vercelGatewayCompatName) {
		return true
	}
	baseURL := strings.ToLower(strings.TrimSpace(compat.BaseURL))
	return strings.Contains(baseURL, "ai-gateway.vercel.sh")
}

func isVercelGatewayProviderName(name string) bool {
	return strings.EqualFold(strings.TrimSpace(name), vercelGatewayCompatName)
}

// fetchVercelGatewayModels queries GET <base-url>/models on Vercel AI Gateway and
// converts every language model (excluding batch-only endpoints) into ModelInfo entries.
// Results are cached per base URL for vercelCatalogCacheTTL.
func fetchVercelGatewayModels(compat *config.OpenAICompatibility) []*ModelInfo {
	if compat == nil {
		return nil
	}
	baseURL := strings.TrimRight(strings.TrimSpace(compat.BaseURL), "/")
	if baseURL == "" {
		baseURL = vercelGatewayDefaultURL
	}

	now := time.Now()
	vercelCatalogMu.Lock()
	if cached, ok := vercelCatalogCache[baseURL]; ok && len(cached.models) > 0 && now.Sub(cached.fetched) < vercelCatalogCacheTTL {
		out := cloneModelInfos(cached.models)
		vercelCatalogMu.Unlock()
		return out
	}
	vercelCatalogMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), vercelCatalogTimeout)
	defer cancel()

	req, errReq := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/models", nil)
	if errReq != nil {
		log.Warnf("vercel gateway: build models request: %v", errReq)
		return nil
	}
	for _, entry := range compat.APIKeyEntries {
		if k := strings.TrimSpace(entry.APIKey); k != "" {
			req.Header.Set("Authorization", "Bearer "+k)
			break
		}
	}

	resp, errDo := vercelCatalogClient.Do(req)
	if errDo != nil {
		log.Warnf("vercel gateway: fetch %s/models: %v", baseURL, errDo)
		return cachedVercelModelsFallback(baseURL)
	}
	defer func() {
		if errClose := resp.Body.Close(); errClose != nil {
			log.Debugf("vercel gateway: close models response: %v", errClose)
		}
	}()
	if resp.StatusCode != http.StatusOK {
		log.Warnf("vercel gateway: %s/models returned status %d", baseURL, resp.StatusCode)
		return cachedVercelModelsFallback(baseURL)
	}

	body, errRead := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if errRead != nil {
		log.Warnf("vercel gateway: read models response: %v", errRead)
		return cachedVercelModelsFallback(baseURL)
	}

	models, errParse := parseVercelGatewayModels(body, compat.Name)
	if errParse != nil {
		log.Warnf("vercel gateway: parse models response: %v", errParse)
		return cachedVercelModelsFallback(baseURL)
	}

	vercelCatalogMu.Lock()
	vercelCatalogCache[baseURL] = vercelCatalogCacheEntry{
		models:  cloneModelInfos(models),
		fetched: now,
	}
	vercelCatalogMu.Unlock()
	return models
}

func cachedVercelModelsFallback(baseURL string) []*ModelInfo {
	vercelCatalogMu.Lock()
	defer vercelCatalogMu.Unlock()
	if cached, ok := vercelCatalogCache[baseURL]; ok && len(cached.models) > 0 {
		return cloneModelInfos(cached.models)
	}
	return nil
}

func parseVercelGatewayModels(raw []byte, ownedBy string) ([]*ModelInfo, error) {
	var parsed struct {
		Data []struct {
			ID            string   `json:"id"`
			Name          string   `json:"name"`
			Created       int64    `json:"created"`
			Type          string   `json:"type"`
			ContextWindow int      `json:"context_window"`
			MaxTokens     int      `json:"max_tokens"`
			Tags          []string `json:"tags"`
			Pricing       *struct {
				Input          string `json:"input"`
				Output         string `json:"output"`
				InputCacheRead string `json:"input_cache_read"`
			} `json:"pricing"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}

	owner := strings.TrimSpace(ownedBy)
	if owner == "" {
		owner = vercelGatewayCompatName
	}
	now := time.Now().Unix()
	out := make([]*ModelInfo, 0, len(parsed.Data))
	seen := make(map[string]struct{}, len(parsed.Data))

	for _, item := range parsed.Data {
		id := strings.TrimSpace(item.ID)
		if id == "" {
			continue
		}
		if item.Type != "" && !strings.EqualFold(strings.TrimSpace(item.Type), "language") {
			continue
		}
		if strings.HasSuffix(strings.ToLower(id), "-batch") {
			continue
		}
		key := strings.ToLower(id)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}

		created := item.Created
		if created <= 0 {
			created = now
		}
		display := strings.TrimSpace(item.Name)
		if display == "" {
			display = id
		}
		info := &ModelInfo{
			ID:                  id,
			MetadataModelID:     id,
			Object:              "model",
			Created:             created,
			OwnedBy:             owner,
			Type:                "openai-compatibility",
			DisplayName:         display,
			ContextLength:       item.ContextWindow,
			MaxContextLength:    item.ContextWindow,
			MaxCompletionTokens: item.MaxTokens,
			Thinking:            modelconfig.NormalizeThinkingSupport(&registry.ThinkingSupport{Levels: []string{"low", "medium", "high"}}),
		}
		if item.Pricing != nil && (strings.TrimSpace(item.Pricing.Input) != "" || strings.TrimSpace(item.Pricing.Output) != "") {
			info.DiscoveryMetadata = &registry.OpenAIDiscoveryMetadata{
				DisplayName: display,
				Pricing: &registry.OpenAIDiscoveryPricing{
					Prompt:         strings.TrimSpace(item.Pricing.Input),
					Completion:     strings.TrimSpace(item.Pricing.Output),
					InputCacheRead: strings.TrimSpace(item.Pricing.InputCacheRead),
				},
			}
		}
		out = append(out, info)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func cloneModelInfos(in []*ModelInfo) []*ModelInfo {
	if len(in) == 0 {
		return nil
	}
	out := make([]*ModelInfo, len(in))
	for i, m := range in {
		if m == nil {
			continue
		}
		cloned := cloneModelInfoForCatalogRoute(m)
		out[i] = &cloned
	}
	return out
}
