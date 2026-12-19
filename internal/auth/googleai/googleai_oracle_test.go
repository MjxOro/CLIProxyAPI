package googleai

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDPoPKeyAndProofShapeAndCryptoVerify(t *testing.T) {
	key, err := GenerateDPoPKey()
	if err != nil {
		t.Fatalf("GenerateDPoPKey() error = %v", err)
	}
	pub := key.PublicJWK()
	priv := key.PrivateJWK()
	if pub["kty"] != "EC" || pub["crv"] != "P-256" {
		t.Fatalf("unexpected public JWK kty/crv: %#v", pub)
	}
	if _, hasD := pub["d"]; hasD {
		t.Fatalf("PublicJWK must not expose private key field d")
	}
	if d, _ := priv["d"].(string); d == "" {
		t.Fatalf("PrivateJWK missing d field: %#v", priv)
	}

	parsed, err := ParseDPoPKey(priv)
	if err != nil {
		t.Fatalf("ParseDPoPKey(PrivateJWK) error = %v", err)
	}

	now := time.Unix(1_800_000_000, 0).UTC()
	proof, err := parsed.SignProof("POST", TokenURL, "jti-123", "nonce-abc", now)
	if err != nil {
		t.Fatalf("SignProof() error = %v", err)
	}
	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		t.Fatalf("proof must have 3 compact JWS segments, got %d", len(parts))
	}

	hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("decode header: %v", err)
	}
	var hdr map[string]any
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil {
		t.Fatalf("unmarshal header: %v", err)
	}
	if hdr["typ"] != "dpop+jwt" || hdr["alg"] != "ES256" {
		t.Fatalf("unexpected DPoP header: %#v", hdr)
	}
	jwk, _ := hdr["jwk"].(map[string]any)
	if jwk == nil || jwk["kty"] != "EC" || jwk["crv"] != "P-256" {
		t.Fatalf("header jwk invalid: %#v", hdr["jwk"])
	}
	if _, hasD := jwk["d"]; hasD {
		t.Fatalf("DPoP proof header jwk must not contain private d")
	}

	payBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	var pay map[string]any
	if err := json.Unmarshal(payBytes, &pay); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if pay["htm"] != "POST" || pay["htu"] != TokenURL || pay["jti"] != "jti-123" || pay["nonce"] != "nonce-abc" {
		t.Fatalf("unexpected DPoP payload: %#v", pay)
	}
	if int64(pay["iat"].(float64)) != now.Unix() {
		t.Fatalf("iat = %v, want %d", pay["iat"], now.Unix())
	}

	// Verify JOSE raw 64-byte r||s signature directly against public JWK.
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("decode signature: %v", err)
	}
	if len(sig) != 64 {
		t.Fatalf("ES256 JOSE signature length = %d, want 64 (raw r||s)", len(sig))
	}
	xb, _ := base64.RawURLEncoding.DecodeString(jwk["x"].(string))
	yb, _ := base64.RawURLEncoding.DecodeString(jwk["y"].(string))
	pubKey := &ecdsa.PublicKey{
		Curve: elliptic.P256(),
		X:     new(big.Int).SetBytes(xb),
		Y:     new(big.Int).SetBytes(yb),
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r := new(big.Int).SetBytes(sig[:32])
	s := new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(pubKey, digest[:], r, s) {
		t.Fatalf("ECDSA signature verification failed for DPoP proof")
	}
}

func TestPKCEAndBuildAuthURL(t *testing.T) {
	pkce, err := GeneratePKCECodes()
	if err != nil {
		t.Fatalf("GeneratePKCECodes() error = %v", err)
	}
	if len(pkce.CodeVerifier) < 43 || pkce.CodeChallenge == "" {
		t.Fatalf("invalid PKCE codes: %+v", pkce)
	}
	sum := sha256.Sum256([]byte(pkce.CodeVerifier))
	wantChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
	if pkce.CodeChallenge != wantChallenge {
		t.Fatalf("CodeChallenge = %q, want S256 %q", pkce.CodeChallenge, wantChallenge)
	}

	c := NewClient(nil)
	rawURL := c.BuildAuthURL("state-xyz", "http://127.0.0.1:43210/oauth2callback", pkce)
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("BuildAuthURL returned invalid URL %q: %v", rawURL, err)
	}
	if !strings.HasPrefix(rawURL, AuthorizeURL) {
		t.Fatalf("auth URL = %q, want prefix %q", rawURL, AuthorizeURL)
	}
	q := u.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") != pkce.CodeChallenge {
		t.Fatalf("missing/invalid PKCE query params: %v", q)
	}
	if q.Get("state") != "state-xyz" || q.Get("redirect_uri") != "http://127.0.0.1:43210/oauth2callback" {
		t.Fatalf("unexpected state/redirect_uri: %v", q)
	}
	if !strings.Contains(q.Get("scope"), "https://www.googleapis.com/auth/generative-language.peruserquota") {
		t.Fatalf("scope missing peruserquota: %q", q.Get("scope"))
	}
}

