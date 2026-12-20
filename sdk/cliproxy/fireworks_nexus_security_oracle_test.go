package cliproxy

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestFireworksNexus_IsFireworksCompatStrictHostAndScheme(t *testing.T) {
	cases := []struct {
		name   string
		compat *config.OpenAICompatibility
		want   bool
	}{
		{name: "nil compat", compat: nil, want: false},
		{name: "name fireworks", compat: &config.OpenAICompatibility{Name: "fireworks", BaseURL: "https://api.fireworks.ai/inference/v1"}, want: true},
		{name: "name fireworks-nexus", compat: &config.OpenAICompatibility{Name: "fireworks-nexus", BaseURL: "https://api.fireworks.ai/inference/v1"}, want: true},
		{name: "name fireworks-nexus case insensitive", compat: &config.OpenAICompatibility{Name: "FIREWORKS-NEXUS"}, want: true},
		{name: "name fireworks with loopback test server", compat: &config.OpenAICompatibility{Name: "fireworks", BaseURL: "http://127.0.0.1:12345/inference/v1"}, want: true},
		{name: "global https host", compat: &config.OpenAICompatibility{Name: "custom", BaseURL: "https://api.fireworks.ai/inference/v1"}, want: true},
		{name: "us residency https host", compat: &config.OpenAICompatibility{Name: "custom", BaseURL: "https://us.api.fireworks.ai/inference/v1"}, want: true},
		{name: "uppercase https host with trailing slash", compat: &config.OpenAICompatibility{Name: "custom", BaseURL: "https://API.FIREWORKS.AI/inference/v1/"}, want: true},
		{name: "us residency explicit 443 port", compat: &config.OpenAICompatibility{Name: "custom", BaseURL: "https://us.api.fireworks.ai:443/inference/v1"}, want: true},

		// Security invariants: reject plaintext HTTP, spoofed hosts, web-console domain, userinfo, and substring tricks.
		{name: "plaintext http global", compat: &config.OpenAICompatibility{Name: "custom", BaseURL: "http://api.fireworks.ai/inference/v1"}, want: false},
		{name: "plaintext http us residency", compat: &config.OpenAICompatibility{Name: "custom", BaseURL: "http://us.api.fireworks.ai/inference/v1"}, want: false},
		{name: "subdomain suffix spoof", compat: &config.OpenAICompatibility{Name: "custom", BaseURL: "https://api.fireworks.ai.evil.example/inference/v1"}, want: false},
		{name: "lookalike subdomain prefix", compat: &config.OpenAICompatibility{Name: "custom", BaseURL: "https://evil-api.fireworks.ai/inference/v1"}, want: false},
		{name: "path substring spoof", compat: &config.OpenAICompatibility{Name: "custom", BaseURL: "https://evil.example/api.fireworks.ai/inference/v1"}, want: false},
		{name: "query substring spoof", compat: &config.OpenAICompatibility{Name: "custom", BaseURL: "https://evil.example/?next=api.fireworks.ai"}, want: false},
		{name: "nexus web console domain is not inference host", compat: &config.OpenAICompatibility{Name: "custom", BaseURL: "https://nexus.fireworks.ai/inference/v1"}, want: false},
		{name: "userinfo present", compat: &config.OpenAICompatibility{Name: "custom", BaseURL: "https://user:pass@api.fireworks.ai/inference/v1"}, want: false},
		{name: "unexpected port", compat: &config.OpenAICompatibility{Name: "custom", BaseURL: "https://api.fireworks.ai:8443/inference/v1"}, want: false},
		{name: "malformed url containing host text", compat: &config.OpenAICompatibility{Name: "custom", BaseURL: "not a url api.fireworks.ai"}, want: false},
		{name: "empty custom compat", compat: &config.OpenAICompatibility{Name: "custom", BaseURL: ""}, want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isFireworksCompat(tc.compat); got != tc.want {
				t.Fatalf("isFireworksCompat(%+v) = %v, want %v", tc.compat, got, tc.want)
			}
		})
	}
}
