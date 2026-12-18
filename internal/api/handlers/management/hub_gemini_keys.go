package management

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/hubstats"
)

// hubGeminiKey is how the dashboard sees a Gemini API key: never the key itself.
type hubGeminiKey struct {
	ID         string              `json:"id"`
	Hint       string              `json:"hint"`
	BaseURL    string              `json:"base_url,omitempty"`
	AuthID     string              `json:"auth_id,omitempty"`
	TokenUsage hubstats.TokenUsage `json:"token_usage"`
}

// AddHubGeminiKey adds a Gemini API key (Google AI Studio or a Vertex express key) to
// api-keys.gemini. Google allows these keys in third-party tools, unlike Antigravity and
// Gemini CLI sign-ins. The key is never returned; the response carries its ID and hint.
func (h *Handler) AddHubGeminiKey(c *gin.Context) {
	var body struct {
		Key string `json:"key"`
	}
	if errBind := c.ShouldBindJSON(&body); errBind != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body"})
		return
	}
	key := strings.TrimSpace(body.Key)
	if len(key) < 20 || strings.ContainsAny(key, " \t\r\n") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "paste the whole API key from Google AI Studio (aistudio.google.com/apikey)"})
		return
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	for _, existing := range h.cfg.GeminiKey {
		if strings.TrimSpace(existing.APIKey) == key {
			c.JSON(http.StatusConflict, gin.H{"error": "this Gemini API key is already on the hub"})
			return
		}
	}
	previous := h.cfg.GeminiKey
	h.cfg.GeminiKey = append(append([]config.GeminiKey(nil), previous...), config.GeminiKey{APIKey: key})
	h.cfg.SanitizeGeminiKeys()
	if !h.persistLockedWithResponse(c, http.StatusCreated, hubGeminiKey{ID: hubstats.KeyID(key), Hint: hubstats.KeyHint(key)}) {
		h.cfg.GeminiKey = previous
	}
}

// DeleteHubGeminiKey removes every api-keys.gemini entry whose key has the given ID.
func (h *Handler) DeleteHubGeminiKey(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	h.mu.Lock()
	defer h.mu.Unlock()
	kept := make([]config.GeminiKey, 0, len(h.cfg.GeminiKey))
	for _, entry := range h.cfg.GeminiKey {
		if hubstats.KeyID(entry.APIKey) != id {
			kept = append(kept, entry)
		}
	}
	if len(kept) == len(h.cfg.GeminiKey) {
		c.JSON(http.StatusNotFound, gin.H{"error": "Gemini API key not found"})
		return
	}
	previous := h.cfg.GeminiKey
	h.cfg.GeminiKey = kept
	if !h.persistLocked(c) {
		h.cfg.GeminiKey = previous
	}
}

// hubGeminiKeys lists the configured Gemini API keys without revealing them.
func hubGeminiKeys(entries []config.GeminiKey) []hubGeminiKey {
	keys := make([]hubGeminiKey, 0, len(entries))
	for _, entry := range entries {
		if strings.TrimSpace(entry.APIKey) == "" {
			continue
		}
		keys = append(keys, hubGeminiKey{ID: hubstats.KeyID(entry.APIKey), Hint: hubstats.KeyHint(entry.APIKey), BaseURL: entry.BaseURL})
	}
	return keys
}
