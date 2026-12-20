package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/api/hubweb"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/hubstats"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/interfaces"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
)

const (
	deviceOracleStartPath   = "/v1/auth/device/start"
	deviceOracleTokenPath   = "/v1/auth/device/token"
	deviceOracleLookupPath  = "/v8/management/access/device/"
	deviceOracleApprovePath = "/v8/management/access/device/approve"
	deviceOracleDenyPath    = "/v8/management/access/device/deny"
	deviceOracleApprovalURI = "/hub/subscriptions/"
	deviceOracleKeysPageURI = "/hub/keys/"
	deviceOracleGateSecret  = "oracle-gate-secret-0123456789abcdef0123456789"
	deviceOracleExistingKey = "existing-0123456789abcdef0123456789abcdef"
)

var deviceOracleUserCodeRe = regexp.MustCompile(`^[2-9A-HJ-NP-Z]{4}-[2-9A-HJ-NP-Z]{4}$`)

type deviceOracleStartResp struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval"`
}

type deviceOracleTokenResp struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Hint  string `json:"hint"`
	Key   string `json:"key"`
	Error string `json:"error"`
}

type deviceOracleSpyLogger struct {
	mu      sync.Mutex
	entries []string
}

func (l *deviceOracleSpyLogger) IsEnabled() bool { return true }

func (l *deviceOracleSpyLogger) LogRequest(rawURL, method string, _ map[string][]string, body []byte, _ int, _ map[string][]string, response, _, _, _, _ []byte, _ []*interfaces.ErrorMessage, _ string, _, _ time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, method+" "+rawURL+" req="+string(body)+" resp="+string(response))
	return nil
}

func (l *deviceOracleSpyLogger) LogStreamingRequest(rawURL, method string, _ map[string][]string, body []byte, _ string) (logging.StreamingLogWriter, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, "STREAM "+method+" "+rawURL+" req="+string(body))
	return nil, nil
}

func newDeviceOracleServer(t *testing.T, spy *deviceOracleSpyLogger) *Server {
	t.Helper()
	t.Setenv("MANAGEMENT_GATE_SECRET", deviceOracleGateSecret)
	cfg := &config.Config{
		TrustedProxies: []string{"192.0.2.0/24"},
		SDKConfig: config.SDKConfig{
			APIKeys:    []string{deviceOracleExistingKey},
			RequestLog: spy != nil,
		},
	}
	opts := []ServerOption{WithLocalManagementPassword("oracle-local-pw")}
	if spy != nil {
		opts = append(opts, WithRequestLoggerFactory(func(*config.Config, string) logging.RequestLogger {
			return spy
		}))
	}
	s := newTestServerWithConfig(t, cfg, opts...)
	if errWrite := os.WriteFile(s.configFilePath, []byte("api-keys:\n  - "+deviceOracleExistingKey+"\n"), 0o600); errWrite != nil {
		t.Fatalf("write config fixture: %v", errWrite)
	}
	return s
}

func deviceOracleReq(s *Server, method, path string, body any, clientIP string, headers map[string]string) *httptest.ResponseRecorder {
	var raw []byte
	if body != nil {
		if str, ok := body.(string); ok {
			raw = []byte(str)
		} else {
			raw, _ = json.Marshal(body)
		}
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(raw))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.RemoteAddr = "192.0.2.10:12345"
	if clientIP != "" {
		req.Header.Set("X-Forwarded-For", clientIP)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.engine.ServeHTTP(rec, req)
	return rec
}

func deviceOracleGateHeaders() map[string]string {
	return map[string]string{
		"X-Management-Gate": deviceOracleGateSecret,
		"X-Forwarded-Email": "admin@example.com",
	}
}

func deviceOracleStart(t *testing.T, s *Server, clientIP string) deviceOracleStartResp {
	t.Helper()
	rec := deviceOracleReq(s, http.MethodPost, deviceOracleStartPath, map[string]string{"name": "laptop"}, clientIP, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST %s = %d, want 200; body=%s", deviceOracleStartPath, rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("start Cache-Control = %q, want no-store", cc)
	}
	var out deviceOracleStartResp
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode start: %v", err)
	}
	return out
}

func deviceOracleApprove(t *testing.T, s *Server, userCode, name string) *httptest.ResponseRecorder {
	t.Helper()
	return deviceOracleReq(s, http.MethodPost, deviceOracleApprovePath, map[string]string{
		"user_code": userCode,
		"name":      name,
	}, "198.51.100.1", deviceOracleGateHeaders())
}

