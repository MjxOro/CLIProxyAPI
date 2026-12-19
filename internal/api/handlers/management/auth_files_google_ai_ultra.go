package management

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	googleaiauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth/googleai"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/misc"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	log "github.com/sirupsen/logrus"
)

// RequestGoogleAIUltraToken starts the Google AI Ultra plan sign-in: a loopback
// PKCE flow with DPoP (RFC 9449). The plan's per-user-quota endpoint only accepts
// tokens whose refresh grant is bound to a device-held DPoP key.
func (h *Handler) RequestGoogleAIUltraToken(c *gin.Context) {
	ctx := context.Background()
	ctx = PopulateAuthContext(ctx, c)

	sessionProxyURL := oauthSessionProxyURLFromContext(c)
	cfg := h.oauthConfigWithProxy(sessionProxyURL)

	state, errState := misc.GenerateRandomState()
	if errState != nil {
		log.Errorf("Failed to generate state parameter: %v", errState)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to generate state parameter"})
		return
	}
	pkce, errPKCE := googleaiauth.GeneratePKCECodes()
	if errPKCE != nil {
		log.Errorf("Failed to generate PKCE codes: %v", errPKCE)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to generate pkce codes"})
		return
	}

	// Loopback callback listener on an OS-assigned port (RFC 8252 desktop client).
	listener, errListen := net.Listen("tcp", "127.0.0.1:0")
	if errListen != nil {
		log.Errorf("google-ai-ultra: failed to bind loopback callback: %v", errListen)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to start callback server"})
		return
	}
	port := listener.Addr().(*net.TCPAddr).Port
	redirectURI := fmt.Sprintf("http://127.0.0.1:%d/oauth2callback", port)

	client := googleaiauth.NewClient(nil)
	authURL := client.BuildAuthURL(state, redirectURI, pkce)

	RegisterOAuthSessionWithProxy(state, googleaiauth.ProviderID, sessionProxyURL)

	callbackServer := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/oauth2callback" {
				http.NotFound(w, r)
				return
			}
			q := r.URL.Query()
			code := strings.TrimSpace(q.Get("code"))
			errMsg := firstNonEmpty(q.Get("error"), q.Get("error_description"))
			if callbackState := strings.TrimSpace(q.Get("state")); callbackState != "" && callbackState != state {
				errMsg = "state mismatch"
			}
			_, _ = WriteOAuthCallbackFileForPendingSession(cfg.AuthDir, googleaiauth.ProviderID, state, code, errMsg)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if errMsg != "" {
				_, _ = w.Write([]byte("<html><body><h3>Google AI Ultra sign-in failed</h3><p>You can close this window and return to the hub.</p></body></html>"))
				return
			}
			_, _ = w.Write([]byte("<html><body><h3>Google AI Ultra connected</h3><p>You can close this window and return to the hub.</p></body></html>"))
		}),
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      5 * time.Second,
	}
	go func() {
		_ = callbackServer.Serve(listener)
	}()
	go func() {
		// Stop the loopback listener when the sign-in session ends.
		for IsOAuthSessionPending(state, googleaiauth.ProviderID) {
			time.Sleep(500 * time.Millisecond)
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = callbackServer.Shutdown(shutdownCtx)
	}()

	go func() {
		defer func() {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = callbackServer.Shutdown(shutdownCtx)
		}()
		waitFile := filepath.Join(cfg.AuthDir, fmt.Sprintf(".oauth-%s-%s.oauth", googleaiauth.ProviderID, state))
		deadline := time.Now().Add(5 * time.Minute)
		var callbackCode string
		for {
			if !IsOAuthSessionPending(state, googleaiauth.ProviderID) {
				return
			}
			if time.Now().After(deadline) {
				SetOAuthSessionError(state, "OAuth flow timed out")
				return
			}
			if data, errRead := os.ReadFile(waitFile); errRead == nil {
				var payload map[string]string
				_ = json.Unmarshal(data, &payload)
				_ = os.Remove(waitFile)
				if errStr := strings.TrimSpace(payload["error"]); errStr != "" {
					SetOAuthSessionError(state, "Authentication failed: "+errStr)
					return
				}
				callbackCode = strings.TrimSpace(payload["code"])
				if callbackCode == "" {
					SetOAuthSessionError(state, "Authentication failed: code not found")
					return
				}
				break
			}
			time.Sleep(500 * time.Millisecond)
		}

		dpopKey, errKey := googleaiauth.GenerateDPoPKey()
		if errKey != nil {
			SetOAuthSessionError(state, "Failed to generate DPoP key")
			return
		}
		tokenResp, errExchange := client.ExchangeCode(ctx, callbackCode, redirectURI, pkce, dpopKey)
		if errExchange != nil {
			log.Errorf("google-ai-ultra: token exchange failed: %s", redactSessionProxyInString(errExchange.Error(), sessionProxyURL))
			SetOAuthSessionError(state, "Failed to exchange authorization code")
			return
		}
		if strings.TrimSpace(tokenResp.RefreshToken) == "" {
			SetOAuthSessionError(state, "Google did not return a refresh token; sign in again and approve offline access")
			return
		}

		email, sub := googleaiauth.ExtractIDTokenIdentity(tokenResp.IDToken)
		now := time.Now()
		metadata := map[string]any{
			"type":          googleaiauth.ProviderID,
			"auth_kind":     "oauth",
			"access_token":  tokenResp.AccessToken,
			"refresh_token": tokenResp.RefreshToken,
			"id_token":      tokenResp.IDToken,
			"token_type":    tokenResp.TokenType,
			"scope":         tokenResp.Scope,
			"dpop_key":      dpopKey.PrivateJWK(),
			"dpop_nonce":    tokenResp.DPoPNonce,
			"timestamp":     now.UnixMilli(),
			"base_url":      googleaiauth.DefaultBaseURL,
		}
		if tokenResp.ExpiresIn > 0 {
			metadata["expires_in"] = tokenResp.ExpiresIn
			metadata["expired"] = now.Add(time.Duration(tokenResp.ExpiresIn) * time.Second).UTC().Format(time.RFC3339)
		}
		if email != "" {
			metadata["email"] = email
		}
		if sub != "" {
			metadata["sub"] = sub
		}

		tokenStorage := &googleaiauth.TokenStorage{
			Type:         googleaiauth.ProviderID,
			AuthKind:     "oauth",
			AccessToken:  tokenResp.AccessToken,
			RefreshToken: tokenResp.RefreshToken,
			IDToken:      tokenResp.IDToken,
			Email:        email,
			Sub:          sub,
			DPoPKey:      dpopKey.PrivateJWK(),
			DPoPNonce:    tokenResp.DPoPNonce,
			Scope:        tokenResp.Scope,
			LastRefresh:  now.UTC().Format(time.RFC3339),
		}
		if exp, ok := metadata["expired"].(string); ok {
			tokenStorage.Expired = exp
		}

		fileStem := firstNonEmpty(email, sub, fmt.Sprintf("%d", now.UnixMilli()))
		fileName := fmt.Sprintf("google-ai-ultra-%s.json", sanitizeCredentialFileStem(fileStem))
		label := firstNonEmpty(email, "Google AI Ultra")
		record := &coreauth.Auth{
			ID:       fileName,
			Provider: googleaiauth.ProviderID,
			FileName: fileName,
			Label:    label,
			Storage:  tokenStorage,
			Metadata: metadata,
			Attributes: map[string]string{
				"auth_kind": "oauth",
				"base_url":  googleaiauth.DefaultBaseURL,
			},
		}
		applySessionProxyToAuthRecord(record, sessionProxyURL)
		if errGuard := claimOAuthSessionCommit(state, googleaiauth.ProviderID); errGuard != nil {
			return
		}
		savedPath, errSave := h.saveTokenRecord(ctx, record)
		if errSave != nil {
			log.Errorf("google-ai-ultra: failed to save token: %v", errSave)
			FailOAuthSessionCommit(state, "Failed to save token to file")
			return
		}
		CompleteOAuthSession(state)
		fmt.Printf("Authentication successful! Google AI Ultra token saved to %s\n", savedPath)
	}()

	c.JSON(http.StatusOK, gin.H{"status": "ok", "url": authURL, "state": state})
}

// sanitizeCredentialFileStem strips characters that would escape the auth-dir path.
func sanitizeCredentialFileStem(stem string) string {
	stem = strings.TrimSpace(stem)
	var b strings.Builder
	for _, r := range stem {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '@', r == '.', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "._-")
	if out == "" {
		return "account"
	}
	return out
}
