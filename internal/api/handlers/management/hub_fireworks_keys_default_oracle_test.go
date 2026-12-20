package management

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/hubstats"
)

func assertNexusErrorCopy(t *testing.T, label string, status int, wantStatus int, body string, secret string) {
	t.Helper()
	if status != wantStatus {
		t.Fatalf("%s: status = %d, want %d; body = %s", label, status, wantStatus, body)
	}
	if secret != "" && strings.Contains(body, secret) {
		t.Fatalf("%s: response leaked API key: %s", label, body)
	}
	var payload struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("%s: decode error JSON: %v (body=%s)", label, err, body)
	}
	if !strings.Contains(payload.Error, "Fireworks Nexus") {
		t.Fatalf("%s: error = %q, want copy referencing Fireworks Nexus", label, payload.Error)
	}
	if strings.Contains(payload.Error, "Fireworks AI") || strings.Contains(payload.Error, "Fireworks API key") {
		t.Fatalf("%s: error = %q still uses legacy Fireworks AI / API key copy", label, payload.Error)
	}
}

func TestHubFireworksKeys_DefaultNexusCopyAndPreservedRouting(t *testing.T) {
	const key = "fw_test_nexus_default_copy_0001"
	configFile := writeTestConfigFile(t)
	h := &Handler{
		cfg:            &config.Config{SDKConfig: config.SDKConfig{APIKeys: []string{"client-key"}}},
		configFilePath: configFile,
	}

	// 400 invalid key uses Fireworks Nexus copy and never echoes the input.
	rec := callFireworksKeyHandler(t, h.AddHubFireworksKey, http.MethodPost, `{"key":"short_fw_bad"}`, "")
	assertNexusErrorCopy(t, "invalid key", rec.Code, http.StatusBadRequest, rec.Body.String(), "short_fw_bad")

	// Security guard: spoofed base_url is rejected without echoing the key or mutating config.
	rec = callFireworksKeyHandler(t, h.AddHubFireworksKey, http.MethodPost, `{"key":"`+key+`","base_url":"https://api.fireworks.ai.evil.example/inference/v1"}`, "")
	if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), key) || len(h.cfg.OpenAICompatibility) != 0 {
		t.Fatalf("spoofed base_url: status=%d body=%s compat=%+v", rec.Code, rec.Body.String(), h.cfg.OpenAICompatibility)
	}

	// 201 create preserves routing name/prefix/default URL and leaves Models empty so
	// dynamic discovery + cold-start DeepSeek V4.1 Flash ultrafast seed remain active.
	rec = callFireworksKeyHandler(t, h.AddHubFireworksKey, http.MethodPost, `{"key":"`+key+`"}`, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want 201; body = %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), key) {
		t.Fatalf("create response leaked API key: %s", rec.Body.String())
	}
	if len(h.cfg.OpenAICompatibility) != 1 {
		t.Fatalf("compat count = %d, want 1", len(h.cfg.OpenAICompatibility))
	}
	fw := h.cfg.OpenAICompatibility[0]
	if fw.Name != hubFireworksCompatName || fw.Prefix != hubFireworksDefaultPrefix || fw.BaseURL != hubFireworksDefaultURL || !fw.SupportPromptCacheKey {
		t.Fatalf("default fireworks routing changed unexpectedly: %+v", fw)
	}
	if len(fw.Models) != 0 {
		t.Fatalf("AddHubFireworksKey must leave Models empty for auto-discovery/seed fallback, got %+v", fw.Models)
	}

	// 409 duplicate key uses Fireworks Nexus copy and never echoes the key.
	rec = callFireworksKeyHandler(t, h.AddHubFireworksKey, http.MethodPost, `{"key":"`+key+`"}`, "")
	assertNexusErrorCopy(t, "duplicate key", rec.Code, http.StatusConflict, rec.Body.String(), key)

	// 404 unknown key ID uses Fireworks Nexus copy.
	rec = callFireworksKeyHandler(t, h.DeleteHubFireworksKey, http.MethodDelete, "", "deadbeefdeadbeef")
	assertNexusErrorCopy(t, "missing key", rec.Code, http.StatusNotFound, rec.Body.String(), key)
}

func TestHubFireworksKeys_ConcurrentReadWriteRace(t *testing.T) {
	const (
		existingKey = "fw_test_nexus_race_existing_001"
		addedKey    = "fw_test_nexus_race_added_000002"
		readers     = 6
	)
	configFile := writeTestConfigFile(t)
	h := &Handler{
		cfg: &config.Config{
			SDKConfig: config.SDKConfig{APIKeys: []string{"client-key"}},
			OpenAICompatibility: []config.OpenAICompatibility{
				{
					Name:                  "fireworks-nexus",
					Prefix:                "fireworks",
					BaseURL:               "https://us.api.fireworks.ai/inference/v1",
					SupportPromptCacheKey: true,
					APIKeyEntries:         []config.OpenAICompatibilityAPIKey{{APIKey: existingKey}},
				},
			},
		},
		configFilePath: configFile,
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	for range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			h.mu.Lock()
			keys := hubFireworksKeys(h.cfg.OpenAICompatibility)
			h.mu.Unlock()
			for _, k := range keys {
				if strings.Contains(k.Hint, existingKey) || strings.Contains(k.Hint, addedKey) {
					t.Errorf("key hint leaked raw secret: %q", k.Hint)
				}
			}
		}()
	}

	dupCode := 0
	dupBody := ""
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		rec := callFireworksKeyHandler(t, h.AddHubFireworksKey, http.MethodPost, `{"key":"`+existingKey+`"}`, "")
		dupCode = rec.Code
		dupBody = rec.Body.String()
	}()

	addCode := 0
	addBody := ""
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		rec := callFireworksKeyHandler(t, h.AddHubFireworksKey, http.MethodPost, `{"key":"`+addedKey+`"}`, "")
		addCode = rec.Code
		addBody = rec.Body.String()
	}()

	close(start)
	wg.Wait()

	assertNexusErrorCopy(t, "concurrent duplicate", dupCode, http.StatusConflict, dupBody, existingKey)
	if addCode != http.StatusCreated || strings.Contains(addBody, addedKey) {
		t.Fatalf("concurrent add: status=%d body=%s", addCode, addBody)
	}
	if len(h.cfg.OpenAICompatibility) != 1 || h.cfg.OpenAICompatibility[0].BaseURL != "https://us.api.fireworks.ai/inference/v1" {
		t.Fatalf("existing fireworks-nexus compat corrupted: %+v", h.cfg.OpenAICompatibility)
	}
	if rec := callFireworksKeyHandler(t, h.DeleteHubFireworksKey, http.MethodDelete, "", hubstats.KeyID(addedKey)); rec.Code != http.StatusOK {
		t.Fatalf("cleanup delete status=%d body=%s", rec.Code, rec.Body.String())
	}
}
