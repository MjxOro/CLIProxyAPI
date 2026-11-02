package claude

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

const (
	// ClaudeCodeCredentialsFileName is where Claude Code stores its OAuth login on Linux
	// and Windows, inside its config directory.
	ClaudeCodeCredentialsFileName = ".credentials.json"
	// ClaudeCodeAccountFileName holds Claude Code's account profile inside a custom
	// CLAUDE_CONFIG_DIR. Without CLAUDE_CONFIG_DIR it lives at ~/.claude.json instead.
	ClaudeCodeAccountFileName = ".claude.json"

	claudeCodeKeychainService = "Claude Code-credentials"
	claudeOAuthTokenPrefix    = "sk-ant-oat"
	setupTokenScope           = "user:inference"
)

type claudeCodeCredentialsFile struct {
	ClaudeAiOauth *struct {
		AccessToken  string   `json:"accessToken"`
		RefreshToken string   `json:"refreshToken"`
		ExpiresAt    int64    `json:"expiresAt"`
		Scopes       []string `json:"scopes"`
	} `json:"claudeAiOauth"`
}

type claudeCodeAccountFile struct {
	OAuthAccount *struct {
		AccountUUID      string `json:"accountUuid"`
		EmailAddress     string `json:"emailAddress"`
		OrganizationUUID string `json:"organizationUuid"`
		OrganizationName string `json:"organizationName"`
	} `json:"oauthAccount"`
}

// ParseClaudeCodeCredentials converts the OAuth login Claude Code keeps in
// .credentials.json (or the macOS keychain) into token storage.
func ParseClaudeCodeCredentials(data []byte) (*ClaudeTokenStorage, error) {
	var file claudeCodeCredentialsFile
	if errUnmarshal := json.Unmarshal(data, &file); errUnmarshal != nil {
		return nil, fmt.Errorf("parse Claude Code credentials: %w", errUnmarshal)
	}
	oauth := file.ClaudeAiOauth
	if oauth == nil {
		return nil, fmt.Errorf("parse Claude Code credentials: missing claudeAiOauth login")
	}
	accessToken := strings.TrimSpace(oauth.AccessToken)
	refreshToken := strings.TrimSpace(oauth.RefreshToken)
	if accessToken == "" && refreshToken == "" {
		return nil, fmt.Errorf("parse Claude Code credentials: login has no tokens")
	}
	storage := &ClaudeTokenStorage{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		Type:         "claude",
		Metadata:     map[string]any{},
	}
	if oauth.ExpiresAt > 0 {
		storage.Expire = time.UnixMilli(oauth.ExpiresAt).UTC().Format(time.RFC3339)
	}
	if len(oauth.Scopes) > 0 {
		storage.Metadata["scopes"] = strings.Join(oauth.Scopes, " ")
	}
	return storage, nil
}

// ApplyClaudeCodeAccount copies the account identity from a Claude Code profile
// (.claude.json) into storage. A profile without an OAuth account is ignored.
func ApplyClaudeCodeAccount(storage *ClaudeTokenStorage, data []byte) error {
	if storage == nil {
		return nil
	}
	var file claudeCodeAccountFile
	if errUnmarshal := json.Unmarshal(data, &file); errUnmarshal != nil {
		return fmt.Errorf("parse Claude Code account: %w", errUnmarshal)
	}
	if file.OAuthAccount == nil {
		return nil
	}
	storage.Email = strings.TrimSpace(file.OAuthAccount.EmailAddress)
	storage.AccountUUID = strings.TrimSpace(file.OAuthAccount.AccountUUID)
	storage.OrganizationUUID = strings.TrimSpace(file.OAuthAccount.OrganizationUUID)
	storage.OrganizationName = strings.TrimSpace(file.OAuthAccount.OrganizationName)
	return nil
}

// NewSetupTokenStorage stores a long-lived token from `claude setup-token`. These tokens
// carry only the inference scope and no refresh token: they stay valid for about a year
// and are never rotated, so they cannot race another client's refresh.
func NewSetupTokenStorage(token string) (*ClaudeTokenStorage, error) {
	token = strings.TrimSpace(token)
	if !strings.HasPrefix(token, claudeOAuthTokenPrefix) {
		return nil, fmt.Errorf("not a Claude setup token: expected the %s... value printed by `claude setup-token`", claudeOAuthTokenPrefix)
	}
	return &ClaudeTokenStorage{
		AccessToken: token,
		Type:        "claude",
		Metadata: map[string]any{
			"is_setup_token": true,
			"scopes":         setupTokenScope,
		},
	}, nil
}

// ClaudeCodeKeychainService returns the macOS keychain service under which Claude Code
// stores the login for configDir. The default config directory (empty configDir) uses
// the bare service name; a custom CLAUDE_CONFIG_DIR appends the first eight hex digits
// of the SHA-256 of the directory path.
func ClaudeCodeKeychainService(configDir string) string {
	if configDir == "" {
		return claudeCodeKeychainService
	}
	digest := sha256.Sum256([]byte(filepath.Clean(configDir)))
	return claudeCodeKeychainService + "-" + hex.EncodeToString(digest[:])[:8]
}
