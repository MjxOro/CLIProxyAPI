package management

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/hubstats"
)

const (
	deviceLoginTTL          = 10 * time.Minute
	deviceLoginPollInterval = 5 * time.Second
	deviceLoginMaxActive    = 128
	deviceLoginStartWindow  = time.Minute
	deviceLoginStartLimit   = 5
	deviceLoginUserCodeLen  = 8
	deviceLoginUserCodeSet  = "23456789CFGHJMPQRVWX"
)

type deviceLoginSession struct {
	state     string // pending | approved | redeeming | redeemed | denied | expired
	userCode  string
	name      string
	approver  string
	createdAt time.Time
	expiresAt time.Time
	lastPoll  time.Time
}

type deviceLoginStore struct {
	mu         sync.Mutex
	now        func() time.Time
	sessions   map[string]*deviceLoginSession // keyed by sha256(device_code)
	byUserCode map[string]string              // user_code -> sha256(device_code)
	startTimes map[string][]time.Time         // client IP -> recent starts
}

func newDeviceLoginStore() *deviceLoginStore {
	return &deviceLoginStore{
		now:        time.Now,
		sessions:   make(map[string]*deviceLoginSession),
		byUserCode: make(map[string]string),
		startTimes: make(map[string][]time.Time),
	}
}

func deviceLoginHash(deviceCode string) string {
	sum := sha256.Sum256([]byte(deviceCode))
	return hex.EncodeToString(sum[:])
}

func normalizeDeviceUserCode(raw string) string {
	return strings.ToUpper(strings.TrimSpace(raw))
}

func isDeviceLoginActive(state string) bool {
	return state == "pending" || state == "approved" || state == "redeeming"
}

func (st *deviceLoginStore) purgeLocked(now time.Time) {
	for hash, sess := range st.sessions {
		if now.After(sess.expiresAt) && isDeviceLoginActive(sess.state) {
			sess.state = "expired"
		}
		if !isDeviceLoginActive(sess.state) && now.After(sess.expiresAt.Add(deviceLoginTTL)) {
			delete(st.sessions, hash)
			delete(st.byUserCode, sess.userCode)
		}
	}
}

func (st *deviceLoginStore) activeCountLocked() int {
	count := 0
	for _, sess := range st.sessions {
		if isDeviceLoginActive(sess.state) {
			count++
		}
	}
	return count
}

func (st *deviceLoginStore) allowStartLocked(ip string, now time.Time) bool {
	cutoff := now.Add(-deviceLoginStartWindow)
	times := st.startTimes[ip]
	kept := times[:0]
	for _, at := range times {
		if at.After(cutoff) {
			kept = append(kept, at)
		}
	}
	if len(kept) >= deviceLoginStartLimit {
		st.startTimes[ip] = kept
		return false
	}
	st.startTimes[ip] = append(kept, now)
	return true
}

func generateDeviceUserCode() (string, error) {
	var raw [deviceLoginUserCodeLen]byte
	if _, errRand := rand.Read(raw[:]); errRand != nil {
		return "", errRand
	}
	var out [deviceLoginUserCodeLen + 1]byte
	for i := range deviceLoginUserCodeLen {
		if i == 4 {
			out[i] = '-'
		}
		pos := i
		if i >= 4 {
			pos = i + 1
		}
		out[pos] = deviceLoginUserCodeSet[int(raw[i])%len(deviceLoginUserCodeSet)]
	}
	return string(out[:]), nil
}

func deviceOriginMatchesHost(origin *url.URL, requestHost string) bool {
	if origin == nil || origin.Host == "" || requestHost == "" {
		return false
	}
	if strings.EqualFold(origin.Host, requestHost) {
		return true
	}
	reqURL, errParse := url.Parse("http://" + requestHost)
	if errParse != nil || reqURL.Hostname() == "" {
		return false
	}
	return strings.EqualFold(origin.Hostname(), reqURL.Hostname())
}

