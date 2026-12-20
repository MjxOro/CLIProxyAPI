package management

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/hubstats"
)

func callFireworksKeyHandler(t *testing.T, handler gin.HandlerFunc, method, body, id string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(method, "/v8/management/credentials/fireworks-keys", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(ConfigV8ContextKey, true)
	if id != "" {
		c.Params = gin.Params{{Key: "id", Value: id}}
	}
	handler(c)
	return rec
}

func TestHubFireworksKeysAddPersistAndRemove(t *testing.T) {
	configFile := writeTestConfigFile(t)
	h := &Handler{cfg: &config.Config{SDKConfig: config.SDKConfig{APIKeys: []string{"client-key"}}}, configFilePath: configFile}
	const key = "fw_test-fireworks-api-key-placeholder-0001"

	rec := callFireworksKeyHandler(t, h.AddHubFireworksKey, http.MethodPost, `{"key":"  `+key+`  "}`, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("add status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), key) {
		t.Fatalf("add response leaks the key: %s", rec.Body.String())
	}
	var added hubFireworksKey
	if errDecode := json.Unmarshal(rec.Body.Bytes(), &added); errDecode != nil {
		t.Fatal(errDecode)
	}
	if added.ID != hubstats.KeyID(key) || added.Hint != hubstats.KeyHint(key) || added.BaseURL != hubFireworksDefaultURL {
		t.Fatalf("added = %+v", added)
	}

	// Saved v8 config must reload with the fireworks openai-compatibility provider, prefix, and prompt cache key enabled.
	loaded, errLoad := config.LoadConfig(configFile)
	if errLoad != nil {
		t.Fatal(errLoad)
	}
	if len(loaded.OpenAICompatibility) != 1 {
		t.Fatalf("reloaded openai-compatibility count = %d, want 1", len(loaded.OpenAICompatibility))
	}
	fw := loaded.OpenAICompatibility[0]
	if fw.Name != hubFireworksCompatName || fw.Prefix != hubFireworksDefaultPrefix || fw.BaseURL != hubFireworksDefaultURL || !fw.SupportPromptCacheKey {
		t.Fatalf("reloaded fireworks compat = %+v", fw)
	}
	if len(fw.APIKeyEntries) != 1 || fw.APIKeyEntries[0].APIKey != key {
		t.Fatalf("reloaded fireworks api-key-entries = %+v", fw.APIKeyEntries)
	}
	if listed := hubFireworksKeys(h.cfg.OpenAICompatibility); len(listed) != 1 || listed[0].ID != added.ID || strings.Contains(listed[0].Hint, key) {
		t.Fatalf("listed = %+v", listed)
	}

	if rec = callFireworksKeyHandler(t, h.AddHubFireworksKey, http.MethodPost, `{"key":"`+key+`"}`, ""); rec.Code != http.StatusConflict {
		t.Fatalf("duplicate status = %d", rec.Code)
	}
	for _, bad := range []string{"", "short", "test fireworks key with spaces"} {
		if rec = callFireworksKeyHandler(t, h.AddHubFireworksKey, http.MethodPost, `{"key":"`+bad+`"}`, ""); rec.Code != http.StatusBadRequest {
			t.Fatalf("key %q status = %d", bad, rec.Code)
		}
	}

	if rec = callFireworksKeyHandler(t, h.DeleteHubFireworksKey, http.MethodDelete, "", "0000000000000000"); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown id status = %d", rec.Code)
	}
	if rec = callFireworksKeyHandler(t, h.DeleteHubFireworksKey, http.MethodDelete, "", added.ID); rec.Code != http.StatusOK {
		t.Fatalf("remove status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(h.cfg.OpenAICompatibility) != 0 {
		t.Fatalf("openai-compatibility after removing last fireworks key = %+v, want empty", h.cfg.OpenAICompatibility)
	}
	saved, _ := os.ReadFile(configFile)
	if strings.Contains(string(saved), key) {
		t.Fatalf("removed key still saved:\n%s", saved)
	}
}
