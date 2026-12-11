package claude

import (
	"strings"
	"testing"
)

func TestParseClaudeCodeCredentials(t *testing.T) {
	storage, errParse := ParseClaudeCodeCredentials([]byte(`{"claudeAiOauth":{
		"accessToken":"sk-ant-oat01-access","refreshToken":"sk-ant-ort01-refresh",
		"expiresAt":1791429960848,"scopes":["user:inference","user:profile"],
		"subscriptionType":"max"}}`))
	if errParse != nil {
		t.Fatalf("ParseClaudeCodeCredentials() error = %v", errParse)
	}
	if storage.AccessToken != "sk-ant-oat01-access" || storage.RefreshToken != "sk-ant-ort01-refresh" {
		t.Fatalf("tokens = %q / %q", storage.AccessToken, storage.RefreshToken)
	}
	if storage.Expire != "2026-10-08T03:26:00Z" {
		t.Fatalf("Expire = %q, want millisecond expiresAt as RFC 3339", storage.Expire)
	}
	if got := storage.Metadata["scopes"]; got != "user:inference user:profile" {
		t.Fatalf("scopes = %v", got)
	}
}

func TestParseClaudeCodeCredentialsRejectsMissingLogin(t *testing.T) {
	for _, input := range []string{`{}`, `{"claudeAiOauth":{}}`, `not json`} {
		if _, errParse := ParseClaudeCodeCredentials([]byte(input)); errParse == nil {
			t.Fatalf("ParseClaudeCodeCredentials(%s) error = nil", input)
		}
	}
}

func TestApplyClaudeCodeAccount(t *testing.T) {
	storage := &ClaudeTokenStorage{}
	errApply := ApplyClaudeCodeAccount(storage, []byte(`{"numStartups":3,"oauthAccount":{
		"accountUuid":"acct-1","emailAddress":"me@example.com",
		"organizationUuid":"org-1","organizationName":"Personal"}}`))
	if errApply != nil {
		t.Fatalf("ApplyClaudeCodeAccount() error = %v", errApply)
	}
	if storage.Email != "me@example.com" || storage.AccountUUID != "acct-1" || storage.OrganizationUUID != "org-1" || storage.OrganizationName != "Personal" {
		t.Fatalf("storage = %+v", storage)
	}
}

func TestNewSetupTokenStorage(t *testing.T) {
	storage, errToken := NewSetupTokenStorage("  sk-ant-oat01-long-lived\n")
	if errToken != nil {
		t.Fatalf("NewSetupTokenStorage() error = %v", errToken)
	}
	if storage.AccessToken != "sk-ant-oat01-long-lived" || storage.RefreshToken != "" || storage.Expire != "" {
		t.Fatalf("storage = %+v", storage)
	}
	if storage.Metadata["is_setup_token"] != true {
		t.Fatalf("metadata = %v, want is_setup_token", storage.Metadata)
	}

	if _, errToken = NewSetupTokenStorage("sk-ant-api03-console-key"); errToken == nil || !strings.Contains(errToken.Error(), "setup-token") {
		t.Fatalf("API key accepted as setup token: %v", errToken)
	}
}

func TestClaudeCodeKeychainService(t *testing.T) {
	if got := ClaudeCodeKeychainService(""); got != "Claude Code-credentials" {
		t.Fatalf("default service = %q", got)
	}
	// Observed on macOS for CLAUDE_CONFIG_DIR=/Users/americano/.claude-acct1.
	if got := ClaudeCodeKeychainService("/Users/americano/.claude-acct1/"); got != "Claude Code-credentials-02ecc8e7" {
		t.Fatalf("custom dir service = %q", got)
	}
}