// Covers TLA+ NoUnauthenticatedMint, SingleUseRedeem, RedeemedImpliesPersisted, TerminalStatesAbsorbing.
func TestDeviceLoginOracle_HappyPathAndSingleUse(t *testing.T) {
	spy := &deviceOracleSpyLogger{}
	s := newDeviceOracleServer(t, spy)

	start := deviceOracleStart(t, s, "198.51.100.1")
	if len(start.DeviceCode) < 43 {
		t.Fatalf("device_code too short: len=%d", len(start.DeviceCode))
	}
	if !deviceOracleUserCodeRe.MatchString(start.UserCode) {
		t.Fatalf("user_code %q does not match unambiguous XXXX-XXXX format", start.UserCode)
	}
	if start.ExpiresIn <= 0 || start.ExpiresIn > 600 || start.Interval < 5 {
		t.Fatalf("unexpected ttl/interval: expires_in=%d interval=%d", start.ExpiresIn, start.Interval)
	}
	if start.VerificationURI != deviceOracleApprovalURI || strings.Contains(start.VerificationURIComplete, start.DeviceCode) {
		t.Fatalf("bad verification URIs: uri=%q complete=%q (want %s)", start.VerificationURI, start.VerificationURIComplete, deviceOracleApprovalURI)
	}
	parsedComplete, errParse := url.Parse(start.VerificationURIComplete)
	if errParse != nil || parsedComplete.Path != deviceOracleApprovalURI || parsedComplete.Query().Get("code") != start.UserCode {
		t.Fatalf("verification_uri_complete %q must target %s?code=%s", start.VerificationURIComplete, deviceOracleApprovalURI, start.UserCode)
	}

	lookup := deviceOracleReq(s, http.MethodGet, deviceOracleLookupPath+start.UserCode, nil, "198.51.100.2", deviceOracleGateHeaders())
	if lookup.Code != http.StatusOK {
		t.Fatalf("GET lookup = %d, want 200; body=%s", lookup.Code, lookup.Body.String())
	}
	if strings.Contains(lookup.Body.String(), start.DeviceCode) {
		t.Fatal("lookup response leaked device_code")
	}

	approve := deviceOracleApprove(t, s, start.UserCode, "laptop")
	if approve.Code != http.StatusOK {
		t.Fatalf("approve = %d, want 200; body=%s", approve.Code, approve.Body.String())
	}
	if strings.Contains(approve.Body.String(), "laptop-") && strings.Contains(approve.Body.String(), `"key"`) {
		t.Fatal("approve response must not mint or return plaintext key")
	}

	tok := deviceOracleReq(s, http.MethodPost, deviceOracleTokenPath, map[string]string{"device_code": start.DeviceCode}, "198.51.100.1", nil)
	if tok.Code != http.StatusOK {
		t.Fatalf("token = %d, want 200; body=%s", tok.Code, tok.Body.String())
	}
	if cc := tok.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("token Cache-Control = %q, want no-store", cc)
	}
	var tr deviceOracleTokenResp
	if err := json.Unmarshal(tok.Body.Bytes(), &tr); err != nil {
		t.Fatalf("decode token: %v", err)
	}
	if tr.Name != "laptop" || !strings.HasPrefix(tr.Key, "laptop-") || len(tr.Key) != len("laptop-")+32 ||
		tr.ID != hubstats.KeyID(tr.Key) || tr.Hint != hubstats.KeyHint(tr.Key) {
		t.Fatalf("unexpected minted key payload: %+v", tr)
	}
	saved, errRead := os.ReadFile(s.configFilePath)
	if errRead != nil || strings.Count(string(saved), tr.Key) != 1 {
		t.Fatalf("config.yaml must contain minted key exactly once; err=%v", errRead)
	}

	// Single-use & absorbing terminal state: replay must fail without returning a key.
	replay := deviceOracleReq(s, http.MethodPost, deviceOracleTokenPath, map[string]string{"device_code": start.DeviceCode}, "198.51.100.3", nil)
	if replay.Code != http.StatusBadRequest || !strings.Contains(replay.Body.String(), "invalid_grant") || strings.Contains(replay.Body.String(), tr.Key) {
		t.Fatalf("replay = %d body=%s, want 400 invalid_grant without key", replay.Code, replay.Body.String())
	}

	// Request logging must never capture device_code or minted key.
	spy.mu.Lock()
	defer spy.mu.Unlock()
	for _, entry := range spy.entries {
		if strings.Contains(entry, "/v1/auth/device") || strings.Contains(entry, start.DeviceCode) || strings.Contains(entry, tr.Key) {
			t.Fatalf("request logger leaked sensitive device flow data: %s", entry)
		}
	}
}

