// Package hubstats keeps activity counters for the hub dashboard: which client keys
// (machines) use the proxy, from where, and how many tokens each client and each upstream
// credential consumed. PersistTo keeps them in a JSON file across restarts.
package hubstats

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
	"sync"
	"time"

	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

// maxEntries bounds each table; the least recently seen entry is evicted first.
const maxEntries = 256

// TokenUsage counts upstream model requests and tokens.
type TokenUsage struct {
	Requests         int64     `json:"requests"`
	Failures         int64     `json:"failures"`
	InputTokens      int64     `json:"input_tokens"`
	OutputTokens     int64     `json:"output_tokens"`
	CacheReadTokens  int64     `json:"cache_read_tokens"`
	CacheWriteTokens int64     `json:"cache_write_tokens"`
	LastRequestAt    time.Time `json:"last_request_at,omitzero"`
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

// Snapshot is a consistent copy of the tracker tables.
type Snapshot struct {
	Clients  []Client              `json:"clients"`
	Rejected []RejectedClient      `json:"rejected"`
	Accounts map[string]TokenUsage `json:"accounts"`
}

// Tracker aggregates client and credential activity. It is safe for concurrent use.
type Tracker struct {
	mu       sync.Mutex
	clients  map[string]*Client
	rejected map[string]*RejectedClient
	accounts map[string]*TokenUsage
	// hourly and daily hold usage history per account and machine (see history.go).
	hourly   map[historyKey]*Point
	daily    map[historyKey]*Point
	prunedAt time.Time
	// changes counts table updates so persistence can skip writes when nothing changed.
	changes uint64
	now     func() time.Time
}

// NewTracker returns an empty tracker.
func NewTracker() *Tracker {
	return &Tracker{
		clients:  make(map[string]*Client),
		rejected: make(map[string]*RejectedClient),
		accounts: make(map[string]*TokenUsage),
		hourly:   make(map[historyKey]*Point),
		daily:    make(map[historyKey]*Point),
		now:      time.Now,
	}
}

var defaultTracker = NewTracker()

func init() {
	coreusage.RegisterPlugin(defaultTracker)
}

// Default returns the process-wide tracker fed by the API middleware and usage records.
func Default() *Tracker { return defaultTracker }

// ObserveClient records an authenticated request from a client key.
func (t *Tracker) ObserveClient(key, ip, userAgent string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	client := t.clientLocked(key)
	client.LastSeen = t.now()
	client.LastIP = ip
	client.UserAgent = truncate(userAgent)
	client.Requests++
	t.changes++
}

// ObserveRejected records a request that failed client authentication.
func (t *Tracker) ObserveRejected(ip, userAgent string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	entry := t.rejected[ip]
	if entry == nil {
		evictOldest(t.rejected, func(e *RejectedClient) time.Time { return e.LastSeen })
		entry = &RejectedClient{IP: ip}
		t.rejected[ip] = entry
	}
	entry.LastSeen = t.now()
	entry.UserAgent = truncate(userAgent)
	entry.Attempts++
	t.changes++
}

// HandleUsage implements usage.Plugin, attributing each upstream request to its client
// key and to the credential that served it.
func (t *Tracker) HandleUsage(_ context.Context, record coreusage.Record) {
	if t == nil {
		return
	}
	at := record.RequestedAt
	if at.IsZero() {
		at = t.now()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.changes++
	if strings.TrimSpace(record.APIKey) != "" {
		addUsage(&t.clientLocked(record.APIKey).Usage, record, at)
	}
	if authID := strings.TrimSpace(record.AuthID); authID != "" {
		usage := t.accounts[authID]
		if usage == nil {
			evictOldest(t.accounts, func(u *TokenUsage) time.Time { return u.LastRequestAt })
			usage = &TokenUsage{}
			t.accounts[authID] = usage
		}
		addUsage(usage, record, at)
	}
	t.recordHistoryLocked(record, at)
}

// Snapshot copies the tables, most recently seen first.
func (t *Tracker) Snapshot() Snapshot {
	snapshot := Snapshot{Clients: []Client{}, Rejected: []RejectedClient{}, Accounts: map[string]TokenUsage{}}
	if t == nil {
		return snapshot
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, client := range t.clients {
		snapshot.Clients = append(snapshot.Clients, *client)
	}
	for _, rejected := range t.rejected {
		snapshot.Rejected = append(snapshot.Rejected, *rejected)
	}
	for id, usage := range t.accounts {
		snapshot.Accounts[id] = *usage
	}
	sort.Slice(snapshot.Clients, func(i, j int) bool { return snapshot.Clients[i].LastSeen.After(snapshot.Clients[j].LastSeen) })
	sort.Slice(snapshot.Rejected, func(i, j int) bool { return snapshot.Rejected[i].LastSeen.After(snapshot.Rejected[j].LastSeen) })
	return snapshot
}

func (t *Tracker) clientLocked(key string) *Client {
	id := KeyID(key)
	client := t.clients[id]
	if client == nil {
		evictOldest(t.clients, func(c *Client) time.Time { return c.LastSeen })
		client = &Client{ID: id, Key: KeyHint(key)}
		t.clients[id] = client
	}
	return client
}

func addUsage(usage *TokenUsage, record coreusage.Record, at time.Time) {
	usage.Requests++
	if record.Failed {
		usage.Failures++
	}
	usage.InputTokens += record.Detail.InputTokens
	usage.OutputTokens += record.Detail.OutputTokens
	cacheRead := record.Detail.CacheReadTokens
	if cacheRead == 0 {
		cacheRead = record.Detail.CachedTokens
	}
	usage.CacheReadTokens += cacheRead
	usage.CacheWriteTokens += record.Detail.CacheCreationTokens
	if at.After(usage.LastRequestAt) {
		usage.LastRequestAt = at
	}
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

// evictOldest makes room for one new entry when table is full.
func evictOldest[V any](table map[string]V, lastSeen func(V) time.Time) {
	if len(table) < maxEntries {
		return
	}
	var oldestKey string
	var oldest time.Time
	for key, value := range table {
		if seen := lastSeen(value); oldestKey == "" || seen.Before(oldest) {
			oldestKey, oldest = key, seen
		}
	}
	delete(table, oldestKey)
}
