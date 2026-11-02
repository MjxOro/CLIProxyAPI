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

func callMachineHandler(t *testing.T, handler gin.HandlerFunc, method, body, id string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(method, "/v8/management/access/machines", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(ConfigV8ContextKey, true)
	if id != "" {
		c.Params = gin.Params{{Key: "id", Value: id}}
	}
	handler(c)
	return rec
}

func TestMachineKeysCreateAndRevoke(t *testing.T) {
	configFile := writeTestConfigFile(t)
	h := &Handler{cfg: &config.Config{SDKConfig: config.SDKConfig{APIKeys: []string{"existing-client-key"}}}, configFilePath: configFile}

	rec := callMachineHandler(t, h.CreateMachineKey, http.MethodPost, `{"name":" Laptop "}`, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var created struct{ ID, Name, Hint, Key string }
	if errDecode := json.Unmarshal(rec.Body.Bytes(), &created); errDecode != nil {
		t.Fatal(errDecode)
	}
	if created.Name != "laptop" || !strings.HasPrefix(created.Key, "laptop-") || len(created.Key) != len("laptop-")+32 ||
		created.ID != hubstats.KeyID(created.Key) || created.Hint != hubstats.KeyHint(created.Key) {
		t.Fatalf("created = %+v", created)
	}
	if len(h.cfg.APIKeys) != 2 || h.cfg.APIKeys[1] != created.Key {
		t.Fatalf("api keys = %v", h.cfg.APIKeys)
	}
	saved, _ := os.ReadFile(configFile)
	if !strings.Contains(string(saved), created.Key) {
		t.Fatalf("saved config does not contain the new key:\n%s", saved)
	}

	if rec = callMachineHandler(t, h.CreateMachineKey, http.MethodPost, `{"name":"laptop"}`, ""); rec.Code != http.StatusConflict {
		t.Fatalf("duplicate name status = %d", rec.Code)
	}
	for _, name := range []string{"", "-laptop", "my laptop", strings.Repeat("a", 25)} {
		if rec = callMachineHandler(t, h.CreateMachineKey, http.MethodPost, `{"name":"`+name+`"}`, ""); rec.Code != http.StatusBadRequest {
			t.Fatalf("name %q status = %d", name, rec.Code)
		}
	}

	if rec = callMachineHandler(t, h.DeleteMachineKey, http.MethodDelete, "", "0000000000000000"); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown id status = %d", rec.Code)
	}
	if rec = callMachineHandler(t, h.DeleteMachineKey, http.MethodDelete, "", created.ID); rec.Code != http.StatusOK {
		t.Fatalf("revoke status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(h.cfg.APIKeys) != 1 || h.cfg.APIKeys[0] != "existing-client-key" {
		t.Fatalf("api keys after revoke = %v", h.cfg.APIKeys)
	}
	saved, _ = os.ReadFile(configFile)
	if strings.Contains(string(saved), created.Key) {
		t.Fatalf("revoked key still saved:\n%s", saved)
	}

	// Revoking the only remaining key would leave the proxy open to requests without a key.
	if rec = callMachineHandler(t, h.DeleteMachineKey, http.MethodDelete, "", hubstats.KeyID("existing-client-key")); rec.Code != http.StatusConflict {
		t.Fatalf("last key revoke status = %d", rec.Code)
	}
	if len(h.cfg.APIKeys) != 1 {
		t.Fatalf("api keys after refused revoke = %v", h.cfg.APIKeys)
	}
}

func TestHubMachinesListsConfiguredKeysWithActivity(t *testing.T) {
	seenKey, idleKey, revokedKey := "laptop-0123456789abcdef0123456789abcdef", "desktop-0123456789abcdef0123456789abcdef", "old-0123456789abcdef0123456789abcdef"
	seen := []hubstats.Client{
		{ID: hubstats.KeyID(revokedKey), Key: hubstats.KeyHint(revokedKey), Requests: 9},
		{ID: hubstats.KeyID(seenKey), Key: hubstats.KeyHint(seenKey), Requests: 3},
	}
	seen[1].LastSeen = seen[1].LastSeen.AddDate(2026, 0, 0)

	machines := hubMachines([]string{idleKey, seenKey}, seen)
	if len(machines) != 2 || machines[0].ID != hubstats.KeyID(seenKey) || machines[0].Requests != 3 ||
		machines[1].ID != hubstats.KeyID(idleKey) || machines[1].Requests != 0 {
		t.Fatalf("machines = %+v", machines)
	}
}
