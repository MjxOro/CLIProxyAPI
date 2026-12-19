// Package googleai provides Google AI Ultra OAuth2 + RFC 9449 DPoP authentication and quota helpers.
package googleai

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sync/singleflight"
)

const (
	ProviderID                   = "google-ai-ultra"
	AuthorizeURL                 = "https://accounts.google.com/o/oauth2/v2/auth"
	TokenURL                     = "https://oauth2.googleapis.com/token"
	RevokeURL                    = "https://oauth2.googleapis.com/revoke"
	DefaultScope                 = "openid email profile https://www.googleapis.com/auth/generative-language.peruserquota"
	InteractionsPerUserQuotaPath = "/v1beta/interactions:createPerUserQuota"
	UsagePerUserQuotaURL         = "https://generativelanguage.googleapis.com/v1alpha:getUsagePerUserQuota"
	DefaultUserAgent             = "omp/19.8.3"
	DefaultBaseURL               = "https://generativelanguage.googleapis.com"

	// Google Desktop OAuth client allowlisted for omp (public client per RFC 8252).
	defaultClientID = "194450317564-ug6vj2221agtt49200ohh4oec2b3hbkl.apps.googleusercontent.com"
	// The OMP desktop client secret is not embedded here; set CLIPROXY_GOOGLE_AI_ULTRA_CLIENT_SECRET
	// (for example in deploy/hub/.env) when the token endpoint requires it.
	defaultClientSecret = ""

	// Signal header keys used to carry Google AI Ultra usage in QuotaState.Signals.
	QuotaSignalRemainingPercentage = "X-Google-Ai-Ultra-Remaining-Percentage"
	QuotaSignalResetTime           = "X-Google-Ai-Ultra-Reset-Time"

	requestTimeout = 30 * time.Second
)

var (
	ErrInvalidGrant       = errors.New("google-ai-ultra: invalid_grant")
	ErrUnauthorizedClient = errors.New("google-ai-ultra: unauthorized_client")

	refreshGroup singleflight.Group
)

type PKCECodes struct {
	CodeVerifier  string
	CodeChallenge string
}

type DPoPKey struct {
	PrivateKey *ecdsa.PrivateKey
	JWK        map[string]any
}

type TokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	TokenType    string `json:"token_type"`
	Scope        string `json:"scope"`
	ExpiresIn    int64  `json:"expires_in"`
	DPoPNonce    string `json:"dpop_nonce,omitempty"`
	Email        string `json:"email,omitempty"`
	Sub          string `json:"sub,omitempty"`
}

type ModelUsage struct {
	ModelID        string  `json:"modelId"`
	UsedPercentage float64 `json:"usedPercentage"`
}

type UsageResponse struct {
	RemainingPercentage float64      `json:"remainingPercentage"`
	ResetTime           string       `json:"resetTime"`
	ModelUsages         []ModelUsage `json:"modelUsages"`
}

type TokenStorage struct {
	Type         string         `json:"type"`
	AuthKind     string         `json:"auth_kind"`
	AccessToken  string         `json:"access_token"`
	RefreshToken string         `json:"refresh_token"`
	IDToken      string         `json:"id_token,omitempty"`
	Email        string         `json:"email,omitempty"`
	Sub          string         `json:"sub,omitempty"`
	DPoPKey      map[string]any `json:"dpop_key"`
	DPoPNonce    string         `json:"dpop_nonce,omitempty"`
	Scope        string         `json:"scope,omitempty"`
	Expired      string         `json:"expired,omitempty"`
	LastRefresh  string         `json:"last_refresh,omitempty"`

	Metadata map[string]any `json:"-"`
}

func (ts *TokenStorage) SetMetadata(meta map[string]any) {
	ts.Metadata = meta
}

// SaveTokenToFile persists the token record as JSON, merging injected metadata.
func (ts *TokenStorage) SaveTokenToFile(authFilePath string) error {
	ts.Type = ProviderID
	ts.AuthKind = "oauth"
	base := map[string]any{}
	if ts.Metadata != nil {
		for k, v := range ts.Metadata {
			base[k] = v
		}
	}
	raw, err := json.Marshal(ts)
	if err != nil {
		return err
	}
	var typed map[string]any
	if err = json.Unmarshal(raw, &typed); err != nil {
		return err
	}
	for k, v := range typed {
		base[k] = v
	}
	data, err := json.MarshalIndent(base, "", "  ")
	if err != nil {
		return err
	}
	if err = writeFileAtomic(authFilePath, data, 0o600); err != nil {
		return fmt.Errorf("google-ai-ultra token storage: %w", err)
	}
	return nil
}

