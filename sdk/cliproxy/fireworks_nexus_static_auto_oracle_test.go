package cliproxy

import (
	"reflect"
	"sync"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// Translates TLA+ AutoAlwaysExposedWhenEnabled from specs/hub_fireworks_subscription.tla.
// Live config.yaml stores static Fireworks aliases under prefix "" (e.g.
// fireworks/deepseek-v4.1-flash-ultrafast); buildOpenAICompatibilityConfigModels must
// preserve those aliases AND expose canonical auto (MetadataModelID: "auto") without
// duplicating an explicit auto entry or leaking auto onto non-Fireworks providers.
func TestFireworksNexusStaticModels_AlwaysExposeAutoWithoutDuplication(t *testing.T) {
	t.Run("live config shape with empty prefix and fireworks/ static aliases", func(t *testing.T) {
		compat := &config.OpenAICompatibility{
			Name:    "fireworks",
			BaseURL: "https://api.fireworks.ai/inference/v1",
			Models: []config.OpenAICompatibilityModel{
				{
					Name:  "accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast",
					Alias: "fireworks/deepseek-v4.1-flash-ultrafast",
				},
			},
			APIKeyEntries: []config.OpenAICompatibilityAPIKey{{APIKey: "fw_test_static_auto_0001"}},
		}
		models := buildOpenAICompatibilityConfigModels(compat)
		if findModelByID(models, "fireworks/deepseek-v4.1-flash-ultrafast") == nil {
			t.Fatalf("existing static alias dropped: %v", modelIDs(models))
		}
		auto := findModelByID(models, "fireworks/auto")
		if auto == nil {
			t.Fatalf("AutoAlwaysExposedWhenEnabled violated: missing fireworks/auto in %v", modelIDs(models))
		}
		if auto.MetadataModelID != "auto" {
			t.Fatalf("fireworks/auto MetadataModelID = %q, want auto", auto.MetadataModelID)
		}
		wantLevels := []string{"low", "medium", "high", "xhigh", "max"}
		if auto.Thinking == nil || !reflect.DeepEqual(auto.Thinking.Levels, wantLevels) {
			t.Fatalf("fireworks/auto thinking levels = %+v, want %v", auto.Thinking, wantLevels)
		}
	})

	t.Run("prefixed static config exposes bare auto for applyModelPrefixes", func(t *testing.T) {
		compat := &config.OpenAICompatibility{
			Name:    "fireworks-nexus",
			Prefix:  "fireworks",
			BaseURL: "https://us.api.fireworks.ai/inference/v1",
			Models: []config.OpenAICompatibilityModel{
				{
					Name:  "accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast",
					Alias: "deepseek-v4p1-flash-1214-ultrafast",
				},
			},
			APIKeyEntries: []config.OpenAICompatibilityAPIKey{{APIKey: "fw_test_static_auto_0002"}},
		}
		models := buildOpenAICompatibilityConfigModels(compat)
		if findModelByID(models, "auto") == nil {
			t.Fatalf("expected unprefixed auto when compat.Prefix is set, got %v", modelIDs(models))
		}
		if findModelByID(models, "fireworks/auto") != nil {
			t.Fatalf("must not pre-prefix auto when compat.Prefix is set (causes fireworks/fireworks/auto): %v", modelIDs(models))
		}
		prefixed := applyModelPrefixes(models, compat.Prefix, true)
		if findModelByID(prefixed, "fireworks/auto") == nil || findModelByID(prefixed, "fireworks/fireworks/auto") != nil {
			t.Fatalf("applyModelPrefixes produced unexpected IDs: %v", modelIDs(prefixed))
		}
	})

	t.Run("explicit auto entry is never duplicated", func(t *testing.T) {
		compat := &config.OpenAICompatibility{
			Name:    "fireworks",
			BaseURL: "https://api.fireworks.ai/inference/v1",
			Models: []config.OpenAICompatibilityModel{
				{Name: "auto", Alias: "fireworks/auto"},
			},
			APIKeyEntries: []config.OpenAICompatibilityAPIKey{{APIKey: "fw_test_static_auto_0003"}},
		}
		models := buildOpenAICompatibilityConfigModels(compat)
		count := 0
		for _, m := range models {
			if m.ID == "fireworks/auto" || m.ID == "auto" {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("expected exactly 1 auto entry, got %d (%v)", count, modelIDs(models))
		}
	})

	t.Run("non-fireworks compat does not receive auto", func(t *testing.T) {
		compat := &config.OpenAICompatibility{
			Name:    "custom-openai",
			BaseURL: "https://example.test/v1",
			Models: []config.OpenAICompatibilityModel{
				{Name: "my-model", Alias: "my-model"},
			},
			APIKeyEntries: []config.OpenAICompatibilityAPIKey{{APIKey: "sk-custom-0001"}},
		}
		models := buildOpenAICompatibilityConfigModels(compat)
		if findModelByID(models, "auto") != nil || findModelByID(models, "custom-openai/auto") != nil {
			t.Fatalf("non-fireworks provider unexpectedly gained auto: %v", modelIDs(models))
		}
	})
}

func TestFireworksNexusStaticModels_ConcurrentBuildIsRaceFree(t *testing.T) {
	compat := &config.OpenAICompatibility{
		Name:    "fireworks",
		BaseURL: "https://api.fireworks.ai/inference/v1",
		Models: []config.OpenAICompatibilityModel{
			{
				Name:  "accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast",
				Alias: "fireworks/deepseek-v4.1-flash-ultrafast",
			},
		},
		APIKeyEntries: []config.OpenAICompatibilityAPIKey{{APIKey: "fw_test_static_auto_race_1"}},
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			models := buildOpenAICompatibilityConfigModels(compat)
			if findModelByID(models, "fireworks/auto") == nil {
				t.Errorf("missing fireworks/auto under concurrent build: %v", modelIDs(models))
			}
		}()
	}
	close(start)
	wg.Wait()
	if len(compat.Models) != 1 {
		t.Fatalf("buildOpenAICompatibilityConfigModels mutated compat.Models: %+v", compat.Models)
	}
}