func TestDeviceLoginOracle_AuthGateAndCSRFDefenses(t *testing.T) {
	s := newDeviceOracleServer(t, nil)
	start := deviceOracleStart(t, s, "198.51.100.1")

	badGate := map[string]string{"X-Management-Gate": strings.Repeat("x", len(deviceOracleGateSecret))}
	for _, hdrs := range []map[string]string{nil, badGate} {
		if rec := deviceOracleReq(s, http.MethodGet, deviceOracleLookupPath+start.UserCode, nil, "198.51.100.2", hdrs); rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
			t.Fatalf("unauthenticated lookup = %d, want 401/403", rec.Code)
		}
		if rec := deviceOracleReq(s, http.MethodPost, deviceOracleApprovePath, map[string]string{"user_code": start.UserCode, "name": "box"}, "198.51.100.2", hdrs); rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
			t.Fatalf("unauthenticated approve = %d, want 401/403", rec.Code)
		}
		if rec := deviceOracleReq(s, http.MethodPost, deviceOracleDenyPath, map[string]string{"user_code": start.UserCode}, "198.51.100.2", hdrs); rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
			t.Fatalf("unauthenticated deny = %d, want 401/403", rec.Code)
		}
	}

	// CSRF checks: non-JSON form POST, cross-site Sec-Fetch-Site, mismatched Origin, and GET must fail.
	formHdrs := deviceOracleGateHeaders()
	formHdrs["Content-Type"] = "application/x-www-form-urlencoded"
	if rec := deviceOracleReq(s, http.MethodPost, deviceOracleApprovePath, "user_code="+start.UserCode+"&name=box", "198.51.100.2", formHdrs); rec.Code != http.StatusUnsupportedMediaType && rec.Code != http.StatusBadRequest {
		t.Fatalf("form POST approve = %d, want 415/400", rec.Code)
	}
	crossSite := deviceOracleGateHeaders()
	crossSite["Sec-Fetch-Site"] = "cross-site"
	if rec := deviceOracleReq(s, http.MethodPost, deviceOracleApprovePath, map[string]string{"user_code": start.UserCode, "name": "box"}, "198.51.100.2", crossSite); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site approve = %d, want 403", rec.Code)
	}
	badOrigin := deviceOracleGateHeaders()
	badOrigin["Origin"] = "https://evil.example"
	if rec := deviceOracleReq(s, http.MethodPost, deviceOracleDenyPath, map[string]string{"user_code": start.UserCode}, "198.51.100.2", badOrigin); rec.Code != http.StatusForbidden {
		t.Fatalf("mismatched Origin deny = %d, want 403", rec.Code)
	}
	if rec := deviceOracleReq(s, http.MethodGet, deviceOracleApprovePath+"?user_code="+start.UserCode, nil, "198.51.100.2", deviceOracleGateHeaders()); rec.Code == http.StatusOK {
		t.Fatal("GET must never approve a device code")
	}
	if rec := deviceOracleReq(s, http.MethodPost, deviceOracleTokenPath, map[string]string{"device_code": start.DeviceCode}, "198.51.100.1", nil); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "authorization_pending") {
		t.Fatalf("session mutated after rejected attacks: %d %s", rec.Code, rec.Body.String())
	}
}

func TestDeviceLoginOracle_SlowDownDenyAndNameValidation(t *testing.T) {
	s := newDeviceOracleServer(t, nil)
	start := deviceOracleStart(t, s, "198.51.100.1")

	if rec := deviceOracleReq(s, http.MethodPost, deviceOracleTokenPath, map[string]string{"device_code": start.DeviceCode}, "198.51.100.1", nil); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "authorization_pending") {
		t.Fatalf("first poll = %d %s, want 400 authorization_pending", rec.Code, rec.Body.String())
	}
	// Immediate second poll while pending must trigger slow_down with no wall-clock sleep.
	if rec := deviceOracleReq(s, http.MethodPost, deviceOracleTokenPath, map[string]string{"device_code": start.DeviceCode}, "198.51.100.1", nil); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "slow_down") {
		t.Fatalf("second immediate poll = %d %s, want 400 slow_down", rec.Code, rec.Body.String())
	}
	if rec := deviceOracleApprove(t, s, start.UserCode, "Bad Name"); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid name approve = %d, want 400", rec.Code)
	}
	if rec := deviceOracleApprove(t, s, start.UserCode, "existing"); rec.Code != http.StatusConflict {
		t.Fatalf("duplicate name approve = %d, want 409", rec.Code)
	}
	if rec := deviceOracleReq(s, http.MethodPost, deviceOracleDenyPath, map[string]string{"user_code": start.UserCode}, "198.51.100.2", deviceOracleGateHeaders()); rec.Code != http.StatusOK {
		t.Fatalf("deny = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if rec := deviceOracleApprove(t, s, start.UserCode, "valid"); rec.Code != http.StatusConflict && rec.Code != http.StatusNotFound {
		t.Fatalf("approve after deny = %d, want 409/404", rec.Code)
	}
	if rec := deviceOracleReq(s, http.MethodPost, deviceOracleTokenPath, map[string]string{"device_code": start.DeviceCode}, "198.51.100.1", nil); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "access_denied") {
		t.Fatalf("poll denied = %d %s, want 400 access_denied", rec.Code, rec.Body.String())
	}
}

