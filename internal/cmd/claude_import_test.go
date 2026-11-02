package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func readImportedAuthFile(t *testing.T, path string) map[string]any {
	t.Helper()
	data, errRead := os.ReadFile(path)
	if errRead != nil {
		t.Fatalf("read imported auth file: %v", errRead)
	}
	var record map[string]any
	if errUnmarshal := json.Unmarshal(data, &record); errUnmarshal != nil {
		t.Fatalf("parse imported auth file: %v", errUnmarshal)
	}
	return record
}

func TestDoClaudeImportFromConfigDir(t *testing.T) {
	configDir := t.TempDir()
	authDir := t.TempDir()
	writeFile := func(name, content string) {
		t.Helper()
		if errWrite := os.WriteFile(filepath.Join(configDir, name), []byte(content), 0o600); errWrite != nil {
			t.Fatal(errWrite)
		}
	}
	writeFile(".credentials.json", `{"claudeAiOauth":{"accessToken":"sk-ant-oat01-a","refreshToken":"sk-ant-ort01-r","expiresAt":1791429960848,"scopes":["user:inference","user:profile"]}}`)
	writeFile(".claude.json", `{"oauthAccount":{"accountUuid":"acct-1","emailAddress":"me@example.com","organizationUuid":"org-1"}}`)

	DoClaudeImport(&config.Config{AuthDir: authDir}, configDir, "")

	matches, _ := filepath.Glob(filepath.Join(authDir, "claude-*-me@example.com.json"))
	if len(matches) != 1 {
		entries, _ := os.ReadDir(authDir)
		t.Fatalf("auth files = %v, want one claude credential named after the account", entries)
	}
	record := readImportedAuthFile(t, matches[0])
	for key, want := range map[string]any{
		"type":          "claude",
		"access_token":  "sk-ant-oat01-a",
		"refresh_token": "sk-ant-ort01-r",
		"email":         "me@example.com",
		"account_uuid":  "acct-1",
		"expired":       "2026-10-08T03:26:00Z",
		"scopes":        "user:inference user:profile",
	} {
		if record[key] != want {
			t.Fatalf("%s = %v, want %v (record %v)", key, record[key], want, record)
		}
	}
}

func TestDoClaudeSetupTokenImport(t *testing.T) {
	authDir := t.TempDir()
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	prompt := func(string) (string, error) { return "sk-ant-oat01-long-lived", nil }

	DoClaudeSetupTokenImport(&config.Config{AuthDir: authDir}, "work max", prompt)

	record := readImportedAuthFile(t, filepath.Join(authDir, "claude-setup-work-max.json"))
	if record["access_token"] != "sk-ant-oat01-long-lived" || record["is_setup_token"] != true || record["label"] != "work max" {
		t.Fatalf("record = %v", record)
	}
	if refresh, _ := record["refresh_token"].(string); refresh != "" {
		t.Fatalf("setup token stored a refresh token: %q", refresh)
	}
}
