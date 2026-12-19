package management

import (
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/hubstats"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestHubCredentialHealth(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	reset := now.Add(2 * time.Hour)
	exhausted := []coreauth.QuotaWindow{{Name: "5h", Exhausted: true, ResetsAt: &reset}}

	tests := []struct {
		name    string
		auth    *coreauth.Auth
		windows []coreauth.QuotaWindow
		want    string
	}{
		{
			name: "rejected refresh needs sign-in even while limited",
			auth: &coreauth.Auth{Provider: "claude", RequiresSignIn: true,
				Metadata: map[string]any{"refresh_token": "r", "expired": now.Add(time.Hour).Format(time.RFC3339)}},
			windows: exhausted,
			want:    hubHealthSignIn,
		},
		{
			name: "terminal unauthorized needs sign-in",
			auth: &coreauth.Auth{Provider: "claude", Unavailable: true, Status: coreauth.StatusError,
				LastError: &coreauth.Error{HTTPStatus: http.StatusUnauthorized, Message: "invalid"}},
			want: hubHealthSignIn,
		},
		{
			name: "token without refresh expiring within a week",
			auth: &coreauth.Auth{Provider: "kimi", Metadata: map[string]any{"access_token": "a", "expired": now.Add(3 * 24 * time.Hour).Format(time.RFC3339)}},
			want: hubHealthExpiring,
		},
		{
			name: "refreshable token expiring soon is fine",
			auth: &coreauth.Auth{Provider: "claude", Metadata: map[string]any{"access_token": "a", "refresh_token": "r", "expired": now.Add(time.Hour).Format(time.RFC3339)}},
			want: hubHealthOK,
		},
		{
			name:    "used-up window is limited",
			auth:    &coreauth.Auth{Provider: "claude", Metadata: map[string]any{"refresh_token": "r"}},
			windows: exhausted,
			want:    hubHealthLimited,
		},
		{
			name: "cooldown is limited",
			auth: &coreauth.Auth{Provider: "claude", NextRetryAfter: now.Add(time.Minute)},
			want: hubHealthLimited,
		},
		{
			name: "disabled wins",
			auth: &coreauth.Auth{Provider: "claude", Disabled: true, RequiresSignIn: true},
			want: hubHealthDisabled,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, detail := hubCredentialHealth(test.auth, test.windows, now)
			if got != test.want {
				t.Fatalf("health = %q (%s), want %q", got, detail, test.want)
			}
		})
	}
}

