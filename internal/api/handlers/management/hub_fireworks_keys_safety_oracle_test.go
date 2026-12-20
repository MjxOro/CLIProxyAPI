package management

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// Translates official nexus-cli lib/keys/mint-api-key.mjs isSafeMintedKey() contract
// (MINTED_KEY_RE = /^fw_[\x21-\x7e]+$/, MINTED_KEY_UNSAFE = /["'\\`{}$]/) and
// TLA+ UnsafeOrNonFwKeyNeverSent from specs/nexus_key_plan_gate.tla:
// Unsafe characters that allow config/template/header/shell expansion must be rejected
// with 400 Bad Request, never echoed, and never persisted.
func TestHubFireworksKeys_RejectsUnsafeFwKeyCharacters(t *testing.T) {
	unsafeKeys := []struct {
		name string
		key  string
	}{
		{name: "curly brace template ref", key: "fw_{env:OPENAI_API_KEY}"},
		{name: "dollar variable ref", key: "fw_test$OPENAI_API_KEY"},
		{name: "double quote", key: `fw_test"injected_00001`},
		{name: "single quote", key: "fw_test'injected_00001"},
		{name: "backslash", key: `fw_test\injected_00001`},
		{name: "backtick", key: "fw_test`id`injected001"},
		{name: "ascii bell control", key: "fw_test\x07control_0001"},
		{name: "del control byte", key: "fw_test\x7fcontrol_0001"},
		{name: "non-ascii utf8", key: "fw_test_unicode_é_0001"},
	}

	for _, tc := range unsafeKeys {
		t.Run(tc.name, func(t *testing.T) {
			configFile := writeTestConfigFile(t)
			h := &Handler{
				cfg:            &config.Config{SDKConfig: config.SDKConfig{APIKeys: []string{"client-key"}}},
				configFilePath: configFile,
			}
			rawBody, errMarshal := json.Marshal(map[string]string{"key": tc.key})
			if errMarshal != nil {
				t.Fatalf("marshal body: %v", errMarshal)
			}
			rec := callFireworksKeyHandler(t, h.AddHubFireworksKey, http.MethodPost, string(rawBody), "")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s: status = %d, want 400; body = %s", tc.name, rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), tc.key) {
				t.Fatalf("%s: response leaked rejected key", tc.name)
			}
			if len(h.cfg.OpenAICompatibility) != 0 {
				t.Fatalf("%s: unsafe key mutated OpenAICompatibility: %+v", tc.name, h.cfg.OpenAICompatibility)
			}
		})
	}
}

func TestHubFireworksKeys_ConcurrentUnsafeAndSafeKeysOnlyPersistsSafe(t *testing.T) {
	const safeKey = "fw_test_safe_nexus_key_0000001"
	inputs := []string{
		safeKey,
		"fw_{env:SECRET_TOKEN_0001}",
		"fw_test$HOME_injection_001",
		`fw_test"quote_injection_01`,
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
			rawBody, _ := json.Marshal(map[string]string{"key": k})
			<-start
			rec := callFireworksKeyHandler(t, h.AddHubFireworksKey, http.MethodPost, string(rawBody), "")
			if strings.Contains(rec.Body.String(), k) {
				t.Errorf("response leaked key prefix %q", k[:6])
			}
		}()
	}
	close(start)
	wg.Wait()

	if len(h.cfg.OpenAICompatibility) != 1 || len(h.cfg.OpenAICompatibility[0].APIKeyEntries) != 1 {
		t.Fatalf("expected exactly 1 persisted safe key, got %+v", h.cfg.OpenAICompatibility)
	}
	if got := h.cfg.OpenAICompatibility[0].APIKeyEntries[0].APIKey; got != safeKey {
		t.Fatalf("persisted key = %q, want %q", got[:6], safeKey[:6])
	}
}
