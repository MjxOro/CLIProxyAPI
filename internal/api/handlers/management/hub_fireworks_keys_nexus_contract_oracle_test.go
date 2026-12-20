package management

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// Translates official nexus-cli key-type.mjs contract and TLA+ NoRetiredOrForeignKeySent:
//   - Retired Fire Pass keys (fpk_...) MUST be rejected with 400 and never echoed.
//   - Foreign/non-fw_ keys (e.g. sk-ant-...) MUST be rejected with 400 and never echoed.
//   - Valid fw_... Nexus keys succeed with 201, empty Models slice (for dynamic discovery),
//     and no secret leakage in response JSON.
func TestHubFireworksKeys_RejectsRetiredFirePassAndNonFwKeys(t *testing.T) {
	rejected := []struct {
		name string
		key  string
	}{
		{name: "retired firepass fpk_ key", key: "fpk_test_retired_firepass_0001"},
		{name: "anthropic sk-ant- key", key: "sk-ant-api03-foreign_key_00001"},
		{name: "arbitrary long non-fw string", key: "not_a_fireworks_nexus_key_0001"},
	}

	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			configFile := writeTestConfigFile(t)
			h := &Handler{
				cfg:            &config.Config{SDKConfig: config.SDKConfig{APIKeys: []string{"client-key"}}},
				configFilePath: configFile,
			}
			rec := callFireworksKeyHandler(t, h.AddHubFireworksKey, http.MethodPost, `{"key":"`+tc.key+`"}`, "")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 for %s; body = %s", rec.Code, tc.name, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), tc.key) {
				t.Fatalf("response leaked rejected key: %s", rec.Body.String())
			}
			if len(h.cfg.OpenAICompatibility) != 0 {
				t.Fatalf("rejected key mutated OpenAICompatibility: %+v", h.cfg.OpenAICompatibility)
			}
			var payload struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatalf("decode error JSON: %v", err)
			}
			lower := strings.ToLower(payload.Error)
			if !strings.Contains(lower, "fw_") && !strings.Contains(lower, "fire pass") && !strings.Contains(lower, "fpk_") {
				t.Fatalf("error = %q must explain fw_ requirement or retired fpk_ Fire Pass key", payload.Error)
			}
		})
	}
}

// Race and security invariant check: concurrent valid, duplicate, retired fpk_, and foreign
// submissions alongside hubFireworksKeys reads must persist only the single valid fw_ key
// without leaking raw credentials.
func TestHubFireworksKeys_ConcurrentMixedKeysNoRaceOrInvalidPersist(t *testing.T) {
	const validKey = "fw_test_nexus_valid_concurrent_1"
	inputs := []string{
		validKey,
		validKey,
		"fpk_test_retired_concurrent_0001",
		"sk-ant-api03-concurrent_0000001",
	}

	configFile := writeTestConfigFile(t)
	h := &Handler{
		cfg:            &config.Config{SDKConfig: config.SDKConfig{APIKeys: []string{"client-key"}}},
		configFilePath: configFile,
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, key := range inputs {
		k := key
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			rec := callFireworksKeyHandler(t, h.AddHubFireworksKey, http.MethodPost, `{"key":"`+k+`"}`, "")
			if strings.Contains(rec.Body.String(), k) {
				t.Errorf("response leaked key %q: %s", k[:6], rec.Body.String())
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		h.mu.Lock()
		listed := hubFireworksKeys(h.cfg.OpenAICompatibility)
		h.mu.Unlock()
		for _, item := range listed {
			if strings.Contains(item.Hint, validKey) {
				t.Errorf("hubFireworksKeys leaked full key in hint: %+v", item)
			}
		}
	}()
	close(start)
	wg.Wait()

	if len(h.cfg.OpenAICompatibility) != 1 || len(h.cfg.OpenAICompatibility[0].APIKeyEntries) != 1 {
		t.Fatalf("expected exactly 1 persisted valid fw_ key, got %+v", h.cfg.OpenAICompatibility)
	}
	if got := h.cfg.OpenAICompatibility[0].APIKeyEntries[0].APIKey; got != validKey {
		t.Fatalf("persisted key = %q, want %q", got[:6], validKey[:6])
	}
}