func TestAttachHubKeyUsage(t *testing.T) {
	t1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	t.Run("active key match across providers ignores oauth without api_key", func(t *testing.T) {
		geminiRaw := "test-gemini-key-placeholder-0001"
		metaRaw := "test-meta-key-placeholder-0001"
		vercelRaw := "test-vercel-key-placeholder-0001"
		fireworksRaw := "test-fireworks-key-placeholder-0001"

		geminiKeys := []hubGeminiKey{{ID: hubstats.KeyID(geminiRaw), Hint: hubstats.KeyHint(geminiRaw)}}
		metaKeys := []hubMetaKey{{ID: hubstats.KeyID(metaRaw), Hint: hubstats.KeyHint(metaRaw)}}
		vercelKeys := []hubVercelKey{{ID: hubstats.KeyID(vercelRaw), Hint: hubstats.KeyHint(vercelRaw)}}
		fireworksKeys := []hubFireworksKey{{ID: hubstats.KeyID(fireworksRaw), Hint: hubstats.KeyHint(fireworksRaw)}}

		auths := []*coreauth.Auth{
			{ID: "gemini:oauth:user", Provider: "gemini", Attributes: map[string]string{}},
			{ID: "gemini:apikey:g1", Provider: "gemini", Attributes: map[string]string{"api_key": geminiRaw}},
			{ID: "meta:apikey:m1", Provider: "meta", Attributes: map[string]string{"api_key": metaRaw}},
			{ID: "openai-compatibility:vercel:v1", Provider: "openai-compatibility", Attributes: map[string]string{"compat_name": "Vercel", "api_key": vercelRaw}},
			{ID: "openai-compatibility:fireworks:f1", Provider: "openai-compatibility", Attributes: map[string]string{"compat_name": "fireworks", "api_key": fireworksRaw}},
		}
		accounts := map[string]hubstats.TokenUsage{
			"gemini:oauth:user":                 {Requests: 99, InputTokens: 999},
			"gemini:apikey:g1":                  {Requests: 4, InputTokens: 40, LastRequestAt: t1},
			"meta:apikey:m1":                    {Requests: 5, OutputTokens: 50, LastRequestAt: t1},
			"openai-compatibility:vercel:v1":    {Requests: 6, CacheReadTokens: 60, LastRequestAt: t1},
			"openai-compatibility:fireworks:f1": {Requests: 7, CacheWriteTokens: 70, LastRequestAt: t2},
		}

		attachHubKeyUsage(geminiKeys, func(k *hubGeminiKey) string { return k.ID }, func(k *hubGeminiKey, authID string, usage hubstats.TokenUsage) {
			k.AuthID = authID
			k.TokenUsage = usage
		}, auths, func(auth *coreauth.Auth) bool { return auth.Provider == "gemini" }, accounts, "gemini:apikey:")
		attachHubKeyUsage(metaKeys, func(k *hubMetaKey) string { return k.ID }, func(k *hubMetaKey, authID string, usage hubstats.TokenUsage) {
			k.AuthID = authID
			k.TokenUsage = usage
		}, auths, func(auth *coreauth.Auth) bool { return auth.Provider == "meta" }, accounts, "meta:apikey:")
		attachHubKeyUsage(vercelKeys, func(k *hubVercelKey) string { return k.ID }, func(k *hubVercelKey, authID string, usage hubstats.TokenUsage) {
			k.AuthID = authID
			k.TokenUsage = usage
		}, auths, func(auth *coreauth.Auth) bool {
			return strings.EqualFold(strings.TrimSpace(auth.Attributes["compat_name"]), hubVercelCompatName)
		}, accounts, "openai-compatibility:vercel:")
		attachHubKeyUsage(fireworksKeys, func(k *hubFireworksKey) string { return k.ID }, func(k *hubFireworksKey, authID string, usage hubstats.TokenUsage) {
			k.AuthID = authID
			k.TokenUsage = usage
		}, auths, func(auth *coreauth.Auth) bool {
			return strings.EqualFold(strings.TrimSpace(auth.Attributes["compat_name"]), hubFireworksCompatName)
		}, accounts, "openai-compatibility:fireworks:")

		if geminiKeys[0].AuthID != "gemini:apikey:g1" || geminiKeys[0].TokenUsage.Requests != 4 {
			t.Fatalf("gemini key = %+v", geminiKeys[0])
		}
		if metaKeys[0].AuthID != "meta:apikey:m1" || metaKeys[0].TokenUsage.Requests != 5 {
			t.Fatalf("meta key = %+v", metaKeys[0])
		}
		if vercelKeys[0].AuthID != "openai-compatibility:vercel:v1" || vercelKeys[0].TokenUsage.Requests != 6 {
			t.Fatalf("vercel key = %+v", vercelKeys[0])
		}
		if fireworksKeys[0].AuthID != "openai-compatibility:fireworks:f1" || fireworksKeys[0].TokenUsage.Requests != 7 || !fireworksKeys[0].TokenUsage.LastRequestAt.Equal(t2) {
			t.Fatalf("fireworks key = %+v", fireworksKeys[0])
		}
	})

	t.Run("single-key historical prefix fold without double-count", func(t *testing.T) {
		fwRaw := "test-fireworks-key-placeholder-0002"
		keys := []hubFireworksKey{{ID: hubstats.KeyID(fwRaw), Hint: hubstats.KeyHint(fwRaw)}}
		auths := []*coreauth.Auth{
			{ID: "openai-compatibility:fireworks:active", Provider: "openai-compatibility", Attributes: map[string]string{"compat_name": "fireworks", "api_key": fwRaw}},
		}
		accounts := map[string]hubstats.TokenUsage{
			"openai-compatibility:fireworks:active": {Requests: 10, Failures: 1, InputTokens: 100, LastRequestAt: t1},
			"openai-compatibility:fireworks:old":    {Requests: 5, Failures: 2, OutputTokens: 50, LastRequestAt: t2},
			"openai-compatibility:vercel:other":     {Requests: 99, InputTokens: 999},
		}

		attachHubKeyUsage(keys, func(k *hubFireworksKey) string { return k.ID }, func(k *hubFireworksKey, authID string, usage hubstats.TokenUsage) {
			k.AuthID = authID
			k.TokenUsage = usage
		}, auths, func(auth *coreauth.Auth) bool {
			return strings.EqualFold(strings.TrimSpace(auth.Attributes["compat_name"]), hubFireworksCompatName)
		}, accounts, "openai-compatibility:fireworks:")

		if keys[0].AuthID != "openai-compatibility:fireworks:active" {
			t.Fatalf("AuthID = %q, want active auth ID", keys[0].AuthID)
		}
		if keys[0].TokenUsage.Requests != 15 || keys[0].TokenUsage.Failures != 3 ||
			keys[0].TokenUsage.InputTokens != 100 || keys[0].TokenUsage.OutputTokens != 50 ||
			!keys[0].TokenUsage.LastRequestAt.Equal(t2) {
			t.Fatalf("TokenUsage = %+v", keys[0].TokenUsage)
		}
	})

	t.Run("multi-key isolation does not fold unclaimed historical entries", func(t *testing.T) {
		rawA := "test-gemini-key-placeholder-a001"
		rawB := "test-gemini-key-placeholder-b002"
		keys := []hubGeminiKey{
			{ID: hubstats.KeyID(rawA), Hint: hubstats.KeyHint(rawA)},
			{ID: hubstats.KeyID(rawB), Hint: hubstats.KeyHint(rawB)},
		}
		auths := []*coreauth.Auth{
			{ID: "gemini:apikey:a", Provider: "gemini", Attributes: map[string]string{"api_key": rawA}},
			{ID: "gemini:apikey:b", Provider: "gemini", Attributes: map[string]string{"api_key": rawB}},
		}
		accounts := map[string]hubstats.TokenUsage{
			"gemini:apikey:a":       {Requests: 3, InputTokens: 30, LastRequestAt: t1},
			"gemini:apikey:b":       {Requests: 8, InputTokens: 80, LastRequestAt: t2},
			"gemini:apikey:rotated": {Requests: 50, InputTokens: 500},
		}

		attachHubKeyUsage(keys, func(k *hubGeminiKey) string { return k.ID }, func(k *hubGeminiKey, authID string, usage hubstats.TokenUsage) {
			k.AuthID = authID
			k.TokenUsage = usage
		}, auths, func(auth *coreauth.Auth) bool { return auth.Provider == "gemini" }, accounts, "gemini:apikey:")

		if keys[0].AuthID != "gemini:apikey:a" || keys[0].TokenUsage.Requests != 3 {
			t.Fatalf("key 0 = %+v", keys[0])
		}
		if keys[1].AuthID != "gemini:apikey:b" || keys[1].TokenUsage.Requests != 8 {
			t.Fatalf("key 1 = %+v", keys[1])
		}
	})
}

