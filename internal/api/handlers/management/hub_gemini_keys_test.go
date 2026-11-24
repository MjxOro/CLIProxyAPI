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

func callGeminiKeyHandler(t *testing.T, handler gin.HandlerFunc, method, body, id string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(method, "/v8/management/credentials/gemini-keys", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(ConfigV8ContextKey, true)
	if id != "" {
		c.Params = gin.Params{{Key: "id", Value: id}}
	}
	handler(c)
	return rec
}

func TestHubGeminiKeysAddPersistAndRemove(t *testing.T) {
	configFile := writeTestConfigFile(t)
	h := &Handler{cfg: &config.Config{SDKConfig: config.SDKConfig{APIKeys: []string{"client-key"}}}, configFilePath: configFile}
	const key = "AIzaSyTestGeminiKey0123456789abcdefghij"

	rec := callGeminiKeyHandler(t, h.AddHubGeminiKey, http.MethodPost, `{"key":"  `+key+`  "}`, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("add status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), key) {
		t.Fatalf("add response leaks the key: %s", rec.Body.String())
	}
	var added hubGeminiKey
	if errDecode := json.Unmarshal(rec.Body.Bytes(), &added); errDecode != nil {
		t.Fatal(errDecode)
	}
	if added.ID != hubstats.KeyID(key) || added.Hint != hubstats.KeyHint(key) {
		t.Fatalf("added = %+v", added)
	}

	// The saved v8 config must load back with the key as a Gemini credential.
	loaded, errLoad := config.LoadConfig(configFile)
	if errLoad != nil {
		t.Fatal(errLoad)
	}
	if len(loaded.GeminiKey) != 1 || loaded.GeminiKey[0].APIKey != key {
		t.Fatalf("reloaded gemini keys = %+v", loaded.GeminiKey)
	}
	if listed := hubGeminiKeys(h.cfg.GeminiKey); len(listed) != 1 || listed[0].ID != added.ID || strings.Contains(listed[0].Hint, key) {
		t.Fatalf("listed = %+v", listed)
	}

	if rec = callGeminiKeyHandler(t, h.AddHubGeminiKey, http.MethodPost, `{"key":"`+key+`"}`, ""); rec.Code != http.StatusConflict {
		t.Fatalf("duplicate status = %d", rec.Code)
	}
	for _, bad := range []string{"", "short", "AIzaSy with spaces inside the key"} {
		if rec = callGeminiKeyHandler(t, h.AddHubGeminiKey, http.MethodPost, `{"key":"`+bad+`"}`, ""); rec.Code != http.StatusBadRequest {
			t.Fatalf("key %q status = %d", bad, rec.Code)
		}
	}

	if rec = callGeminiKeyHandler(t, h.DeleteHubGeminiKey, http.MethodDelete, "", "0000000000000000"); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown id status = %d", rec.Code)
	}
	if rec = callGeminiKeyHandler(t, h.DeleteHubGeminiKey, http.MethodDelete, "", added.ID); rec.Code != http.StatusOK {
		t.Fatalf("remove status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(h.cfg.GeminiKey) != 0 {
		t.Fatalf("gemini keys after remove = %+v", h.cfg.GeminiKey)
	}
	saved, _ := os.ReadFile(configFile)
	if strings.Contains(string(saved), key) {
		t.Fatalf("removed key still saved:\n%s", saved)
	}
}
