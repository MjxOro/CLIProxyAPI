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

func TestHubFireworksKeys_BaseURLValidationAndUSRegion(t *testing.T) {
	const key = "fw_test_nexus_baseurl_validation_0001"

	valid := []struct {
		name    string
		baseURL string
		want    string
	}{
		{name: "omitted defaults to global", baseURL: "", want: "https://api.fireworks.ai/inference/v1"},
		{name: "global explicit with trailing slash", baseURL: "https://api.fireworks.ai/inference/v1/", want: "https://api.fireworks.ai/inference/v1"},
		{name: "us residency endpoint", baseURL: "https://us.api.fireworks.ai/inference/v1", want: "https://us.api.fireworks.ai/inference/v1"},
		{name: "us residency uppercase with trailing slash", baseURL: "https://US.API.FIREWORKS.AI/inference/v1/", want: "https://us.api.fireworks.ai/inference/v1"},
		{name: "global explicit port 443", baseURL: "https://api.fireworks.ai:443/inference/v1", want: "https://api.fireworks.ai/inference/v1"},
	}
	for _, tc := range valid {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			configFile := writeTestConfigFile(t)
			h := &Handler{cfg: &config.Config{SDKConfig: config.SDKConfig{APIKeys: []string{"client-key"}}}, configFilePath: configFile}
			body := `{"key":"` + key + `"`
			if tc.baseURL != "" {
				body += `,"base_url":"` + tc.baseURL + `"`
			}
			body += `}`
			rec := callFireworksKeyHandler(t, h.AddHubFireworksKey, http.MethodPost, body, "")
			if rec.Code != http.StatusCreated {
				t.Fatalf("status = %d, want 201; body = %s", rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), key) {
				t.Fatalf("response leaked API key: %s", rec.Body.String())
			}
			var got hubFireworksKey
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if got.BaseURL != tc.want {
				t.Fatalf("returned base_url = %q, want %q", got.BaseURL, tc.want)
			}
			if len(h.cfg.OpenAICompatibility) != 1 || h.cfg.OpenAICompatibility[0].BaseURL != tc.want {
				t.Fatalf("stored compat = %+v, want base-url %q", h.cfg.OpenAICompatibility, tc.want)
			}
		})
	}

	invalid := []string{
		"http://api.fireworks.ai/inference/v1",
		"http://us.api.fireworks.ai/inference/v1",
		"https://nexus.fireworks.ai",
		"https://nexus.fireworks.ai/inference/v1",
		"https://api.fireworks.ai.evil.example/inference/v1",
		"https://evil.example/inference/v1",
		"https://evil.example/?next=api.fireworks.ai",
		"http://169.254.169.254/latest/meta-data",
		"https://user:pass@api.fireworks.ai/inference/v1",
		"https://api.fireworks.ai/inference/v1?x=1",
		"https://api.fireworks.ai/inference/v1#frag",
		"https://api.fireworks.ai/inference",
		"https://api.fireworks.ai:8443/inference/v1",
		"javascript:alert(1)",
	}
	for _, bad := range invalid {
		t.Run("reject/"+bad, func(t *testing.T) {
			configFile := writeTestConfigFile(t)
			h := &Handler{cfg: &config.Config{SDKConfig: config.SDKConfig{APIKeys: []string{"client-key"}}}, configFilePath: configFile}
			body := `{"key":"` + key + `","base_url":"` + bad + `"}`
			rec := callFireworksKeyHandler(t, h.AddHubFireworksKey, http.MethodPost, body, "")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("base_url %q: status = %d, want 400; body = %s", bad, rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), key) {
				t.Fatalf("error response leaked API key: %s", rec.Body.String())
			}
			if len(h.cfg.OpenAICompatibility) != 0 {
				t.Fatalf("base_url %q persisted config despite 400: %+v", bad, h.cfg.OpenAICompatibility)
			}
		})
	}
}

