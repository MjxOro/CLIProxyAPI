package hubstats

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	log "github.com/sirupsen/logrus"
	// Pure-Go SQLite driver, so the hub builds without cgo.
	_ "modernc.org/sqlite"
)

const (
	// flushEvery is how often buffered activity is saved.
	flushEvery = 3 * time.Second
	// eventRetention bounds the per-request history.
	eventRetention = 400 * 24 * time.Hour
	// maxRejected bounds the rejected-client table (scanners rotate addresses).
	maxRejected = 256
)

// schema creates the tables. Timestamps are unix milliseconds; 0 means unknown.
const schema = `
CREATE TABLE IF NOT EXISTS usage_events (
	at                 INTEGER NOT NULL,
	auth_id            TEXT    NOT NULL DEFAULT '',
	key_id             TEXT    NOT NULL DEFAULT '',
	provider           TEXT    NOT NULL DEFAULT '',
	model              TEXT    NOT NULL DEFAULT '',
	requests           INTEGER NOT NULL DEFAULT 1,
	failures           INTEGER NOT NULL DEFAULT 0,
	input_tokens       INTEGER NOT NULL DEFAULT 0,
	output_tokens      INTEGER NOT NULL DEFAULT 0,
	cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
	cache_write_tokens INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS usage_events_at ON usage_events (at);
CREATE TABLE IF NOT EXISTS usage_totals (
	kind               TEXT    NOT NULL,
	id                 TEXT    NOT NULL,
	requests           INTEGER NOT NULL DEFAULT 0,
	failures           INTEGER NOT NULL DEFAULT 0,
	input_tokens       INTEGER NOT NULL DEFAULT 0,
	output_tokens      INTEGER NOT NULL DEFAULT 0,
	cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
	cache_write_tokens INTEGER NOT NULL DEFAULT 0,
	last_request_at    INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (kind, id)
);
CREATE TABLE IF NOT EXISTS clients (
	id         TEXT PRIMARY KEY,
	key_hint   TEXT    NOT NULL DEFAULT '',
	last_seen  INTEGER NOT NULL DEFAULT 0,
	last_ip    TEXT    NOT NULL DEFAULT '',
	user_agent TEXT    NOT NULL DEFAULT '',
	requests   INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS rejected (
	ip         TEXT PRIMARY KEY,
	user_agent TEXT    NOT NULL DEFAULT '',
	attempts   INTEGER NOT NULL DEFAULT 0,
	last_seen  INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS quota_snapshots (
	auth_id     TEXT PRIMARY KEY,
	provider    TEXT    NOT NULL DEFAULT '',
	observed_at INTEGER NOT NULL,
	state       TEXT    NOT NULL
);
CREATE TABLE IF NOT EXISTS model_totals (
	auth_id            TEXT    NOT NULL,
	model              TEXT    NOT NULL,
	requests           INTEGER NOT NULL DEFAULT 0,
	failures           INTEGER NOT NULL DEFAULT 0,
	input_tokens       INTEGER NOT NULL DEFAULT 0,
	output_tokens      INTEGER NOT NULL DEFAULT 0,
	cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
	cache_write_tokens INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (auth_id, model)
);
CREATE TABLE IF NOT EXISTS plan_prices (
	account_id  TEXT PRIMARY KEY,
	monthly_usd REAL NOT NULL
);
CREATE TABLE IF NOT EXISTS meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);`

