package management

import (
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/hubstats"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

const (
	hubStencilCompatName    = "stencil"
	hubStencilDefaultPrefix = "stencil"
	hubStencilDefaultURL    = "https://cloud.stencil.so/v1"
)

// hubStencilKey is how the dashboard sees an OMP Pass (Stencil Cloud) subscription
// credential: never the key itself. Quota windows and plan status come from Stencil
// Cloud's /v1/usage endpoint.
type hubStencilKey struct {
	ID              string                 `json:"id"`
	Hint            string                 `json:"hint"`
	BaseURL         string                 `json:"base_url,omitempty"`
	AuthID          string                 `json:"auth_id,omitempty"`
	TokenUsage      hubstats.TokenUsage    `json:"token_usage"`
	Health          string                 `json:"health,omitempty"`
	HealthDetail    string                 `json:"health_detail,omitempty"`
	QuotaWindows    []coreauth.QuotaWindow `json:"quota_windows"`
	QuotaObservedAt *time.Time             `json:"quota_observed_at,omitempty"`
	QuotaError      string                 `json:"quota_error,omitempty"`
	PlanName        string                 `json:"plan_name,omitempty"`
	PlanStatus      string                 `json:"plan_status,omitempty"`
	PlanExempt      bool                   `json:"plan_exempt,omitempty"`
	PlanPriceUSD    *float64               `json:"plan_price_usd,omitempty"`
	apiKey          string
}

// AddHubStencilKey adds an OMP Pass key (sk-omp-…) to api-keys.openai-compatibility
// under the "stencil" provider (prefix "stencil", default base URL https://cloud.stencil.so/v1).
// The key is never returned; the response carries its ID, hint, and base URL.
func (h *Handler) AddHubStencilKey(c *gin.Context) {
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
		c.JSON(http.StatusBadRequest, gin.H{"error": "paste the whole OMP Pass key (sk-omp-…)"})
		return
	}
	baseURL := strings.TrimRight(strings.TrimSpace(body.BaseURL), "/")
	if baseURL == "" {
		baseURL = hubStencilDefaultURL
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	for _, compat := range h.cfg.OpenAICompatibility {
		if !strings.EqualFold(strings.TrimSpace(compat.Name), hubStencilCompatName) {
			continue
		}
		for _, entry := range compat.APIKeyEntries {
			if strings.TrimSpace(entry.APIKey) == key {
				c.JSON(http.StatusConflict, gin.H{"error": "this OMP Pass key is already on the hub"})
				return
			}
		}
	}

	previous := cloneOpenAICompatList(h.cfg.OpenAICompatibility)
	updated := cloneOpenAICompatList(h.cfg.OpenAICompatibility)

	idx := -1
	for i := range updated {
		if strings.EqualFold(strings.TrimSpace(updated[i].Name), hubStencilCompatName) {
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
			updated[idx].Prefix = hubStencilDefaultPrefix
		}
		updated[idx].SupportPromptCacheKey = true
		if updated[idx].Headers == nil {
			updated[idx].Headers = map[string]string{}
		}
		updated[idx].Headers["X-Stencil-Client"] = "omp"
		updated[idx].APIKeyEntries = append(updated[idx].APIKeyEntries, config.OpenAICompatibilityAPIKey{
			APIKey: key,
		})
	} else {
		updated = append(updated, config.OpenAICompatibility{
			Name:                  hubStencilCompatName,
			Prefix:                hubStencilDefaultPrefix,
			BaseURL:               baseURL,
			SupportPromptCacheKey: true,
			Headers: map[string]string{
				"X-Stencil-Client": "omp",
			},
			APIKeyEntries: []config.OpenAICompatibilityAPIKey{
				{APIKey: key},
			},
		})
	}

	h.cfg.OpenAICompatibility = updated
	if !h.persistLockedWithResponse(c, http.StatusCreated, hubStencilKey{
		ID:      hubstats.KeyID(key),
		Hint:    hubstats.KeyHint(key),
		BaseURL: baseURL,
	}) {
		h.cfg.OpenAICompatibility = previous
	}
}

// DeleteHubStencilKey removes every OMP Pass key matching the given ID.
// When the last key is removed from the stencil entry, the empty provider entry is removed too.
func (h *Handler) DeleteHubStencilKey(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	h.mu.Lock()
	defer h.mu.Unlock()

	previous := cloneOpenAICompatList(h.cfg.OpenAICompatibility)
	updated := make([]config.OpenAICompatibility, 0, len(h.cfg.OpenAICompatibility))
	removed := false

	for _, compat := range h.cfg.OpenAICompatibility {
		if !strings.EqualFold(strings.TrimSpace(compat.Name), hubStencilCompatName) {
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
		c.JSON(http.StatusNotFound, gin.H{"error": "OMP Pass key not found"})
		return
	}
	forgetHubStencilUsage(id)

	h.cfg.OpenAICompatibility = updated
	if !h.persistLocked(c) {
		h.cfg.OpenAICompatibility = previous
	}
}

// hubStencilKeys lists configured OMP Pass keys without revealing them.
func hubStencilKeys(entries []config.OpenAICompatibility) []hubStencilKey {
	keys := make([]hubStencilKey, 0)
	for _, compat := range entries {
		if !strings.EqualFold(strings.TrimSpace(compat.Name), hubStencilCompatName) {
			continue
		}
		baseURL := strings.TrimSpace(compat.BaseURL)
		if baseURL == "" {
			baseURL = hubStencilDefaultURL
		}
		for _, entry := range compat.APIKeyEntries {
			if strings.TrimSpace(entry.APIKey) == "" {
				continue
			}
			keys = append(keys, hubStencilKey{
				ID:           hubstats.KeyID(entry.APIKey),
				Hint:         hubstats.KeyHint(entry.APIKey),
				BaseURL:      baseURL,
				QuotaWindows: []coreauth.QuotaWindow{},
				apiKey:       strings.TrimSpace(entry.APIKey),
			})
		}
	}
	return keys
}