func TestExchangeCodeUsesSHA256CodeJTI(t *testing.T) {
	key, err := GenerateDPoPKey()
	if err != nil {
		t.Fatalf("GenerateDPoPKey: %v", err)
	}
	pkce, err := GeneratePKCECodes()
	if err != nil {
		t.Fatalf("GeneratePKCECodes: %v", err)
	}

	const authCode = "4/0AeanS0-test-code"
	wantJTI := ExchangeJTI(authCode)
	sum := sha256.Sum256([]byte(authCode))
	if wantJTI != base64.RawURLEncoding.EncodeToString(sum[:]) {
		t.Fatalf("ExchangeJTI(%q) = %q, want base64url(sha256(code))", authCode, wantJTI)
	}

	var gotProof string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotProof = r.Header.Get("DPoP")
		w.Header().Set("DPoP-Nonce", "initial-nonce")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"at-1","refresh_token":"rt-1","expires_in":3600,"token_type":"DPoP"}`))
	}))
	defer srv.Close()

	c := NewClient(srv.Client())
	c.TokenEndpoint = srv.URL
	resp, err := c.ExchangeCode(context.Background(), authCode, "http://127.0.0.1:9999/oauth2callback", pkce, key)
	if err != nil {
		t.Fatalf("ExchangeCode() error = %v", err)
	}
	if resp.AccessToken != "at-1" || resp.DPoPNonce != "initial-nonce" {
		t.Fatalf("unexpected token response: %+v", resp)
	}
	_, payload, err := VerifyProof(gotProof)
	if err != nil {
		t.Fatalf("VerifyProof() error = %v", err)
	}
	if payload["jti"] != wantJTI {
		t.Fatalf("exchange DPoP jti = %v, want %q", payload["jti"], wantJTI)
	}
	if payload["htm"] != "POST" || payload["htu"] != srv.URL {
		t.Fatalf("exchange DPoP htm/htu = %v/%v, want POST/%s", payload["htm"], payload["htu"], srv.URL)
	}
}

func TestRefreshTokenRetriesAndDefinitiveErrors(t *testing.T) {
	key, err := GenerateDPoPKey()
	if err != nil {
		t.Fatalf("GenerateDPoPKey: %v", err)
	}

	t.Run("use_dpop_nonce retries once with fresh JTI and stores nonce", func(t *testing.T) {
		var attempts int32
		var jtis []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := atomic.AddInt32(&attempts, 1)
			_, pay, errV := VerifyProof(r.Header.Get("DPoP"))
			if errV != nil {
				t.Errorf("invalid DPoP proof on attempt %d: %v", n, errV)
			}
			jti, _ := pay["jti"].(string)
			jtis = append(jtis, jti)
			if n == 1 {
				w.Header().Set("DPoP-Nonce", "nonce-2")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"use_dpop_nonce"}`))
				return
			}
			if pay["nonce"] != "nonce-2" {
				t.Errorf("retry proof nonce = %v, want nonce-2", pay["nonce"])
			}
			w.Header().Set("DPoP-Nonce", "nonce-3")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"at-2","refresh_token":"rt-2","expires_in":3600}`))
		}))
		defer srv.Close()

		c := NewClient(srv.Client())
		c.TokenEndpoint = srv.URL
		resp, err := c.RefreshToken(context.Background(), "cred-nonce", "rt-1", key, "nonce-1")
		if err != nil {
			t.Fatalf("RefreshToken() error = %v", err)
		}
		if atomic.LoadInt32(&attempts) != 2 {
			t.Fatalf("attempts = %d, want 2", attempts)
		}
		if len(jtis) != 2 || jtis[0] == "" || jtis[0] == jtis[1] {
			t.Fatalf("TLA+ NoJTIReuse violated: jtis=%v", jtis)
		}
		if resp.AccessToken != "at-2" || resp.DPoPNonce != "nonce-3" {
			t.Fatalf("unexpected refresh response: %+v", resp)
		}
	})

	t.Run("invalid_dpop_proof retries once with Date clock offset and fresh JTI", func(t *testing.T) {
		serverNow := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
		clientSkewedNow := serverNow.Add(-10 * time.Minute)
		var attempts int32
		var jtis []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := atomic.AddInt32(&attempts, 1)
			_, pay, errV := VerifyProof(r.Header.Get("DPoP"))
			if errV != nil {
				t.Errorf("invalid DPoP proof: %v", errV)
			}
			jtis = append(jtis, pay["jti"].(string))
			if n == 1 {
				w.Header().Set("Date", serverNow.Format(http.TimeFormat))
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_dpop_proof"}`))
				return
			}
			iat := int64(pay["iat"].(float64))
			if iat < serverNow.Unix()-5 || iat > serverNow.Unix()+5 {
				t.Errorf("retry iat = %d, want near server Date %d", iat, serverNow.Unix())
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"at-skew","expires_in":3600}`))
		}))
		defer srv.Close()

		c := NewClient(srv.Client())
		c.TokenEndpoint = srv.URL
		c.Now = func() time.Time { return clientSkewedNow }
		resp, err := c.RefreshToken(context.Background(), "cred-skew", "rt-1", key, "")
		if err != nil {
			t.Fatalf("RefreshToken() error = %v", err)
		}
		if resp.AccessToken != "at-skew" {
			t.Fatalf("AccessToken = %q, want at-skew", resp.AccessToken)
		}
		if len(jtis) != 2 || jtis[0] == jtis[1] {
			t.Fatalf("TLA+ NoJTIReuse violated on skew retry: %v", jtis)
		}
	})

	t.Run("definitive invalid_grant and unauthorized_client return sentinel errors", func(t *testing.T) {
		for _, tc := range []struct {
			code string
			want error
		}{
			{"invalid_grant", ErrInvalidGrant},
			{"unauthorized_client", ErrUnauthorizedClient},
		} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"` + tc.code + `"}`))
			}))
			c := NewClient(srv.Client())
			c.TokenEndpoint = srv.URL
			_, err := c.RefreshToken(context.Background(), "cred-"+tc.code, "rt-bad", key, "")
			srv.Close()
			if !errors.Is(err, tc.want) {
				t.Fatalf("error for %s = %v, want errors.Is(_, %v)", tc.code, err, tc.want)
			}
		}
	})
}

