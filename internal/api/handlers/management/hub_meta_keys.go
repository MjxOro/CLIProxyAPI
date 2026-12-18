package management

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/hubstats"
)

// hubMetaKey is how the dashboard sees a Meta Model API key: never the key itself.
type hubMetaKey struct {
	ID         string              `json:"id"`
	Hint       string              `json:"hint"`
	BaseURL    string              `json:"base_url,omitempty"`
	AuthID     string              `json:"auth_id,omitempty"`
	TokenUsage hubstats.TokenUsage `json:"token_usage"`
}

// AddHubMetaKey adds a Meta Model API key (for Meta Muse models) to api-keys.meta.
// The key is never returned; the response carries its ID, hint, and base URL.
func (h *Handler) AddHubMetaKey(c *gin.Context) {
	var body struct {
		Key     string `json:"key"`
		BaseURL string `json:"base_url"`
	}
	if errBind := c.ShouldBindJSON(&body); errBind != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body"})
		return
	}
	key := strings.TrimSpace(body.Key)
	if strings.HasPrefix(key, "dca:") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "DCA tokens require OAuth login; paste an API key from dev.meta.ai/api-keys"})
		return
	}
	if len(key) < 16 || strings.ContainsAny(key, " \t\r\n") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "paste the whole API key from Meta Model API (dev.meta.ai/api-keys)"})
		return
	}
	baseURL := strings.TrimSpace(body.BaseURL)

	h.mu.Lock()
	defer h.mu.Unlock()
	for _, existing := range h.cfg.MetaKey {
		if strings.TrimSpace(existing.APIKey) == key {
			c.JSON(http.StatusConflict, gin.H{"error": "this Meta API key is already on the hub"})
			return
		}
	}
	previous := h.cfg.MetaKey
	h.cfg.MetaKey = append(append([]config.MetaKey(nil), previous...), config.MetaKey{
		APIKey:  key,
		BaseURL: baseURL,
	})
	h.cfg.SanitizeMetaKeys()
	effectiveBaseURL := baseURL
	for _, entry := range h.cfg.MetaKey {
		if strings.TrimSpace(entry.APIKey) == key {
			effectiveBaseURL = entry.BaseURL
			break
		}
	}
	if !h.persistLockedWithResponse(c, http.StatusCreated, hubMetaKey{
		ID:      hubstats.KeyID(key),
		Hint:    hubstats.KeyHint(key),
		BaseURL: effectiveBaseURL,
	}) {
		h.cfg.MetaKey = previous
	}
}

// DeleteHubMetaKey removes every api-keys.meta entry whose key has the given ID.
func (h *Handler) DeleteHubMetaKey(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	h.mu.Lock()
	defer h.mu.Unlock()
	kept := make([]config.MetaKey, 0, len(h.cfg.MetaKey))
	for _, entry := range h.cfg.MetaKey {
		if hubstats.KeyID(entry.APIKey) != id {
			kept = append(kept, entry)
		}
	}
	if len(kept) == len(h.cfg.MetaKey) {
		c.JSON(http.StatusNotFound, gin.H{"error": "Meta API key not found"})
		return
	}
	previous := h.cfg.MetaKey
	h.cfg.MetaKey = kept
	if !h.persistLocked(c) {
		h.cfg.MetaKey = previous
	}
}

// hubMetaKeys lists the configured Meta API keys without revealing them.
func hubMetaKeys(entries []config.MetaKey) []hubMetaKey {
	keys := make([]hubMetaKey, 0, len(entries))
	for _, entry := range entries {
		if strings.TrimSpace(entry.APIKey) == "" {
			continue
		}
		keys = append(keys, hubMetaKey{
			ID:      hubstats.KeyID(entry.APIKey),
			Hint:    hubstats.KeyHint(entry.APIKey),
			BaseURL: entry.BaseURL,
		})
	}
	return keys
}