func deviceLoginRejectCSRF(c *gin.Context) bool {
	contentType := strings.ToLower(strings.TrimSpace(c.GetHeader("Content-Type")))
	if contentType != "application/json" && !strings.HasPrefix(contentType, "application/json;") {
		c.JSON(http.StatusUnsupportedMediaType, gin.H{"error": "Content-Type must be application/json"})
		return true
	}
	if strings.EqualFold(strings.TrimSpace(c.GetHeader("Sec-Fetch-Site")), "cross-site") {
		c.JSON(http.StatusForbidden, gin.H{"error": "cross-site request rejected"})
		return true
	}
	origin := strings.TrimSpace(c.GetHeader("Origin"))
	if origin != "" {
		parsed, errParse := url.Parse(origin)
		requestHost := strings.TrimSpace(strings.Split(c.GetHeader("X-Forwarded-Host"), ",")[0])
		if requestHost == "" && c.Request != nil {
			requestHost = c.Request.Host
		}
		if errParse != nil || !deviceOriginMatchesHost(parsed, requestHost) {
			c.JSON(http.StatusForbidden, gin.H{"error": "origin mismatch"})
			return true
		}
	}
	return false
}

// DeviceLoginStart begins an RFC 8628-style device login for a terminal client.
// It is public: minting still requires an authenticated approval on the hub.
func (h *Handler) DeviceLoginStart(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var body struct {
		Name string `json:"name"`
	}
	if c.Request != nil && c.Request.Body != nil {
		if errBind := c.ShouldBindJSON(&body); errBind != nil && !errors.Is(errBind, io.EOF) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body"})
			return
		}
	}
	name := strings.ToLower(strings.TrimSpace(body.Name))
	if name != "" && !machineNamePattern.MatchString(name) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "name must be 1-24 lowercase letters, digits or dashes, starting with a letter or digit"})
		return
	}

	rawCode := make([]byte, 32)
	if _, errRand := rand.Read(rawCode); errRand != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to start device login"})
		return
	}
	deviceCode := base64.RawURLEncoding.EncodeToString(rawCode)
	hash := deviceLoginHash(deviceCode)

	st := h.deviceStore()
	now := st.now()
	clientIP := c.ClientIP()

	st.mu.Lock()
	st.purgeLocked(now)
	if !st.allowStartLocked(clientIP, now) {
		st.mu.Unlock()
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "too many device login requests"})
		return
	}
	if st.activeCountLocked() >= deviceLoginMaxActive {
		st.mu.Unlock()
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "too many pending device logins"})
		return
	}
	var userCode string
	for attempt := 0; attempt < 16; attempt++ {
		candidate, errGen := generateDeviceUserCode()
		if errGen != nil {
			st.mu.Unlock()
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to start device login"})
			return
		}
		if _, exists := st.byUserCode[candidate]; !exists {
			userCode = candidate
			break
		}
	}
	if userCode == "" {
		st.mu.Unlock()
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "failed to allocate device code"})
		return
	}
	st.sessions[hash] = &deviceLoginSession{
		state:     "pending",
		userCode:  userCode,
		name:      name,
		createdAt: now,
		expiresAt: now.Add(deviceLoginTTL),
	}
	st.byUserCode[userCode] = hash
	st.mu.Unlock()

	c.JSON(http.StatusOK, gin.H{
		"device_code":               deviceCode,
		"user_code":                 userCode,
		"verification_uri":          "/hub/subscriptions/",
		"verification_uri_complete": "/hub/subscriptions/?code=" + url.QueryEscape(userCode),
		"expires_in":                int(deviceLoginTTL / time.Second),
		"interval":                  int(deviceLoginPollInterval / time.Second),
	})
}

