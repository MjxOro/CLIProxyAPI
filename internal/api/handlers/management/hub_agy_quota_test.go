package management

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/agentlogin"
)

func TestAgyQuotaWindows(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	windows := agyQuotaWindows(map[string]agentlogin.QuotaBucket{
		"3p-weekly":     {RemainingFraction: f(1), ResetTime: "1970-01-01T00:00:00Z"},
		"gemini-weekly": {RemainingFraction: f(0.9185), ResetTime: "2026-12-04T20:17:06Z"},
		"gemini-5h":     {RemainingFraction: f(0), ResetTime: "2026-11-27T23:00:00Z"},
		"3p-5h":         {RemainingFraction: f(1)},
		"credits":       {RemainingAmount: f(42)},
		"gemini-argon":  {RemainingFraction: f(1), Disabled: true},
	})
	var names []string
	for _, w := range windows {
		names = append(names, w.Name)
	}
	if got := len(windows); got != 4 || names[0] != "gemini-5h" || names[1] != "gemini-weekly" || names[2] != "3p-5h" || names[3] != "3p-weekly" {
		t.Fatalf("windows = %v", names)
	}
	short, weekly, thirdParty := windows[0], windows[1], windows[3]
	if !short.Exhausted || *short.UsedPercent != 100 || short.Weekly || short.Label != "Gemini 5-hour" || short.ResetsAt == nil {
		t.Fatalf("gemini 5h = %+v", short)
	}
	if weekly.Exhausted || !weekly.Weekly || weekly.Label != "Gemini weekly" || weekly.ResetsAt == nil || *weekly.UsedPercent < 8.1 || *weekly.UsedPercent > 8.2 {
		t.Fatalf("gemini weekly = %+v", weekly)
	}
	if thirdParty.ResetsAt != nil || *thirdParty.UsedPercent != 0 || thirdParty.Label != "Claude & GPT weekly" {
		t.Fatalf("unused third-party weekly = %+v", thirdParty)
	}
}
