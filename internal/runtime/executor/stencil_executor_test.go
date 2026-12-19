package executor

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestStencilExecutorRoutesNativeWires(t *testing.T) {
	exec := NewStencilExecutor("openai-compatible-stencil", &config.Config{})
	auth := &cliproxyauth.Auth{
		Provider: "openai-compatible-stencil",
		Attributes: map[string]string{
			"api_key":  "sk-omp-test",
			"base_url": "https://cloud.stencil.so/v1",
		},
	}

	claudeDelegate, claudeAuth := exec.resolve("anthropic/claude-opus-5-5", auth)
	if _, ok := claudeDelegate.(*ClaudeExecutor); !ok {
		t.Fatalf("anthropic delegate = %T, want *ClaudeExecutor", claudeDelegate)
	}
	if claudeAuth.Attributes["base_url"] != "https://cloud.stencil.so" {
		t.Fatalf("claude base_url = %q", claudeAuth.Attributes["base_url"])
	}
	if claudeAuth.Attributes["api_key"] != "sk-omp-test" || claudeAuth.Attributes["header:X-Stencil-Client"] != "omp" {
		t.Fatalf("claude auth attrs = %+v", claudeAuth.Attributes)
	}

	codexDelegate, codexAuth := exec.resolve("openai/gpt-6.3-astra", auth)
	if _, ok := codexDelegate.(*CodexExecutor); !ok {
		t.Fatalf("openai delegate = %T, want *CodexExecutor", codexDelegate)
	}
	if codexAuth.Attributes["base_url"] != "https://cloud.stencil.so/v1" {
		t.Fatalf("codex base_url = %q", codexAuth.Attributes["base_url"])
	}

	compatDelegate, compatAuth := exec.resolve("stencil/google/gemini-4-neon", auth)
	if _, ok := compatDelegate.(*OpenAICompatExecutor); !ok {
		t.Fatalf("gemini delegate = %T, want *OpenAICompatExecutor", compatDelegate)
	}
	if compatAuth.Attributes["base_url"] != "https://cloud.stencil.so/v1" {
		t.Fatalf("compat base_url = %q", compatAuth.Attributes["base_url"])
	}
}

func TestStencilExecutorJoinsCustomBaseOrigin(t *testing.T) {
	exec := NewStencilExecutor("stencil", &config.Config{})
	auth := &cliproxyauth.Auth{Attributes: map[string]string{"base_url": "https://example.test/v1/", "api_key": "k"}}
	_, claudeAuth := exec.resolve("anthropic/claude-sonnet-5-5", auth)
	if claudeAuth.Attributes["base_url"] != "https://example.test" {
		t.Fatalf("base_url = %q", claudeAuth.Attributes["base_url"])
	}
}