func TestHubFireworksKeys_SupportsFireworksNexusCompatName(t *testing.T) {
	const (
		key1 = "fw_test_nexus_existing_key_0001"
		key2 = "fw_test_nexus_second_key_000002"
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
					APIKeyEntries:         []config.OpenAICompatibilityAPIKey{{APIKey: key1}},
				},
			},
		},
		configFilePath: configFile,
	}

	listed := hubFireworksKeys(h.cfg.OpenAICompatibility)
	if len(listed) != 1 || listed[0].ID != hubstats.KeyID(key1) || listed[0].BaseURL != "https://us.api.fireworks.ai/inference/v1" {
		t.Fatalf("hubFireworksKeys missed fireworks-nexus entry: %+v", listed)
	}
	if compat := hubCompatProviders(h.cfg.OpenAICompatibility, nil, nil); len(compat) != 0 {
		t.Fatalf("hubCompatProviders leaked fireworks-nexus into generic compat_providers: %+v", compat)
	}

	if rec := callFireworksKeyHandler(t, h.AddHubFireworksKey, http.MethodPost, `{"key":"`+key1+`"}`, ""); rec.Code != http.StatusConflict {
		t.Fatalf("duplicate key under fireworks-nexus: status = %d, want 409; body = %s", rec.Code, rec.Body.String())
	}

	rec := callFireworksKeyHandler(t, h.AddHubFireworksKey, http.MethodPost, `{"key":"`+key2+`"}`, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("append key2 status = %d, want 201; body = %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), key2) {
		t.Fatalf("response leaked key2: %s", rec.Body.String())
	}
	if len(h.cfg.OpenAICompatibility) != 1 {
		t.Fatalf("expected append to existing fireworks-nexus entry, got %d entries: %+v", len(h.cfg.OpenAICompatibility), h.cfg.OpenAICompatibility)
	}
	if gotURL := h.cfg.OpenAICompatibility[0].BaseURL; gotURL != "https://us.api.fireworks.ai/inference/v1" {
		t.Fatalf("existing base_url changed to %q", gotURL)
	}

	if rec = callFireworksKeyHandler(t, h.DeleteHubFireworksKey, http.MethodDelete, "", hubstats.KeyID(key1)); rec.Code != http.StatusOK {
		t.Fatalf("delete key1 status = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}
	if rec = callFireworksKeyHandler(t, h.DeleteHubFireworksKey, http.MethodDelete, "", hubstats.KeyID(key2)); rec.Code != http.StatusOK {
		t.Fatalf("delete key2 status = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}
	if len(h.cfg.OpenAICompatibility) != 0 {
		t.Fatalf("empty fireworks-nexus entry remained after deleting last key: %+v", h.cfg.OpenAICompatibility)
	}
}

func TestHubFireworksKeys_ConcurrentDuplicateAddRace(t *testing.T) {
	const (
		key     = "fw_test_nexus_concurrent_key_001"
		workers = 8
	)
	configFile := writeTestConfigFile(t)
	h := &Handler{
		cfg:            &config.Config{SDKConfig: config.SDKConfig{APIKeys: []string{"client-key"}}},
		configFilePath: configFile,
	}

	start := make(chan struct{})
	codes := make([]int, workers)
	bodies := make([]string, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			rec := callFireworksKeyHandler(t, h.AddHubFireworksKey, http.MethodPost, `{"key":"`+key+`","base_url":"https://us.api.fireworks.ai/inference/v1"}`, "")
			codes[idx] = rec.Code
			bodies[idx] = rec.Body.String()
		}(i)
	}
	close(start)
	wg.Wait()

	created, conflict := 0, 0
	for i, code := range codes {
		if strings.Contains(bodies[i], key) {
			t.Fatalf("worker %d leaked key in response: %s", i, bodies[i])
		}
		switch code {
		case http.StatusCreated:
			created++
		case http.StatusConflict:
			conflict++
		default:
			t.Fatalf("worker %d unexpected status %d: %s", i, code, bodies[i])
		}
	}
	if created != 1 || conflict != workers-1 {
		t.Fatalf("created=%d conflict=%d, want created=1 conflict=%d", created, conflict, workers-1)
	}
	if len(h.cfg.OpenAICompatibility) != 1 || len(h.cfg.OpenAICompatibility[0].APIKeyEntries) != 1 {
		t.Fatalf("expected exactly one stored key, got %+v", h.cfg.OpenAICompatibility)
	}
}
