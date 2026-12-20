package executor

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
	"github.com/tidwall/gjson"
)

const fireworksUltrafastModel = "accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast"

func fireworksUltrafastModelInfo() *registry.ModelInfo {
	return &registry.ModelInfo{
		ID:       fireworksUltrafastModel,
		IsCompat: true,
		Thinking: &registry.ThinkingSupport{
			ZeroAllowed: true,
			Levels:      []string{"none", "low", "medium", "high", "max"},
		},
	}
}

func TestFireworksNexusExecutor_ChatCompletionsAndThinkingSuffix(t *testing.T) {
	cases := []struct {
		suffix     string
		wantEffort string
	}{
		{"(none)", "none"},
		{"(low)", "low"},
		{"(high)", "high"},
		{"(max)", "max"},
	}

	for _, tc := range cases {
		t.Run(tc.wantEffort, func(t *testing.T) {
			var gotPath, gotAuth string
			var gotBody []byte
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				gotAuth = r.Header.Get("Authorization")
				gotBody, _ = io.ReadAll(r.Body)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"chatcmpl-fw","object":"chat.completion","model":"` + fireworksUltrafastModel + `","choices":[{"index":0,"message":{"role":"assistant","reasoning_content":"step","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
			}))
			defer server.Close()

			cfg := &config.Config{
				Payload: config.PayloadConfig{
					Override: []config.PayloadRule{{
						Models: []config.PayloadModelRule{{Name: fireworksUltrafastModel}},
						Params: map[string]any{"temperature": 0.2},
					}},
					Filter: []config.PayloadFilterRule{{
						Models: []config.PayloadModelRule{{Name: fireworksUltrafastModel}},
						Params: []string{"user"},
					}},
				},
			}
			exec := NewOpenAICompatExecutor("fireworks", cfg)
			auth := &cliproxyauth.Auth{
				Provider: "fireworks",
				Attributes: map[string]string{
					"base_url": server.URL + "/inference/v1",
					"api_key":  "fw_test_executor_key_0001",
				},
			}
			req := cliproxyexecutor.Request{
				Model:   fireworksUltrafastModel + tc.suffix,
				Payload: []byte(`{"model":"` + fireworksUltrafastModel + tc.suffix + `","user":"drop-me","temperature":0.9,"messages":[{"role":"user","content":"hi"}]}`),
				Metadata: map[string]any{
					"cliproxy.resolved_api_key_model_info": fireworksUltrafastModelInfo(),
				},
			}
			opts := cliproxyexecutor.Options{
				SourceFormat:   sdktranslator.FormatOpenAI,
				ResponseFormat: sdktranslator.FormatOpenAI,
			}

			resp, err := exec.Execute(context.Background(), auth, req, opts)
			if err != nil {
				t.Fatalf("Execute error: %v", err)
			}
			if gotPath != "/inference/v1/chat/completions" {
				t.Fatalf("path = %q, want /inference/v1/chat/completions", gotPath)
			}
			if gotAuth != "Bearer fw_test_executor_key_0001" {
				t.Fatalf("Authorization = %q, want Bearer key", gotAuth)
			}
			if gotModel := gjson.GetBytes(gotBody, "model").String(); gotModel != fireworksUltrafastModel {
				t.Fatalf("wire model = %q, want %q", gotModel, fireworksUltrafastModel)
			}
			if gotEffort := gjson.GetBytes(gotBody, "reasoning_effort").String(); gotEffort != tc.wantEffort {
				t.Fatalf("reasoning_effort = %q, want %q; body=%s", gotEffort, tc.wantEffort, gotBody)
			}
			if gjson.GetBytes(gotBody, "temperature").Float() != 0.2 {
				t.Fatalf("payload override was not final semantic barrier: %s", gotBody)
			}
			if gjson.GetBytes(gotBody, "user").Exists() {
				t.Fatalf("payload filter did not strip user field: %s", gotBody)
			}
			if got := gjson.GetBytes(resp.Payload, "choices.0.message.reasoning_content").String(); got != "step" {
				t.Fatalf("response reasoning_content = %q, want step", got)
			}
		})
	}
}

func TestFireworksNexusExecutor_StreamIncludesUsageAndPreservesReasoning(t *testing.T) {
	var gotBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"chatcmpl-s\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"think\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"id\":\"chatcmpl-s\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"done\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":2,\"total_tokens\":6}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()

	exec := NewOpenAICompatExecutor("fireworks", &config.Config{})
	auth := &cliproxyauth.Auth{
		Provider: "fireworks",
		Attributes: map[string]string{
			"base_url": server.URL + "/inference/v1",
			"api_key":  "fw_test_stream_key_0001",
		},
	}
	req := cliproxyexecutor.Request{
		Model:   fireworksUltrafastModel + "(high)",
		Payload: []byte(`{"model":"` + fireworksUltrafastModel + `(high)","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		Metadata: map[string]any{
			"cliproxy.resolved_api_key_model_info": fireworksUltrafastModelInfo(),
		},
	}
	opts := cliproxyexecutor.Options{
		SourceFormat:   sdktranslator.FormatOpenAI,
		ResponseFormat: sdktranslator.FormatOpenAI,
		Stream:         true,
	}

	res, err := exec.ExecuteStream(context.Background(), auth, req, opts)
	if err != nil {
		t.Fatalf("ExecuteStream error: %v", err)
	}
	var combined strings.Builder
	for chunk := range res.Chunks {
		if chunk.Err != nil {
			t.Fatalf("stream chunk error: %v", chunk.Err)
		}
		combined.Write(chunk.Payload)
	}
	if !gjson.GetBytes(gotBody, "stream_options.include_usage").Bool() {
		t.Fatalf("expected stream_options.include_usage=true; body=%s", gotBody)
	}
	if !strings.Contains(combined.String(), "think") || !strings.Contains(combined.String(), "done") {
		t.Fatalf("missing streamed reasoning or content: %s", combined.String())
	}
}
