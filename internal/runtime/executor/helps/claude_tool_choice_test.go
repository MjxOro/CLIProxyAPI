package helps

import (
	"testing"

	"github.com/tidwall/gjson"
)

func TestNormalizeClaudeToolChoiceOpus56(t *testing.T) {
	for _, model := range []string{
		"claude-opus-5-6",
		"claude-opus-5-6-high",
		"claude-opus-5-6-reasoning",
		"claude-opus-5-6-20261221",
		"claude-opus-5-6-20261221[1m]",
		"claude-opus-5-6[1m]",
		"claude-opus-5-6(high)",
	} {
		for _, choice := range []string{`{"type":"any"}`, `{"type":"tool","name":"lookup"}`} {
			payload := []byte(`{"model":"claude-opus-5-6","tool_choice":` + choice + `,"thinking":{"type":"adaptive"},"output_config":{"effort":"high"}}`)
			out := NormalizeClaudeToolChoice("claude", model, payload)
			if got := gjson.GetBytes(out, "tool_choice.type").String(); got != "auto" {
				t.Errorf("%s %s tool_choice.type = %q, want auto", model, choice, got)
			}
			if gjson.GetBytes(out, "tool_choice.name").Exists() {
				t.Errorf("%s %s tool_choice.name survived: %s", model, choice, out)
			}
			if got := gjson.GetBytes(out, "thinking.type").String(); got != "adaptive" {
				t.Errorf("%s %s thinking.type = %q, want adaptive", model, choice, got)
			}
			if got := gjson.GetBytes(out, "output_config.effort").String(); got != "high" {
				t.Errorf("%s %s output_config.effort = %q, want high", model, choice, got)
			}
		}
	}

	for _, tc := range []struct {
		provider string
		model    string
	}{
		{provider: "claude", model: "claude-sonnet-5-6"},
		{provider: "claude", model: "claude-opus-5-7"},
		{provider: "agy", model: "claude-opus-5-6"},
	} {
		payload := []byte(`{"tool_choice":{"type":"any","name":"lookup"}}`)
		out := NormalizeClaudeToolChoice(tc.provider, tc.model, payload)
		if got := gjson.GetBytes(out, "tool_choice.type").String(); got != "any" {
			t.Errorf("%s/%s tool_choice.type = %q, want any unchanged", tc.provider, tc.model, got)
		}
		if got := gjson.GetBytes(out, "tool_choice.name").String(); got != "lookup" {
			t.Errorf("%s/%s tool_choice.name = %q, want lookup unchanged", tc.provider, tc.model, got)
		}
	}
}
