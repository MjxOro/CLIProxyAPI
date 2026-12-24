// Package hubstats keeps the hub dashboard's activity data in a SQLite database: every
// upstream request (account, machine, model, tokens), the client keys (machines) that use
// the proxy and from where, rejected clients, and the last quota windows each account
// reported. Request handling only appends to an in-memory buffer; a background writer
// saves it every few seconds, and readers flush it first.
package hubstats

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"math"
	"strings"
	"sync"
	"time"
	"unicode"

	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
	log "github.com/sirupsen/logrus"
)

// maxPendingEvents bounds the unsaved request buffer if the database stops accepting
// writes; older unsaved events are dropped first.
const maxPendingEvents = 100_000

// ModelPricing holds USD prices per 1M tokens for one model. It is filled from live
// discovery metadata at request time and never stored in the database.
type ModelPricing struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cache_read,omitempty"`
	CacheWrite float64 `json:"cache_write,omitempty"`
}

// ModelUsage counts one model's requests and tokens for a credential.
type ModelUsage struct {
	Model            string        `json:"model"`
	Requests         int64         `json:"requests"`
	Failures         int64         `json:"failures"`
	InputTokens      int64         `json:"input_tokens"`
	OutputTokens     int64         `json:"output_tokens"`
	CacheReadTokens  int64         `json:"cache_read_tokens"`
	CacheWriteTokens int64         `json:"cache_write_tokens"`
	Pricing          *ModelPricing `json:"pricing,omitempty"`
}

// TokenUsage counts upstream model requests and tokens.
type TokenUsage struct {
	Requests         int64        `json:"requests"`
	Failures         int64        `json:"failures"`
	InputTokens      int64        `json:"input_tokens"`
	OutputTokens     int64        `json:"output_tokens"`
	CacheReadTokens  int64        `json:"cache_read_tokens"`
	CacheWriteTokens int64        `json:"cache_write_tokens"`
	LastRequestAt    time.Time    `json:"last_request_at,omitzero"`
	Models           []ModelUsage `json:"models,omitempty"`
}

// Client is one client key (normally one machine) that authenticated to the proxy.
type Client struct {
	// ID is a stable, non-secret identifier of the client key (see KeyID).
	ID string `json:"id"`
	// Key is a non-secret hint of the client key, e.g. "laptop-…9f3c".
	Key       string     `json:"key"`
	LastSeen  time.Time  `json:"last_seen"`
	LastIP    string     `json:"last_ip"`
	UserAgent string     `json:"user_agent"`
	Requests  int64      `json:"requests"`
	Usage     TokenUsage `json:"usage"`
}

// RejectedClient is a client address that presented a missing or wrong client key.
type RejectedClient struct {
	IP        string    `json:"ip"`
	UserAgent string    `json:"user_agent"`
	Attempts  int64     `json:"attempts"`
	LastSeen  time.Time `json:"last_seen"`
}

// Snapshot is the dashboard's view of the activity tables.
type Snapshot struct {
	Clients           []Client              `json:"clients"`
	Rejected          []RejectedClient      `json:"rejected"`
	Accounts          map[string]TokenUsage `json:"accounts"`
	TrackingStartedAt time.Time             `json:"tracking_started_at,omitzero"`
}

// SavedQuota is the last quota state an account reported, kept across restarts.
type SavedQuota struct {
	Provider   string
	ObservedAt time.Time
	// State is the provider quota state as JSON (coreauth.QuotaState).
	State []byte
}

// event is one upstream request, or an aggregate imported from the old JSON file.
type event struct {
	at       time.Time
	authID   string
	keyID    string
	provider string
	model    string
	point    Point
}

// pending holds writes not yet saved.
type pending struct {
	events   []event
	clients  map[string]*Client         // Requests is the unsaved increment
	rejected map[string]*RejectedClient // Attempts is the unsaved increment
	quotas   map[string]SavedQuota
}

func newPending() pending {
	return pending{clients: map[string]*Client{}, rejected: map[string]*RejectedClient{}, quotas: map[string]SavedQuota{}}
}

func (p *pending) empty() bool {
	return len(p.events) == 0 && len(p.clients) == 0 && len(p.rejected) == 0 && len(p.quotas) == 0
}

// Tracker records activity and serves it from the database. It is safe for concurrent
// use; until Open succeeds it records nothing and reports empty tables.
type Tracker struct {
	mu      sync.Mutex
	pending pending
	// flushMu serializes saving, so a reader's flush and the writer's never interleave.
	flushMu sync.Mutex
	db      *sql.DB
	stop    chan struct{}
	done    chan struct{}
	closing chan struct{}
	now     func() time.Time
}

