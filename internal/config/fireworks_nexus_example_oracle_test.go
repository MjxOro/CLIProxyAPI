package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFireworksNexusExampleInConfigTemplate(t *testing.T) {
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

	var uncommented strings.Builder
	for _, line := range strings.Split(strings.TrimSuffix(block, "\n"), "\n") {
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "#") {
			t.Fatalf("API key example line must remain commented: %q", line)
		}
		uncommented.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "#"), " "))
		uncommented.WriteByte('\n')
	}

	combined := []byte(text + "\n" + uncommented.String())
	if err := ValidateV8Config(combined); err != nil {
		t.Fatalf("ValidateV8Config failed on uncommented examples: %v", err)
	}
	cfg, err := ParseConfigBytes(combined)
	if err != nil {
		t.Fatalf("ParseConfigBytes failed on uncommented examples: %v", err)
	}

	var fw *OpenAICompatibility
	for i := range cfg.OpenAICompatibility {
		entry := &cfg.OpenAICompatibility[i]
		if strings.EqualFold(strings.TrimSpace(entry.Name), "fireworks") {
			fw = entry
			break
		}
	}
	if fw == nil {
		t.Fatalf("config.example.yaml missing commented fireworks openai-compatibility example")
	}
	if fw.BaseURL != "https://api.fireworks.ai/inference/v1" {
		t.Fatalf("fireworks base-url = %q, want https://api.fireworks.ai/inference/v1", fw.BaseURL)
	}
	if !fw.SupportPromptCacheKey {
		t.Fatal("fireworks example should set support-prompt-cache-key: true")
	}
	foundUltrafast := false
	for _, m := range fw.Models {
		if m.Name == "accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast" {
			foundUltrafast = true
			if m.Alias != "deepseek-v4p1-flash-1214-ultrafast" {
				t.Fatalf("ultrafast alias = %q, want deepseek-v4p1-flash-1214-ultrafast", m.Alias)
			}
			if m.MaxContextLength != 1048576 {
				t.Fatalf("ultrafast max-context-length = %d, want 1048576", m.MaxContextLength)
			}
		}
	}
	if !foundUltrafast {
		t.Fatalf("fireworks example missing accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast model pin: %+v", fw.Models)
	}
}