type Client struct {
	HTTPClient        *http.Client
	AuthorizeEndpoint string
	TokenEndpoint     string
	RevokeEndpoint    string
	UsageEndpoint     string
	ClientID          string
	ClientSecret      string
	Now               func() time.Time
}

func NewClient(httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: requestTimeout}
	}
	return &Client{
		HTTPClient:        httpClient,
		AuthorizeEndpoint: AuthorizeURL,
		TokenEndpoint:     TokenURL,
		RevokeEndpoint:    RevokeURL,
		UsageEndpoint:     UsagePerUserQuotaURL,
		ClientID:          firstEnv("CLIPROXY_GOOGLE_AI_ULTRA_CLIENT_ID", defaultClientID),
		ClientSecret:      firstEnv("CLIPROXY_GOOGLE_AI_ULTRA_CLIENT_SECRET", defaultClientSecret),
		Now:               time.Now,
	}
}

func firstEnv(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func (c *Client) now() time.Time {
	if c != nil && c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) httpClient() *http.Client {
	if c != nil && c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: requestTimeout}
}

func b64url(b []byte) string {
	return base64.RawURLEncoding.EncodeToString(b)
}

func pad32(v *big.Int) []byte {
	out := make([]byte, 32)
	v.FillBytes(out)
	return out
}

func GeneratePKCECodes() (*PKCECodes, error) {
	verifier := make([]byte, 64)
	if _, err := rand.Read(verifier); err != nil {
		return nil, err
	}
	codeVerifier := b64url(verifier)
	sum := sha256.Sum256([]byte(codeVerifier))
	return &PKCECodes{CodeVerifier: codeVerifier, CodeChallenge: b64url(sum[:])}, nil
}

func GenerateDPoPKey() (*DPoPKey, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	key := &DPoPKey{PrivateKey: priv}
	key.JWK = key.PrivateJWK()
	return key, nil
}

func ParseDPoPKey(raw any) (*DPoPKey, error) {
	var m map[string]any
	switch v := raw.(type) {
	case map[string]any:
		m = v
	case []byte:
		if err := json.Unmarshal(v, &m); err != nil {
			return nil, fmt.Errorf("google-ai-ultra: parse dpop key: %w", err)
		}
	case string:
		if err := json.Unmarshal([]byte(v), &m); err != nil {
			return nil, fmt.Errorf("google-ai-ultra: parse dpop key: %w", err)
		}
	default:
		return nil, errors.New("google-ai-ultra: unsupported dpop key type")
	}
	if m["kty"] != "EC" || m["crv"] != "P-256" {
		return nil, errors.New("google-ai-ultra: dpop key must be EC P-256")
	}
	decodeField := func(name string) ([]byte, error) {
		s, _ := m[name].(string)
		if s == "" {
			return nil, fmt.Errorf("google-ai-ultra: dpop key missing %s", name)
		}
		return base64.RawURLEncoding.DecodeString(s)
	}
	xb, err := decodeField("x")
	if err != nil {
		return nil, err
	}
	yb, err := decodeField("y")
	if err != nil {
		return nil, err
	}
	db, err := decodeField("d")
	if err != nil {
		return nil, err
	}
	priv := &ecdsa.PrivateKey{
		PublicKey: ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(xb), Y: new(big.Int).SetBytes(yb)},
		D:         new(big.Int).SetBytes(db),
	}
	key := &DPoPKey{PrivateKey: priv}
	key.JWK = key.PrivateJWK()
	return key, nil
}

func (k *DPoPKey) PublicJWK() map[string]any {
	if k == nil || k.PrivateKey == nil {
		return nil
	}
	pub := &k.PrivateKey.PublicKey
	return map[string]any{
		"kty": "EC",
		"crv": "P-256",
		"x":   b64url(pad32(pub.X)),
		"y":   b64url(pad32(pub.Y)),
	}
}

func (k *DPoPKey) PrivateJWK() map[string]any {
	if k == nil || k.PrivateKey == nil {
		return nil
	}
	jwk := k.PublicJWK()
	jwk["d"] = b64url(pad32(k.PrivateKey.D))
	return jwk
}

