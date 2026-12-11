// Package cmd contains CLI helpers. This file imports existing Claude Code logins and
// long-lived `claude setup-token` tokens into the auth store as "claude" credentials.
package cmd

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/auth/claude"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	sdkAuth "github.com/router-for-me/CLIProxyAPI/v8/sdk/auth"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	log "github.com/sirupsen/logrus"
)

// DoClaudeImport imports the OAuth login of an existing Claude Code installation.
// source is a Claude Code config directory (the default ~/.claude or a CLAUDE_CONFIG_DIR)
// or a credentials JSON file exported from one. On macOS, a directory without a
// .credentials.json is read from the login keychain. label names the credential when
// the login carries no account email.
func DoClaudeImport(cfg *config.Config, source, label string) {
	storage, errRead := readClaudeCodeLogin(source)
	if errRead != nil {
		log.Errorf("claude-import: %v", errRead)
		return
	}
	label = strings.TrimSpace(label)
	var fileName string
	switch {
	case storage.Email != "":
		fileName = claude.CredentialFileName(storage.Email, storage.OrganizationUUID, storage.AccountUUID)
	case label != "":
		fileName = fmt.Sprintf("claude-%s.json", sanitizeFilePart(label))
	default:
		log.Error("claude-import: the login has no account email; pass -claude-label to name it")
		return
	}
	path, errSave := saveImportedClaudeCredential(cfg, fileName, label, storage)
	if errSave != nil {
		log.Errorf("claude-import: save credential failed: %v", errSave)
		return
	}
	fmt.Printf("Claude Code login imported: %s\n", path)
	if storage.RefreshToken != "" {
		fmt.Println("This proxy now refreshes the imported login. Claude refresh tokens are single-use, so if")
		fmt.Println("Claude Code keeps using the same login, whichever side refreshes second is signed out.")
		fmt.Println("Stop using that login elsewhere, or import a `claude setup-token` token with -claude-setup-token.")
	}
}

// DoClaudeSetupTokenImport stores a long-lived token printed by `claude setup-token`.
// The token is read from CLAUDE_CODE_OAUTH_TOKEN when set, otherwise from prompt.
func DoClaudeSetupTokenImport(cfg *config.Config, label string, prompt func(string) (string, error)) {
	label = strings.TrimSpace(label)
	if label == "" {
		log.Error("claude-setup-token: pass -claude-label to name the account (for example -claude-label work)")
		return
	}
	token := strings.TrimSpace(os.Getenv("CLAUDE_CODE_OAUTH_TOKEN"))
	if token == "" {
		if prompt == nil {
			prompt = defaultProjectPrompt()
		}
		input, errPrompt := prompt("Paste the token printed by `claude setup-token`: ")
		if errPrompt != nil {
			log.Errorf("claude-setup-token: read token failed: %v", errPrompt)
			return
		}
		token = input
	}
	storage, errToken := claude.NewSetupTokenStorage(token)
	if errToken != nil {
		log.Errorf("claude-setup-token: %v", errToken)
		return
	}
	fileName := fmt.Sprintf("claude-setup-%s.json", sanitizeFilePart(label))
	path, errSave := saveImportedClaudeCredential(cfg, fileName, label, storage)
	if errSave != nil {
		log.Errorf("claude-setup-token: save credential failed: %v", errSave)
		return
	}
	fmt.Printf("Claude setup token saved: %s\n", path)
}

func saveImportedClaudeCredential(cfg *config.Config, fileName, label string, storage *claude.ClaudeTokenStorage) (string, error) {
	if cfg == nil {
		cfg = &config.Config{}
	}
	if resolved, errResolve := util.ResolveAuthDir(cfg.AuthDir); errResolve == nil {
		cfg.AuthDir = resolved
	}
	metadata := storage.Metadata
	if metadata == nil {
		metadata = make(map[string]any)
	}
	metadata["type"] = "claude"
	if storage.Email != "" {
		metadata["email"] = storage.Email
	}
	if label != "" {
		metadata["label"] = label
	}
	record := &coreauth.Auth{
		ID:       fileName,
		Provider: "claude",
		FileName: fileName,
		Label:    label,
		Storage:  storage,
		Metadata: metadata,
	}
	store := sdkAuth.GetTokenStore()
	if setter, ok := store.(interface{ SetBaseDir(string) }); ok {
		setter.SetBaseDir(cfg.AuthDir)
	}
	return store.Save(context.Background(), record)
}

