package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFireworksNexusConfigExampleDocumentsOfficialSetup(t *testing.T) {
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
		"https://api.fireworks.ai/inference/v1",
		"https://us.api.fireworks.ai/inference/v1",
		"https://nexus.fireworks.ai/settings/api-keys",
		"app.fireworks.ai",
		"accounts/fireworks/routers/auto",
		"X-Fireworks-Api-Key",
		"x-anthropic-api-key",
		"x-openai-api-key",
		"/v1/messages",
	}
	for _, needle := range required {
		if !strings.Contains(fwSection, needle) {
			t.Errorf("Fireworks Nexus config.example.yaml section missing documented setting/note %q", needle)
		}
	}
}