// Covers TLA+ SingleUseRedeem, RedeemMutualExclusion, and NoNameConflictMint under -race.
func TestDeviceLoginOracle_ConcurrentRedeemAndNameConflict(t *testing.T) {
	s := newDeviceOracleServer(t, nil)
	start := deviceOracleStart(t, s, "198.51.100.1")
	if rec := deviceOracleApprove(t, s, start.UserCode, "workstation"); rec.Code != http.StatusOK {
		t.Fatalf("approve = %d, want 200", rec.Code)
	}

	var okCount atomic.Int32
	var mintedKey sync.Map
	var wg sync.WaitGroup
	gate := make(chan struct{})
	for i := 0; i < 16; i++ {
		ip := "198.51.100." + strconv.Itoa(10+i)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			rec := deviceOracleReq(s, http.MethodPost, deviceOracleTokenPath, map[string]string{"device_code": start.DeviceCode}, ip, nil)
			if rec.Code == http.StatusOK {
				var tr deviceOracleTokenResp
				if err := json.Unmarshal(rec.Body.Bytes(), &tr); err == nil && tr.Key != "" {
					okCount.Add(1)
					mintedKey.Store(tr.Key, true)
				}
			} else if strings.Contains(rec.Body.String(), "workstation-") {
				t.Errorf("losing poller leaked key: %s", rec.Body.String())
			}
		}()
	}
	close(gate)
	wg.Wait()
	if okCount.Load() != 1 {
		t.Fatalf("concurrent redeem succeeded %d times, want exactly 1", okCount.Load())
	}

	// Name conflict created between approve and token must never overwrite or duplicate.
	s2 := deviceOracleStart(t, s, "198.51.100.2")
	if rec := deviceOracleApprove(t, s, s2.UserCode, "racebox"); rec.Code != http.StatusOK {
		t.Fatalf("approve s2 = %d, want 200", rec.Code)
	}
	if rec := deviceOracleReq(s, http.MethodPost, "/v8/management/access/machines", map[string]string{"name": "racebox"}, "198.51.100.2", deviceOracleGateHeaders()); rec.Code != http.StatusCreated {
		t.Fatalf("external create racebox = %d, want 201", rec.Code)
	}
	if rec := deviceOracleReq(s, http.MethodPost, deviceOracleTokenPath, map[string]string{"device_code": s2.DeviceCode}, "198.51.100.2", nil); rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), `"key"`) {
		t.Fatalf("name conflict minted key: %d %s", rec.Code, rec.Body.String())
	}
}

// Covers TLA+ BoundedCapacity and UniqueActiveUserCodes plus per-IP rate limiting.
func TestDeviceLoginOracle_BoundedCapacityAndRateLimit(t *testing.T) {
	s := newDeviceOracleServer(t, nil)
	seen := make(map[string]struct{}, 128)
	for i := 1; i <= 128; i++ {
		rec := deviceOracleReq(s, http.MethodPost, deviceOracleStartPath, nil, "198.51.100."+strconv.Itoa(i), nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("start #%d = %d, want 200; body=%s", i, rec.Code, rec.Body.String())
		}
		var out deviceOracleStartResp
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode start #%d: %v", i, err)
		}
		if _, dup := seen[out.UserCode]; dup {
			t.Fatalf("duplicate active user_code %q", out.UserCode)
		}
		seen[out.UserCode] = struct{}{}
	}
	over := deviceOracleReq(s, http.MethodPost, deviceOracleStartPath, nil, "198.51.100.200", nil)
	if over.Code != http.StatusTooManyRequests && over.Code != http.StatusServiceUnavailable {
		t.Fatalf("129th active start = %d, want 429/503", over.Code)
	}

	sRate := newDeviceOracleServer(t, nil)
	rateLimited := false
	for i := 0; i < 6; i++ {
		rec := deviceOracleReq(sRate, http.MethodPost, deviceOracleStartPath, nil, "203.0.113.9", nil)
		if rec.Code == http.StatusTooManyRequests {
			rateLimited = true
			break
		}
	}
	if !rateLimited {
		t.Fatal("expected per-IP rate limit (429) within 6 start requests from one IP")
	}
}

