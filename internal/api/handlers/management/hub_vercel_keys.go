package management

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/hubstats"
)

const (
	hubVercelCompatName    = "vercel"
	hubVercelDefaultPrefix = "vercel"
	hubVercelDefaultURL    = "https://ai-gateway.vercel.sh/v1"
)

// hubVercelKey is how the dashboard sees a Vercel AI Gateway API key: never the key itself.
type hubVercelKey struct {
	ID         string              `json:"id"`
	Hint       string              `json:"hint"`
	BaseURL    string              `json:"base_url,omitempty"`
	AuthID     string              `json:"auth_id,omitempty"`
	TokenUsage hubstats.TokenUsage `json:"token_usage"`
}

// AddHubVercelKey adds a Vercel AI Gateway API key to api-keys.openai-compatibility
// under the "vercel" provider (prefix "vercel", default base URL https://ai-gateway.vercel.sh/v1).
// The key is never returned; the response carries its ID, hint, and base URL.
func (h *Handler) AddHubVercelKey(c *gin.Context) {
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
		c.JSON(http.StatusBadRequest, gin.H{"error": "paste the whole API key from Vercel AI Gateway"})
		return
	}
	baseURL := strings.TrimRight(strings.TrimSpace(body.BaseURL), "/")
	if baseURL == "" {
		baseURL = hubVercelDefaultURL
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	for _, compat := range h.cfg.OpenAICompatibility {
		if !strings.EqualFold(strings.TrimSpace(compat.Name), hubVercelCompatName) {
			continue
		}
		for _, entry := range compat.APIKeyEntries {
			if strings.TrimSpace(entry.APIKey) == key {
				c.JSON(http.StatusConflict, gin.H{"error": "this Vercel AI Gateway key is already on the hub"})
				return
			}
		}
	}

	previous := cloneOpenAICompatList(h.cfg.OpenAICompatibility)
	updated := cloneOpenAICompatList(h.cfg.OpenAICompatibility)

	idx := -1
	for i := range updated {
		if strings.EqualFold(strings.TrimSpace(updated[i].Name), hubVercelCompatName) {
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
		if strings.TrimSpace(updated[idx].Prefix) == "" {
			updated[idx].Prefix = hubVercelDefaultPrefix
		}
		updated[idx].APIKeyEntries = append(updated[idx].APIKeyEntries, config.OpenAICompatibilityAPIKey{
			APIKey: key,
		})
	} else {
		updated = append(updated, config.OpenAICompatibility{
			Name:    hubVercelCompatName,
			Prefix:  hubVercelDefaultPrefix,
			BaseURL: baseURL,
			APIKeyEntries: []config.OpenAICompatibilityAPIKey{
				{APIKey: key},
			},
		})
	}

	h.cfg.OpenAICompatibility = updated
	if !h.persistLockedWithResponse(c, http.StatusCreated, hubVercelKey{
		ID:      hubstats.KeyID(key),
		Hint:    hubstats.KeyHint(key),
		BaseURL: baseURL,
	}) {
		h.cfg.OpenAICompatibility = previous
	}
}

// DeleteHubVercelKey removes every Vercel AI Gateway key matching the given ID.
// When the last key is removed from the vercel entry, the empty provider entry is removed too.
func (h *Handler) DeleteHubVercelKey(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	h.mu.Lock()
	defer h.mu.Unlock()

	previous := cloneOpenAICompatList(h.cfg.OpenAICompatibility)
	updated := make([]config.OpenAICompatibility, 0, len(h.cfg.OpenAICompatibility))
	removed := false

	for _, compat := range h.cfg.OpenAICompatibility {
		if !strings.EqualFold(strings.TrimSpace(compat.Name), hubVercelCompatName) {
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
		c.JSON(http.StatusNotFound, gin.H{"error": "Vercel API key not found"})
		return
	}

	h.cfg.OpenAICompatibility = updated
	if !h.persistLocked(c) {
		h.cfg.OpenAICompatibility = previous
	}
}

// hubVercelKeys lists configured Vercel AI Gateway keys without revealing them.
func hubVercelKeys(entries []config.OpenAICompatibility) []hubVercelKey {
	keys := make([]hubVercelKey, 0)
	for _, compat := range entries {
		if !strings.EqualFold(strings.TrimSpace(compat.Name), hubVercelCompatName) {
			continue
		}
		baseURL := strings.TrimSpace(compat.BaseURL)
		if baseURL == "" {
			baseURL = hubVercelDefaultURL
		}
		for _, entry := range compat.APIKeyEntries {
			if strings.TrimSpace(entry.APIKey) == "" {
				continue
			}
			keys = append(keys, hubVercelKey{
				ID:      hubstats.KeyID(entry.APIKey),
				Hint:    hubstats.KeyHint(entry.APIKey),
				BaseURL: baseURL,
			})
		}
	}
	return keys
}

func cloneOpenAICompatList(in []config.OpenAICompatibility) []config.OpenAICompatibility {
	if len(in) == 0 {
		return nil
	}
	out := make([]config.OpenAICompatibility, len(in))
	for i := range in {
		out[i] = in[i]
		if len(in[i].APIKeyEntries) > 0 {
			out[i].APIKeyEntries = append([]config.OpenAICompatibilityAPIKey(nil), in[i].APIKeyEntries...)
		}
		if len(in[i].Models) > 0 {
			out[i].Models = append([]config.OpenAICompatibilityModel(nil), in[i].Models...)
		}
	}
	return out
}
