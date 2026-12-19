package management

import (
	"math"
	"strconv"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/hubstats"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

// hubModelPricing converts registry discovery prices (USD per token as decimal strings)
// to USD per 1M tokens for the dashboard.
type hubModelPricing struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cache_read,omitempty"`
	CacheWrite float64 `json:"cache_write,omitempty"`
}

// attachModelPricing fills per-model prices on usage from live model discovery metadata
// (OpenGateway, Vercel AI Gateway). Models without discovery prices keep the field empty
// so the dashboard falls back to its static rates or shows the estimate as unavailable.
func attachModelPricing(usage *hubstats.TokenUsage, providerKey string) {
	if usage == nil || len(usage.Models) == 0 {
		return
	}
	for i := range usage.Models {
		entry := &usage.Models[i]
		if entry.Pricing != nil {
			continue
		}
		price := lookupHubModelPricing(entry.Model, providerKey)
		if price == nil {
			continue
		}
		entry.Pricing = &hubstats.ModelPricing{
			Input:      price.Input,
			Output:     price.Output,
			CacheRead:  price.CacheRead,
			CacheWrite: price.CacheWrite,
		}
	}
}

func lookupHubModelPricing(model, providerKey string) *hubModelPricing {
	provider := strings.ToLower(strings.TrimSpace(providerKey))
	for _, candidate := range hubPricingCandidates(model) {
		info := registry.LookupModelInfo(candidate, provider)
		if info == nil && provider != "" {
			info = registry.LookupModelInfo(candidate)
		}
		if price := pricingFromModelInfo(info); price != nil {
			return price
		}
	}
	return nil
}

// hubPricingCandidates lists the forms a recorded model name can take in the registry:
// the raw name, a provider-prefixed alias, and Fireworks upstream paths shortened to the
// catalog alias the registry registered.
func hubPricingCandidates(model string) []string {
	trimmed := strings.TrimSpace(model)
	if trimmed == "" {
		return nil
	}
	candidates := []string{trimmed}
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		for _, existing := range candidates {
			if existing == value {
				return
			}
		}
		candidates = append(candidates, value)
	}
	lower := strings.ToLower(trimmed)
	const modelsPrefix = "accounts/fireworks/models/"
	const routersPrefix = "accounts/fireworks/routers/"
	switch {
	case strings.HasPrefix(lower, modelsPrefix):
		short := trimmed[len(modelsPrefix):]
		add(short)
		add("fireworks/" + short)
	case strings.HasPrefix(lower, routersPrefix):
		short := trimmed[len(routersPrefix):]
		add(short)
		add("fireworks/" + short)
	}
	for _, prefix := range []string{"vercel/", "fireworks/", "stencil/", "gemini/"} {
		if strings.HasPrefix(lower, prefix) {
			add(trimmed[len(prefix):])
		}
	}
	add("vercel/" + trimmed)
	add("fireworks/" + trimmed)
	add("stencil/" + trimmed)
	return candidates
}

func pricingFromModelInfo(info *registry.ModelInfo) *hubModelPricing {
	if info == nil || info.DiscoveryMetadata == nil || info.DiscoveryMetadata.Pricing == nil {
		return nil
	}
	src := info.DiscoveryMetadata.Pricing
	input, okInput := hubPerMillion(src.Prompt)
	output, okOutput := hubPerMillion(src.Completion)
	if !okInput && !okOutput {
		return nil
	}
	price := &hubModelPricing{Input: input, Output: output}
	if cacheRead, ok := hubPerMillion(src.InputCacheRead); ok {
		price.CacheRead = cacheRead
	}
	if cacheWrite, ok := hubPerMillion(src.InputCacheWrite); ok {
		price.CacheWrite = cacheWrite
	}
	return price
}

// hubPerMillion parses a per-token USD price string into USD per 1M tokens.
func hubPerMillion(raw string) (float64, bool) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return 0, false
	}
	value, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0, false
	}
	return value * 1_000_000, true
}