// DeviceLoginToken is polled by the terminal client until the user approves or denies.
func (h *Handler) DeviceLoginToken(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var body struct {
		DeviceCode string `json:"device_code"`
	}
	if errBind := c.ShouldBindJSON(&body); errBind != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
		return
	}
	deviceCode := strings.TrimSpace(body.DeviceCode)
	if deviceCode == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_grant"})
		return
	}
	hash := deviceLoginHash(deviceCode)

	st := h.deviceStore()
	now := st.now()
	st.mu.Lock()
	sess, ok := st.sessions[hash]
	if !ok {
		st.mu.Unlock()
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_grant"})
		return
	}
	if !now.Before(sess.expiresAt) {
		if isDeviceLoginActive(sess.state) {
			sess.state = "expired"
		}
		st.mu.Unlock()
		c.JSON(http.StatusBadRequest, gin.H{"error": "expired_token"})
		return
	}
	switch sess.state {
	case "pending":
		if !sess.lastPoll.IsZero() && now.Sub(sess.lastPoll) < deviceLoginPollInterval {
			st.mu.Unlock()
			c.JSON(http.StatusBadRequest, gin.H{"error": "slow_down"})
			return
		}
		sess.lastPoll = now
		st.mu.Unlock()
		c.JSON(http.StatusBadRequest, gin.H{"error": "authorization_pending"})
	case "denied":
		st.mu.Unlock()
		c.JSON(http.StatusBadRequest, gin.H{"error": "access_denied"})
	case "redeemed", "redeeming":
		st.mu.Unlock()
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_grant"})
	case "expired":
		st.mu.Unlock()
		c.JSON(http.StatusBadRequest, gin.H{"error": "expired_token"})
	case "approved":
		// Atomic single-use claim: only one concurrent poller may move approved -> redeeming.
		sess.state = "redeeming"
		name := sess.name
		st.mu.Unlock()
		h.completeDeviceLoginRedeem(c, st, sess, name)
	default:
		st.mu.Unlock()
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_grant"})
	}
}

func (h *Handler) completeDeviceLoginRedeem(c *gin.Context, st *deviceLoginStore, sess *deviceLoginSession, name string) {
	if name == "" || !machineNamePattern.MatchString(name) {
		st.mu.Lock()
		if sess.state == "redeeming" {
			sess.state = "denied"
		}
		st.mu.Unlock()
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
		return
	}

	key, status, message := h.mintDeviceMachineKey(c, name)
	if status != 0 {
		st.mu.Lock()
		if sess.state == "redeeming" {
			switch status {
			case http.StatusConflict:
				sess.state = "denied"
			default:
				if st.now().Before(sess.expiresAt) {
					sess.state = "approved"
				} else {
					sess.state = "expired"
				}
			}
		}
		st.mu.Unlock()
		c.JSON(status, gin.H{"error": message})
		return
	}

	st.mu.Lock()
	sess.state = "redeemed"
	st.mu.Unlock()

	c.JSON(http.StatusOK, gin.H{
		"id":   hubstats.KeyID(key),
		"name": name,
		"hint": hubstats.KeyHint(key),
		"key":  key,
	})
}

func (h *Handler) mintDeviceMachineKey(c *gin.Context, name string) (string, int, string) {
	secret := make([]byte, 16)
	if _, errRand := rand.Read(secret); errRand != nil {
		return "", http.StatusInternalServerError, "failed to generate machine credential"
	}
	key := name + "-" + hex.EncodeToString(secret)

	h.mu.Lock()
	if h.cfg == nil {
		h.mu.Unlock()
		return "", http.StatusInternalServerError, "configuration unavailable"
	}
	for _, existing := range h.cfg.APIKeys {
		if machineKeyName(existing) == name {
			h.mu.Unlock()
			return "", http.StatusConflict, "a machine with this name already exists"
		}
	}
	previous := h.cfg.APIKeys
	h.cfg.APIKeys = append(append([]string(nil), previous...), key)
	migrateV8 := false
	if c != nil {
		migrateV8 = c.GetBool(ConfigV8ContextKey)
	}
	if errSave := config.SaveConfigPreserveComments(h.configFilePath, h.cfg, migrateV8); errSave != nil {
		h.cfg.APIKeys = previous
		h.mu.Unlock()
		return "", http.StatusInternalServerError, "failed to save config"
	}
	snapshot := h.reloadSnapshotConfigLocked()
	h.mu.Unlock()

	reqCtx := context.Background()
	if c != nil && c.Request != nil {
		reqCtx = c.Request.Context()
	}
	h.reloadConfigAfterManagementSaveAsync(reqCtx, snapshot)
	return key, 0, ""
}

// DeviceLoginLookup returns pending device-login metadata for the hub approval UI.
// It never exposes the device_code or any minted credential.
func (h *Handler) DeviceLoginLookup(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	userCode := normalizeDeviceUserCode(c.Param("user_code"))
	st := h.deviceStore()
	now := st.now()
	st.mu.Lock()
	defer st.mu.Unlock()
	hash, ok := st.byUserCode[userCode]
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "device login not found"})
		return
	}
	sess, ok := st.sessions[hash]
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "device login not found"})
		return
	}
	state := sess.state
	if !now.Before(sess.expiresAt) && isDeviceLoginActive(state) {
		state = "expired"
	}
	c.JSON(http.StatusOK, gin.H{
		"user_code":  userCode,
		"state":      state,
		"name":       sess.name,
		"expires_at": sess.expiresAt.UTC().Format(time.RFC3339),
	})
}

