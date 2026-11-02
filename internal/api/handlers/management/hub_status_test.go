package management

import (
	"net/http"
	"testing"
	"time"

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
