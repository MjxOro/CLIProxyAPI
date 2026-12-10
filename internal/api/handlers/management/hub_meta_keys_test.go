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

func callMetaKeyHandler(t *testing.T, handler gin.HandlerFunc, method, body, id string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(method, "/v8/management/credentials/meta-keys", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(ConfigV8ContextKey, true)
	if id != "" {
		c.Params = gin.Params{{Key: "id", Value: id}}
	}
	handler(c)
	return rec
}

func TestHubMetaKeysAddPersistAndRemove(t *testing.T) {
	configFile := writeTestConfigFile(t)
	h := &Handler{cfg: &config.Config{SDKConfig: config.SDKConfig{APIKeys: []string{"client-key"}}}, configFilePath: configFile}
	const key = "test-meta-muse-key-placeholder-0001"

	rec := callMetaKeyHandler(t, h.AddHubMetaKey, http.MethodPost, `{"key":"  `+key+`  "}`, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("add status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), key) {
		t.Fatalf("add response leaks the key: %s", rec.Body.String())
	}
	var added hubMetaKey
	if errDecode := json.Unmarshal(rec.Body.Bytes(), &added); errDecode != nil {
		t.Fatal(errDecode)
	}
	if added.ID != hubstats.KeyID(key) || added.Hint != hubstats.KeyHint(key) || added.BaseURL != "https://api.meta.ai/v1" {
		t.Fatalf("added = %+v", added)
	}

	// The saved v8 config must load back with the key as a Meta credential.
	loaded, errLoad := config.LoadConfig(configFile)
	if errLoad != nil {
		t.Fatal(errLoad)
	}
	if len(loaded.MetaKey) != 1 || loaded.MetaKey[0].APIKey != key || loaded.MetaKey[0].BaseURL != "https://api.meta.ai/v1" {
		t.Fatalf("reloaded meta keys = %+v", loaded.MetaKey)
	}
	if listed := hubMetaKeys(h.cfg.MetaKey); len(listed) != 1 || listed[0].ID != added.ID || strings.Contains(listed[0].Hint, key) {
		t.Fatalf("listed = %+v", listed)
	}

	if rec = callMetaKeyHandler(t, h.AddHubMetaKey, http.MethodPost, `{"key":"`+key+`"}`, ""); rec.Code != http.StatusConflict {
		t.Fatalf("duplicate status = %d", rec.Code)
	}
	for _, bad := range []string{"", "short", "test meta key with spaces", "dca:placeholder-token-000001"} {
		if rec = callMetaKeyHandler(t, h.AddHubMetaKey, http.MethodPost, `{"key":"`+bad+`"}`, ""); rec.Code != http.StatusBadRequest {
			t.Fatalf("key %q status = %d", bad, rec.Code)
		}
	}

	if rec = callMetaKeyHandler(t, h.DeleteHubMetaKey, http.MethodDelete, "", "0000000000000000"); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown id status = %d", rec.Code)
	}
	if rec = callMetaKeyHandler(t, h.DeleteHubMetaKey, http.MethodDelete, "", added.ID); rec.Code != http.StatusOK {
		t.Fatalf("remove status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(h.cfg.MetaKey) != 0 {
		t.Fatalf("meta keys after remove = %+v", h.cfg.MetaKey)
	}
	saved, _ := os.ReadFile(configFile)
	if strings.Contains(string(saved), key) {
		t.Fatalf("removed key still saved:\n%s", saved)
	}
}