// Covers TLA+ RedeemedImpliesPersisted: failed config save must not return a key or burn the approval.
func TestDeviceLoginOracle_PersistFailureRollsBack(t *testing.T) {
	s := newDeviceOracleServer(t, nil)
	start := deviceOracleStart(t, s, "198.51.100.1")
	if rec := deviceOracleApprove(t, s, start.UserCode, "retrybox"); rec.Code != http.StatusOK {
		t.Fatalf("approve = %d, want 200", rec.Code)
	}
	orig, errRead := os.ReadFile(s.configFilePath)
	if errRead != nil {
		t.Fatal(errRead)
	}
	if err := os.Remove(s.configFilePath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(s.configFilePath, 0o700); err != nil {
		t.Fatal(err)
	}
	fail := deviceOracleReq(s, http.MethodPost, deviceOracleTokenPath, map[string]string{"device_code": start.DeviceCode}, "198.51.100.1", nil)
	if fail.Code != http.StatusInternalServerError || strings.Contains(fail.Body.String(), `"key"`) {
		t.Fatalf("save failure = %d body=%s, want 500 without key", fail.Code, fail.Body.String())
	}
	if err := os.Remove(s.configFilePath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.configFilePath, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	retry := deviceOracleReq(s, http.MethodPost, deviceOracleTokenPath, map[string]string{"device_code": start.DeviceCode}, "198.51.100.1", nil)
	if retry.Code != http.StatusOK || !strings.Contains(retry.Body.String(), "retrybox-") {
		t.Fatalf("retry after save recovery = %d body=%s, want 200 with key", retry.Code, retry.Body.String())
	}
}

var deviceOracleChunkRe = regexp.MustCompile(`/_next/static/chunks/[^"'\s<>\\]+\.js`)

func deviceOracleFetchChunks(t *testing.T, s *Server, pagePath string) string {
	t.Helper()
	pageRec := httptest.NewRecorder()
	s.engine.ServeHTTP(pageRec, httptest.NewRequest(http.MethodGet, pagePath, nil))
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200", pagePath, pageRec.Code)
	}
	matches := deviceOracleChunkRe.FindAllString(pageRec.Body.String(), -1)
	if len(matches) == 0 {
		t.Fatalf("GET %s HTML referenced no /_next/static/chunks/*.js assets", pagePath)
	}
	seen := make(map[string]struct{}, len(matches))
	var combined strings.Builder
	for _, chunkPath := range matches {
		if _, dup := seen[chunkPath]; dup {
			continue
		}
		seen[chunkPath] = struct{}{}
		rec := httptest.NewRecorder()
		s.engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, chunkPath, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", chunkPath, rec.Code)
		}
		combined.WriteString(rec.Body.String())
		combined.WriteByte('\n')
	}
	return combined.String()
}

// Covers TLA+ ApprovalUIOnlyOnSubscriptions and VerificationTargetsSubscriptions against the embedded hub build.
func TestDeviceLoginOracle_EmbeddedHubApprovalRoute(t *testing.T) {
	s := newTestServer(t)
	s.managementRoutesEnabled.Store(true)
	if !hubweb.Built() {
		t.Fatal("hubweb.Built() = false; run `bun run build` in web/hub so internal/api/hubweb/dist is updated")
	}

	subsChunks := deviceOracleFetchChunks(t, s, deviceOracleApprovalURI)
	for _, needle := range []string{"Approve a terminal sign-in", "/access/device/approve", "/access/device/deny"} {
		if !strings.Contains(subsChunks, needle) {
			t.Fatalf("embedded %s bundle missing %q", deviceOracleApprovalURI, needle)
		}
	}

	keysChunks := deviceOracleFetchChunks(t, s, deviceOracleKeysPageURI)
	for _, forbidden := range []string{"Approve a terminal sign-in", "/access/device/approve", "/access/device/deny"} {
		if strings.Contains(keysChunks, forbidden) {
			t.Fatalf("embedded %s bundle must not contain %q (moved to %s)", deviceOracleKeysPageURI, forbidden, deviceOracleApprovalURI)
		}
	}
}
