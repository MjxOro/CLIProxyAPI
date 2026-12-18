package management

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/hubstats"
)

const (
	hubFireworksCompatName    = "fireworks"
	hubFireworksDefaultPrefix = "fireworks"
	hubFireworksDefaultURL    = "https://api.fireworks.ai/inference/v1"
)

// hubFireworksKey is how the dashboard sees a Fireworks AI API key: never the key itself.
type hubFireworksKey struct {
	ID         string              `json:"id"`
	Hint       string              `json:"hint"`
	BaseURL    string              `json:"base_url,omitempty"`
	AuthID     string              `json:"auth_id,omitempty"`
	TokenUsage hubstats.TokenUsage `json:"token_usage"`
}

// AddHubFireworksKey adds a Fireworks AI API key to api-keys.openai-compatibility
// under the "fireworks" provider (prefix "fireworks", default base URL https://api.fireworks.ai/inference/v1).
// The key is never returned; the response carries its ID, hint, and base URL.
func (h *Handler) AddHubFireworksKey(c *gin.Context) {
	var body struct {
		Key     string `json:"key"`
		BaseURL string `json:"base_url"`
	}
	if errBind := c.ShouldBindJSON(&body); errBind != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body"})
		return
	}
	key := strings.TrimSpace(body.Key)
	if len(key) < 16 || strings.ContainsAny(key, " \t\r\n") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "paste the whole API key from Fireworks AI"})
		return
	}
	baseURL := strings.TrimRight(strings.TrimSpace(body.BaseURL), "/")
	if baseURL == "" {
		baseURL = hubFireworksDefaultURL
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	for _, compat := range h.cfg.OpenAICompatibility {
		if !strings.EqualFold(strings.TrimSpace(compat.Name), hubFireworksCompatName) {
			continue
		}
		for _, entry := range compat.APIKeyEntries {
			if strings.TrimSpace(entry.APIKey) == key {
				c.JSON(http.StatusConflict, gin.H{"error": "this Fireworks AI key is already on the hub"})
				return
			}
		}
	}

	previous := cloneOpenAICompatList(h.cfg.OpenAICompatibility)
	updated := cloneOpenAICompatList(h.cfg.OpenAICompatibility)

	idx := -1
	for i := range updated {
		if strings.EqualFold(strings.TrimSpace(updated[i].Name), hubFireworksCompatName) {
			idx = i
			break
		}
	}
	if idx >= 0 {
		if strings.TrimSpace(updated[idx].BaseURL) == "" {
			updated[idx].BaseURL = baseURL
		} else {
			baseURL = strings.TrimRight(strings.TrimSpace(updated[idx].BaseURL), "/")
		}
		if strings.TrimSpace(updated[idx].Prefix) == "" && len(updated[idx].Models) == 0 {
			updated[idx].Prefix = hubFireworksDefaultPrefix
		}
		updated[idx].SupportPromptCacheKey = true
		updated[idx].APIKeyEntries = append(updated[idx].APIKeyEntries, config.OpenAICompatibilityAPIKey{
			APIKey: key,
		})
	} else {
		updated = append(updated, config.OpenAICompatibility{
			Name:                  hubFireworksCompatName,
			Prefix:                hubFireworksDefaultPrefix,
			BaseURL:               baseURL,
			SupportPromptCacheKey: true,
			APIKeyEntries: []config.OpenAICompatibilityAPIKey{
				{APIKey: key},
			},
		})
	}

	h.cfg.OpenAICompatibility = updated
	if !h.persistLockedWithResponse(c, http.StatusCreated, hubFireworksKey{
		ID:      hubstats.KeyID(key),
		Hint:    hubstats.KeyHint(key),
		BaseURL: baseURL,
	}) {
		h.cfg.OpenAICompatibility = previous
	}
}

// DeleteHubFireworksKey removes every Fireworks AI key matching the given ID.
// When the last key is removed from the fireworks entry, the empty provider entry is removed too.
func (h *Handler) DeleteHubFireworksKey(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	h.mu.Lock()
	defer h.mu.Unlock()

	previous := cloneOpenAICompatList(h.cfg.OpenAICompatibility)
	updated := make([]config.OpenAICompatibility, 0, len(h.cfg.OpenAICompatibility))
	removed := false

	for _, compat := range h.cfg.OpenAICompatibility {
		if !strings.EqualFold(strings.TrimSpace(compat.Name), hubFireworksCompatName) {
			updated = append(updated, compat)
			continue
		}
		keptKeys := make([]config.OpenAICompatibilityAPIKey, 0, len(compat.APIKeyEntries))
		for _, entry := range compat.APIKeyEntries {
			if hubstats.KeyID(entry.APIKey) == id {
				removed = true
				continue
			}
			keptKeys = append(keptKeys, entry)
		}
		if len(keptKeys) > 0 {
			compat.APIKeyEntries = keptKeys
			updated = append(updated, compat)
		}
	}

	if !removed {
		c.JSON(http.StatusNotFound, gin.H{"error": "Fireworks API key not found"})
		return
	}

	h.cfg.OpenAICompatibility = updated
	if !h.persistLocked(c) {
		h.cfg.OpenAICompatibility = previous
	}
}

// hubFireworksKeys lists configured Fireworks AI keys without revealing them.
func hubFireworksKeys(entries []config.OpenAICompatibility) []hubFireworksKey {
	keys := make([]hubFireworksKey, 0)
	for _, compat := range entries {
		if !strings.EqualFold(strings.TrimSpace(compat.Name), hubFireworksCompatName) {
			continue
		}
		baseURL := strings.TrimSpace(compat.BaseURL)
		if baseURL == "" {
			baseURL = hubFireworksDefaultURL
		}
		for _, entry := range compat.APIKeyEntries {
			if strings.TrimSpace(entry.APIKey) == "" {
				continue
			}
			keys = append(keys, hubFireworksKey{
				ID:      hubstats.KeyID(entry.APIKey),
				Hint:    hubstats.KeyHint(entry.APIKey),
				BaseURL: baseURL,
			})
		}
	}
	return keys
}
