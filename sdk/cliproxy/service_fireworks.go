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
	fireworksCompatName    = "fireworks"
	fireworksDefaultURL    = "https://api.fireworks.ai/inference/v1"
	fireworksCatalogTTL    = 5 * time.Minute
	fireworksCatalogTimout = 10 * time.Second
)

type fireworksCatalogCacheEntry struct {
	models  []*ModelInfo
	fetched time.Time
}

var (
	fireworksCatalogMu     sync.Mutex
	fireworksCatalogCache  = make(map[string]fireworksCatalogCacheEntry)
	fireworksCatalogClient = &http.Client{Timeout: fireworksCatalogTimout}
)

func isFireworksCompat(compat *config.OpenAICompatibility) bool {
	if compat == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(compat.Name), fireworksCompatName) {
		return true
	}
	baseURL := strings.ToLower(strings.TrimSpace(compat.BaseURL))
	return strings.Contains(baseURL, "api.fireworks.ai")
}

func isFireworksProviderName(name string) bool {
	return strings.EqualFold(strings.TrimSpace(name), fireworksCompatName)
}

// fetchFireworksModels queries GET <base-url>/models on Fireworks AI and converts every
// chat/reasoning model and router into clean short-alias ModelInfo entries whose
// MetadataModelID preserves the full upstream Fireworks path (accounts/fireworks/...).
// Results are cached per base URL for fireworksCatalogTTL.
func fetchFireworksModels(compat *config.OpenAICompatibility) []*ModelInfo {
	if compat == nil {
		return nil
	}
	baseURL := strings.TrimRight(strings.TrimSpace(compat.BaseURL), "/")
	if baseURL == "" {
		baseURL = fireworksDefaultURL
	}

	now := time.Now()
	fireworksCatalogMu.Lock()
	if cached, ok := fireworksCatalogCache[baseURL]; ok && len(cached.models) > 0 && now.Sub(cached.fetched) < fireworksCatalogTTL {
		out := cloneModelInfos(cached.models)
		fireworksCatalogMu.Unlock()
		return out
	}
	fireworksCatalogMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), fireworksCatalogTimout)
	defer cancel()

	req, errReq := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/models", nil)
	if errReq != nil {
		log.Warnf("fireworks: build models request: %v", errReq)
		return nil
	}
	for _, entry := range compat.APIKeyEntries {
		if k := strings.TrimSpace(entry.APIKey); k != "" {
			req.Header.Set("Authorization", "Bearer "+k)
			break
		}
	}

	resp, errDo := fireworksCatalogClient.Do(req)
	if errDo != nil {
		log.Warnf("fireworks: fetch %s/models: %v", baseURL, errDo)
		return cachedFireworksModelsFallback(baseURL)
	}
	defer func() {
		if errClose := resp.Body.Close(); errClose != nil {
			log.Debugf("fireworks: close models response: %v", errClose)
		}
	}()
	if resp.StatusCode != http.StatusOK {
		log.Warnf("fireworks: %s/models returned status %d", baseURL, resp.StatusCode)
		return cachedFireworksModelsFallback(baseURL)
	}

	body, errRead := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if errRead != nil {
		log.Warnf("fireworks: read models response: %v", errRead)
		return cachedFireworksModelsFallback(baseURL)
	}

	models, errParse := parseFireworksModels(body, compat.Name)
	if errParse != nil {
		log.Warnf("fireworks: parse models response: %v", errParse)
		return cachedFireworksModelsFallback(baseURL)
	}

	fireworksCatalogMu.Lock()
	fireworksCatalogCache[baseURL] = fireworksCatalogCacheEntry{
		models:  cloneModelInfos(models),
		fetched: now,
	}
	fireworksCatalogMu.Unlock()
	return models
}

func cachedFireworksModelsFallback(baseURL string) []*ModelInfo {
	fireworksCatalogMu.Lock()
	defer fireworksCatalogMu.Unlock()
	if cached, ok := fireworksCatalogCache[baseURL]; ok && len(cached.models) > 0 {
		return cloneModelInfos(cached.models)
	}
	return nil
}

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
	if strings.Contains(lower, "embedding") || strings.Contains(lower, "reranker") {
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
				Levels: []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"},
			}),
		}
		out = append(out, info)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}