func (k *DPoPKey) SignProof(htm, htu, jti, nonce string, iat time.Time) (string, error) {
	if k == nil || k.PrivateKey == nil {
		return "", errors.New("google-ai-ultra: nil dpop key")
	}
	header := map[string]any{"typ": "dpop+jwt", "alg": "ES256", "jwk": k.PublicJWK()}
	payload := map[string]any{
		"jti": jti,
		"htm": strings.ToUpper(htm),
		"htu": htu,
		"iat": iat.Unix(),
	}
	if nonce != "" {
		payload["nonce"] = nonce
	}
	hb, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	pb, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	signingInput := b64url(hb) + "." + b64url(pb)
	digest := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, k.PrivateKey, digest[:])
	if err != nil {
		return "", err
	}
	sig := append(pad32(r), pad32(s)...)
	return signingInput + "." + b64url(sig), nil
}

func ExchangeJTI(code string) string {
	sum := sha256.Sum256([]byte(code))
	return b64url(sum[:])
}

func VerifyProof(proofJWT string) (map[string]any, map[string]any, error) {
	parts := strings.Split(strings.TrimSpace(proofJWT), ".")
	if len(parts) != 3 {
		return nil, nil, errors.New("google-ai-ultra: malformed dpop proof")
	}
	hb, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, nil, err
	}
	pb, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, nil, err
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		return nil, nil, errors.New("google-ai-ultra: invalid dpop signature")
	}
	var header, payload map[string]any
	if err = json.Unmarshal(hb, &header); err != nil {
		return nil, nil, err
	}
	if err = json.Unmarshal(pb, &payload); err != nil {
		return nil, nil, err
	}
	if header["typ"] != "dpop+jwt" || header["alg"] != "ES256" {
		return nil, nil, errors.New("google-ai-ultra: unexpected dpop header")
	}
	jwk, _ := header["jwk"].(map[string]any)
	if jwk == nil || jwk["kty"] != "EC" || jwk["crv"] != "P-256" {
		return nil, nil, errors.New("google-ai-ultra: missing dpop jwk")
	}
	xb, errX := base64.RawURLEncoding.DecodeString(fmt.Sprint(jwk["x"]))
	yb, errY := base64.RawURLEncoding.DecodeString(fmt.Sprint(jwk["y"]))
	if errX != nil || errY != nil {
		return nil, nil, errors.New("google-ai-ultra: invalid dpop jwk coordinates")
	}
	pub := &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(xb), Y: new(big.Int).SetBytes(yb)}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r := new(big.Int).SetBytes(sig[:32])
	s := new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(pub, digest[:], r, s) {
		return nil, nil, errors.New("google-ai-ultra: dpop signature verification failed")
	}
	return header, payload, nil
}

func (c *Client) BuildAuthURL(state, redirectURI string, pkce *PKCECodes) string {
	q := url.Values{}
	q.Set("client_id", c.ClientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("response_type", "code")
	q.Set("scope", DefaultScope)
	q.Set("code_challenge", pkce.CodeChallenge)
	q.Set("code_challenge_method", "S256")
	q.Set("state", state)
	q.Set("access_type", "offline")
	return c.AuthorizeEndpoint + "?" + q.Encode()
}

func (c *Client) postToken(ctx context.Context, form url.Values, proof string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", DefaultUserAgent)
	if proof != "" {
		req.Header.Set("DPoP", proof)
	}
	return c.httpClient().Do(req)
}

func readTokenError(resp *http.Response) (string, string) {
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var payload struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(data, &payload)
	if payload.Error == "" {
		payload.Error = strings.TrimSpace(string(data))
	}
	return payload.Error, payload.Description
}

func (c *Client) ExchangeCode(ctx context.Context, code, redirectURI string, pkce *PKCECodes, dpopKey *DPoPKey) (*TokenResponse, error) {
	proof, err := dpopKey.SignProof("POST", c.TokenEndpoint, ExchangeJTI(code), "", c.now())
	if err != nil {
		return nil, err
	}
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("code_verifier", pkce.CodeVerifier)
	form.Set("redirect_uri", redirectURI)
	form.Set("client_id", c.ClientID)
	if c.ClientSecret != "" {
		form.Set("client_secret", c.ClientSecret)
	}
	resp, err := c.postToken(ctx, form, proof)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		codeStr, desc := readTokenError(resp)
		return nil, fmt.Errorf("google-ai-ultra: exchange failed (%d %s %s)", resp.StatusCode, codeStr, desc)
	}
	var out TokenResponse
	if err = json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("google-ai-ultra: decode token response: %w", err)
	}
	out.DPoPNonce = strings.TrimSpace(resp.Header.Get("DPoP-Nonce"))
	return &out, nil
}