// NewTracker returns a tracker without a database.
func NewTracker() *Tracker {
	return &Tracker{pending: newPending(), now: time.Now}
}

var defaultTracker = NewTracker()

func init() {
	coreusage.RegisterPlugin(defaultTracker)
}

// Default returns the process-wide tracker fed by the API middleware and usage records.
func Default() *Tracker { return defaultTracker }

func (t *Tracker) open() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.db != nil
}

// ObserveClient records an authenticated request from a client key.
func (t *Tracker) ObserveClient(key, ip, userAgent string) {
	if t == nil || !t.open() {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	id := KeyID(key)
	client := t.pending.clients[id]
	if client == nil {
		client = &Client{ID: id, Key: KeyHint(key)}
		t.pending.clients[id] = client
	}
	client.LastSeen = t.now()
	client.LastIP = ip
	client.UserAgent = truncate(userAgent)
	client.Requests++
}

// ObserveRejected records a request that failed client authentication.
func (t *Tracker) ObserveRejected(ip, userAgent string) {
	if t == nil || !t.open() {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	entry := t.pending.rejected[ip]
	if entry == nil {
		entry = &RejectedClient{IP: ip}
		t.pending.rejected[ip] = entry
	}
	entry.LastSeen = t.now()
	entry.UserAgent = truncate(userAgent)
	entry.Attempts++
}

// HandleUsage implements usage.Plugin: one event per upstream request, attributed to the
// credential that served it and the client key that asked.
func (t *Tracker) HandleUsage(_ context.Context, record coreusage.Record) {
	if t == nil || !t.open() {
		return
	}
	at := record.RequestedAt
	if at.IsZero() {
		at = t.now()
	}
	ev := event{
		at:       at,
		authID:   strings.TrimSpace(record.AuthID),
		provider: strings.TrimSpace(record.Provider),
		model:    strings.TrimSpace(record.Model),
		point:    pointFromRecord(record),
	}
	if strings.TrimSpace(record.APIKey) != "" {
		ev.keyID = KeyID(record.APIKey)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.pending.events) >= maxPendingEvents {
		t.pending.events = t.pending.events[1:]
	}
	t.pending.events = append(t.pending.events, ev)
}

// SaveQuota keeps an account's latest quota state; older observations are ignored.
func (t *Tracker) SaveQuota(authID string, quota SavedQuota) {
	if t == nil || !t.open() || authID == "" || quota.ObservedAt.IsZero() {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if current, ok := t.pending.quotas[authID]; ok && !quota.ObservedAt.After(current.ObservedAt) {
		return
	}
	t.pending.quotas[authID] = quota
}

// Snapshot returns the clients, rejected clients and per-account totals.
func (t *Tracker) Snapshot() Snapshot {
	snapshot := Snapshot{Clients: []Client{}, Rejected: []RejectedClient{}, Accounts: map[string]TokenUsage{}}
	db := t.flushForRead()
	if db == nil {
		return snapshot
	}
	loaded, errLoad := loadSnapshot(db)
	if errLoad != nil {
		log.Warnf("hub stats: read activity: %v", errLoad)
		return snapshot
	}
	return loaded
}

// Quotas returns the last saved quota state of every account.
func (t *Tracker) Quotas() map[string]SavedQuota {
	db := t.flushForRead()
	if db == nil {
		return map[string]SavedQuota{}
	}
	quotas, errLoad := loadQuotas(db)
	if errLoad != nil {
		log.Warnf("hub stats: read saved quotas: %v", errLoad)
		return map[string]SavedQuota{}
	}
	return quotas
}

// SetPlanPrice stores or clears the monthly subscription price for one credential ID.
// It fails when the database is not open or the input is invalid so callers can report
// the problem without corrupting stored prices.
func (t *Tracker) SetPlanPrice(accountID string, monthlyUSD *float64) error {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" || strings.ContainsFunc(accountID, unicode.IsControl) {
		return errors.New("invalid plan price account id")
	}
	if monthlyUSD != nil {
		price := *monthlyUSD
		if math.IsNaN(price) || math.IsInf(price, 0) || price < 0 {
			return errors.New("invalid plan price amount")
		}
		if price == 0 {
			price = 0 // normalize -0 to +0
		}
		monthlyUSD = &price
	}
	db := t.flushForRead()
	if db == nil {
		return errors.New("hub stats database is not open")
	}
	if monthlyUSD == nil {
		_, errDelete := db.Exec(`DELETE FROM plan_prices WHERE account_id = ?`, accountID)
		return errDelete
	}
	_, errUpsert := db.Exec(`INSERT INTO plan_prices (account_id, monthly_usd) VALUES (?, ?)
		ON CONFLICT (account_id) DO UPDATE SET monthly_usd = excluded.monthly_usd`, accountID, *monthlyUSD)
	return errUpsert
}

// PlanPrices returns the configured monthly plan prices keyed by credential ID.
func (t *Tracker) PlanPrices() map[string]float64 {
	prices := map[string]float64{}
	db := t.flushForRead()
	if db == nil {
		return prices
	}
	rows, errQuery := db.Query(`SELECT account_id, monthly_usd FROM plan_prices`)
	if errQuery != nil {
		log.Warnf("hub stats: read plan prices: %v", errQuery)
		return prices
	}
	for rows.Next() {
		var accountID string
		var price float64
		if errScan := rows.Scan(&accountID, &price); errScan != nil {
			log.Warnf("hub stats: skip unreadable plan price row: %v", errScan)
			continue
		}
		if strings.TrimSpace(accountID) == "" || strings.ContainsFunc(accountID, unicode.IsControl) {
			log.Warnf("hub stats: skip invalid plan price account id %q", accountID)
			continue
		}
		if math.IsNaN(price) || math.IsInf(price, 0) || price < 0 {
			log.Warnf("hub stats: skip invalid plan price for %q: %v", accountID, price)
			continue
		}
		if price == 0 {
			price = 0 // normalize -0 to +0
		}
		prices[accountID] = price
	}
	if errRows := closeRowsErr(rows); errRows != nil {
		log.Warnf("hub stats: read plan prices: %v", errRows)
	}
	return prices
}

// flushForRead saves pending writes so a read sees them, and returns the database.
func (t *Tracker) flushForRead() *sql.DB {
	if t == nil {
		return nil
	}
	if errFlush := t.flush(); errFlush != nil {
		log.Warnf("hub stats: %v", errFlush)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.db
}

func pointFromRecord(record coreusage.Record) Point {
	point := Point{Requests: 1, OutputTokens: record.Detail.OutputTokens}
	point.InputTokens, point.CacheReadTokens, point.CacheWriteTokens = inputBuckets(record)
	if record.Failed {
		point.Failures = 1
	}
	return point
}

// inputBuckets splits a record's input into uncached, cache-read and cache-write tokens, so the
// dashboard's hit rate means the same for every provider: OpenAI-style prompt_tokens include the
// cached tokens, Claude's input_tokens do not.
func inputBuckets(record coreusage.Record) (uncached, cacheRead, cacheWrite int64) {
	detail := record.Detail
	if detail.CacheReadTokens == 0 {
		detail.CacheReadTokens = detail.CachedTokens
	}
	if b := detail.TokenBreakdown; !b.Valid() || b.Quality != coreusage.TokenAccountingQualityComplete {
		detail.TokenBreakdown = coreusage.TokenBreakdown{}
		detail = coreusage.EnsureTokenBreakdownForProvider(detail, record.Provider, record.ExecutorType)
	}
	if b := detail.TokenBreakdown; b.Valid() && b.Quality == coreusage.TokenAccountingQualityComplete {
		return b.Input.UncachedTokens, b.Input.CacheReadTokens, b.Input.CacheWriteTokens
	}
	return detail.InputTokens, detail.CacheReadTokens, detail.CacheCreationTokens
}

// KeyHint renders a client key without revealing it: a readable name prefix such as
// "laptop-" is kept, the secret part is reduced to its last four characters.
func KeyHint(key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return "(no key)"
	}
	if len(key) < 12 {
		return "…" + key[len(key)-min(2, len(key)):]
	}
	prefix := key[:4]
	if dash := strings.IndexByte(key, '-'); dash > 0 && dash <= 32 && dash < len(key)-8 {
		prefix = key[:dash+1]
	}
	return prefix + "…" + key[len(key)-4:]
}

// KeyID identifies a client key without revealing it: the first 16 hex digits of its SHA-256.
func KeyID(key string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(key)))
	return hex.EncodeToString(sum[:8])
}

func truncate(value string) string {
	const maxLen = 160
	if len(value) > maxLen {
		return strings.ToValidUTF8(value[:maxLen], "")
	}
	return value
}