// readClaudeCodeLogin loads a Claude Code login and its account profile from source.
func readClaudeCodeLogin(source string) (*claude.ClaudeTokenStorage, error) {
	source = strings.TrimSpace(source)
	if source == "" {
		return nil, errors.New("missing Claude Code config directory or credentials file")
	}
	expanded, errExpand := util.ResolveAuthDir(source)
	if errExpand != nil {
		return nil, fmt.Errorf("resolve %s: %w", source, errExpand)
	}
	// Claude Code derives the keychain service from the configured directory path, which
	// is absolute in practice, so relative arguments are resolved before hashing.
	source, errAbs := filepath.Abs(expanded)
	if errAbs != nil {
		return nil, fmt.Errorf("resolve %s: %w", expanded, errAbs)
	}
	info, errStat := os.Stat(source)
	if errStat != nil {
		return nil, errStat
	}

	configDir := source
	var credentials []byte
	if info.IsDir() {
		data, errRead := os.ReadFile(filepath.Join(source, claude.ClaudeCodeCredentialsFileName))
		switch {
		case errRead == nil:
			credentials = data
		case errors.Is(errRead, fs.ErrNotExist) && runtime.GOOS == "darwin":
			credentials, errRead = readClaudeCodeKeychain(source)
			if errRead != nil {
				return nil, errRead
			}
		default:
			return nil, fmt.Errorf("read Claude Code credentials: %w", errRead)
		}
	} else {
		data, errRead := os.ReadFile(source)
		if errRead != nil {
			return nil, fmt.Errorf("read Claude Code credentials: %w", errRead)
		}
		credentials = data
		configDir = filepath.Dir(source)
	}

	storage, errParse := claude.ParseClaudeCodeCredentials(credentials)
	if errParse != nil {
		return nil, errParse
	}
	for _, accountPath := range claudeCodeAccountPaths(configDir) {
		data, errRead := os.ReadFile(accountPath)
		if errRead != nil {
			continue
		}
		if errApply := claude.ApplyClaudeCodeAccount(storage, data); errApply != nil {
			log.Warnf("claude-import: ignoring %s: %v", accountPath, errApply)
			continue
		}
		if storage.Email != "" {
			break
		}
	}
	return storage, nil
}

// claudeCodeAccountPaths lists where Claude Code keeps the account profile for configDir.
// The default ~/.claude directory keeps it next to the directory as ~/.claude.json.
func claudeCodeAccountPaths(configDir string) []string {
	paths := []string{filepath.Join(configDir, claude.ClaudeCodeAccountFileName)}
	if home, errHome := os.UserHomeDir(); errHome == nil && configDir == filepath.Join(home, ".claude") {
		paths = append(paths, filepath.Join(home, claude.ClaudeCodeAccountFileName))
	}
	return paths
}

// readClaudeCodeKeychain reads the login Claude Code stored in the macOS keychain for
// configDir. The default ~/.claude directory may use either the bare service name (no
// CLAUDE_CONFIG_DIR) or the hashed one (CLAUDE_CONFIG_DIR pointing at it).
func readClaudeCodeKeychain(configDir string) ([]byte, error) {
	services := []string{claude.ClaudeCodeKeychainService(configDir)}
	if home, errHome := os.UserHomeDir(); errHome == nil && configDir == filepath.Join(home, ".claude") {
		services = append([]string{claude.ClaudeCodeKeychainService("")}, services...)
	}
	for _, service := range services {
		out, errExec := exec.Command("security", "find-generic-password", "-s", service, "-w").Output()
		if errExec == nil && len(strings.TrimSpace(string(out))) > 0 {
			return out, nil
		}
	}
	return nil, fmt.Errorf("no Claude Code login for %s in the keychain (tried %s); run `CLAUDE_CONFIG_DIR=%s claude` and log in, or unlock the keychain when running over SSH",
		configDir, strings.Join(services, ", "), configDir)
}