func TestHubCompatProviders(t *testing.T) {
	t1 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC)

	entries := []config.OpenAICompatibility{
		{
			Name:    "vercel",
			BaseURL: "https://ai-gateway.vercel.sh/v1",
			APIKeyEntries: []config.OpenAICompatibilityAPIKey{
				{APIKey: "vercel-key"},
			},
		},
		{
			Name:    "Fireworks",
			BaseURL: "https://api.fireworks.ai/inference/v1",
			APIKeyEntries: []config.OpenAICompatibilityAPIKey{
				{APIKey: "fireworks-key"},
			},
		},
		{
			Name:     "disabled-provider",
			Disabled: true,
			BaseURL:  "https://disabled.example/v1",
			APIKeyEntries: []config.OpenAICompatibilityAPIKey{
				{APIKey: "disabled-key"},
			},
		},
		{
			Name:    " ",
			BaseURL: "https://blank.example/v1",
		},
		{
			Name:    "opengateway",
			BaseURL: "https://gw.example/v1",
			APIKeyEntries: []config.OpenAICompatibilityAPIKey{
				{APIKey: "gw-key-1"},
				{APIKey: " "},
			},
		},
		{
			Name:    "OpenGateway",
			BaseURL: "",
			APIKeyEntries: []config.OpenAICompatibilityAPIKey{
				{APIKey: "gw-key-2"},
			},
		},
		{
			Name:    "alpha",
			BaseURL: "https://alpha.example/v1",
			APIKeyEntries: []config.OpenAICompatibilityAPIKey{
				{APIKey: "alpha-key"},
			},
		},
	}

	auths := []*coreauth.Auth{
		{ID: "openai-compatibility:opengateway:active1", Attributes: map[string]string{"compat_name": "opengateway"}},
		{ID: "custom:opengateway:active2", Attributes: map[string]string{"compat_name": "OpenGateway"}},
		{ID: "openai-compatibility:vercel:v1", Attributes: map[string]string{"compat_name": "vercel"}},
	}
	accounts := map[string]hubstats.TokenUsage{
		"openai-compatibility:opengateway:active1": {Requests: 10, InputTokens: 100, LastRequestAt: t1},
		"custom:opengateway:active2":               {Requests: 4, OutputTokens: 40, LastRequestAt: t2},
		"openai-compatibility:opengateway:legacy":  {Requests: 2, CacheReadTokens: 20},
		"openai-compatibility:vercel:v1":           {Requests: 99},
	}

	got := hubCompatProviders(entries, auths, accounts)
	if len(got) != 2 {
		t.Fatalf("len(providers) = %d, want 2 (%+v)", len(got), got)
	}
	if got[0].ID != "compat:alpha" || got[0].Name != "alpha" || got[0].Keys != 1 || len(got[0].AuthIDs) != 0 || got[0].TokenUsage.Requests != 0 {
		t.Fatalf("provider[0] = %+v", got[0])
	}
	gw := got[1]
	wantAuthIDs := []string{
		"custom:opengateway:active2",
		"openai-compatibility:opengateway:active1",
		"openai-compatibility:opengateway:legacy",
	}
	if gw.ID != "compat:opengateway" || gw.Name != "opengateway" || gw.BaseURL != "https://gw.example/v1" || gw.Keys != 2 {
		t.Fatalf("opengateway metadata = %+v", gw)
	}
	if !slices.Equal(gw.AuthIDs, wantAuthIDs) {
		t.Fatalf("opengateway AuthIDs = %v, want %v", gw.AuthIDs, wantAuthIDs)
	}
	if gw.TokenUsage.Requests != 16 || gw.TokenUsage.InputTokens != 100 ||
		gw.TokenUsage.OutputTokens != 40 || gw.TokenUsage.CacheReadTokens != 20 ||
		!gw.TokenUsage.LastRequestAt.Equal(t2) {
		t.Fatalf("opengateway TokenUsage = %+v", gw.TokenUsage)
	}
}