// Open attaches the SQLite database at path (created if missing, owner-only), imports
// legacyJSON (the old hubstats.json) once if it exists, and starts the background writer.
// Call Close on shutdown to save the last writes. A tracker holds one database at a time.
func (t *Tracker) Open(path, legacyJSON string) error {
	if t.open() {
		return errors.New("the hub stats database is already open")
	}
	if path != ":memory:" {
		// SQLite gives the -wal and -shm files the database file's mode, so create it
		// owner-only first; existing files are tightened too.
		restrictFiles(path, path+"-wal", path+"-shm")
		file, errCreate := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
		if errCreate != nil {
			return fmt.Errorf("create %s: %w", path, errCreate)
		}
		if errClose := file.Close(); errClose != nil {
			log.Debugf("hub stats: close %s: %v", path, errClose)
		}
	}
	db, errOpen := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)")
	if errOpen != nil {
		return fmt.Errorf("open %s: %w", path, errOpen)
	}
	// One connection: writes are batched, and an in-memory database stays one database.
	db.SetMaxOpenConns(1)
	if _, errSchema := db.Exec(schema); errSchema != nil {
		closeDB(db)
		return fmt.Errorf("create tables in %s: %w", path, errSchema)
	}
	if errBackfill := backfillModelTotals(db); errBackfill != nil {
		closeDB(db)
		return fmt.Errorf("backfill model totals in %s: %w", path, errBackfill)
	}
	if legacyJSON != "" {
		if errImport := importLegacy(db, legacyJSON); errImport != nil {
			log.Warnf("hub stats: could not import %s: %v", legacyJSON, errImport)
		}
	}
	if errPrune := prune(db, time.Now()); errPrune != nil {
		log.Warnf("hub stats: %v", errPrune)
	}

	t.mu.Lock()
	if t.db != nil || t.closing != nil {
		t.mu.Unlock()
		closeDB(db)
		return errors.New("the hub stats database is already open")
	}
	t.db = db
	t.stop = make(chan struct{})
	t.done = make(chan struct{})
	stop, done := t.stop, t.done
	t.mu.Unlock()
	go t.writeLoop(stop, done)
	return nil
}

// Close saves pending writes and closes the database. Concurrent callers wait for the
// active shutdown to finish so Close returns only after SQLite is closed.
func (t *Tracker) Close() {
	if t == nil {
		return
	}
	t.mu.Lock()
	stop, done := t.stop, t.done
	if stop == nil {
		closing := t.closing
		t.mu.Unlock()
		if closing != nil {
			<-closing
		}
		return
	}
	closing := make(chan struct{})
	t.stop = nil
	t.closing = closing
	t.mu.Unlock()

	defer func() {
		t.mu.Lock()
		if t.closing == closing {
			t.closing = nil
		}
		t.mu.Unlock()
		close(closing)
	}()

	close(stop)
	<-done
	if errFlush := t.flush(); errFlush != nil {
		log.Warnf("hub stats: %v", errFlush)
	}
	t.flushMu.Lock()
	t.mu.Lock()
	db := t.db
	t.db = nil
	t.pending = newPending()
	t.mu.Unlock()
	t.flushMu.Unlock()
	closeDB(db)
}

func (t *Tracker) writeLoop(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(flushEvery)
	defer ticker.Stop()
	lastPrune := time.Now()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
		}
		if errFlush := t.flush(); errFlush != nil {
			log.Warnf("hub stats: %v", errFlush)
		}
		if time.Since(lastPrune) < 6*time.Hour {
			continue
		}
		lastPrune = time.Now()
		t.mu.Lock()
		db := t.db
		t.mu.Unlock()
		if db != nil {
			if errPrune := prune(db, lastPrune); errPrune != nil {
				log.Warnf("hub stats: %v", errPrune)
			}
		}
	}
}

// flush saves pending writes in one transaction. On failure they stay pending.
func (t *Tracker) flush() error {
	t.flushMu.Lock()
	defer t.flushMu.Unlock()
	t.mu.Lock()
	db := t.db
	if db == nil || t.pending.empty() {
		t.mu.Unlock()
		return nil
	}
	batch := t.pending
	t.pending = newPending()
	t.mu.Unlock()

	if errWrite := writeBatch(db, batch); errWrite != nil {
		t.mu.Lock()
		t.pending = mergePending(batch, t.pending)
		t.mu.Unlock()
		return fmt.Errorf("save activity: %w", errWrite)
	}
	return nil
}

// mergePending puts an unsaved older batch back in front of newer pending writes.
func mergePending(older, newer pending) pending {
	merged := newPending()
	merged.events = append(older.events, newer.events...)
	if extra := len(merged.events) - maxPendingEvents; extra > 0 {
		merged.events = merged.events[extra:]
	}
	merged.clients = older.clients
	for id, client := range newer.clients {
		if previous, ok := merged.clients[id]; ok {
			client.Requests += previous.Requests
		}
		merged.clients[id] = client
	}
	merged.rejected = older.rejected
	for ip, entry := range newer.rejected {
		if previous, ok := merged.rejected[ip]; ok {
			entry.Attempts += previous.Attempts
		}
		merged.rejected[ip] = entry
	}
	merged.quotas = older.quotas
	for id, quota := range newer.quotas {
		if previous, ok := merged.quotas[id]; !ok || quota.ObservedAt.After(previous.ObservedAt) {
			merged.quotas[id] = quota
		}
	}
	return merged
}