func randomJTI() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("jti-%d", time.Now().UnixNano())
	}
	return b64url(b)
}

// RefreshToken redeems a DPoP-bound refresh grant. Concurrent calls for the same
// credentialID coalesce into one upstream refresh.
func (c *Client) RefreshToken(ctx context.Context, credentialID, refreshToken string, dpopKey *DPoPKey, dpopNonce string) (*TokenResponse, error) {
	key := strings.TrimSpace(credentialID)
	if key == "" {
		key = refreshToken
	}
	v, errVal, _ := refreshGroup.Do(key, func() (any, error) {
		nonce := strings.TrimSpace(dpopNonce)
		nonceRetried := false
		clockRetried := false
		var clockOffset time.Duration
		for {
			iat := c.now().Add(clockOffset)
			proof, err := dpopKey.SignProof("POST", c.TokenEndpoint, randomJTI(), nonce, iat)
			if err != nil {
				return nil, err
			}
			form := url.Values{}
			form.Set("grant_type", "refresh_token")
			form.Set("refresh_token", refreshToken)
			form.Set("client_id", c.ClientID)
			if c.ClientSecret != "" {
				form.Set("client_secret", c.ClientSecret)
			}
			resp, err := c.postToken(ctx, form, proof)
			if err != nil {
				return nil, err
			}
			if headerNonce := strings.TrimSpace(resp.Header.Get("DPoP-Nonce")); headerNonce != "" {
				nonce = headerNonce
			}
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				var out TokenResponse
				if errDecode := json.NewDecoder(resp.Body).Decode(&out); errDecode != nil {
					resp.Body.Close()
					return nil, fmt.Errorf("google-ai-ultra: decode refresh response: %w", errDecode)
				}
				resp.Body.Close()
				out.DPoPNonce = nonce
				return &out, nil
			}
			codeStr, desc := readTokenError(resp)
			serverDate := resp.Header.Get("Date")
			status := resp.StatusCode
			resp.Body.Close()
			if status == http.StatusBadRequest && codeStr == "use_dpop_nonce" && nonce != "" && !nonceRetried {
				nonceRetried = true
				continue
			}
			if status == http.StatusBadRequest && codeStr == "invalid_dpop_proof" && !clockRetried {
				if parsed, errDate := http.ParseTime(serverDate); errDate == nil {
					clockRetried = true
					clockOffset = parsed.Sub(c.now())
					continue
				}
			}
			switch codeStr {
			case "invalid_grant":
				return nil, fmt.Errorf("%w: %s", ErrInvalidGrant, desc)
			case "unauthorized_client":
				return nil, fmt.Errorf("%w: %s", ErrUnauthorizedClient, desc)
			default:
				return nil, fmt.Errorf("google-ai-ultra: refresh failed (%d %s %s)", status, codeStr, desc)
			}
		}
	})
	if errVal != nil {
		return nil, errVal
	}
	return v.(*TokenResponse), nil
}

func (c *Client) RevokeToken(ctx context.Context, token string) error {
	form := url.Values{}
	form.Set("token", token)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.RevokeEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		codeStr, desc := readTokenError(resp)
		return fmt.Errorf("google-ai-ultra: revoke failed (%d %s %s)", resp.StatusCode, codeStr, desc)
	}
	return nil
}

func (c *Client) FetchUsage(ctx context.Context, accessToken string) (*UsageResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.UsageEndpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(accessToken))
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", DefaultUserAgent)
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("google-ai-ultra: usage failed (%d %s)", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out UsageResponse
	if err = json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ExtractIDTokenIdentity decodes email/sub from an ID token returned over TLS by Google.
func ExtractIDTokenIdentity(idToken string) (email, sub string) {
	parts := strings.Split(strings.TrimSpace(idToken), ".")
	if len(parts) < 2 {
		return "", ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", ""
	}
	var claims struct {
		Email string `json:"email"`
		Sub   string `json:"sub"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return "", ""
	}
	return strings.TrimSpace(claims.Email), strings.TrimSpace(claims.Sub)
}

// writeFileAtomic writes data via a temp file in the same directory and renames it into place.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".google-ai-ultra-tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err = tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err = tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