func TestHubTotalUsage(t *testing.T) {
	t1 := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 4, 18, 30, 0, 0, time.UTC)
	t3 := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	if empty := hubTotalUsage(nil); empty.Requests != 0 || empty.InputTokens != 0 || len(empty.Models) != 0 {
		t.Fatalf("empty total = %+v, want zero", empty)
	}

	accounts := map[string]hubstats.TokenUsage{
		"claude:oauth:a":                          {Requests: 10, Failures: 1, InputTokens: 100, OutputTokens: 20, CacheReadTokens: 5, CacheWriteTokens: 1, LastRequestAt: t1},
		hubAgyProvider:                            {Requests: 2, InputTokens: 50, OutputTokens: 10, LastRequestAt: t2},
		"openai-compatibility:fireworks:fw1":      {Requests: 3, Failures: 1, InputTokens: 30, OutputTokens: 15, CacheReadTokens: 2, LastRequestAt: t3, Models: []hubstats.ModelUsage{{Model: "accounts/fireworks/models/deepseek-v4p1-flash", Requests: 3, InputTokens: 30}}},
		"openai-compatibility:opengateway:gw1":    {Requests: 4, InputTokens: 40, CacheWriteTokens: 3},
		"meta:apikey:m1":                          {Requests: 1, OutputTokens: 5},
		"openai-compatibility:vercel:v1":          {Requests: 2, InputTokens: 20},
		"gemini:apikey:g1":                        {Requests: 5, OutputTokens: 25},
		"openai-compatibility:fireworks:archived": {Requests: 6, Failures: 2, InputTokens: 60},
	}

	got := hubTotalUsage(accounts)
	if got.Requests != 33 || got.Failures != 4 ||
		got.InputTokens != 300 || got.OutputTokens != 75 ||
		got.CacheReadTokens != 7 || got.CacheWriteTokens != 4 ||
		!got.LastRequestAt.Equal(t2) {
		t.Fatalf("total usage = %+v", got)
	}
	if len(got.Models) != 1 || got.Models[0].Model != "accounts/fireworks/models/deepseek-v4p1-flash" || got.Models[0].Requests != 3 {
		t.Fatalf("total models = %+v", got.Models)
	}
}

