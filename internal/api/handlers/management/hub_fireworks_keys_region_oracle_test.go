package management

import (
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// Per official Fireworks Nexus docs (apis-and-sdks.md), US-residency accounts must call
// https://us.api.fireworks.ai/inference/v1 while global accounts call https://api.fireworks.ai/inference/v1.
// Explicitly adding a key with a conflicting base_url must fail with 409 Conflict instead of
// silently routing the key to the existing region's endpoint.
func TestHubFireworksKeys_RejectConflictingExplicitBaseURL(t *testing.T) {
	const (
		globalKey = "fw_test_region_global_key_000001"
		usKey     = "fw_test_region_us_key_0000000002"
	)
	configFile := writeTestConfigFile(t)
	h := &Handler{
		cfg:            &config.Config{SDKConfig: config.SDKConfig{APIKeys: []string{"client-key"}}},
		configFilePath: configFile,
	}

	rec := callFireworksKeyHandler(t, h.AddHubFireworksKey, http.MethodPost, `{"key":"`+globalKey+`","base_url":"https://api.fireworks.ai/inference/v1"}`, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("add global key status = %d, want 201; body = %s", rec.Code, rec.Body.String())
	}

	// Explicitly requesting US residency when the entry is global must return 409, not silently save to global.
	rec = callFireworksKeyHandler(t, h.AddHubFireworksKey, http.MethodPost, `{"key":"`+usKey+`","base_url":"https://us.api.fireworks.ai/inference/v1"}`, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("conflicting explicit base_url status = %d, want 409; body = %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), usKey) || strings.Contains(rec.Body.String(), globalKey) {
		t.Fatalf("409 response leaked API key: %s", rec.Body.String())
	}
	if len(h.cfg.OpenAICompatibility) != 1 || len(h.cfg.OpenAICompatibility[0].APIKeyEntries) != 1 {
		t.Fatalf("conflicting key mutated config: %+v", h.cfg.OpenAICompatibility)
	}

	// Omitting base_url still inherits the existing group region (backward compatibility).
	rec = callFireworksKeyHandler(t, h.AddHubFireworksKey, http.MethodPost, `{"key":"`+usKey+`"}`, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("append key with omitted base_url status = %d, want 201; body = %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), usKey) {
		t.Fatalf("201 response leaked API key: %s", rec.Body.String())
	}
}

func TestHubFireworksKeys_ConcurrentConflictingRegionsRace(t *testing.T) {
	const (
		globalKey = "fw_test_race_global_region_00001"
		usKey     = "fw_test_race_us_region_000000002"
	)
	configFile := writeTestConfigFile(t)
	h := &Handler{
		cfg:            &config.Config{SDKConfig: config.SDKConfig{APIKeys: []string{"client-key"}}},
		configFilePath: configFile,
	}

	start := make(chan struct{})
	codes := make([]int, 2)
	bodies := make([]string, 2)
	reqs := []string{
		`{"key":"` + globalKey + `","base_url":"https://api.fireworks.ai/inference/v1"}`,
		`{"key":"` + usKey + `","base_url":"https://us.api.fireworks.ai/inference/v1"}`,
	}

	var wg sync.WaitGroup
	for i := range 2 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			rec := callFireworksKeyHandler(t, h.AddHubFireworksKey, http.MethodPost, reqs[idx], "")
			codes[idx] = rec.Code
			bodies[idx] = rec.Body.String()
		}(i)
	}
	close(start)
	wg.Wait()

	created, conflict := 0, 0
	for i, code := range codes {
		if strings.Contains(bodies[i], globalKey) || strings.Contains(bodies[i], usKey) {
			t.Fatalf("worker %d leaked API key: %s", i, bodies[i])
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
	if created != 1 || conflict != 1 {
		t.Fatalf("created=%d conflict=%d, want created=1 conflict=1 (codes=%v bodies=%v)", created, conflict, codes, bodies)
	}
	if len(h.cfg.OpenAICompatibility) != 1 || len(h.cfg.OpenAICompatibility[0].APIKeyEntries) != 1 {
		t.Fatalf("expected exactly 1 persisted key matching winner's region, got %+v", h.cfg.OpenAICompatibility)
	}
}
