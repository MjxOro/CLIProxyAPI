package executor

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

const stencilCloudOrigin = "https://cloud.stencil.so"

// StencilExecutor routes OMP Pass (Stencil Cloud) models to the vendor-native executor
// that speaks each model's wire protocol: anthropic/* → Claude Messages, openai/* →
// OpenAI Responses, everything else → OpenAI chat completions.
type StencilExecutor struct {
	provider string
	cfg      *config.Config
	claude   *ClaudeExecutor
	codex    *CodexExecutor
	compat   *OpenAICompatExecutor
}

// NewStencilExecutor creates an executor for the Stencil Cloud compatibility provider.
func NewStencilExecutor(providerKey string, cfg *config.Config) *StencilExecutor {
	providerKey = strings.ToLower(strings.TrimSpace(providerKey))
	if providerKey == "" {
		providerKey = "stencil"
	}
	claudeCfg := cfg
	codexCfg := cfg
	if cfg != nil {
		clone := *cfg
		clone.DisableImageGeneration = config.DisableImageGenerationAll
		codexCfg = &clone
	}
	claude := NewClaudeExecutor(claudeCfg)
	claude.requestLogProvider = providerKey
	return &StencilExecutor{
		provider: providerKey,
		cfg:      cfg,
		claude:   claude,
		codex:    NewCodexExecutor(codexCfg),
		compat:   NewOpenAICompatExecutor(providerKey, cfg),
	}
}

func (e *StencilExecutor) Identifier() string { return e.provider }

func (e *StencilExecutor) UsesConfig(cfg *config.Config) bool {
	return e != nil && e.cfg == cfg
}

func stencilOrigin(baseURL string) string {
	origin := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	origin = strings.TrimSuffix(origin, "/v1")
	origin = strings.TrimRight(origin, "/")
	if origin == "" {
		return stencilCloudOrigin
	}
	return origin
}

func stencilAPIKey(auth *cliproxyauth.Auth) string {
	if auth == nil {
		return ""
	}
	if auth.Attributes != nil {
		if key := strings.TrimSpace(auth.Attributes["api_key"]); key != "" {
			return key
		}
	}
	if auth.Metadata != nil {
		if key, ok := auth.Metadata["access_token"].(string); ok {
			return strings.TrimSpace(key)
		}
	}
	return ""
}

func (e *StencilExecutor) authFor(auth *cliproxyauth.Auth, baseURL string) *cliproxyauth.Auth {
	if auth == nil {
		return nil
	}
	clone := auth.Clone()
	if clone.Attributes == nil {
		clone.Attributes = map[string]string{}
	}
	clone.Attributes["base_url"] = baseURL
	if clone.Attributes["api_key"] == "" {
		if key := stencilAPIKey(auth); key != "" {
			clone.Attributes["api_key"] = key
		}
	}
	if clone.Attributes["header:X-Stencil-Client"] == "" {
		clone.Attributes["header:X-Stencil-Client"] = "omp"
	}
	return clone
}

func (e *StencilExecutor) resolve(model string, auth *cliproxyauth.Auth) (cliproxyauth.ProviderExecutor, *cliproxyauth.Auth) {
	model = strings.TrimSpace(model)
	if strings.HasPrefix(strings.ToLower(model), "stencil/") {
		model = model[len("stencil/"):]
	}
	baseURL := stencilCloudOrigin + "/v1"
	if auth != nil && auth.Attributes != nil {
		if raw := strings.TrimSpace(auth.Attributes["base_url"]); raw != "" {
			baseURL = stencilOrigin(raw) + "/v1"
		}
	}
	origin := stencilOrigin(baseURL)
	model = strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.HasPrefix(model, "anthropic/"):
		return e.claude, e.authFor(auth, origin)
	case strings.HasPrefix(model, "openai/"):
		return e.codex, e.authFor(auth, origin+"/v1")
	default:
		return e.compat, e.authFor(auth, origin+"/v1")
	}
}

// PrepareRequest injects Stencil Cloud credentials into the outgoing HTTP request.
func (e *StencilExecutor) PrepareRequest(req *http.Request, auth *cliproxyauth.Auth) error {
	if req == nil {
		return nil
	}
	if key := stencilAPIKey(auth); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	req.Header.Set("X-Stencil-Client", "omp")
	var attrs map[string]string
	if auth != nil {
		attrs = auth.Attributes
	}
	util.ApplyCustomHeadersFromAttrs(req, attrs)
	return nil
}

// HttpRequest injects credentials and executes the request.
func (e *StencilExecutor) HttpRequest(ctx context.Context, auth *cliproxyauth.Auth, req *http.Request) (*http.Response, error) {
	if req == nil {
		return nil, fmt.Errorf("stencil executor: request is nil")
	}
	if ctx == nil {
		ctx = req.Context()
	}
	httpReq := req.WithContext(ctx)
	if err := e.PrepareRequest(httpReq, auth); err != nil {
		return nil, err
	}
	client := helps.NewProxyAwareHTTPClient(ctx, e.cfg, auth, 0)
	return client.Do(httpReq)
}

func (e *StencilExecutor) Execute(ctx context.Context, auth *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	delegate, delegateAuth := e.resolve(req.Model, auth)
	return delegate.Execute(ctx, delegateAuth, req, opts)
}

func (e *StencilExecutor) ExecuteStream(ctx context.Context, auth *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (*cliproxyexecutor.StreamResult, error) {
	delegate, delegateAuth := e.resolve(req.Model, auth)
	return delegate.ExecuteStream(ctx, delegateAuth, req, opts)
}

func (e *StencilExecutor) CountTokens(ctx context.Context, auth *cliproxyauth.Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	delegate, delegateAuth := e.resolve(req.Model, auth)
	return delegate.CountTokens(ctx, delegateAuth, req, opts)
}

func (e *StencilExecutor) Refresh(ctx context.Context, auth *cliproxyauth.Auth) (*cliproxyauth.Auth, error) {
	if auth == nil {
		return nil, fmt.Errorf("stencil executor: auth is nil")
	}
	return auth, nil
}
