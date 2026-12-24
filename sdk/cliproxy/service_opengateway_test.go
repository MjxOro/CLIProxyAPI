package cliproxy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func resetOpenGatewayTestState(t *testing.T) {
	t.Helper()
	origClient := openGatewayCatalogClient
	origSite := openGatewaySiteURLOverride
	origNow := openGatewayNow

	openGatewayCatalogMu.Lock()
	openGatewayCatalogCache = make(map[string]openGatewayCatalogCacheEntry)
	openGatewayCatalogMu.Unlock()

	t.Cleanup(func() {
		openGatewayCatalogClient = origClient
		openGatewaySiteURLOverride = origSite
		openGatewayNow = origNow
		openGatewayCatalogMu.Lock()
		openGatewayCatalogCache = make(map[string]openGatewayCatalogCacheEntry)
		openGatewayCatalogMu.Unlock()
	})
}

func TestFormatOpenGatewayDisplayNameAndVersionTag(t *testing.T) {
	displayCases := []struct {
		id      string
		version string
		want    string
	}{
		{"deepseek/deepseek-v4.1-flash-ultrafast", "1214", "DeepSeek V4.1 Flash 1214 Ultrafast"},
		{"deepseek/deepseek-v4.1-flash-eco", "1214", "DeepSeek V4.1 Flash 1214 Eco"},
		{"deepseek/deepseek-flash", "", "DeepSeek Flash"},
		{"deepseek/deepseek-v4-pro", "", "DeepSeek V4 Pro"},
		{"deepseek/deepseek-v4.1-flash-ultrafast", "0115", "DeepSeek V4.1 Flash 0115 Ultrafast"},
		{"deepseek/deepseek-v4.1-flash-1214-ultrafast", "1214", "DeepSeek V4.1 Flash 1214 Ultrafast"},
		{"deepseek/deepseek-r1", "0528", "DeepSeek R1 0528"},
	}
	for _, tc := range displayCases {
		if got := formatOpenGatewayDisplayName(tc.id, tc.version); got != tc.want {
			t.Errorf("formatOpenGatewayDisplayName(%q, %q) = %q, want %q", tc.id, tc.version, got, tc.want)
		}
	}

	aliasCases := []struct {
		id      string
		version string
		want    string
	}{
		{"deepseek/deepseek-v4.1-flash-ultrafast", "1214", "deepseek/deepseek-v4.1-flash-1214-ultrafast"},
		{"deepseek/deepseek-v4.1-flash-eco", "1214", "deepseek/deepseek-v4.1-flash-1214-eco"},
		{"deepseek/deepseek-v4-pro", "0315", "deepseek/deepseek-v4-pro-0315"},
		{"deepseek/deepseek-flash", "", ""},
		{"deepseek/deepseek-v4.1-flash-1214-ultrafast", "1214", ""},
	}
	for _, tc := range aliasCases {
		if got := applyOpenGatewayVersionTag(tc.id, tc.version); got != tc.want {
			t.Errorf("applyOpenGatewayVersionTag(%q, %q) = %q, want %q", tc.id, tc.version, got, tc.want)
		}
	}
}

func TestExtractOpenGatewayVersionBadges(t *testing.T) {
	html := `<div>
		<a href="/models/deepseek/deepseek-v4.1-flash-ultrafast">deepseek-v4.1-flash-ultrafast (1214)</a>
		<a href="/models/deepseek/deepseek-v4.1-flash-eco"><span class="truncate">deepseek-v4.1-flash-eco (1214)</span></a>
		<a href="/models/deepseek/deepseek-flash">deepseek-flash</a>
		<a href="/models/deepseek/deepseek-v4-pro">deepseek-v4-pro (beta)</a>
		<a href="/models/deepseek/deepseek-tee">deepseek-tee (TEE)</a>
	</div>`

	badges := extractOpenGatewayVersionBadges(html)
	if got := badges["deepseek/deepseek-v4.1-flash-ultrafast"]; got != "1214" {
		t.Fatalf("ultrafast badge = %q, want 1214", got)
	}
	if got := badges["deepseek/deepseek-v4.1-flash-eco"]; got != "1214" {
		t.Fatalf("eco badge = %q, want 1214", got)
	}
	if _, exists := badges["deepseek/deepseek-flash"]; exists {
		t.Fatalf("unexpected badge for deepseek-flash: %#v", badges)
	}
	if _, exists := badges["deepseek/deepseek-v4-pro"]; exists {
		t.Fatalf("expected non-numeric (beta) to be ignored: %#v", badges)
	}
	if _, exists := badges["deepseek/deepseek-tee"]; exists {
		t.Fatalf("expected non-numeric (TEE) to be ignored: %#v", badges)
	}
}

