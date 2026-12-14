package cliproxy

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/agentlogin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

func TestSyncAgyHostOnceRegistersModelsAndRespectsExclusions(t *testing.T) {
	dir := t.TempDir()
	socket := filepath.Join(dir, agentlogin.SocketName)

	ln, errListen := net.Listen("unix", socket)
	if errListen != nil {
		t.Fatalf("listen unix socket: %v", errListen)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /agy/models", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"models": []agentlogin.ModelSpec{
				{ID: "gemini-4-neon", Name: "Gemini 4 Neon", Efforts: []string{"low", "medium", "high", "xhigh"}},
				{ID: "gemini-4-carbon", Name: "Gemini 4 Carbon", Efforts: []string{"low", "medium", "high"}},
				{ID: "gemini-3.8-flash", Name: "Gemini 3.8 Flash", Efforts: []string{"low"}},
			},
		})
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		GlobalModelRegistry().UnregisterClient(executor.AgyHostAuthID)
	})

	cfg := &config.Config{}
	cfg.OAuthExcludedModels = map[string][]string{
		"agy": {"*gemini-3.8-flash*"},
	}
	svc := &Service{
		cfg:         cfg,
		configPath:  filepath.Join(dir, "config.yaml"),
		coreManager: coreauth.NewManager(nil, nil, nil),
	}

	ids := svc.syncAgyHostOnce(context.Background(), socket, true)
	if len(ids) != 2 {
		t.Fatalf("registered ids = %v, want 2 models (neon + carbon)", ids)
	}

	if _, ok := svc.coreManager.Executor(executor.AgyHostProvider); !ok {
		t.Fatalf("expected %s executor to be registered", executor.AgyHostProvider)
	}
	auth, okAuth := svc.coreManager.GetByID(executor.AgyHostAuthID)
	if !okAuth || auth == nil || auth.Provider != executor.AgyHostProvider {
		t.Fatalf("expected runtime auth %s, got %+v", executor.AgyHostAuthID, auth)
	}

	providers := registry.GetGlobalRegistry().GetModelProviders("agy/gemini-4-neon")
	found := false
	for _, p := range providers {
		if p == executor.AgyHostProvider {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected agy/gemini-4-neon providers %v to include %s", providers, executor.AgyHostProvider)
	}
	if excl := registry.GetGlobalRegistry().GetModelProviders("agy/gemini-3.8-flash"); len(excl) != 0 {
		t.Fatalf("expected agy/gemini-3.8-flash to be excluded, got providers %v", excl)
	}
	info := registry.GetGlobalRegistry().GetModelInfo("agy/gemini-4-neon", executor.AgyHostProvider)
	if info == nil || !info.ExplicitInputModalities {
		t.Fatalf("expected agy/gemini-4-neon model info with explicit input modalities, got %+v", info)
	}
	wantModalities := map[string]bool{"text": false, "image": false, "audio": false, "video": false}
	for _, m := range info.SupportedInputModalities {
		if _, ok := wantModalities[m]; ok {
			wantModalities[m] = true
		}
	}
	for mod, seen := range wantModalities {
		if !seen {
			t.Fatalf("expected agy/gemini-4-neon SupportedInputModalities %v to include %q", info.SupportedInputModalities, mod)
		}
	}
}
