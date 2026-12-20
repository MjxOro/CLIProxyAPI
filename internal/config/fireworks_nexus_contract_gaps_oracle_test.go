package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Verifies config.example.yaml documents the live Fireworks Nexus gateway contract
// details confirmed from docs.fireworks.ai/nexus/{service-accounts,cli-reference,llm-gateways}
// and github.com/fw-ai-external/nexus-cli (v0.12.10).
func TestFireworksNexusConfigExampleDocumentsServiceAccountExpiryAndServedModelHeader(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "config.example.yaml"))
	if err != nil {
		t.Fatalf("read config.example.yaml: %v", err)
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	_, block, found := strings.Cut(text, "# BEGIN API KEY EXAMPLES\n")
	if !found {
		t.Fatal("config.example.yaml missing BEGIN API KEY EXAMPLES")
	}
	block, _, found = strings.Cut(block, "# END API KEY EXAMPLES")
	if !found {
		t.Fatal("config.example.yaml missing END API KEY EXAMPLES")
	}
	_, fwSection, found := strings.Cut(block, "#     # Fireworks Nexus")
	if !found {
		t.Fatal("config.example.yaml missing Fireworks Nexus example section")
	}

	required := []string{
		"Service Account",
		"7 days",
		"web app",
		"x-firerouter-served-model",
		"ENDED",
	}
	for _, needle := range required {
		if !strings.Contains(fwSection, needle) {
			t.Errorf("Fireworks Nexus config.example.yaml section missing contract note %q", needle)
		}
	}
}
