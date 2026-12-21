package management

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/hubstats"
)

const (
	hubFireworksCompatName      = "fireworks"
	hubFireworksNexusCompatName = "fireworks-nexus"
	hubFireworksDefaultPrefix   = "fireworks"
	hubFireworksDefaultURL      = "https://api.fireworks.ai/inference/v1"
)

func isHubFireworksCompatName(name string) bool {
	trimmed := strings.TrimSpace(name)
	return strings.EqualFold(trimmed, hubFireworksCompatName) || strings.EqualFold(trimmed, hubFireworksNexusCompatName)
}

// normalizeHubFireworksBaseURL accepts the documented global and US-residency
// Fireworks inference endpoints, normalizing case, trailing slashes, and default port.
// isSafeHubFireworksKey mirrors nexus-cli's isSafeMintedKey: visible ASCII only,
// rejecting quotes, backslash, backtick, braces, and $ that template/shell
// expansion would interpret.
func isSafeHubFireworksKey(key string) bool {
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

func normalizeHubFireworksBaseURL(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return hubFireworksDefaultURL, true
	}
	parsed, errParse := url.Parse(trimmed)
	if errParse != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", false
	}
	host := strings.ToLower(parsed.Hostname())
	if host != "api.fireworks.ai" && host != "us.api.fireworks.ai" {
		return "", false
	}
	if port := parsed.Port(); port != "" && port != "443" {
		return "", false
	}
	if parsed.Path != "/inference/v1" && parsed.Path != "/inference/v1/" {
		return "", false
	}
	return "https://" + host + "/inference/v1", true
}

// hubFireworksKey is how the dashboard sees a Fireworks Nexus API key: never the key itself.
type hubFireworksKey struct {
	ID           string               `json:"id"`
	Hint         string               `json:"hint"`
	BaseURL      string               `json:"base_url,omitempty"`
	AuthID       string               `json:"auth_id,omitempty"`
	TokenUsage   hubstats.TokenUsage  `json:"token_usage"`
	Health       string               `json:"health,omitempty"`
	HealthDetail string               `json:"health_detail,omitempty"`
	PlanName     string               `json:"plan_name,omitempty"`
	PlanStatus   string               `json:"plan_status,omitempty"`
	PlanPriceUSD *float64             `json:"plan_price_usd,omitempty"`
	Usage        *hubFireworksUsage   `json:"usage,omitempty"`
	Savings      *hubFireworksSavings `json:"savings,omitempty"`
	Disabled     bool                 `json:"disabled,omitempty"`
	apiKey       string
	compatName   string
	legacyPrefix string
}

// AddHubFireworksKey adds a Fireworks Nexus API key to api-keys.openai-compatibility
// under the "fireworks" provider (prefix "fireworks", default base URL https://api.fireworks.ai/inference/v1).
// The key backs a Fireworks Nexus monthly plan; direct open-model IDs require Enterprise.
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
		c.JSON(http.StatusBadRequest, gin.H{"error": "paste the whole API key from Fireworks Nexus"})
		return
	}
	if !isSafeHubFireworksKey(key) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Fireworks Nexus key contains unsupported characters"})
		return
	}
	if strings.HasPrefix(key, "fpk_") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Fire Pass keys (fpk_...) are no longer supported. Use a Fireworks Nexus fw_... key."})
		return
	}
	if !strings.HasPrefix(key, "fw_") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "paste a Fireworks Nexus API key starting with fw_"})
		return
	}
	explicitBaseURL := strings.TrimSpace(body.BaseURL) != ""
	baseURL, okBaseURL := normalizeHubFireworksBaseURL(body.BaseURL)
	if !okBaseURL {
		c.JSON(http.StatusBadRequest, gin.H{"error": "base_url must be https://api.fireworks.ai/inference/v1 or https://us.api.fireworks.ai/inference/v1"})
		return
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	for _, compat := range h.cfg.OpenAICompatibility {
		if !isHubFireworksCompatName(compat.Name) {
			continue
		}
		for _, entry := range compat.APIKeyEntries {
			if strings.TrimSpace(entry.APIKey) == key {
				c.JSON(http.StatusConflict, gin.H{"error": "this Fireworks Nexus key is already on the hub"})
				return
			}
		}
	}

	previous := cloneOpenAICompatList(h.cfg.OpenAICompatibility)
	updated := cloneOpenAICompatList(h.cfg.OpenAICompatibility)

	idx := -1
	for i := range updated {
		if isHubFireworksCompatName(updated[i].Name) {
			idx = i
			break
		}
	}
	if idx >= 0 {
		existingBaseURL := strings.TrimSpace(updated[idx].BaseURL)
		if existingBaseURL == "" {
			updated[idx].BaseURL = baseURL
		} else {
			normalizedExisting, okExisting := normalizeHubFireworksBaseURL(existingBaseURL)
			if !okExisting {
				normalizedExisting = strings.TrimRight(existingBaseURL, "/")
			}
			if explicitBaseURL && normalizedExisting != baseURL {
				c.JSON(http.StatusConflict, gin.H{"error": "Fireworks Nexus base_url conflicts with existing configured region"})
				return
			}
			baseURL = strings.TrimRight(existingBaseURL, "/")
		}
		if strings.TrimSpace(updated[idx].Prefix) == "" && len(updated[idx].Models) == 0 {
			updated[idx].Prefix = hubFireworksDefaultPrefix
		}
		// Re-enable a previously disabled entry without touching operator static models.
		updated[idx].Disabled = false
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

// DeleteHubFireworksKey removes every Fireworks Nexus key matching the given ID.
// When the last key is removed from the fireworks entry, the empty provider entry is removed too.
func (h *Handler) DeleteHubFireworksKey(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	h.mu.Lock()
	defer h.mu.Unlock()

	previous := cloneOpenAICompatList(h.cfg.OpenAICompatibility)
	updated := make([]config.OpenAICompatibility, 0, len(h.cfg.OpenAICompatibility))
	removed := false

	for _, compat := range h.cfg.OpenAICompatibility {
		if !isHubFireworksCompatName(compat.Name) {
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
		c.JSON(http.StatusNotFound, gin.H{"error": "Fireworks Nexus key not found"})
		return
	}

	forgetHubFireworksPlan(id)

	h.cfg.OpenAICompatibility = updated
	if !h.persistLocked(c) {
		h.cfg.OpenAICompatibility = previous
	}
}

// hubFireworksKeys lists configured Fireworks Nexus keys without revealing them.
func hubFireworksKeys(entries []config.OpenAICompatibility) []hubFireworksKey {
	keys := make([]hubFireworksKey, 0)
	for _, compat := range entries {
		if !isHubFireworksCompatName(compat.Name) {
			continue
		}
		baseURL := strings.TrimSpace(compat.BaseURL)
		if baseURL == "" {
			baseURL = hubFireworksDefaultURL
		}
		legacyPrefix := "openai-compatibility:" + strings.ToLower(strings.TrimSpace(compat.Name)) + ":"
		for _, entry := range compat.APIKeyEntries {
			apiKey := strings.TrimSpace(entry.APIKey)
			if apiKey == "" {
				continue
			}
			keys = append(keys, hubFireworksKey{
				ID:           hubstats.KeyID(entry.APIKey),
				Hint:         hubstats.KeyHint(entry.APIKey),
				BaseURL:      baseURL,
				Disabled:     compat.Disabled,
				apiKey:       apiKey,
				compatName:   compat.Name,
				legacyPrefix: legacyPrefix,
			})
		}
	}
	return keys
}
