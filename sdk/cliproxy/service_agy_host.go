package cliproxy

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/agentlogin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
	log "github.com/sirupsen/logrus"
)

const (
	agyHostRefreshInterval = 2 * time.Minute
	agyHostStartupTimeout  = 5 * time.Second
	agyHostPollTimeout     = 10 * time.Second
)

func (s *Service) agyHostSocketPath() string {
	if s == nil || strings.TrimSpace(s.configPath) == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(s.configPath), agentlogin.SocketName)
}

// startAgyHost connects the hub's /v1/messages and /v1/chat/completions model router to the
// host-side cliproxy-agent-login persistent session service (/agy/sessions) when agent-login.sock
// is present next to the hub config. It performs one quick synchronous sync before plugin
// arbitration so native agy-host claims agy/<model> cleanly, then refreshes periodically.
func (s *Service) startAgyHost(ctx context.Context, dir string) func() {
	if s == nil || s.coreManager == nil || strings.TrimSpace(dir) == "" {
		return nil
	}
	socket := filepath.Join(dir, agentlogin.SocketName)
	initCtx, initCancel := context.WithTimeout(ctx, agyHostStartupTimeout)
	lastIDs := s.syncAgyHostOnce(initCtx, socket, false)
	initCancel()

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(agyHostRefreshInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				pollCtx, pollCancel := context.WithTimeout(ctx, agyHostPollTimeout)
				nextIDs := s.syncAgyHostOnce(pollCtx, socket, true)
				pollCancel()
				if !reflect.DeepEqual(lastIDs, nextIDs) {
					lastIDs = nextIDs
					s.configRuntimeMu.Lock()
					s.syncPluginModelRuntime(ctx)
					s.configRuntimeMu.Unlock()
				}
			}
		}
	}()

	return func() {
		close(stop)
		<-done
	}
}

func (s *Service) syncAgyHostOnce(ctx context.Context, socket string, refreshScheduler bool) []string {
	if s == nil || s.coreManager == nil || strings.TrimSpace(socket) == "" {
		return nil
	}
	cfg := s.currentConfig()
	models := s.fetchAgyHostRegistryModels(ctx, cfg, socket)
	if len(models) == 0 {
		if _, exists := s.coreManager.GetByID(executor.AgyHostAuthID); exists {
			GlobalModelRegistry().UnregisterClient(executor.AgyHostAuthID)
			s.coreManager.Remove(coreauth.WithSkipPersist(ctx), executor.AgyHostAuthID)
			if refreshScheduler {
				s.coreManager.RefreshSchedulerAll()
			}
		}
		return nil
	}

	s.ensureAgyHostExecutor(cfg, socket)

	now := time.Now().UTC()
	auth := &coreauth.Auth{
		ID:       executor.AgyHostAuthID,
		Provider: executor.AgyHostProvider,
		Label:    "Google (agy)",
		Status:   coreauth.StatusActive,
		Attributes: map[string]string{
			"socket_path": socket,
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	regCtx := coreauth.WithSkipPersist(ctx)
	if existing, ok := s.coreManager.GetByID(auth.ID); ok && existing != nil {
		auth.CreatedAt = existing.CreatedAt
		if _, errUpdate := s.coreManager.Update(regCtx, auth); errUpdate != nil {
			log.Debugf("agy host: update runtime auth: %v", errUpdate)
		}
	} else {
		if _, errReg := s.coreManager.Register(regCtx, auth); errReg != nil {
			log.Warnf("agy host: register runtime auth: %v", errReg)
			return nil
		}
	}

	GlobalModelRegistry().RegisterClient(executor.AgyHostAuthID, executor.AgyHostProvider, models)
	if refreshScheduler {
		s.coreManager.RefreshSchedulerAll()
	}

	ids := make([]string, 0, len(models))
	for _, m := range models {
		if m != nil && m.ID != "" {
			ids = append(ids, m.ID)
		}
	}
	return ids
}

func (s *Service) ensureAgyHostExecutor(cfg *config.Config, socket string) {
	if s == nil || s.coreManager == nil {
		return
	}
	if existing, ok := s.coreManager.Executor(executor.AgyHostProvider); ok {
		if agyExec, isAgy := existing.(*executor.AgySessionExecutor); isAgy && agyExec != nil {
			agyExec.SetConfig(cfg)
			return
		}
	}
	s.coreManager.RegisterExecutor(executor.NewAgySessionExecutor(cfg, socket))
}

func (s *Service) fetchAgyHostRegistryModels(ctx context.Context, cfg *config.Config, socket string) []*ModelInfo {
	if strings.TrimSpace(socket) == "" {
		return nil
	}
	if _, errStat := os.Stat(socket); errStat != nil {
		return nil
	}
	specs, errFetch := fetchAgyHostModelSpecs(ctx, socket)
	if errFetch != nil || len(specs) == 0 {
		if errFetch != nil {
			log.Debugf("agy host: list models from %s: %v", socket, errFetch)
		}
		return nil
	}

	now := time.Now().Unix()
	models := make([]*ModelInfo, 0, len(specs))
	for _, spec := range specs {
		id := strings.TrimSpace(spec.ID)
		if id == "" {
			continue
		}
		if !strings.HasPrefix(strings.ToLower(id), "agy/") {
			id = "agy/" + id
		}
		displayName := strings.TrimSpace(spec.Name)
		if displayName == "" {
			displayName = spec.ID
		}
		info := &ModelInfo{
			ID:                       id,
			Object:                   "model",
			Created:                  now,
			OwnedBy:                  executor.AgyHostProvider,
			Type:                     executor.AgyHostProvider,
			DisplayName:              displayName,
			SupportedInputModalities: []string{"text", "image", "audio", "video"},
			ExplicitInputModalities:  true,
		}
		if len(spec.Efforts) > 0 {
			levels := append([]string(nil), spec.Efforts...)
			info.Thinking = &registry.ThinkingSupport{
				Levels: levels,
			}
			info.ExplicitThinking = true
		}
		models = append(models, info)
	}

	excluded := agyHostExcludedModels(cfg)
	if len(excluded) > 0 {
		models = applyExcludedModels(models, excluded)
	}
	return models
}

func agyHostExcludedModels(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	var out []string
	out = append(out, oauthExcludedModelsForConfig(cfg, "agy", "")...)
	out = append(out, oauthExcludedModelsForConfig(cfg, executor.AgyHostProvider, "")...)
	return out
}

func fetchAgyHostModelSpecs(ctx context.Context, socket string) ([]agentlogin.ModelSpec, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	req, errReq := http.NewRequestWithContext(ctx, http.MethodGet, "http://agent-login/agy/models", nil)
	if errReq != nil {
		return nil, errReq
	}
	resp, errDo := agentlogin.Client(socket).Do(req)
	if errDo != nil {
		return nil, errDo
	}
	defer func() {
		if errClose := resp.Body.Close(); errClose != nil {
			log.Debugf("agy host: close models response: %v", errClose)
		}
	}()
	if resp.StatusCode != http.StatusOK {
		return nil, nil
	}
	var body struct {
		Models []agentlogin.ModelSpec `json:"models"`
	}
	if errDecode := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 1<<20)).Decode(&body); errDecode != nil {
		return nil, errDecode
	}
	return body.Models, nil
}