type totalsKey struct{ kind, id string }

type modelKey struct{ authID, model string }

func writeBatch(db *sql.DB, batch pending) (errTx error) {
	tx, errBegin := db.Begin()
	if errBegin != nil {
		return errBegin
	}
	defer func() {
		if errTx != nil {
			if errRollback := tx.Rollback(); errRollback != nil && !errors.Is(errRollback, sql.ErrTxDone) {
				log.Debugf("hub stats: rollback: %v", errRollback)
			}
		}
	}()

	totals := map[totalsKey]*TokenUsage{}
	addTotal := func(kind, id string, ev event) {
		if id == "" {
			return
		}
		key := totalsKey{kind, id}
		usage := totals[key]
		if usage == nil {
			usage = &TokenUsage{}
			totals[key] = usage
		}
		usage.Requests += ev.point.Requests
		usage.Failures += ev.point.Failures
		usage.InputTokens += ev.point.InputTokens
		usage.OutputTokens += ev.point.OutputTokens
		usage.CacheReadTokens += ev.point.CacheReadTokens
		usage.CacheWriteTokens += ev.point.CacheWriteTokens
		if ev.at.After(usage.LastRequestAt) {
			usage.LastRequestAt = ev.at
		}
	}
	modelTotals := map[modelKey]*ModelUsage{}
	addModelTotal := func(ev event) {
		if ev.authID == "" {
			return
		}
		key := modelKey{ev.authID, ev.model}
		usage := modelTotals[key]
		if usage == nil {
			usage = &ModelUsage{Model: ev.model}
			modelTotals[key] = usage
		}
		usage.Requests += ev.point.Requests
		usage.Failures += ev.point.Failures
		usage.InputTokens += ev.point.InputTokens
		usage.OutputTokens += ev.point.OutputTokens
		usage.CacheReadTokens += ev.point.CacheReadTokens
		usage.CacheWriteTokens += ev.point.CacheWriteTokens
	}
	for _, ev := range batch.events {
		if errInsert := insertEvent(tx, ev); errInsert != nil {
			return errInsert
		}
		addTotal(kindAccount, ev.authID, ev)
		addTotal(kindMachine, ev.keyID, ev)
		addModelTotal(ev)
	}
	for key, usage := range totals {
		if errTotals := addTotals(tx, key.kind, key.id, *usage); errTotals != nil {
			return errTotals
		}
	}
	for key, usage := range modelTotals {
		if errModel := addModelTotals(tx, key.authID, *usage); errModel != nil {
			return errModel
		}
	}
	for _, client := range batch.clients {
		if _, errClient := tx.Exec(`INSERT INTO clients (id, key_hint, last_seen, last_ip, user_agent, requests) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (id) DO UPDATE SET key_hint = excluded.key_hint, last_seen = excluded.last_seen, last_ip = excluded.last_ip,
				user_agent = excluded.user_agent, requests = clients.requests + excluded.requests`,
			client.ID, client.Key, millis(client.LastSeen), client.LastIP, client.UserAgent, client.Requests); errClient != nil {
			return errClient
		}
	}
	for _, entry := range batch.rejected {
		if _, errRejected := tx.Exec(`INSERT INTO rejected (ip, user_agent, attempts, last_seen) VALUES (?, ?, ?, ?)
			ON CONFLICT (ip) DO UPDATE SET user_agent = excluded.user_agent, last_seen = excluded.last_seen,
				attempts = rejected.attempts + excluded.attempts`,
			entry.IP, entry.UserAgent, entry.Attempts, millis(entry.LastSeen)); errRejected != nil {
			return errRejected
		}
	}
	for authID, quota := range batch.quotas {
		if _, errQuota := tx.Exec(`INSERT INTO quota_snapshots (auth_id, provider, observed_at, state) VALUES (?, ?, ?, ?)
			ON CONFLICT (auth_id) DO UPDATE SET provider = excluded.provider, observed_at = excluded.observed_at, state = excluded.state
			WHERE excluded.observed_at > quota_snapshots.observed_at`,
			authID, quota.Provider, millis(quota.ObservedAt), string(quota.State)); errQuota != nil {
			return errQuota
		}
	}
	return tx.Commit()
}