// TestRefreshTokenSingleFlightConcurrencyInvariants enforces the TLA+ proven invariants
// (MutualExclusionSingleFlight, NoJTIReuse, MonotonicTokenAndNonce) under -race.
func TestRefreshTokenSingleFlightConcurrencyInvariants(t *testing.T) {
	key, err := GenerateDPoPKey()
	if err != nil {
		t.Fatalf("GenerateDPoPKey: %v", err)
	}

	var active, maxActive, totalCalls int32
	var jtiMu sync.Mutex
	seenJTIs := make(map[string]struct{})
	release := make(chan struct{})
	firstEntered := make(chan struct{}, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := atomic.AddInt32(&active, 1)
		defer atomic.AddInt32(&active, -1)
		for {
			prev := atomic.LoadInt32(&maxActive)
			if cur <= prev || atomic.CompareAndSwapInt32(&maxActive, prev, cur) {
				break
			}
		}
		atomic.AddInt32(&totalCalls, 1)
		_, pay, errV := VerifyProof(r.Header.Get("DPoP"))
		if errV == nil {
			jti, _ := pay["jti"].(string)
			jtiMu.Lock()
			if _, dup := seenJTIs[jti]; dup {
				t.Errorf("TLA+ NoJTIReuse violated: duplicate jti %q", jti)
			}
			seenJTIs[jti] = struct{}{}
			jtiMu.Unlock()
		}
		select {
		case firstEntered <- struct{}{}:
		default:
		}
		<-release
		w.Header().Set("DPoP-Nonce", "nonce-rotated")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"at-shared","refresh_token":"rt-shared","expires_in":3600}`))
	}))
	defer srv.Close()

	c := NewClient(srv.Client())
	c.TokenEndpoint = srv.URL

	const workers = 8
	var wg sync.WaitGroup
	results := make([]*TokenResponse, workers)
	errs := make([]error, workers)

	// Start first worker and wait until it enters upstream so remaining workers overlap deterministically.
	wg.Add(1)
	go func() {
		defer wg.Done()
		results[0], errs[0] = c.RefreshToken(context.Background(), "cred-concurrent", "rt-1", key, "nonce-0")
	}()
	select {
	case <-firstEntered:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("timed out waiting for first refresh worker to reach upstream")
	}
	for i := 1; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = c.RefreshToken(context.Background(), "cred-concurrent", "rt-1", key, "nonce-0")
		}(i)
	}
	// Brief yield so concurrent workers queue behind single-flight before releasing upstream.
	time.Sleep(25 * time.Millisecond)
	close(release)
	wg.Wait()

	if atomic.LoadInt32(&maxActive) != 1 {
		t.Fatalf("TLA+ MutualExclusionSingleFlight violated: max concurrent upstream refreshes = %d, want 1", maxActive)
	}
	if atomic.LoadInt32(&totalCalls) != 1 {
		t.Fatalf("expected single-flight coalescing (1 upstream call), got %d", totalCalls)
	}
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("worker %d error = %v", i, errs[i])
		}
		if results[i] == nil || results[i].AccessToken != "at-shared" || results[i].DPoPNonce != "nonce-rotated" {
			t.Fatalf("worker %d got stale/missing result: %+v", i, results[i])
		}
	}
}

func TestFetchUsagePerUserQuota(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer ultra-access-token" {
			t.Errorf("Authorization = %q, want Bearer ultra-access-token", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"remainingPercentage":62.5,"resetTime":"2027-01-01T00:00:00Z","modelUsages":[{"modelId":"gemini-4-neon","usedPercentage":37.5}]}`))
	}))
	defer srv.Close()

	c := NewClient(srv.Client())
	c.UsageEndpoint = srv.URL
	usage, err := c.FetchUsage(context.Background(), "ultra-access-token")
	if err != nil {
		t.Fatalf("FetchUsage() error = %v", err)
	}
	if usage.RemainingPercentage != 62.5 || usage.ResetTime != "2027-01-01T00:00:00Z" || len(usage.ModelUsages) != 1 {
		t.Fatalf("unexpected usage response: %+v", usage)
	}
}