func TestOpenGatewayCatalogDiscoveryScopingAndDeprecated(t *testing.T) {
	resetOpenGatewayTestState(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"object": "list",
				"data": [
					{
						"id": "deepseek/deepseek-v4.1-flash-ultrafast",
						"created": 1700000000,
						"owned_by": "deepseek",
						"status": "active",
						"context_window": 1000000,
						"max_output_tokens": 65536,
						"modalities": {"input": ["text", "image"], "output": ["text"]},
						"pricing": {
							"prompt": "0.00000009",
							"completion": "0.00000036",
							"input_cache_read": "0.0000000018",
							"list": {
								"prompt": "0.0000003",
								"completion": "0.0000012",
								"input_cache_read": "0.000000006"
							}
						}
					},
					{
						"id": "deepseek/deepseek-v4.1-flash-eco",
						"created": 1700000000,
						"owned_by": "deepseek",
						"status": "active",
						"context_window": 1000000,
						"max_output_tokens": 65536,
						"modalities": {"input": ["text", "image"], "output": ["text"]},
						"pricing": {
							"prompt": "0.00000003",
							"completion": "0.00000012",
							"list": {
								"prompt": "0.0000003",
								"completion": "0.0000012",
								"input_cache_read": "0.000000006"
							}
						}
					},
					{
						"id": "deepseek/deepseek-flash",
						"created": 1700000000,
						"owned_by": "deepseek",
						"status": "active",
						"context_window": 1000000,
						"modalities": {"input": ["text", "image"], "output": ["text"]},
						"pricing": {
							"prompt": "0.00000015",
							"completion": "0.0000006",
							"input_cache_read": "0.000000003"
						}
					},
					{
						"id": "deepseek/deepseek-v4-pro",
						"created": 1700000000,
						"owned_by": "deepseek",
						"status": "active",
						"context_window": 1000000,
						"modalities": {"input": ["text"], "output": ["text"]},
						"pricing": {
							"prompt": "0.000001188",
							"completion": "0.000003564",
							"list": {
								"prompt": "0.00000132",
								"completion": "0.00000396",
								"input_cache_read": "0.000000044"
							}
						}
					},
					{
						"id": "deepseek/deepseek-v4-flash",
						"created": 1700000000,
						"owned_by": "deepseek",
						"status": "deprecated",
						"context_window": 1000000
					},
					{
						"id": "openai/gpt-5",
						"created": 1700000000,
						"owned_by": "openai",
						"status": "active",
						"context_window": 400000
					}
				]
			}`))
		case "/models":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`
				<a href="/models/deepseek/deepseek-v4.1-flash-ultrafast">deepseek-v4.1-flash-ultrafast (1214)</a>
				<a href="/models/deepseek/deepseek-v4.1-flash-eco">deepseek-v4.1-flash-eco (1214)</a>
				<a href="/models/deepseek/deepseek-flash">deepseek-flash</a>
				<a href="/models/deepseek/deepseek-v4-pro">deepseek-v4-pro</a>
			`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	openGatewayCatalogClient = srv.Client()

	compat := &config.OpenAICompatibility{
		Name:    "opengateway",
		BaseURL: srv.URL + "/v1",
		Models: []config.OpenAICompatibilityModel{
			{Name: "deepseek/deepseek-v4.1-flash-ultrafast", Alias: "deepseek/deepseek-v4.1-flash-ultrafast"},
			{Name: "deepseek/deepseek-v4-pro", Alias: "deepseek/deepseek-v4-pro"},
			{Name: "deepseek/deepseek-v4-flash", Alias: "deepseek/deepseek-v4-flash"},
			{Name: "deepseek/deepseek-flash", Alias: "deepseek/deepseek-flash"},
		},
	}

	models := buildOpenAICompatibilityConfigModels(compat)
	byID := make(map[string]*ModelInfo, len(models))
	for _, m := range models {
		byID[m.ID] = m
	}

	if _, exists := byID["openai/gpt-5"]; exists {
		t.Fatal("expected non-deepseek model openai/gpt-5 to be excluded by vendor prefix scope")
	}

	uf := byID["deepseek/deepseek-v4.1-flash-ultrafast"]
	if uf == nil || uf.Hidden {
		t.Fatalf("expected visible deepseek-v4.1-flash-ultrafast, got %+v", uf)
	}
	if uf.DisplayName != "DeepSeek V4.1 Flash 1214 Ultrafast" {
		t.Fatalf("ultrafast DisplayName = %q, want DeepSeek V4.1 Flash 1214 Ultrafast", uf.DisplayName)
	}
	if uf.DiscoveryMetadata == nil || uf.DiscoveryMetadata.Pricing == nil {
		t.Fatalf("expected DiscoveryMetadata with pricing on ultrafast")
	}
	if uf.DiscoveryMetadata.Pricing.Prompt != "0.0000003" || uf.DiscoveryMetadata.Pricing.Completion != "0.0000012" {
		t.Fatalf("expected list pricing (0.0000003/0.0000012), got %+v", uf.DiscoveryMetadata.Pricing)
	}
	if uf.DiscoveryMetadata.ContextWindow != 1000000 || uf.DiscoveryMetadata.MaxOutputTokens != 65536 {
		t.Fatalf("unexpected limits: %+v", uf.DiscoveryMetadata)
	}
	if len(uf.DiscoveryMetadata.InputModalities) != 2 || uf.DiscoveryMetadata.InputModalities[0] != "text" || uf.DiscoveryMetadata.InputModalities[1] != "image" {
		t.Fatalf("unexpected input modalities: %v", uf.DiscoveryMetadata.InputModalities)
	}

	eco := byID["deepseek/deepseek-v4.1-flash-eco"]
	if eco == nil || eco.Hidden {
		t.Fatalf("expected auto-discovered visible deepseek-v4.1-flash-eco, got %+v", eco)
	}
	if eco.DisplayName != "DeepSeek V4.1 Flash 1214 Eco" {
		t.Fatalf("eco DisplayName = %q, want DeepSeek V4.1 Flash 1214 Eco", eco.DisplayName)
	}

	ufAlias := byID["deepseek/deepseek-v4.1-flash-1214-ultrafast"]
	if ufAlias == nil || !ufAlias.Hidden || ufAlias.UpstreamModelID != "deepseek/deepseek-v4.1-flash-ultrafast" {
		t.Fatalf("expected hidden versioned alias for ultrafast, got %+v", ufAlias)
	}
	ecoAlias := byID["deepseek/deepseek-v4.1-flash-1214-eco"]
	if ecoAlias == nil || !ecoAlias.Hidden || ecoAlias.UpstreamModelID != "deepseek/deepseek-v4.1-flash-eco" {
		t.Fatalf("expected hidden versioned alias for eco, got %+v", ecoAlias)
	}

	dep := byID["deepseek/deepseek-v4-flash"]
	if dep == nil || !dep.Hidden {
		t.Fatalf("expected deprecated deepseek-v4-flash to be retained as hidden fallback route, got %+v", dep)
	}

	flash := byID["deepseek/deepseek-flash"]
	if flash == nil || flash.Hidden || flash.DisplayName != "DeepSeek Flash" {
		t.Fatalf("expected visible DeepSeek Flash, got %+v", flash)
	}
}

func TestOpenGatewayLiveRefreshVersionBumpAndContinuity(t *testing.T) {
	resetOpenGatewayTestState(t)

	var (
		mu      sync.Mutex
		version = "1214"
		addV42  = false
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		curVer := version
		includeV42 := addV42
		mu.Unlock()

		switch r.URL.Path {
		case "/v1/models":
			data := []map[string]any{
				{
					"id":                "deepseek/deepseek-v4.1-flash-ultrafast",
					"created":           1700000000,
					"owned_by":          "deepseek",
					"status":            "active",
					"context_window":    1000000,
					"max_output_tokens": 65536,
					"modalities":        map[string]any{"input": []string{"text", "image"}, "output": []string{"text"}},
					"pricing":           map[string]any{"list": map[string]any{"prompt": "0.0000003", "completion": "0.0000012"}},
				},
			}
			if includeV42 {
				data = append(data, map[string]any{
					"id":                "deepseek/deepseek-v4.2-flash",
					"created":           1700000100,
					"owned_by":          "deepseek",
					"status":            "active",
					"context_window":    1000000,
					"max_output_tokens": 65536,
				})
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
		case "/models":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<a href="/models/deepseek/deepseek-v4.1-flash-ultrafast">deepseek-v4.1-flash-ultrafast (` + curVer + `)</a>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	openGatewayCatalogClient = srv.Client()

	cfg := &config.Config{
		OpenAICompatibility: []config.OpenAICompatibility{
			{
				Name:    "opengateway",
				BaseURL: srv.URL + "/v1",
				APIKeyEntries: []config.OpenAICompatibilityAPIKey{
					{APIKey: "test-og-key"},
				},
				Models: []config.OpenAICompatibilityModel{
					{Name: "deepseek/deepseek-v4.1-flash-ultrafast", Alias: "deepseek/deepseek-v4.1-flash-ultrafast"},
				},
			},
		},
	}

	manager := coreauth.NewManager(nil, nil, nil)
	authID := "test-opengateway-live-refresh-auth"
	auth := &coreauth.Auth{
		ID:       authID,
		Provider: "opengateway",
		Status:   coreauth.StatusActive,
		Attributes: map[string]string{
			"source":                      coreauth.AuthSourceConfig,
			"compat_name":                 "opengateway",
			"provider_key":                "opengateway",
			"api_key":                     "test-og-key",
			"base_url":                    srv.URL + "/v1",
			coreauth.AttributeConfigIndex: "0",
		},
	}
	if _, errReg := manager.Register(coreauth.WithSkipPersist(context.Background()), auth); errReg != nil {
		t.Fatalf("register auth: %v", errReg)
	}
	t.Cleanup(func() {
		registry.GetGlobalRegistry().UnregisterClient(authID)
	})

	svc := &Service{
		cfg:         cfg,
		coreManager: manager,
	}
	// Initial registration (populates 1214).
	svc.refreshModelRegistrationForAuthWithContext(context.Background(), auth, nil)

	reg := registry.GetGlobalRegistry()
	info := reg.GetModelInfo("deepseek/deepseek-v4.1-flash-ultrafast", "opengateway")
	if info == nil || info.DisplayName != "DeepSeek V4.1 Flash 1214 Ultrafast" {
		t.Fatalf("initial DisplayName = %+v, want 1214", info)
	}
	if got := manager.ResolveExecutionModel(auth, "deepseek/deepseek-v4.1-flash-1214-ultrafast"); got != "deepseek/deepseek-v4.1-flash-ultrafast" {
		t.Fatalf("ResolveExecutionModel(1214) = %q, want unversioned upstream", got)
	}

	// No-op sync should return false.
	if svc.syncOpenGatewayOnce(context.Background()) {
		t.Fatal("expected no-op sync when upstream unchanged")
	}

	// Bump upstream badge 1214 -> 0115 and add a new model.
	mu.Lock()
	version = "0115"
	addV42 = true
	mu.Unlock()

	if !svc.syncOpenGatewayOnce(context.Background()) {
		t.Fatal("expected syncOpenGatewayOnce to report update after version bump")
	}

	updated := reg.GetModelInfo("deepseek/deepseek-v4.1-flash-ultrafast", "opengateway")
	if updated == nil || updated.DisplayName != "DeepSeek V4.1 Flash 0115 Ultrafast" {
		t.Fatalf("updated DisplayName = %+v, want 0115", updated)
	}
	if reg.GetModelInfo("deepseek/deepseek-v4.2-flash", "opengateway") == nil {
		t.Fatal("expected newly discovered deepseek/deepseek-v4.2-flash in registry")
	}
	// Both new 0115 alias and historical 1214 alias must remain routable (hidden).
	if got := reg.ResolveClientUpstreamModel(authID, "deepseek/deepseek-v4.1-flash-0115-ultrafast"); got != "deepseek/deepseek-v4.1-flash-ultrafast" {
		t.Fatalf("0115 alias upstream = %q, want ultrafast", got)
	}
	if got := reg.ResolveClientUpstreamModel(authID, "deepseek/deepseek-v4.1-flash-1214-ultrafast"); got != "deepseek/deepseek-v4.1-flash-ultrafast" {
		t.Fatalf("historical 1214 alias upstream = %q, want ultrafast", got)
	}
	// Ensure hidden aliases are omitted from /v1/models listing.
	for _, m := range reg.GetAvailableModels("openai") {
		if id, _ := m["id"].(string); id == "deepseek/deepseek-v4.1-flash-0115-ultrafast" || id == "deepseek/deepseek-v4.1-flash-1214-ultrafast" {
			t.Fatalf("hidden versioned alias %q leaked into GetAvailableModels", id)
		}
	}

	// Second call with no further upstream change returns false.
	if svc.syncOpenGatewayOnce(context.Background()) {
		t.Fatal("expected second sync with no changes to return false")
	}
}

func TestOpenGatewayFallbackOnUpstreamErrors(t *testing.T) {
	resetOpenGatewayTestState(t)

	var (
		failJSON atomic.Bool
		failHTML atomic.Bool
	)
	failJSON.Store(true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			if failJSON.Load() {
				http.Error(w, "upstream down", http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"deepseek/deepseek-v4.1-flash-ultrafast","status":"active","context_window":1000000}]}`))
		case "/models":
			if failHTML.Load() {
				http.Error(w, "web down", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<a href="/models/deepseek/deepseek-v4.1-flash-ultrafast">deepseek-v4.1-flash-ultrafast (1214)</a>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	openGatewayCatalogClient = srv.Client()

	compat := &config.OpenAICompatibility{
		Name:    "opengateway",
		BaseURL: srv.URL + "/v1",
		Models: []config.OpenAICompatibilityModel{
			{Name: "deepseek/deepseek-v4.1-flash-ultrafast", Alias: "deepseek/deepseek-v4.1-flash-ultrafast"},
		},
	}

	// 1. Startup failure falls back to static models untouched.
	models := buildOpenAICompatibilityConfigModels(compat)
	if len(models) != 1 || models[0].ID != "deepseek/deepseek-v4.1-flash-ultrafast" || models[0].Hidden {
		t.Fatalf("expected visible static fallback on startup error, got %+v", models)
	}

	// 2. Subsequent healthy fetch populates 1214 badge.
	failJSON.Store(false)
	models, _, fetched := fetchOpenGatewayModels(context.Background(), compat, buildOpenAICompatibilityStaticModels(compat), true)
	if !fetched || len(models) < 1 || models[0].DisplayName != "DeepSeek V4.1 Flash 1214 Ultrafast" {
		t.Fatalf("expected 1214 badge after recovery, got %+v", models)
	}

	// 3. Transient HTML failure retains previous 1214 badge.
	failHTML.Store(true)
	models, _, fetched = fetchOpenGatewayModels(context.Background(), compat, buildOpenAICompatibilityStaticModels(compat), true)
	if !fetched || models[0].DisplayName != "DeepSeek V4.1 Flash 1214 Ultrafast" {
		t.Fatalf("expected retained 1214 badge on HTML error, got %+v", models)
	}

	// 4. Transient JSON failure retains previous cached catalog.
	failJSON.Store(true)
	models, _, fetched = fetchOpenGatewayModels(context.Background(), compat, buildOpenAICompatibilityStaticModels(compat), true)
	if fetched || len(models) == 0 || models[0].DisplayName != "DeepSeek V4.1 Flash 1214 Ultrafast" {
		t.Fatalf("expected cached catalog preserved on JSON outage, got fetched=%v models=%+v", fetched, models)
	}
}

func TestOpenGatewayCacheTTLWithMockClock(t *testing.T) {
	resetOpenGatewayTestState(t)

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"deepseek/deepseek-flash","status":"active"}]}`))
		case "/models":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<a href="/models/deepseek/deepseek-flash">deepseek-flash</a>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	openGatewayCatalogClient = srv.Client()

	current := time.Date(2026, 12, 14, 16, 0, 0, 0, time.UTC)
	openGatewayNow = func() time.Time { return current }

	compat := &config.OpenAICompatibility{
		Name:    "opengateway",
		BaseURL: srv.URL + "/v1",
		Models: []config.OpenAICompatibilityModel{
			{Name: "deepseek/deepseek-flash", Alias: "deepseek/deepseek-flash"},
		},
	}

	_ = buildOpenAICompatibilityConfigModels(compat)
	if got := hits.Load(); got != 1 {
		t.Fatalf("initial hits = %d, want 1", got)
	}

	// Within 30m TTL: cached, no second fetch.
	current = current.Add(15 * time.Minute)
	_ = buildOpenAICompatibilityConfigModels(compat)
	if got := hits.Load(); got != 1 {
		t.Fatalf("cached hits = %d, want 1", got)
	}

	// Past 30m TTL: refetches.
	current = current.Add(16 * time.Minute)
	_ = buildOpenAICompatibilityConfigModels(compat)
	if got := hits.Load(); got != 2 {
		t.Fatalf("post-TTL hits = %d, want 2", got)
	}
}

func TestOpenGatewayModelsJSONRetriesUnauthenticatedOnAuthOrBillingStatus(t *testing.T) {
	statuses := []int{http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden}
	for _, rejectStatus := range statuses {
		t.Run(http.StatusText(rejectStatus), func(t *testing.T) {
			resetOpenGatewayTestState(t)

			var (
				authHits   atomic.Int32
				unauthHits atomic.Int32
			)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/models":
					if r.Header.Get("Authorization") != "" {
						authHits.Add(1)
						http.Error(w, `{"error":{"code":"insufficient_balance"}}`, rejectStatus)
						return
					}
					unauthHits.Add(1)
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{
						"object": "list",
						"data": [
							{"id": "deepseek/deepseek-v4.1-flash-ultrafast", "status": "active", "context_window": 1000000},
							{"id": "deepseek/deepseek-v4.1-flash-eco", "status": "active", "context_window": 1000000}
						]
					}`))
				case "/models":
					w.Header().Set("Content-Type", "text/html")
					_, _ = w.Write([]byte(`
						<a href="/models/deepseek/deepseek-v4.1-flash-ultrafast">deepseek-v4.1-flash-ultrafast (1214)</a>
						<a href="/models/deepseek/deepseek-v4.1-flash-eco">deepseek-v4.1-flash-eco (1214)</a>
					`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			openGatewayCatalogClient = srv.Client()

			compat := &config.OpenAICompatibility{
				Name:    "opengateway",
				BaseURL: srv.URL + "/v1",
				APIKeyEntries: []config.OpenAICompatibilityAPIKey{
					{APIKey: "suspended-og-key"},
				},
				Models: []config.OpenAICompatibilityModel{
					{Name: "deepseek/deepseek-v4.1-flash-ultrafast", Alias: "deepseek/deepseek-v4.1-flash-ultrafast"},
				},
			}

			models := buildOpenAICompatibilityConfigModels(compat)
			if got := authHits.Load(); got != 1 {
				t.Fatalf("authHits = %d, want 1", got)
			}
			if got := unauthHits.Load(); got != 1 {
				t.Fatalf("unauthHits = %d, want 1", got)
			}

			byID := make(map[string]*ModelInfo, len(models))
			for _, m := range models {
				byID[m.ID] = m
			}
			eco := byID["deepseek/deepseek-v4.1-flash-eco"]
			if eco == nil || eco.Hidden || eco.DisplayName != "DeepSeek V4.1 Flash 1214 Eco" {
				t.Fatalf("expected auto-discovered visible deepseek-v4.1-flash-eco via unauth fallback, got %+v", eco)
			}
		})
	}
}

