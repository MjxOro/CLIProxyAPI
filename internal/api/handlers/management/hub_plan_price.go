package management

import (
	"encoding/json"
	"math"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/hubstats"
)

const (
	hubPlanPriceMaxLen  = 256
	hubPlanPriceMaxUSD  = 100000
	hubPlanPriceBodyMax = 1 << 16
)

// SetHubPlanPrice stores or clears the monthly price of one subscription-plan credential
// (an account ID, OMP Pass key ID, or Fireworks Nexus key ID). The value is used only to
// compare subscription fees with API-equivalent usage in the dashboard.
func (h *Handler) SetHubPlanPrice(c *gin.Context) {
	if h == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "management handler is not available"})
		return
	}
	body, errRead := c.GetRawData()
	if errRead != nil || len(body) == 0 || len(body) > hubPlanPriceBodyMax {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body"})
		return
	}
	var raw map[string]json.RawMessage
	if errDecode := json.Unmarshal(body, &raw); errDecode != nil || raw == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body"})
		return
	}
	accountRaw, hasAccount := raw["account_id"]
	priceRaw, hasPrice := raw["monthly_usd"]
	if !hasAccount || !hasPrice {
		c.JSON(http.StatusBadRequest, gin.H{"error": "account_id and monthly_usd are required"})
		return
	}
	var accountID string
	if errAccount := json.Unmarshal(accountRaw, &accountID); errAccount != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid account_id"})
		return
	}
	accountID = strings.TrimSpace(accountID)
	if accountID == "" || len(accountID) > hubPlanPriceMaxLen || !utf8.ValidString(accountID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid account_id"})
		return
	}
	for _, r := range accountID {
		if unicode.IsControl(r) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid account_id"})
			return
		}
	}

	var monthlyUSD *float64
	if strings.TrimSpace(string(priceRaw)) != "null" {
		var value float64
		if errPrice := json.Unmarshal(priceRaw, &value); errPrice != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "monthly_usd must be a number or null"})
			return
		}
		if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 || value > hubPlanPriceMaxUSD {
			c.JSON(http.StatusBadRequest, gin.H{"error": "monthly_usd must be between 0 and 100000"})
			return
		}
		if value == 0 {
			value = 0 // normalize -0 to +0
		}
		monthlyUSD = &value
	}

	if errSet := hubstats.Default().SetPlanPrice(accountID, monthlyUSD); errSet != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "hub stats database is not available"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"account_id": accountID, "monthly_usd": monthlyUSD})
}