type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func insertEvent(tx execer, ev event) error {
	_, errInsert := tx.Exec(`INSERT INTO usage_events (at, auth_id, key_id, provider, model, requests, failures,
		input_tokens, output_tokens, cache_read_tokens, cache_write_tokens) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		millis(ev.at), ev.authID, ev.keyID, ev.provider, ev.model, ev.point.Requests, ev.point.Failures,
		ev.point.InputTokens, ev.point.OutputTokens, ev.point.CacheReadTokens, ev.point.CacheWriteTokens)
	return errInsert
}

func addModelTotals(tx execer, authID string, usage ModelUsage) error {
	_, errTotals := tx.Exec(`INSERT INTO model_totals (auth_id, model, requests, failures, input_tokens, output_tokens,
		cache_read_tokens, cache_write_tokens) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (auth_id, model) DO UPDATE SET requests = model_totals.requests + excluded.requests,
			failures = model_totals.failures + excluded.failures,
			input_tokens = model_totals.input_tokens + excluded.input_tokens,
			output_tokens = model_totals.output_tokens + excluded.output_tokens,
			cache_read_tokens = model_totals.cache_read_tokens + excluded.cache_read_tokens,
			cache_write_tokens = model_totals.cache_write_tokens + excluded.cache_write_tokens`,
		authID, usage.Model, usage.Requests, usage.Failures, usage.InputTokens, usage.OutputTokens,
		usage.CacheReadTokens, usage.CacheWriteTokens)
	return errTotals
}

// backfillModelTotals fills model_totals from existing usage_events once, so databases
// created before per-model totals existed show the same model breakdown.
func backfillModelTotals(db *sql.DB) error {
	var count int
	if errQuery := db.QueryRow(`SELECT COUNT(*) FROM meta WHERE key = 'model_totals_backfilled'`).Scan(&count); errQuery != nil {
		return errQuery
	}
	if count > 0 {
		return nil
	}
	if _, errInsert := db.Exec(`INSERT OR IGNORE INTO model_totals (auth_id, model, requests, failures, input_tokens,
		output_tokens, cache_read_tokens, cache_write_tokens)
		SELECT auth_id, model, SUM(requests), SUM(failures), SUM(input_tokens), SUM(output_tokens),
			SUM(cache_read_tokens), SUM(cache_write_tokens)
		FROM usage_events WHERE auth_id <> '' GROUP BY auth_id, model`); errInsert != nil {
		return errInsert
	}
	_, errMeta := db.Exec(`INSERT OR REPLACE INTO meta (key, value) VALUES ('model_totals_backfilled', ?)`, time.Now().UTC().Format(time.RFC3339))
	return errMeta
}

func addTotals(tx execer, kind, id string, usage TokenUsage) error {
	_, errTotals := tx.Exec(`INSERT INTO usage_totals (kind, id, requests, failures, input_tokens, output_tokens,
		cache_read_tokens, cache_write_tokens, last_request_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (kind, id) DO UPDATE SET requests = usage_totals.requests + excluded.requests,
			failures = usage_totals.failures + excluded.failures,
			input_tokens = usage_totals.input_tokens + excluded.input_tokens,
			output_tokens = usage_totals.output_tokens + excluded.output_tokens,
			cache_read_tokens = usage_totals.cache_read_tokens + excluded.cache_read_tokens,
			cache_write_tokens = usage_totals.cache_write_tokens + excluded.cache_write_tokens,
			last_request_at = MAX(usage_totals.last_request_at, excluded.last_request_at)`,
		kind, id, usage.Requests, usage.Failures, usage.InputTokens, usage.OutputTokens,
		usage.CacheReadTokens, usage.CacheWriteTokens, millis(usage.LastRequestAt))
	return errTotals
}

func prune(db *sql.DB, now time.Time) error {
	if _, errEvents := db.Exec(`DELETE FROM usage_events WHERE at < ?`, millis(now.Add(-eventRetention))); errEvents != nil {
		return fmt.Errorf("prune old requests: %w", errEvents)
	}
	if _, errRejected := db.Exec(`DELETE FROM rejected WHERE ip NOT IN (SELECT ip FROM rejected ORDER BY last_seen DESC LIMIT ?)`, maxRejected); errRejected != nil {
		return fmt.Errorf("prune rejected clients: %w", errRejected)
	}
	return nil
}

func loadSnapshot(db *sql.DB) (Snapshot, error) {
	snapshot := Snapshot{Clients: []Client{}, Rejected: []RejectedClient{}, Accounts: map[string]TokenUsage{}}
	rows, errClients := db.Query(`SELECT c.id, c.key_hint, c.last_seen, c.last_ip, c.user_agent, c.requests,
		COALESCE(t.requests, 0), COALESCE(t.failures, 0), COALESCE(t.input_tokens, 0), COALESCE(t.output_tokens, 0),
		COALESCE(t.cache_read_tokens, 0), COALESCE(t.cache_write_tokens, 0), COALESCE(t.last_request_at, 0)
		FROM clients c LEFT JOIN usage_totals t ON t.kind = 'machine' AND t.id = c.id ORDER BY c.last_seen DESC`)
	if errClients != nil {
		return snapshot, errClients
	}
	for rows.Next() {
		var client Client
		var lastSeen, lastRequest int64
		if errScan := rows.Scan(&client.ID, &client.Key, &lastSeen, &client.LastIP, &client.UserAgent, &client.Requests,
			&client.Usage.Requests, &client.Usage.Failures, &client.Usage.InputTokens, &client.Usage.OutputTokens,
			&client.Usage.CacheReadTokens, &client.Usage.CacheWriteTokens, &lastRequest); errScan != nil {
			closeRows(rows)
			return snapshot, errScan
		}
		client.LastSeen, client.Usage.LastRequestAt = fromMillis(lastSeen), fromMillis(lastRequest)
		snapshot.Clients = append(snapshot.Clients, client)
	}
	if errRows := closeRowsErr(rows); errRows != nil {
		return snapshot, errRows
	}

	rows, errRejected := db.Query(`SELECT ip, user_agent, attempts, last_seen FROM rejected ORDER BY last_seen DESC`)
	if errRejected != nil {
		return snapshot, errRejected
	}
	for rows.Next() {
		var entry RejectedClient
		var lastSeen int64
		if errScan := rows.Scan(&entry.IP, &entry.UserAgent, &entry.Attempts, &lastSeen); errScan != nil {
			closeRows(rows)
			return snapshot, errScan
		}
		entry.LastSeen = fromMillis(lastSeen)
		snapshot.Rejected = append(snapshot.Rejected, entry)
	}
	if errRows := closeRowsErr(rows); errRows != nil {
		return snapshot, errRows
	}

	modelsByAuth, errModels := loadModelUsage(db)
	if errModels != nil {
		return snapshot, errModels
	}

	var earliest int64
	if errEarliest := db.QueryRow(`SELECT COALESCE(MIN(at), 0) FROM usage_events`).Scan(&earliest); errEarliest != nil {
		return snapshot, errEarliest
	}
	snapshot.TrackingStartedAt = fromMillis(earliest)

	rows, errAccounts := db.Query(`SELECT id, requests, failures, input_tokens, output_tokens, cache_read_tokens,
		cache_write_tokens, last_request_at FROM usage_totals WHERE kind = 'account'`)
	if errAccounts != nil {
		return snapshot, errAccounts
	}
	for rows.Next() {
		var id string
		var usage TokenUsage
		var lastRequest int64
		if errScan := rows.Scan(&id, &usage.Requests, &usage.Failures, &usage.InputTokens, &usage.OutputTokens,
			&usage.CacheReadTokens, &usage.CacheWriteTokens, &lastRequest); errScan != nil {
			closeRows(rows)
			return snapshot, errScan
		}
		usage.LastRequestAt = fromMillis(lastRequest)
		usage.Models = modelsByAuth[id]
		snapshot.Accounts[id] = usage
	}
	if errRows := closeRowsErr(rows); errRows != nil {
		return snapshot, errRows
	}
	return snapshot, nil
}

// loadModelUsage reads the all-time per-model totals for every credential.
func loadModelUsage(db *sql.DB) (map[string][]ModelUsage, error) {
	rows, errQuery := db.Query(`SELECT auth_id, model, requests, failures, input_tokens, output_tokens,
		cache_read_tokens, cache_write_tokens FROM model_totals ORDER BY auth_id, model`)
	if errQuery != nil {
		return nil, errQuery
	}
	byAuth := map[string][]ModelUsage{}
	for rows.Next() {
		var authID string
		var usage ModelUsage
		if errScan := rows.Scan(&authID, &usage.Model, &usage.Requests, &usage.Failures, &usage.InputTokens,
			&usage.OutputTokens, &usage.CacheReadTokens, &usage.CacheWriteTokens); errScan != nil {
			closeRows(rows)
			return nil, errScan
		}
		byAuth[authID] = append(byAuth[authID], usage)
	}
	return byAuth, closeRowsErr(rows)
}

func loadQuotas(db *sql.DB) (map[string]SavedQuota, error) {
	quotas := map[string]SavedQuota{}
	rows, errQuery := db.Query(`SELECT auth_id, provider, observed_at, state FROM quota_snapshots`)
	if errQuery != nil {
		return quotas, errQuery
	}
	for rows.Next() {
		var authID, state string
		var quota SavedQuota
		var observedAt int64
		if errScan := rows.Scan(&authID, &quota.Provider, &observedAt, &state); errScan != nil {
			closeRows(rows)
			return quotas, errScan
		}
		quota.ObservedAt, quota.State = fromMillis(observedAt), []byte(state)
		quotas[authID] = quota
	}
	return quotas, closeRowsErr(rows)
}

// legacyFile is the hubstats.json written before the database existed.
type legacyFile struct {
	Snapshot
	Hourly []legacyBucket `json:"hourly"`
	Daily  []legacyBucket `json:"daily"`
}

type legacyBucket struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	Start int64  `json:"start"`
	Point
}

// importLegacy copies hubstats.json into the database once, then renames the file.
// Totals, clients and rejected clients carry over as they were; history buckets become
// events at their bucket start. Days that also have hourly buckets use those, plus one
// event for any part of the day the hourly buckets no longer cover.
func importLegacy(db *sql.DB, path string) (errImport error) {
	data, errRead := os.ReadFile(path)
	if errors.Is(errRead, fs.ErrNotExist) {
		return nil
	}
	if errRead != nil {
		return errRead
	}
	var imported int
	if errDone := db.QueryRow(`SELECT COUNT(*) FROM meta WHERE key = 'legacy_json_imported'`).Scan(&imported); errDone != nil {
		return errDone
	}
	if imported > 0 {
		return nil
	}
	var legacy legacyFile
	if errDecode := json.Unmarshal(data, &legacy); errDecode != nil {
		return fmt.Errorf("decode: %w", errDecode)
	}

	tx, errBegin := db.Begin()
	if errBegin != nil {
		return errBegin
	}
	defer func() {
		if errImport != nil {
			if errRollback := tx.Rollback(); errRollback != nil && !errors.Is(errRollback, sql.ErrTxDone) {
				log.Debugf("hub stats: rollback import: %v", errRollback)
			}
		}
	}()
	for _, client := range legacy.Clients {
		if client.ID == "" {
			continue
		}
		if _, errClient := tx.Exec(`INSERT OR REPLACE INTO clients (id, key_hint, last_seen, last_ip, user_agent, requests) VALUES (?, ?, ?, ?, ?, ?)`,
			client.ID, client.Key, millis(client.LastSeen), client.LastIP, client.UserAgent, client.Requests); errClient != nil {
			return errClient
		}
		if errTotals := addTotals(tx, kindMachine, client.ID, client.Usage); errTotals != nil {
			return errTotals
		}
	}
	for _, entry := range legacy.Rejected {
		if _, errRejected := tx.Exec(`INSERT OR REPLACE INTO rejected (ip, user_agent, attempts, last_seen) VALUES (?, ?, ?, ?)`,
			entry.IP, entry.UserAgent, entry.Attempts, millis(entry.LastSeen)); errRejected != nil {
			return errRejected
		}
	}
	for id, usage := range legacy.Accounts {
		if errTotals := addTotals(tx, kindAccount, id, usage); errTotals != nil {
			return errTotals
		}
	}
	for _, ev := range legacyEvents(legacy.Hourly, legacy.Daily) {
		if errInsert := insertEvent(tx, ev); errInsert != nil {
			return errInsert
		}
	}
	if _, errMeta := tx.Exec(`INSERT INTO meta (key, value) VALUES ('legacy_json_imported', ?)`, time.Now().UTC().Format(time.RFC3339)); errMeta != nil {
		return errMeta
	}
	if errCommit := tx.Commit(); errCommit != nil {
		return errCommit
	}
	if errRename := os.Rename(path, path+".imported"); errRename != nil {
		log.Warnf("hub stats: imported %s but could not rename it: %v", path, errRename)
	}
	log.Infof("hub stats: imported %s into the database", path)
	return nil
}

func legacyEvents(hourly, daily []legacyBucket) []event {
	type dayKey struct {
		kind, id string
		day      int64
	}
	const daySeconds = 24 * 60 * 60
	covered := map[dayKey]Point{}
	var events []event
	for _, bucket := range hourly {
		key := dayKey{bucket.Kind, bucket.ID, bucket.Start - bucket.Start%daySeconds}
		sum := covered[key]
		addInto(&sum, bucket.Point)
		covered[key] = sum
		events = append(events, legacyEvent(bucket.Kind, bucket.ID, bucket.Start, bucket.Point))
	}
	for _, bucket := range daily {
		rest := bucket.Point
		if sum, ok := covered[dayKey{bucket.Kind, bucket.ID, bucket.Start}]; ok {
			rest = Point{
				Requests:         max(0, rest.Requests-sum.Requests),
				Failures:         max(0, rest.Failures-sum.Failures),
				InputTokens:      max(0, rest.InputTokens-sum.InputTokens),
				OutputTokens:     max(0, rest.OutputTokens-sum.OutputTokens),
				CacheReadTokens:  max(0, rest.CacheReadTokens-sum.CacheReadTokens),
				CacheWriteTokens: max(0, rest.CacheWriteTokens-sum.CacheWriteTokens),
			}
		}
		if rest.Requests > 0 || rest.tokens() > 0 {
			events = append(events, legacyEvent(bucket.Kind, bucket.ID, bucket.Start, rest))
		}
	}
	return events
}

func legacyEvent(kind, id string, start int64, point Point) event {
	ev := event{at: time.Unix(start, 0), point: point}
	if kind == kindMachine {
		ev.keyID = id
	} else {
		ev.authID = id
	}
	return ev
}

func addInto(sum *Point, add Point) {
	sum.Requests += add.Requests
	sum.Failures += add.Failures
	sum.InputTokens += add.InputTokens
	sum.OutputTokens += add.OutputTokens
	sum.CacheReadTokens += add.CacheReadTokens
	sum.CacheWriteTokens += add.CacheWriteTokens
}

func millis(at time.Time) int64 {
	if at.IsZero() {
		return 0
	}
	return at.UnixMilli()
}

func fromMillis(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

// restrictFiles makes existing files owner-only; missing ones are skipped.
func restrictFiles(paths ...string) {
	for _, path := range paths {
		if errChmod := os.Chmod(path, 0o600); errChmod != nil && !errors.Is(errChmod, fs.ErrNotExist) {
			log.Warnf("hub stats: restrict %s: %v", path, errChmod)
		}
	}
}

func closeDB(db *sql.DB) {
	if db == nil {
		return
	}
	if errClose := db.Close(); errClose != nil {
		log.Debugf("hub stats: close database: %v", errClose)
	}
}

func closeRows(rows *sql.Rows) {
	if errClose := rows.Close(); errClose != nil {
		log.Debugf("hub stats: close rows: %v", errClose)
	}
}

func closeRowsErr(rows *sql.Rows) error {
	errRows := rows.Err()
	closeRows(rows)
	return errRows
}