func TestOpenGatewayModelsJSONDoesNotRetryUnauthenticatedOnServerError(t *testing.T) {
	resetOpenGatewayTestState(t)

	var (
		authHits   atomic.Int32
		unauthHits atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			if r.Header.Get("Authorization") != "" {
				authHits.Add(1)
				http.Error(w, "bad gateway", http.StatusBadGateway)
				return
			}
			unauthHits.Add(1)
			http.Error(w, "should not be called", http.StatusInternalServerError)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	openGatewayCatalogClient = srv.Client()

	compat := &config.OpenAICompatibility{
		Name:    "opengateway",
		BaseURL: srv.URL + "/v1",
		APIKeyEntries: []config.OpenAICompatibilityAPIKey{
			{APIKey: "og-key"},
		},
		Models: []config.OpenAICompatibilityModel{
			{Name: "deepseek/deepseek-v4.1-flash-ultrafast", Alias: "deepseek/deepseek-v4.1-flash-ultrafast"},
		},
	}

	models := buildOpenAICompatibilityConfigModels(compat)
	if got := authHits.Load(); got != 1 {
		t.Fatalf("authHits = %d, want 1", got)
	}
	if got := unauthHits.Load(); got != 0 {
		t.Fatalf("unauthHits = %d, want 0", got)
	}
	if len(models) != 1 || models[0].ID != "deepseek/deepseek-v4.1-flash-ultrafast" {
		t.Fatalf("expected static fallback on 502, got %+v", models)
	}
}