// DeviceLoginApprove approves a pending device login and binds it to a machine name.
// The key is minted only when the terminal redeems the approval.
func (h *Handler) DeviceLoginApprove(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if deviceLoginRejectCSRF(c) {
		return
	}
	var body struct {
		UserCode string `json:"user_code"`
		Name     string `json:"name"`
	}
	if errBind := c.ShouldBindJSON(&body); errBind != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body"})
		return
	}
	userCode := normalizeDeviceUserCode(body.UserCode)
	name := strings.ToLower(strings.TrimSpace(body.Name))
	if !machineNamePattern.MatchString(name) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "name must be 1-24 lowercase letters, digits or dashes, starting with a letter or digit"})
		return
	}

	st := h.deviceStore()
	now := st.now()
	st.mu.Lock()
	hash, ok := st.byUserCode[userCode]
	if !ok {
		st.mu.Unlock()
		c.JSON(http.StatusNotFound, gin.H{"error": "device login not found"})
		return
	}
	sess, ok := st.sessions[hash]
	if !ok {
		st.mu.Unlock()
		c.JSON(http.StatusNotFound, gin.H{"error": "device login not found"})
		return
	}
	if !now.Before(sess.expiresAt) {
		if isDeviceLoginActive(sess.state) {
			sess.state = "expired"
		}
		st.mu.Unlock()
		c.JSON(http.StatusNotFound, gin.H{"error": "device login expired"})
		return
	}
	if sess.state != "pending" {
		st.mu.Unlock()
		c.JSON(http.StatusConflict, gin.H{"error": "device login is no longer pending"})
		return
	}
	st.mu.Unlock()

	h.mu.Lock()
	duplicate := false
	if h.cfg != nil {
		for _, existing := range h.cfg.APIKeys {
			if machineKeyName(existing) == name {
				duplicate = true
				break
			}
		}
	}
	h.mu.Unlock()
	if duplicate {
		c.JSON(http.StatusConflict, gin.H{"error": "a machine with this name already exists; revoke it first"})
		return
	}

	approver := strings.TrimSpace(c.GetHeader("X-Forwarded-Email"))
	if approver == "" {
		approver = strings.TrimSpace(c.GetHeader("X-Auth-Request-Email"))
	}
	st.mu.Lock()
	if sess.state != "pending" || !now.Before(sess.expiresAt) {
		st.mu.Unlock()
		c.JSON(http.StatusConflict, gin.H{"error": "device login is no longer pending"})
		return
	}
	sess.name = name
	sess.approver = approver
	sess.state = "approved"
	st.mu.Unlock()

	c.JSON(http.StatusOK, gin.H{"status": "approved", "user_code": userCode, "name": name})
}

// DeviceLoginDeny rejects a pending device login.
func (h *Handler) DeviceLoginDeny(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if deviceLoginRejectCSRF(c) {
		return
	}
	var body struct {
		UserCode string `json:"user_code"`
	}
	if errBind := c.ShouldBindJSON(&body); errBind != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body"})
		return
	}
	userCode := normalizeDeviceUserCode(body.UserCode)
	st := h.deviceStore()
	now := st.now()
	st.mu.Lock()
	defer st.mu.Unlock()
	hash, ok := st.byUserCode[userCode]
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "device login not found"})
		return
	}
	sess, ok := st.sessions[hash]
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "device login not found"})
		return
	}
	if !now.Before(sess.expiresAt) {
		if isDeviceLoginActive(sess.state) {
			sess.state = "expired"
		}
		c.JSON(http.StatusNotFound, gin.H{"error": "device login expired"})
		return
	}
	if sess.state != "pending" {
		c.JSON(http.StatusConflict, gin.H{"error": "device login is no longer pending"})
		return
	}
	sess.state = "denied"
	c.JSON(http.StatusOK, gin.H{"status": "denied", "user_code": userCode})
}
