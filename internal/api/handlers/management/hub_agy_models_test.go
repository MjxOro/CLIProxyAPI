package management

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/agentlogin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// serveFakeHelper answers /v1/models on the helper socket next to configFile.
func serveFakeHelper(t *testing.T, configFile string, models *string) {
	t.Helper()
	listener, errListen := net.Listen("unix", filepath.Join(filepath.Dir(configFile), agentlogin.SocketName))
	if errListen != nil {
		t.Fatal(errListen)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.URL.Query().Get("refresh") == "" {
			http.Error(w, "unexpected "+r.URL.String(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(*models))
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
}

func syncAgy(t *testing.T, h *Handler) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v8/management/credentials/agy-models", nil)
	c.Set(ConfigV8ContextKey, true)
	h.SyncAgyModels(c)
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return rec.Code, body
}

func TestSyncAgyModelsServesWhatAgyLists(t *testing.T) {
	configFile := writeTestConfigFile(t)
	h := &Handler{cfg: &config.Config{Port: 8317}, configFilePath: configFile}
	models := `{"data":[{"id":"gemini-4-hydrogen-high","name":"Gemini 4 Hydrogen (High)"},{"id":"gemini-4-hydrogen-low","name":"Gemini 4 Hydrogen (Low)"},{"id":"claude-sonnet-4-6","name":"Claude Sonnet 4.6"}]}`
	serveFakeHelper(t, configFile, &models)

	code, body := syncAgy(t, h)
	if code != http.StatusOK || body["added"] != float64(4) {
		t.Fatalf("first sync = %d %v", code, body)
	}
	entry := findAgyProvider(h.cfg)
	if entry == nil || entry.Prefix != "agy" || entry.BaseURL != "http://127.0.0.1:8317/agent-bridge/v1" || len(entry.APIKeyEntries) != 1 || entry.APIKeyEntries[0].ProxyURL != "direct" {
		t.Fatalf("created provider = %+v", entry)
	}
	aliases := map[string]string{}
	for _, model := range entry.Models {
		aliases[model.Alias] = model.Name
	}
	// Every listed id, plus the family name for the high effort level.
	if len(aliases) != 4 || aliases["gemini-4-hydrogen"] != "gemini-4-hydrogen-high" || aliases["gemini-4-hydrogen-low"] != "gemini-4-hydrogen-low" || aliases["claude-sonnet-4-6"] != "claude-sonnet-4-6" {
		t.Fatalf("models = %+v", entry.Models)
	}
	reloaded, errLoad := config.LoadConfig(configFile)
	if errLoad != nil || findAgyProvider(reloaded) == nil || len(findAgyProvider(reloaded).Models) != 4 {
		t.Fatalf("saved config does not reload the agy provider: %v", errLoad)
	}

	if code, body = syncAgy(t, h); code != http.StatusOK || body["added"] != float64(0) || body["removed"] != float64(0) {
		t.Fatalf("unchanged sync = %d %v", code, body)
	}

	// A plan upgrade adds Neon; Hydrogen Low is gone.
	models = `{"data":[{"id":"gemini-4-hydrogen-high","name":"Gemini 4 Hydrogen (High)"},{"id":"gemini-4-neon-high","name":"Gemini 4 Neon (High)"},{"id":"claude-sonnet-4-6","name":"Claude Sonnet 4.6"}]}`
	if code, body = syncAgy(t, h); code != http.StatusOK || body["added"] != float64(2) || body["removed"] != float64(1) {
		t.Fatalf("upgrade sync = %d %v", code, body)
	}
	if views := agyModelViews(findAgyProvider(h.cfg)); len(views) != 5 || views[0].ID != "agy/gemini-4-hydrogen-high" {
		t.Fatalf("views after upgrade = %+v", views)
	}

	models = `{"error":{"message":"agy models: exit status 1 (is agy signed in?)"}}`
	if code, body = syncAgy(t, h); code != http.StatusBadGateway {
		t.Fatalf("signed-out sync = %d %v", code, body)
	}
}
