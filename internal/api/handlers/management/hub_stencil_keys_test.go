package management

import (
	"context"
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

func callStencilKeyHandler(t *testing.T, handler gin.HandlerFunc, method, body, id string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(method, "/v8/management/credentials/stencil-keys", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(ConfigV8ContextKey, true)
	if id != "" {
		c.Params = gin.Params{{Key: "id", Value: id}}
	}
	handler(c)
	return rec
}

func TestHubStencilKeysAddPersistAndRemove(t *testing.T) {
	configFile := writeTestConfigFile(t)
	h := &Handler{cfg: &config.Config{SDKConfig: config.SDKConfig{APIKeys: []string{"client-key"}}}, configFilePath: configFile}
	const key = "sk-omp-test-placeholder-0001"

	rec := callStencilKeyHandler(t, h.AddHubStencilKey, http.MethodPost, `{"key":"  `+key+`  "}`, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("add status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), key) {
		t.Fatalf("add response leaks the key: %s", rec.Body.String())
	}
	var added hubStencilKey
	if errDecode := json.Unmarshal(rec.Body.Bytes(), &added); errDecode != nil {
		t.Fatal(errDecode)
	}
	if added.ID != hubstats.KeyID(key) || added.Hint != hubstats.KeyHint(key) || added.BaseURL != hubStencilDefaultURL {
		t.Fatalf("added = %+v", added)
	}

	loaded, errLoad := config.LoadConfig(configFile)
	if errLoad != nil {
		t.Fatal(errLoad)
	}
	if len(loaded.OpenAICompatibility) != 1 {
		t.Fatalf("reloaded openai-compatibility count = %d, want 1", len(loaded.OpenAICompatibility))
	}
	st := loaded.OpenAICompatibility[0]
	if st.Name != hubStencilCompatName || st.Prefix != hubStencilDefaultPrefix || st.BaseURL != hubStencilDefaultURL || !st.SupportPromptCacheKey {
		t.Fatalf("reloaded stencil compat = %+v", st)
	}
	if len(st.APIKeyEntries) != 1 || st.APIKeyEntries[0].APIKey != key {
		t.Fatalf("reloaded stencil api-key-entries = %+v", st.APIKeyEntries)
	}
	if listed := hubStencilKeys(h.cfg.OpenAICompatibility); len(listed) != 1 || listed[0].ID != added.ID || strings.Contains(listed[0].Hint, key) {
		t.Fatalf("listed = %+v", listed)
	}

	if rec = callStencilKeyHandler(t, h.AddHubStencilKey, http.MethodPost, `{"key":"`+key+`"}`, ""); rec.Code != http.StatusConflict {
		t.Fatalf("duplicate status = %d", rec.Code)
	}
	for _, bad := range []string{"", "short", "test stencil key with spaces"} {
		if rec = callStencilKeyHandler(t, h.AddHubStencilKey, http.MethodPost, `{"key":"`+bad+`"}`, ""); rec.Code != http.StatusBadRequest {
			t.Fatalf("key %q status = %d", bad, rec.Code)
		}
	}

	if rec = callStencilKeyHandler(t, h.DeleteHubStencilKey, http.MethodDelete, "", "0000000000000000"); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown id status = %d", rec.Code)
	}
	if rec = callStencilKeyHandler(t, h.DeleteHubStencilKey, http.MethodDelete, "", added.ID); rec.Code != http.StatusOK {
		t.Fatalf("remove status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(h.cfg.OpenAICompatibility) != 0 {
		t.Fatalf("openai-compatibility after removing last stencil key = %+v, want empty", h.cfg.OpenAICompatibility)
	}
	saved, _ := os.ReadFile(configFile)
	if strings.Contains(string(saved), key) {
		t.Fatalf("removed key still saved:\n%s", saved)
	}
}

func TestHubStencilUsageURL(t *testing.T) {
	tests := map[string]string{
		"":                               "https://cloud.stencil.so/v1/usage",
		"https://cloud.stencil.so":       "https://cloud.stencil.so/v1/usage",
		"https://cloud.stencil.so/v1":    "https://cloud.stencil.so/v1/usage",
		"https://cloud.stencil.so/v1/":   "https://cloud.stencil.so/v1/usage",
		"https://example.test/custom/v1": "https://example.test/custom/v1/usage",
	}
	for base, want := range tests {
		if got := hubStencilUsageURL(base); got != want {
			t.Errorf("hubStencilUsageURL(%q) = %q, want %q", base, got, want)
		}
	}
}

func TestParseHubStencilUsageWindowsAndPlan(t *testing.T) {
	body := []byte(`{
		"windows": {
			"rolling5h": {"usedFraction": 0.42, "resetsAt": 1800000000, "state": "ok"},
			"weekly7d":  {"usedFraction": 1.0, "resetsAt": 1800100000, "state": "exhausted"}
		},
		"plan": {"name": "OMP Pass", "status": "active"}
	}`)
	got, err := parseHubStencilUsage(body, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.PlanName != "OMP Pass" || got.PlanStatus != "active" || got.PlanExempt {
		t.Fatalf("plan = %+v", got)
	}
	if len(got.Windows) != 2 {
		t.Fatalf("windows = %+v, want 2", got.Windows)
	}
	short, weekly := got.Windows[0], got.Windows[1]
	if short.Name != "5h" || short.Weekly || short.Exhausted || short.UsedPercent == nil || *short.UsedPercent != 42 {
		t.Fatalf("short window = %+v", short)
	}
	if short.ResetsAt == nil || short.ResetsAt.Unix() != 1800000000 {
		t.Fatalf("short reset = %v", short.ResetsAt)
	}
	if weekly.Name != "7d" || !weekly.Weekly || !weekly.Exhausted || weekly.UsedPercent == nil || *weekly.UsedPercent != 100 {
		t.Fatalf("weekly window = %+v", weekly)
	}
}

func TestParseHubStencilUsageFallbackToHeaders(t *testing.T) {
	header := http.Header{}
	header.Set("stencil-limit-5h-used", "0.25")
	header.Set("stencil-limit-5h-reset", "1800000000")
	header.Set("stencil-limit-7d-used", "0.9")
	header.Set("stencil-limit-7d-reset", "2026-12-26T00:00:00Z")
	got, err := parseHubStencilUsage([]byte(`{"plan":{"name":"OMP Pass","status":"active","exempt":true}}`), header)
	if err != nil {
		t.Fatal(err)
	}
	if !got.PlanExempt {
		t.Fatal("plan exempt not parsed")
	}
	if len(got.Windows) != 2 {
		t.Fatalf("windows = %+v, want 2", got.Windows)
	}
	if got.Windows[0].Name != "5h" || got.Windows[0].UsedPercent == nil || *got.Windows[0].UsedPercent != 25 {
		t.Fatalf("5h window = %+v", got.Windows[0])
	}
	if got.Windows[1].Name != "7d" || !got.Windows[1].Weekly || got.Windows[1].UsedPercent == nil || *got.Windows[1].UsedPercent != 90 {
		t.Fatalf("7d window = %+v", got.Windows[1])
	}
	if got.Windows[1].ResetsAt == nil || got.Windows[1].ResetsAt.Year() != 2026 {
		t.Fatalf("7d reset = %v", got.Windows[1].ResetsAt)
	}
}

func TestFetchHubStencilUsageRequestAndStatus(t *testing.T) {
	var gotPath, gotAuth, gotClient string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotClient = r.Header.Get("X-Stencil-Client")
		if r.Header.Get("Authorization") == "Bearer rejected" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"windows":{"rolling5h":{"usedFraction":0.5,"resetsAt":1800000000,"state":"ok"},"weekly7d":{"usedFraction":1,"resetsAt":1800100000,"state":"exhausted"}},"plan":{"name":"OMP Pass","status":"active"}}`))
	}))
	defer server.Close()

	got := fetchHubStencilUsage(context.Background(), server.URL+"/v1", "sk-omp-test")
	if gotPath != "/v1/usage" || gotAuth != "Bearer sk-omp-test" || gotClient != "omp" {
		t.Fatalf("request = path %q auth %q client %q", gotPath, gotAuth, gotClient)
	}
	if got.Health != hubHealthLimited || got.HealthDetail == "" || len(got.Windows) != 2 {
		t.Fatalf("result = %+v", got)
	}
	if got.PlanName != "OMP Pass" || got.PlanStatus != "active" {
		t.Fatalf("plan = %+v", got)
	}

	rejected := fetchHubStencilUsage(context.Background(), server.URL+"/v1", "rejected")
	if rejected.Health != hubHealthSignIn || rejected.HealthDetail != hubStencilUsageRejectedMsg {
		t.Fatalf("rejected = %+v", rejected)
	}
}