func TestMergeModelUsage(t *testing.T) {
	if got := mergeModelUsage(nil, nil); got != nil {
		t.Fatalf("empty merge = %+v, want nil", got)
	}
	got := mergeModelUsage(
		[]hubstats.ModelUsage{{Model: "b", Requests: 1, InputTokens: 10, CacheReadTokens: 2}, {Model: "a", Requests: 2, OutputTokens: 5}},
		[]hubstats.ModelUsage{{Model: "b", Requests: 3, InputTokens: 20, CacheWriteTokens: 4}, {Model: "c", Failures: 1}},
	)
	if len(got) != 3 || got[0].Model != "a" || got[1].Model != "b" || got[2].Model != "c" {
		t.Fatalf("merged models = %+v", got)
	}
	if got[1].Requests != 4 || got[1].InputTokens != 30 || got[1].CacheReadTokens != 2 || got[1].CacheWriteTokens != 4 {
		t.Fatalf("merged b = %+v", got[1])
	}
	if got[2].Failures != 1 || got[2].Requests != 0 {
		t.Fatalf("merged c = %+v", got[2])
	}
}

func TestHubPerMillion(t *testing.T) {
	for _, test := range []struct {
		raw    string
		want   float64
		wantOK bool
	}{
		{"0.00000009", 0.09, true},
		{"0", 0, true},
		{"0.000004", 4, true},
		{"", 0, false},
		{"nope", 0, false},
		{"-1", 0, false},
		{"NaN", 0, false},
		{"Inf", 0, false},
	} {
		got, ok := hubPerMillion(test.raw)
		if ok != test.wantOK || (ok && math.Abs(got-test.want) > 1e-9) {
			t.Fatalf("hubPerMillion(%q) = %g, %v; want %g, %v", test.raw, got, ok, test.want, test.wantOK)
		}
	}
}

func TestHubPricingCandidates(t *testing.T) {
	candidates := hubPricingCandidates("accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast")
	want := []string{
		"accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast",
		"deepseek-v4p1-flash-1214-ultrafast",
		"fireworks/deepseek-v4p1-flash-1214-ultrafast",
	}
	for _, w := range want {
		if !slices.Contains(candidates, w) {
			t.Fatalf("candidates %v missing %q", candidates, w)
		}
	}
	if got := hubPricingCandidates("  "); got != nil {
		t.Fatalf("blank candidates = %v, want nil", got)
	}
}
