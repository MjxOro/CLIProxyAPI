package agentlogin

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	log "github.com/sirupsen/logrus"
)

const (
	defaultAgyModel           = "gemini-4-hydrogen"
	defaultAgyEffort          = "high"
	defaultTurnTimeoutSeconds = 1800
	maxTurnTimeoutSeconds     = 3600
	modelCacheTTL             = 5 * time.Minute
	maxWorkspaceUploadBytes   = 100 << 20 // 100 MiB
	maxFileReadBytes          = 2 << 20   // 2 MiB
	maxSingleExtractBytes     = 20 << 20  // 20 MiB per file in workspace tar
	maxExtractTotalBytes      = 256 << 20 // 256 MiB uncompressed guard
	emptyGitTreeHash          = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
	hubSessionTitlePrefix     = "hub-sess:"
	maxStagedAttachmentDigest = 200
)

var (
	validSessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	modelEffortSuffixRe   = regexp.MustCompile(`^(.+)-(low|medium|high|xhigh|max)$`)
	displayEffortSuffixRe = regexp.MustCompile(`\s*\((?i:low|medium|high|xhigh|max)\)\s*$`)
	effortOrder           = []string{"low", "medium", "high", "xhigh", "max"}

	errSessionNotFound = errors.New("session not found")
	errSessionBusy     = errors.New("session is busy")
)

// ModelSpec describes one base agy model and the effort levels it supports.
type ModelSpec struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Efforts []string `json:"efforts"`
}

// Usage tracks agy token counters reported by stream-json.
type Usage struct {
	InputTokens     int64 `json:"input_tokens"`
	OutputTokens    int64 `json:"output_tokens"`
	ThinkingTokens  int64 `json:"thinking_tokens"`
	CacheReadTokens int64 `json:"cache_read_tokens"`
	TotalTokens     int64 `json:"total_tokens"`
}

func (u *Usage) add(other Usage) {
	u.InputTokens += other.InputTokens
	u.OutputTokens += other.OutputTokens
	u.ThinkingTokens += other.ThinkingTokens
	u.CacheReadTokens += other.CacheReadTokens
	u.TotalTokens += other.TotalTokens
}

func (u Usage) isZero() bool {
	return u.InputTokens == 0 &&
		u.OutputTokens == 0 &&
		u.ThinkingTokens == 0 &&
		u.CacheReadTokens == 0 &&
		u.TotalTokens == 0
}

func (u Usage) atLeast(other Usage) bool {
	return u.InputTokens >= other.InputTokens &&
		u.OutputTokens >= other.OutputTokens &&
		u.ThinkingTokens >= other.ThinkingTokens &&
		u.CacheReadTokens >= other.CacheReadTokens &&
		u.TotalTokens >= other.TotalTokens
}

func (u Usage) sub(other Usage) Usage {
	clamp := func(a, b int64) int64 {
		if a <= b {
			return 0
		}
		return a - b
	}
	return Usage{
		InputTokens:     clamp(u.InputTokens, other.InputTokens),
		OutputTokens:    clamp(u.OutputTokens, other.OutputTokens),
		ThinkingTokens:  clamp(u.ThinkingTokens, other.ThinkingTokens),
		CacheReadTokens: clamp(u.CacheReadTokens, other.CacheReadTokens),
		TotalTokens:     clamp(u.TotalTokens, other.TotalTokens),
	}
}

func cacheHitPercent(u Usage) float64 {
	// agy CLI reports input_tokens as uncached input, separate from cache_read_tokens.
	total := u.InputTokens + u.CacheReadTokens
	if total <= 0 || u.CacheReadTokens <= 0 {
		return 0
	}
	return (float64(u.CacheReadTokens) / float64(total)) * 100
}

type modelRates struct {
	input     float64
	output    float64
	cacheRead float64
}

// agyModelRates holds list API rates in USD per 1M tokens so subscription-backed
// agy sessions still report equivalent API cost.
var agyModelRates = map[string]modelRates{
	"gemini-4-hydrogen":             {input: 1.5, output: 7.5, cacheRead: 0.075},
	"gemini-4-neon":                 {input: 3, output: 15, cacheRead: 0.15},
	"gemini-4-carbon":               {input: 4, output: 20, cacheRead: 0.2},
	"gemini-pro-orchestrator":       {input: 3, output: 15, cacheRead: 0.15},
	"gemini-pro-orchestrator-argon": {input: 3, output: 15, cacheRead: 0.15},
	"gemini-pro-orchestrator-neon":  {input: 3, output: 15, cacheRead: 0.15},
	"claude-opus-5-5":               {input: 4, output: 20, cacheRead: 0.2},
	"claude-sonnet-5-5":             {input: 2, output: 10, cacheRead: 0.1},
	"claude-haiku-5-5":              {input: 0.1, output: 0.5, cacheRead: 0.01},
	"claude-fable-5-2":              {input: 8, output: 40, cacheRead: 0.2},
}

func normalizeAgyPricingModel(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	m = strings.TrimPrefix(m, "agy/")
	for _, suffix := range []string{"-low", "-medium", "-high", "-xhigh", "-max"} {
		if strings.HasSuffix(m, suffix) {
			m = strings.TrimSuffix(m, suffix)
			break
		}
	}
	return m
}

func estimateCostUSD(model string, u Usage) float64 {
	rates, ok := agyModelRates[normalizeAgyPricingModel(model)]
	if !ok {
		return 0
	}
	// agy CLI reports input_tokens as uncached input separate from cache_read_tokens,
	// and output_tokens already includes thinking_tokens.
	return (float64(u.InputTokens)*rates.input +
		float64(u.OutputTokens)*rates.output +
		float64(u.CacheReadTokens)*rates.cacheRead) / 1_000_000
}

// TurnRecord captures one completed turn inside an agy session.
type TurnRecord struct {
	Index           int                     `json:"index"`
	Prompt          string                  `json:"prompt"`
	Response        string                  `json:"response"`
	Status          string                  `json:"status"`
	Error           string                  `json:"error,omitempty"`
	DeniedActions   any                     `json:"denied_actions,omitempty"`
	Model           string                  `json:"model"`
	Effort          string                  `json:"effort"`
	ConversationID  string                  `json:"conversation_id"`
	DurationSeconds float64                 `json:"duration_seconds"`
	NumTurns        int                     `json:"num_turns"`
	Usage           Usage                   `json:"usage"`
	LastStepUsage   Usage                   `json:"last_step_usage,omitempty"`
	CacheHitPercent float64                 `json:"cache_hit_percent"`
	CostUSD         float64                 `json:"cost_usd"`
	Attachments     []TurnAttachmentSummary `json:"attachments,omitempty"`
	ChangedFiles    []string                `json:"changed_files,omitempty"`
	StartedAt       string                  `json:"started_at"`
	FinishedAt      string                  `json:"finished_at"`
}

// SessionSummary is the lightweight view of an agy session.
type SessionSummary struct {
	ID                      string   `json:"id"`
	Title                   string   `json:"title"`
	Status                  string   `json:"status"`
	Model                   string   `json:"model"`
	Effort                  string   `json:"effort"`
	Mode                    string   `json:"mode,omitempty"`
	WorkspaceKind           string   `json:"workspace_kind"`
	CWD                     string   `json:"cwd"`
	ConversationID          string   `json:"conversation_id"`
	TurnsCount              int      `json:"turns_count"`
	Usage                   Usage    `json:"usage"`
	CacheHitPercent         float64  `json:"cache_hit_percent"`
	CostUSD                 float64  `json:"cost_usd"`
	StagedAttachmentDigests []string `json:"staged_attachment_digests,omitempty"`
	CreatedAt               string   `json:"created_at"`
	UpdatedAt               string   `json:"updated_at"`
}

// SessionDetail includes full turn history alongside the session summary.
type SessionDetail struct {
	SessionSummary
	Turns []TurnRecord `json:"turns"`
}

type agySession struct {
	SessionDetail
	cancel context.CancelFunc
	pgid   int
}

type modelCache struct {
	mu      sync.Mutex
	models  []ModelSpec
	fetched time.Time
}

type sessionStore struct {
	cfg       Config
	mu        sync.Mutex
	sessions  map[string]*agySession
	pruneStop chan struct{}
	pruneOnce sync.Once
}

func newSessionStore(cfg Config) *sessionStore {
	st := &sessionStore{
		cfg:       cfg,
		sessions:  make(map[string]*agySession),
		pruneStop: make(chan struct{}),
	}
	st.load()
	st.prune(time.Now().UTC())
	if cfg.PruneInterval > 0 {
		go st.reapLoop(cfg.PruneInterval)
	}
	return st
}

func (st *sessionStore) reapLoop(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-st.pruneStop:
			return
		case now := <-ticker.C:
			st.prune(now.UTC())
		}
	}
}

func (st *sessionStore) stateFile() string {
	if st.cfg.StateDir == "" {
		return ""
	}
	return filepath.Join(st.cfg.StateDir, "sessions.json")
}

func (st *sessionStore) load() {
	path := st.stateFile()
	if path == "" {
		return
	}
	data, errRead := os.ReadFile(path)
	if errRead != nil {
		return
	}
	var list []SessionDetail
	if errUnmarshal := json.Unmarshal(data, &list); errUnmarshal != nil {
		log.Warnf("agent login: ignore unreadable %s: %v", path, errUnmarshal)
		return
	}
	for _, item := range list {
		if item.ID == "" {
			continue
		}
		item.Status = "idle"
		if item.Turns == nil {
			item.Turns = []TurnRecord{}
		}
		item.TurnsCount = len(item.Turns)
		item.CacheHitPercent = cacheHitPercent(item.Usage)
		var totalCost float64
		for i := range item.Turns {
			if item.Turns[i].CostUSD == 0 {
				item.Turns[i].CostUSD = estimateCostUSD(item.Turns[i].Model, item.Turns[i].Usage)
			}
			totalCost += item.Turns[i].CostUSD
		}
		if item.CostUSD == 0 && totalCost > 0 {
			item.CostUSD = totalCost
		}
		copyItem := item
		st.sessions[item.ID] = &agySession{SessionDetail: copyItem}
	}
}

func (st *sessionStore) saveLocked() {
	path := st.stateFile()
	if path == "" {
		return
	}
	if errMkdir := os.MkdirAll(filepath.Dir(path), 0o700); errMkdir != nil {
		log.Warnf("agent login: create state dir: %v", errMkdir)
		return
	}
	list := make([]SessionDetail, 0, len(st.sessions))
	for _, sess := range st.sessions {
		list = append(list, sess.SessionDetail)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].UpdatedAt > list[j].UpdatedAt })
	data, errMarshal := json.MarshalIndent(list, "", "  ")
	if errMarshal != nil {
		log.Warnf("agent login: marshal sessions: %v", errMarshal)
		return
	}
	tmp := path + ".tmp"
	if errWrite := os.WriteFile(tmp, data, 0o600); errWrite != nil {
		log.Warnf("agent login: write %s: %v", tmp, errWrite)
		return
	}
	if errRename := os.Rename(tmp, path); errRename != nil {
		log.Warnf("agent login: rename %s: %v", path, errRename)
	}
}

func (st *sessionStore) closeAll() {
	st.pruneOnce.Do(func() {
		if st.pruneStop != nil {
			close(st.pruneStop)
		}
	})
	st.mu.Lock()
	var cancels []context.CancelFunc
	var pgids []int
	for _, sess := range st.sessions {
		if sess.cancel != nil {
			cancels = append(cancels, sess.cancel)
		}
		if sess.pgid > 0 {
			pgids = append(pgids, sess.pgid)
		}
	}
	st.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	for _, pgid := range pgids {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	}
}

func (st *sessionStore) listSummaries() []SessionSummary {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make([]SessionSummary, 0, len(st.sessions))
	for _, sess := range st.sessions {
		out = append(out, cloneSummary(sess.SessionSummary))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt != out[j].UpdatedAt {
			return out[i].UpdatedAt > out[j].UpdatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func parseSessionTimestamp(raw string) time.Time {
	if raw == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC()
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC()
	}
	return time.Time{}
}

func (st *sessionStore) managedWorkspacePrefix() string {
	if st.cfg.StateDir == "" {
		return ""
	}
	return filepath.Join(st.cfg.StateDir, "workspaces") + string(filepath.Separator)
}

func (st *sessionStore) removeManagedWorkspaces(dirs []string) {
	prefix := st.managedWorkspacePrefix()
	if prefix == "" {
		return
	}
	for _, dir := range dirs {
		if dir != "" && strings.HasPrefix(filepath.Clean(dir), prefix) {
			removeDir(dir)
		}
	}
}

// prune removes idle sessions that exceeded their TTL or the idle hub session cap,
// and cleans up any managed workspaces left behind. Running sessions are never pruned.
func (st *sessionStore) prune(now time.Time) int {
	if st == nil {
		return 0
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	var dirsToRemove []string
	var prunedIDs []string
	var activeIDs map[string]struct{}
	pruned := 0

	st.mu.Lock()
	var idleHub []*agySession
	for id, sess := range st.sessions {
		if sess == nil || sess.Status == "running" {
			continue
		}
		isHub := strings.HasPrefix(sess.Title, hubSessionTitlePrefix)
		ttl := st.cfg.SessionIdleTTL
		if isHub {
			ttl = st.cfg.HubSessionIdleTTL
		}
		updated := parseSessionTimestamp(sess.UpdatedAt)
		if updated.IsZero() {
			updated = parseSessionTimestamp(sess.CreatedAt)
		}
		if ttl > 0 && !updated.IsZero() && now.Sub(updated) > ttl {
			if sess.WorkspaceKind == "managed" && sess.CWD != "" {
				dirsToRemove = append(dirsToRemove, sess.CWD)
			}
			prunedIDs = append(prunedIDs, id)
			delete(st.sessions, id)
			pruned++
			continue
		}
		if isHub {
			idleHub = append(idleHub, sess)
		}
	}

	if st.cfg.MaxIdleHubSessions > 0 && len(idleHub) > st.cfg.MaxIdleHubSessions {
		sort.Slice(idleHub, func(i, j int) bool {
			if idleHub[i].UpdatedAt != idleHub[j].UpdatedAt {
				return idleHub[i].UpdatedAt > idleHub[j].UpdatedAt
			}
			return idleHub[i].ID < idleHub[j].ID
		})
		for _, sess := range idleHub[st.cfg.MaxIdleHubSessions:] {
			if sess.WorkspaceKind == "managed" && sess.CWD != "" {
				dirsToRemove = append(dirsToRemove, sess.CWD)
			}
			prunedIDs = append(prunedIDs, sess.ID)
			delete(st.sessions, sess.ID)
			pruned++
		}
	}

	if pruned > 0 {
		st.saveLocked()
	}
	if st.cfg.StateDir != "" {
		activeIDs = make(map[string]struct{}, len(st.sessions))
		for id := range st.sessions {
			activeIDs[id] = struct{}{}
		}
	}
	st.mu.Unlock()

	st.removeManagedWorkspaces(dirsToRemove)
	st.removeSessionAttachments(prunedIDs)

	if st.cfg.StateDir != "" {
		wsRoot := filepath.Join(st.cfg.StateDir, "workspaces")
		if entries, errRead := os.ReadDir(wsRoot); errRead == nil {
			for _, entry := range entries {
				if _, ok := activeIDs[entry.Name()]; !ok {
					removeDir(filepath.Join(wsRoot, entry.Name()))
				}
			}
		}
		attRoot := filepath.Join(st.cfg.StateDir, "attachments")
		if entries, errRead := os.ReadDir(attRoot); errRead == nil {
			for _, entry := range entries {
				if _, ok := activeIDs[entry.Name()]; !ok {
					removeDir(filepath.Join(attRoot, entry.Name()))
				}
			}
		}
	}
	return pruned
}

func (st *sessionStore) count() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.sessions)
}

func cloneSummary(s SessionSummary) SessionSummary {
	out := s
	if len(s.StagedAttachmentDigests) > 0 {
		out.StagedAttachmentDigests = append([]string(nil), s.StagedAttachmentDigests...)
	}
	return out
}

func cloneDetail(d SessionDetail) SessionDetail {
	out := d
	out.SessionSummary = cloneSummary(d.SessionSummary)
	out.Turns = make([]TurnRecord, len(d.Turns))
	copy(out.Turns, d.Turns)
	return out
}

func mergeStagedAttachmentDigests(existing, added []string, limit int) []string {
	if len(added) == 0 {
		return existing
	}
	addedSet := make(map[string]struct{}, len(added))
	cleanAdded := make([]string, 0, len(added))
	for _, d := range added {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		if _, ok := addedSet[d]; ok {
			continue
		}
		addedSet[d] = struct{}{}
		cleanAdded = append(cleanAdded, d)
	}
	if len(cleanAdded) == 0 {
		return existing
	}

	combined := make([]string, 0, len(existing)+len(cleanAdded))
	seen := make(map[string]struct{}, len(existing)+len(cleanAdded))
	for _, d := range existing {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		if _, moved := addedSet[d]; moved {
			continue
		}
		if _, ok := seen[d]; ok {
			continue
		}
		seen[d] = struct{}{}
		combined = append(combined, d)
	}
	combined = append(combined, cleanAdded...)
	if limit > 0 && len(combined) > limit {
		combined = append([]string(nil), combined[len(combined)-limit:]...)
	}
	return combined
}

func (s *Service) listModels(ctx context.Context, refresh bool) ([]ModelSpec, error) {
	s.models.mu.Lock()
	if !refresh && len(s.models.models) > 0 && time.Since(s.models.fetched) < modelCacheTTL {
		cached := append([]ModelSpec(nil), s.models.models...)
		s.models.mu.Unlock()
		return cached, nil
	}
	s.models.mu.Unlock()

	if _, errStat := os.Stat(s.cfg.Agy); errStat != nil {
		return nil, fmt.Errorf("agy is not installed at %s", s.cfg.Agy)
	}
	runCtx, cancel := context.WithTimeout(ctx, s.cfg.StatusTimeout)
	defer cancel()
	out, errRun := exec.CommandContext(runCtx, s.cfg.Agy, "models").CombinedOutput()
	if errRun != nil {
		return nil, fmt.Errorf("agy models: %s", strings.TrimSpace(string(out)))
	}
	parsed := parseModelsOutput(string(out))
	s.models.mu.Lock()
	s.models.models = parsed
	s.models.fetched = time.Now()
	s.models.mu.Unlock()
	return append([]ModelSpec(nil), parsed...), nil
}

func parseModelsOutput(raw string) []ModelSpec {
	byID := make(map[string]*ModelSpec)
	var order []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(strings.ToLower(line), "fetching ") || strings.HasPrefix(line, "Error:") {
			continue
		}
		var id, name string
		if tabIdx := strings.IndexByte(line, '\t'); tabIdx >= 0 {
			id = strings.TrimSpace(line[:tabIdx])
			name = strings.TrimSpace(line[tabIdx+1:])
		} else {
			fields := strings.Fields(line)
			if len(fields) == 0 {
				continue
			}
			id = fields[0]
			if len(fields) > 1 {
				name = strings.Join(fields[1:], " ")
			}
		}
		if id == "" || strings.ContainsAny(id, " :/") {
			continue
		}
		baseID := id
		effort := ""
		if m := modelEffortSuffixRe.FindStringSubmatch(id); m != nil {
			baseID = m[1]
			effort = m[2]
		}
		cleanName := strings.TrimSpace(displayEffortSuffixRe.ReplaceAllString(name, ""))
		if cleanName == "" {
			cleanName = baseID
		}
		spec, exists := byID[baseID]
		if !exists {
			spec = &ModelSpec{ID: baseID, Name: cleanName, Efforts: []string{}}
			byID[baseID] = spec
			order = append(order, baseID)
		}
		if effort != "" && !containsString(spec.Efforts, effort) {
			spec.Efforts = append(spec.Efforts, effort)
		}
	}
	out := make([]ModelSpec, 0, len(order))
	for _, id := range order {
		spec := byID[id]
		sortEfforts(spec.Efforts)
		out = append(out, *spec)
	}
	return out
}

func containsString(list []string, target string) bool {
	for _, v := range list {
		if v == target {
			return true
		}
	}
	return false
}

func effortRank(e string) int {
	for i, v := range effortOrder {
		if v == e {
			return i
		}
	}
	return -1
}

func sortEfforts(list []string) {
	sort.Slice(list, func(i, j int) bool {
		ri, rj := effortRank(list[i]), effortRank(list[j])
		if ri != rj {
			return ri < rj
		}
		return list[i] < list[j]
	})
}

func clampEffort(wanted string, models []ModelSpec, modelID string) string {
	wanted = strings.ToLower(strings.TrimSpace(wanted))
	if wanted == "" {
		wanted = defaultAgyEffort
	}
	var offered []string
	for _, m := range models {
		if m.ID == modelID {
			offered = m.Efforts
			break
		}
	}
	if len(offered) == 0 {
		return wanted
	}
	wantedRank := effortRank(wanted)
	if wantedRank < 0 {
		return offered[0]
	}
	best := ""
	for _, e := range offered {
		if effortRank(e) <= wantedRank {
			best = e
		}
	}
	if best != "" {
		return best
	}
	return offered[0]
}

func newSessionID() string {
	var b [6]byte
	if _, errRand := rand.Read(b[:]); errRand != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

func validateHostCWD(cwd string, allowedRoots []string) (string, error) {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return "", errors.New("cwd is empty")
	}
	if !filepath.IsAbs(cwd) {
		return "", errors.New("cwd must be an absolute path")
	}
	resolved, errEval := filepath.EvalSymlinks(cwd)
	if errEval != nil {
		return "", fmt.Errorf("invalid cwd: %w", errEval)
	}
	info, errStat := os.Stat(resolved)
	if errStat != nil || !info.IsDir() {
		return "", errors.New("cwd must be an existing directory")
	}
	for _, root := range allowedRoots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		resolvedRoot, errRoot := filepath.EvalSymlinks(root)
		if errRoot != nil {
			resolvedRoot = filepath.Clean(root)
		}
		if resolved == resolvedRoot || strings.HasPrefix(resolved, resolvedRoot+string(filepath.Separator)) {
			return resolved, nil
		}
	}
	return "", fmt.Errorf("cwd %q is outside allowed host roots", cwd)
}

func createManagedWorkspace(stateDir, id string) (string, error) {
	if strings.TrimSpace(stateDir) == "" {
		return "", errors.New("state directory is not configured")
	}
	ws := filepath.Join(stateDir, "workspaces", id)
	if errMkdir := os.MkdirAll(ws, 0o700); errMkdir != nil {
		return "", fmt.Errorf("create managed workspace: %w", errMkdir)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "user.name", "hub-agy"},
		{"config", "user.email", "hub-agy@local"},
		{"commit", "--allow-empty", "-q", "-m", "workspace baseline"},
	} {
		cmd := exec.Command("git", append([]string{"-C", ws}, args...)...)
		if out, errRun := cmd.CombinedOutput(); errRun != nil {
			_ = os.RemoveAll(ws)
			return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(string(out)))
		}
	}
	return ws, nil
}

func syncWorkspaceTarGz(workspace string, body io.Reader) (int, string, error) {
	resolvedWS, errEval := filepath.EvalSymlinks(workspace)
	if errEval != nil {
		return 0, "", fmt.Errorf("resolve workspace: %w", errEval)
	}
	limited := io.LimitReader(body, maxWorkspaceUploadBytes+1)
	raw, errRead := io.ReadAll(limited)
	if errRead != nil {
		return 0, "", fmt.Errorf("read upload: %w", errRead)
	}
	if int64(len(raw)) > maxWorkspaceUploadBytes {
		return 0, "", fmt.Errorf("workspace archive exceeds %d bytes", maxWorkspaceUploadBytes)
	}

	gz, errGz := gzip.NewReader(bytes.NewReader(raw))
	if errGz != nil {
		return 0, "", fmt.Errorf("invalid gzip archive: %w", errGz)
	}
	defer func() { _ = gz.Close() }()

	// Validate all archive entries before mutating the workspace.
	type stagedEntry struct {
		hdr  *tar.Header
		data []byte
	}
	var entries []stagedEntry
	var totalBytes int64
	tr := tar.NewReader(gz)
	for {
		hdr, errNext := tr.Next()
		if errors.Is(errNext, io.EOF) {
			break
		}
		if errNext != nil {
			return 0, "", fmt.Errorf("invalid tar archive: %w", errNext)
		}
		cleanRel, errRel := cleanArchiveRelPath(hdr.Name)
		if errRel != nil {
			return 0, "", errRel
		}
		if cleanRel == "." || cleanRel == "" {
			continue
		}
		if cleanRel == ".git" || strings.HasPrefix(cleanRel, ".git/") {
			return 0, "", fmt.Errorf("archive must not contain .git entries (%s)", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			hdrCopy := *hdr
			hdrCopy.Name = cleanRel
			entries = append(entries, stagedEntry{hdr: &hdrCopy})
		case tar.TypeReg, tar.TypeRegA:
			if hdr.Size < 0 || hdr.Size > maxSingleExtractBytes {
				return 0, "", fmt.Errorf("archive file %s exceeds size limit", cleanRel)
			}
			totalBytes += hdr.Size
			if totalBytes > maxExtractTotalBytes {
				return 0, "", errors.New("uncompressed archive exceeds size limit")
			}
			data, errData := io.ReadAll(io.LimitReader(tr, hdr.Size+1))
			if errData != nil {
				return 0, "", fmt.Errorf("read %s from archive: %w", cleanRel, errData)
			}
			hdrCopy := *hdr
			hdrCopy.Name = cleanRel
			entries = append(entries, stagedEntry{hdr: &hdrCopy, data: data})
		case tar.TypeSymlink:
			if filepath.IsAbs(hdr.Linkname) {
				return 0, "", fmt.Errorf("absolute symlink target rejected: %s -> %s", cleanRel, hdr.Linkname)
			}
			target := filepath.Clean(filepath.Join(resolvedWS, filepath.Dir(cleanRel), hdr.Linkname))
			if target != resolvedWS && !strings.HasPrefix(target, resolvedWS+string(filepath.Separator)) {
				return 0, "", fmt.Errorf("symlink escapes workspace: %s -> %s", cleanRel, hdr.Linkname)
			}
			hdrCopy := *hdr
			hdrCopy.Name = cleanRel
			entries = append(entries, stagedEntry{hdr: &hdrCopy})
		case tar.TypeXHeader, tar.TypeXGlobalHeader, tar.TypeGNULongName, tar.TypeGNULongLink:
			continue
		default:
			return 0, "", fmt.Errorf("unsupported archive entry type for %s", cleanRel)
		}
	}

	// Clear existing non-.git entries.
	dirEntries, errDir := os.ReadDir(resolvedWS)
	if errDir != nil {
		return 0, "", fmt.Errorf("list workspace: %w", errDir)
	}
	for _, de := range dirEntries {
		if de.Name() == ".git" {
			continue
		}
		if errRm := os.RemoveAll(filepath.Join(resolvedWS, de.Name())); errRm != nil {
			return 0, "", fmt.Errorf("clear workspace entry %s: %w", de.Name(), errRm)
		}
	}

	filesCount := 0
	for _, item := range entries {
		dest := filepath.Join(resolvedWS, filepath.FromSlash(item.hdr.Name))
		if dest != resolvedWS && !strings.HasPrefix(dest, resolvedWS+string(filepath.Separator)) {
			return 0, "", fmt.Errorf("path escapes workspace: %s", item.hdr.Name)
		}
		switch item.hdr.Typeflag {
		case tar.TypeDir:
			if errMkdir := os.MkdirAll(dest, 0o755); errMkdir != nil {
				return 0, "", fmt.Errorf("mkdir %s: %w", item.hdr.Name, errMkdir)
			}
		case tar.TypeReg, tar.TypeRegA:
			if errMkdir := os.MkdirAll(filepath.Dir(dest), 0o755); errMkdir != nil {
				return 0, "", fmt.Errorf("mkdir parent %s: %w", item.hdr.Name, errMkdir)
			}
			mode := os.FileMode(item.hdr.Mode) & 0o777
			if mode == 0 {
				mode = 0o644
			}
			if errWrite := os.WriteFile(dest, item.data, mode); errWrite != nil {
				return 0, "", fmt.Errorf("write %s: %w", item.hdr.Name, errWrite)
			}
			filesCount++
		case tar.TypeSymlink:
			if errMkdir := os.MkdirAll(filepath.Dir(dest), 0o755); errMkdir != nil {
				return 0, "", fmt.Errorf("mkdir parent %s: %w", item.hdr.Name, errMkdir)
			}
			_ = os.Remove(dest)
			if errLink := os.Symlink(item.hdr.Linkname, dest); errLink != nil {
				return 0, "", fmt.Errorf("symlink %s: %w", item.hdr.Name, errLink)
			}
			filesCount++
		}
	}

	for _, args := range [][]string{
		{"add", "-A"},
		{"commit", "--allow-empty", "-q", "-m", "client sync"},
	} {
		cmd := exec.Command("git", append([]string{"-C", resolvedWS}, args...)...)
		if out, errRun := cmd.CombinedOutput(); errRun != nil {
			return 0, "", fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(string(out)))
		}
	}
	shaOut, errSHA := exec.Command("git", "-C", resolvedWS, "rev-parse", "--short", "HEAD").Output()
	if errSHA != nil {
		return filesCount, "", nil
	}
	return filesCount, strings.TrimSpace(string(shaOut)), nil
}

func cleanArchiveRelPath(name string) (string, error) {
	if strings.HasPrefix(name, "/") || strings.HasPrefix(name, `\`) {
		return "", fmt.Errorf("absolute path rejected: %s", name)
	}
	slash := strings.ReplaceAll(name, `\`, "/")
	cleaned := filepath.ToSlash(filepath.Clean(slash))
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("path traversal rejected: %s", name)
	}
	return cleaned, nil
}

// computeDiff returns changed files and unified patch in dir without mutating the repo's index.
func computeDiff(ctx context.Context, dir string) ([]string, string, error) {
	gitDirOut, errGit := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--git-dir").Output()
	if errGit != nil {
		return nil, "", nil
	}
	gitDir := strings.TrimSpace(string(gitDirOut))
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(dir, gitDir)
	}
	tmpIdx, errTmp := os.CreateTemp("", "agy-diff-idx-*")
	if errTmp != nil {
		return nil, "", errTmp
	}
	tmpPath := tmpIdx.Name()
	_ = tmpIdx.Close()
	defer func() { _ = os.Remove(tmpPath) }()

	realIdx := filepath.Join(gitDir, "index")
	if data, errRead := os.ReadFile(realIdx); errRead == nil {
		if errWrite := os.WriteFile(tmpPath, data, 0o600); errWrite != nil {
			return nil, "", errWrite
		}
	} else {
		_ = os.Remove(tmpPath)
	}

	env := append(os.Environ(), "GIT_INDEX_FILE="+tmpPath)
	addCmd := exec.CommandContext(ctx, "git", "-C", dir, "add", "-A")
	addCmd.Env = env
	if out, errAdd := addCmd.CombinedOutput(); errAdd != nil {
		return nil, "", fmt.Errorf("git add (temp index): %s", strings.TrimSpace(string(out)))
	}

	baseRef := "HEAD"
	if errHead := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--verify", "HEAD").Run(); errHead != nil {
		baseRef = emptyGitTreeHash
	}

	namesCmd := exec.CommandContext(ctx, "git", "-C", dir, "diff", "--cached", "--name-only", baseRef)
	namesCmd.Env = env
	namesOut, errNames := namesCmd.Output()
	if errNames != nil {
		return nil, "", fmt.Errorf("git diff --name-only: %w", errNames)
	}
	var changed []string
	for _, line := range strings.Split(strings.TrimSpace(string(namesOut)), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			changed = append(changed, line)
		}
	}

	patchCmd := exec.CommandContext(ctx, "git", "-C", dir, "diff", "--cached", "--binary", baseRef)
	patchCmd.Env = env
	patchOut, errPatch := patchCmd.Output()
	if errPatch != nil {
		return changed, "", fmt.Errorf("git diff: %w", errPatch)
	}
	return changed, string(patchOut), nil
}

type createSessionRequest struct {
	Title          string           `json:"title"`
	Model          string           `json:"model"`
	Effort         string           `json:"effort"`
	Mode           string           `json:"mode"`
	CWD            string           `json:"cwd"`
	Prompt         string           `json:"prompt"`
	Attachments    []TurnAttachment `json:"attachments,omitempty"`
	TimeoutSeconds int              `json:"timeout_seconds"`
	Stream         bool             `json:"stream"`
}

type turnRequest struct {
	Prompt         string           `json:"prompt"`
	Attachments    []TurnAttachment `json:"attachments,omitempty"`
	Model          string           `json:"model"`
	Effort         string           `json:"effort"`
	Mode           string           `json:"mode"`
	TimeoutSeconds int              `json:"timeout_seconds"`
	Stream         bool             `json:"stream"`
}

// agyPlanSettings makes plan sessions read-only. agy's own --mode plan is only a prompt
// instruction; deny rules hold even under --dangerously-skip-permissions and in subagents.
const agyPlanSettings = `{"permissions":{"deny":["write_file(*)","command(*)","mcp(*)","execute_url(*)"]}}`

func validateMode(mode string) error {
	switch strings.TrimSpace(mode) {
	case "", "auto", "accept-edits", "plan":
		return nil
	default:
		return fmt.Errorf("mode must be auto, accept-edits, or plan (got %q)", mode)
	}
}

func (s *Service) registerSessionRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /agy/info", s.handleAgyInfo)
	mux.HandleFunc("GET /agy/models", s.handleAgyModels)
	mux.HandleFunc("GET /agy/sessions", s.handleListSessions)
	mux.HandleFunc("POST /agy/sessions", s.handleCreateSession)
	mux.HandleFunc("POST /agy/sessions/prune", s.handlePruneSessions)
	mux.HandleFunc("GET /agy/sessions/{id}", s.handleGetSession)
	mux.HandleFunc("DELETE /agy/sessions/{id}", s.handleDeleteSession)
	mux.HandleFunc("POST /agy/sessions/{id}/turns", s.handleRunTurn)
	mux.HandleFunc("POST /agy/sessions/{id}/cancel", s.handleCancelSession)
	mux.HandleFunc("PUT /agy/sessions/{id}/workspace", s.handleSyncWorkspace)
	mux.HandleFunc("GET /agy/sessions/{id}/diff", s.handleSessionDiff)
	mux.HandleFunc("GET /agy/sessions/{id}/files/{filepath...}", s.handleSessionFile)
}

func (s *Service) handleAgyInfo(w http.ResponseWriter, r *http.Request) {
	refresh := r.URL.Query().Get("refresh") != ""
	status := s.Status(r.Context())
	models := []ModelSpec{}
	if status.Installed && status.SignedIn {
		if list, errModels := s.listModels(r.Context(), refresh); errModels == nil {
			models = list
		}
	}
	host, _ := os.Hostname()
	quotaState := s.Quota(r.Context(), false)
	quotaObj := map[string]any{"error": quotaState.Error}
	if quotaState.Quota != nil {
		quotaObj["plan_tier"] = quotaState.Quota.PlanTier
		quotaObj["email"] = quotaState.Quota.Email
		quotaObj["read_at"] = quotaState.Quota.ReadAt.UTC().Format(time.RFC3339)
		quotaObj["buckets"] = quotaState.Quota.Buckets
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"available":      status.Installed,
		"signed_in":      status.SignedIn,
		"detail":         status.Detail,
		"host":           host,
		"default_model":  defaultAgyModel,
		"default_effort": defaultAgyEffort,
		"models":         models,
		"quota":          quotaObj,
		"sessions":       s.sessions.listSummaries(),
		"endpoints": map[string]string{
			"info":     "/v1/agy",
			"models":   "/v1/agy/models",
			"sessions": "/v1/agy/sessions",
			"acp":      "/v1/agy/acp",
		},
	})
}

func (s *Service) handleAgyModels(w http.ResponseWriter, r *http.Request) {
	refresh := r.URL.Query().Get("refresh") != ""
	models, errModels := s.listModels(r.Context(), refresh)
	if errModels != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": errModels.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"models":         models,
		"default_model":  defaultAgyModel,
		"default_effort": defaultAgyEffort,
	})
}

func (s *Service) handleListSessions(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"sessions": s.sessions.listSummaries()})
}

func (s *Service) handlePruneSessions(w http.ResponseWriter, _ *http.Request) {
	pruned := s.sessions.prune(time.Now().UTC())
	writeJSON(w, http.StatusOK, map[string]any{
		"pruned":    pruned,
		"remaining": s.sessions.count(),
	})
}

func (s *Service) handleCreateSession(w http.ResponseWriter, r *http.Request) {
	var req createSessionRequest
	if status, errDecode := decodeJSONBody(w, r, maxTurnRequestBytes, &req, true); errDecode != nil {
		writeJSON(w, status, map[string]string{"error": errDecode.Error()})
		return
	}
	if errMode := validateMode(req.Mode); errMode != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": errMode.Error()})
		return
	}
	if _, status, errAtt := validateTurnAttachments(req.Attachments); errAtt != nil {
		writeJSON(w, status, map[string]string{"error": errAtt.Error()})
		return
	}

	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = defaultAgyModel
	}
	models, _ := s.listModels(r.Context(), false)
	effort := clampEffort(req.Effort, models, model)

	id := newSessionID()
	var cwd, kind string
	if strings.TrimSpace(req.CWD) != "" {
		resolved, errCWD := validateHostCWD(req.CWD, s.cfg.AllowedRoots)
		if errCWD != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": errCWD.Error()})
			return
		}
		cwd = resolved
		kind = "host"
	} else {
		ws, errWS := createManagedWorkspace(s.cfg.StateDir, id)
		if errWS != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": errWS.Error()})
			return
		}
		cwd = ws
		kind = "managed"
	}

	now := time.Now().UTC().Format(time.RFC3339)
	sess := &agySession{
		SessionDetail: SessionDetail{
			SessionSummary: SessionSummary{
				ID:            id,
				Title:         strings.TrimSpace(req.Title),
				Status:        "idle",
				Model:         model,
				Effort:        effort,
				Mode:          strings.TrimSpace(req.Mode),
				WorkspaceKind: kind,
				CWD:           cwd,
				CreatedAt:     now,
				UpdatedAt:     now,
			},
			Turns: []TurnRecord{},
		},
	}

	var replacedDirs []string
	var replacedIDs []string
	s.sessions.mu.Lock()
	// When the hub starts a fresh session under the same hub-sess:* title (e.g. after /clear or
	// compaction), drop any older idle duplicate with the exact same title so sessions don't pile up.
	if strings.HasPrefix(sess.Title, hubSessionTitlePrefix) {
		for oldID, oldSess := range s.sessions.sessions {
			if oldSess != nil && oldSess.Title == sess.Title && oldSess.Status != "running" {
				if oldSess.WorkspaceKind == "managed" && oldSess.CWD != "" {
					replacedDirs = append(replacedDirs, oldSess.CWD)
				}
				replacedIDs = append(replacedIDs, oldID)
				delete(s.sessions.sessions, oldID)
			}
		}
	}
	s.sessions.sessions[id] = sess
	s.sessions.saveLocked()
	snap := cloneDetail(sess.SessionDetail)
	s.sessions.mu.Unlock()
	s.sessions.removeManagedWorkspaces(replacedDirs)
	s.sessions.removeSessionAttachments(replacedIDs)
	s.sessions.prune(time.Now().UTC())

	if strings.TrimSpace(req.Prompt) == "" && len(req.Attachments) == 0 {
		writeJSON(w, http.StatusCreated, map[string]any{"session": snap})
		return
	}

	s.executeTurnHTTP(w, r, id, turnRequest{
		Prompt:         req.Prompt,
		Attachments:    req.Attachments,
		Model:          model,
		Effort:         effort,
		Mode:           req.Mode,
		TimeoutSeconds: req.TimeoutSeconds,
		Stream:         req.Stream,
	})
}

func (s *Service) handleGetSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validSessionIDPattern.MatchString(id) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid session id"})
		return
	}
	s.sessions.mu.Lock()
	sess, ok := s.sessions.sessions[id]
	var snap SessionDetail
	if ok {
		snap = cloneDetail(sess.SessionDetail)
	}
	s.sessions.mu.Unlock()
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": errSessionNotFound.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": snap})
}

func (s *Service) handleRunTurn(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validSessionIDPattern.MatchString(id) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid session id"})
		return
	}
	var req turnRequest
	if status, errDecode := decodeJSONBody(w, r, maxTurnRequestBytes, &req, false); errDecode != nil {
		writeJSON(w, status, map[string]string{"error": errDecode.Error()})
		return
	}
	if strings.TrimSpace(req.Prompt) == "" && len(req.Attachments) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "prompt or attachments required"})
		return
	}
	if errMode := validateMode(req.Mode); errMode != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": errMode.Error()})
		return
	}
	s.executeTurnHTTP(w, r, id, req)
}

func (s *Service) executeTurnHTTP(w http.ResponseWriter, r *http.Request, id string, req turnRequest) {
	validatedAttachments, attStatus, errAtt := validateTurnAttachments(req.Attachments)
	if errAtt != nil {
		writeJSON(w, attStatus, map[string]string{"error": errAtt.Error()})
		return
	}

	timeoutSec := req.TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = defaultTurnTimeoutSeconds
	}
	if timeoutSec > maxTurnTimeoutSeconds {
		timeoutSec = maxTurnTimeoutSeconds
	}

	s.sessions.mu.Lock()
	sess, ok := s.sessions.sessions[id]
	if !ok {
		s.sessions.mu.Unlock()
		writeJSON(w, http.StatusNotFound, map[string]string{"error": errSessionNotFound.Error()})
		return
	}
	if sess.Status == "running" {
		s.sessions.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]string{"error": errSessionBusy.Error()})
		return
	}
	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = sess.Model
	}
	effort := strings.TrimSpace(req.Effort)
	if effort == "" {
		effort = sess.Effort
	}
	mode := strings.TrimSpace(req.Mode)
	if mode == "" {
		mode = sess.Mode
	}
	cwd := sess.CWD
	convID := sess.ConversationID
	turnIndex := len(sess.Turns) + 1
	priorUsage := sess.Usage
	runCtx, cancel := context.WithTimeout(r.Context(), time.Duration(timeoutSec)*time.Second)
	sess.Status = "running"
	sess.cancel = cancel
	sess.pgid = 0
	s.sessions.mu.Unlock()

	models, _ := s.listModels(runCtx, false)
	effort = clampEffort(effort, models, model)

	var streamWriter io.Writer
	var flusher http.Flusher
	if req.Stream {
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		streamWriter = w
		if f, okF := w.(http.Flusher); okF {
			flusher = f
			flusher.Flush()
		}
	}

	turn, stagedDigests, errLaunch := s.runAgyTurn(runCtx, id, cwd, convID, model, effort, mode, req.Prompt, validatedAttachments, turnIndex, priorUsage, streamWriter, flusher)
	cancel()

	s.sessions.mu.Lock()
	sess, stillExists := s.sessions.sessions[id]
	var snap SessionDetail
	if stillExists {
		sess.cancel = nil
		sess.pgid = 0
		sess.Status = "idle"
		if errLaunch == nil {
			sess.Model = model
			sess.Effort = effort
			if mode != "" {
				sess.Mode = mode
			}
			if turn.ConversationID != "" {
				sess.ConversationID = turn.ConversationID
			}
			sess.Turns = append(sess.Turns, turn)
			sess.TurnsCount = len(sess.Turns)
			sess.Usage.add(turn.Usage)
			sess.CacheHitPercent = cacheHitPercent(sess.Usage)
			sess.CostUSD += turn.CostUSD
			if len(stagedDigests) > 0 && !strings.EqualFold(turn.Status, "ERROR") && !strings.EqualFold(turn.Status, "CANCELLED") {
				sess.StagedAttachmentDigests = mergeStagedAttachmentDigests(sess.StagedAttachmentDigests, stagedDigests, maxStagedAttachmentDigest)
			}
			sess.UpdatedAt = turn.FinishedAt
			s.sessions.saveLocked()
		}
		snap = cloneDetail(sess.SessionDetail)
	}
	s.sessions.mu.Unlock()

	if errLaunch != nil {
		if req.Stream {
			_ = json.NewEncoder(w).Encode(map[string]any{"event": "error", "error": errLaunch.Error()})
			if flusher != nil {
				flusher.Flush()
			}
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": errLaunch.Error()})
		return
	}

	if req.Stream {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"event":   "turn_complete",
			"session": snap,
			"turn":    turn,
		})
		if flusher != nil {
			flusher.Flush()
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"session": snap,
		"turn":    turn,
	})
}

func (s *Service) runAgyTurn(
	ctx context.Context,
	sessionID, cwd, convID, model, effort, mode, prompt string,
	attachments []validatedAttachment,
	turnIndex int,
	priorUsage Usage,
	streamWriter io.Writer,
	flusher http.Flusher,
) (TurnRecord, []string, error) {
	started := time.Now().UTC()
	staged, errStage := s.stageTurnAttachments(sessionID, turnIndex, attachments)
	if errStage != nil {
		return TurnRecord{}, nil, fmt.Errorf("stage attachments: %w", errStage)
	}
	defer staged.cleanup()
	stagedDigests := staged.digests()
	effectivePrompt := applyStagedAttachmentsToPrompt(prompt, staged.files)

	args := []string{
		"--model", model,
		"--effort", effort,
		"--dangerously-skip-permissions",
		"--output-format", "stream-json",
	}
	if staged.sessionDir != "" {
		args = append(args, "--add-dir", staged.sessionDir)
	}
	if mode != "" {
		args = append(args, "--mode", mode)
	}
	if strings.TrimSpace(mode) == "plan" {
		args = append(args, "--settings", agyPlanSettings)
	}
	if convID != "" {
		args = append(args, "--conversation", convID)
	}
	args = append(args, "-p", effectivePrompt)

	cmd := exec.Command(s.cfg.Agy, args...)
	cmd.Dir = cwd
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, errStdout := cmd.StdoutPipe()
	if errStdout != nil {
		return TurnRecord{}, nil, fmt.Errorf("open agy stdout: %w", errStdout)
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if errStart := cmd.Start(); errStart != nil {
		return TurnRecord{}, nil, fmt.Errorf("start agy: %w", errStart)
	}
	pid := cmd.Process.Pid
	s.sessions.mu.Lock()
	if sess, ok := s.sessions.sessions[sessionID]; ok {
		sess.pgid = pid
	}
	s.sessions.mu.Unlock()

	doneKill := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = syscall.Kill(-pid, syscall.SIGTERM)
			select {
			case <-doneKill:
			case <-time.After(3 * time.Second):
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
		case <-doneKill:
		}
	}()

	type streamEnvelope struct {
		Event          string `json:"event"`
		ConversationID string `json:"conversation_id"`
		StepUpdate     *struct {
			StepIndex *int   `json:"step_index"`
			StepType  string `json:"step_type"`
			TextDelta string `json:"text_delta"`
			Usage     *Usage `json:"usage"`
		} `json:"step_update"`
		Result *struct {
			ConversationID  string  `json:"conversation_id"`
			Status          string  `json:"status"`
			Response        string  `json:"response"`
			Error           string  `json:"error"`
			DeniedActions   any     `json:"denied_actions"`
			DurationSeconds float64 `json:"duration_seconds"`
			NumTurns        int     `json:"num_turns"`
			Usage           Usage   `json:"usage"`
		} `json:"result"`
	}

	turn := TurnRecord{
		Index:          turnIndex,
		Prompt:         effectivePrompt,
		Model:          model,
		Effort:         effort,
		ConversationID: convID,
		Attachments:    summarizeStagedAttachments(staged.files),
		StartedAt:      started.Format(time.RFC3339),
	}

	var streamedText strings.Builder
	var gotResult bool
	var resultUsage Usage
	stepUsageByIndex := make(map[int]Usage)
	var unindexedStepUsage Usage
	var lastStepUsage Usage
	lastStepIndex := -1
	hasLastStepIndex := false
	var hasStepUsage bool
	reader := bufio.NewReaderSize(stdout, 64*1024)
	for {
		line, errLine := reader.ReadBytes('\n')
		if len(line) > 0 {
			if streamWriter != nil {
				_, _ = streamWriter.Write(line)
				if flusher != nil {
					flusher.Flush()
				}
			}
			var env streamEnvelope
			if json.Unmarshal(bytes.TrimSpace(line), &env) == nil {
				if env.ConversationID != "" {
					turn.ConversationID = env.ConversationID
				}
				if env.StepUpdate != nil {
					if env.StepUpdate.StepType == "agent_response" && env.StepUpdate.TextDelta != "" {
						streamedText.WriteString(env.StepUpdate.TextDelta)
					}
					if env.StepUpdate.Usage != nil && !env.StepUpdate.Usage.isZero() {
						hasStepUsage = true
						if env.StepUpdate.StepIndex != nil {
							idx := *env.StepUpdate.StepIndex
							stepUsageByIndex[idx] = *env.StepUpdate.Usage
							if !hasLastStepIndex || idx >= lastStepIndex {
								lastStepIndex = idx
								hasLastStepIndex = true
								lastStepUsage = *env.StepUpdate.Usage
							}
						} else {
							unindexedStepUsage.add(*env.StepUpdate.Usage)
							if !hasLastStepIndex {
								lastStepUsage = *env.StepUpdate.Usage
							}
						}
					}
				}
				if env.Result != nil {
					gotResult = true
					if env.Result.ConversationID != "" {
						turn.ConversationID = env.Result.ConversationID
					}
					turn.Status = env.Result.Status
					turn.Response = env.Result.Response
					turn.Error = env.Result.Error
					turn.DeniedActions = env.Result.DeniedActions
					turn.DurationSeconds = env.Result.DurationSeconds
					turn.NumTurns = env.Result.NumTurns
					resultUsage = env.Result.Usage
				}
			}
		}
		if errLine != nil {
			if !errors.Is(errLine, io.EOF) {
				log.Debugf("agent login: read agy stream: %v", errLine)
			}
			break
		}
	}

	// agy's result.usage is cumulative across the entire conversation, while
	// each step_update carries only that step's token usage for the current turn.
	var stepSum Usage
	if hasStepUsage {
		for _, u := range stepUsageByIndex {
			stepSum.add(u)
		}
		stepSum.add(unindexedStepUsage)
	}
	switch {
	case hasStepUsage && gotResult:
		expectedCum := priorUsage
		expectedCum.add(stepSum)
		if resultUsage.atLeast(expectedCum) {
			turn.Usage = resultUsage.sub(priorUsage)
		} else {
			turn.Usage = stepSum
		}
	case hasStepUsage:
		turn.Usage = stepSum
	case gotResult:
		if convID != "" && !priorUsage.isZero() && resultUsage.atLeast(priorUsage) {
			turn.Usage = resultUsage.sub(priorUsage)
		} else {
			turn.Usage = resultUsage
		}
	}
	if !lastStepUsage.isZero() {
		turn.LastStepUsage = lastStepUsage
	}

	errWait := cmd.Wait()
	close(doneKill)
	finished := time.Now().UTC()
	turn.FinishedAt = finished.Format(time.RFC3339)
	if turn.DurationSeconds <= 0 {
		turn.DurationSeconds = finished.Sub(started).Seconds()
	}

	if ctx.Err() != nil {
		turn.Status = "CANCELLED"
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			turn.Error = "turn timed out"
		} else {
			turn.Error = "turn cancelled"
		}
	} else if !gotResult {
		if errWait != nil {
			turn.Status = "ERROR"
			msg := strings.TrimSpace(stderrBuf.String())
			if msg == "" {
				msg = errWait.Error()
			}
			turn.Error = msg
		} else {
			turn.Status = "SUCCESS"
			turn.Response = streamedText.String()
		}
	} else if turn.Status == "" {
		turn.Status = "SUCCESS"
	}

	turn.CacheHitPercent = cacheHitPercent(turn.Usage)
	turn.CostUSD = estimateCostUSD(turn.Model, turn.Usage)
	diffCtx, diffCancel := context.WithTimeout(context.Background(), 15*time.Second)
	if changed, _, errDiff := computeDiff(diffCtx, cwd); errDiff == nil && len(changed) > 0 {
		turn.ChangedFiles = changed
	}
	diffCancel()
	return turn, stagedDigests, nil
}

func (s *Service) handleCancelSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validSessionIDPattern.MatchString(id) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid session id"})
		return
	}
	s.sessions.mu.Lock()
	sess, ok := s.sessions.sessions[id]
	if !ok {
		s.sessions.mu.Unlock()
		writeJSON(w, http.StatusNotFound, map[string]string{"error": errSessionNotFound.Error()})
		return
	}
	cancel := sess.cancel
	pgid := sess.pgid
	cancelled := sess.Status == "running" && (cancel != nil || pgid > 0)
	s.sessions.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if pgid > 0 {
		_ = syscall.Kill(-pgid, syscall.SIGTERM)
	}
	writeJSON(w, http.StatusOK, map[string]any{"session_id": id, "cancelled": cancelled})
}

func (s *Service) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validSessionIDPattern.MatchString(id) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid session id"})
		return
	}
	s.sessions.mu.Lock()
	sess, ok := s.sessions.sessions[id]
	if !ok {
		s.sessions.mu.Unlock()
		writeJSON(w, http.StatusNotFound, map[string]string{"error": errSessionNotFound.Error()})
		return
	}
	cancel := sess.cancel
	pgid := sess.pgid
	kind := sess.WorkspaceKind
	cwd := sess.CWD
	delete(s.sessions.sessions, id)
	s.sessions.saveLocked()
	s.sessions.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if pgid > 0 {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	}
	if kind == "managed" && cwd != "" && s.cfg.StateDir != "" {
		managedPrefix := filepath.Join(s.cfg.StateDir, "workspaces") + string(filepath.Separator)
		if strings.HasPrefix(filepath.Clean(cwd), managedPrefix) {
			removeDir(cwd)
		}
	}
	s.sessions.removeSessionAttachments([]string{id})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "session_id": id})
}

func (s *Service) handleSyncWorkspace(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validSessionIDPattern.MatchString(id) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid session id"})
		return
	}
	s.sessions.mu.Lock()
	sess, ok := s.sessions.sessions[id]
	if !ok {
		s.sessions.mu.Unlock()
		writeJSON(w, http.StatusNotFound, map[string]string{"error": errSessionNotFound.Error()})
		return
	}
	if sess.WorkspaceKind != "managed" {
		s.sessions.mu.Unlock()
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "workspace upload is only allowed for managed workspaces"})
		return
	}
	if sess.Status == "running" {
		s.sessions.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]string{"error": errSessionBusy.Error()})
		return
	}
	cwd := sess.CWD
	s.sessions.mu.Unlock()

	count, sha, errSync := syncWorkspaceTarGz(cwd, r.Body)
	if errSync != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": errSync.Error()})
		return
	}
	s.sessions.mu.Lock()
	if cur, exists := s.sessions.sessions[id]; exists {
		cur.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		s.sessions.saveLocked()
	}
	s.sessions.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"session_id":  id,
		"files_count": count,
		"commit":      sha,
	})
}

func (s *Service) handleSessionDiff(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validSessionIDPattern.MatchString(id) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid session id"})
		return
	}
	s.sessions.mu.Lock()
	sess, ok := s.sessions.sessions[id]
	var cwd, kind string
	if ok {
		cwd = sess.CWD
		kind = sess.WorkspaceKind
	}
	s.sessions.mu.Unlock()
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": errSessionNotFound.Error()})
		return
	}
	changed, patch, errDiff := computeDiff(r.Context(), cwd)
	if errDiff != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": errDiff.Error()})
		return
	}
	if r.URL.Query().Get("format") == "patch" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, patch)
		return
	}
	if changed == nil {
		changed = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id":     id,
		"cwd":            cwd,
		"workspace_kind": kind,
		"changed_files":  changed,
		"patch":          patch,
	})
}

func (s *Service) handleSessionFile(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validSessionIDPattern.MatchString(id) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid session id"})
		return
	}
	relPath := strings.TrimPrefix(r.PathValue("filepath"), "/")
	cleanRel, errRel := cleanArchiveRelPath(relPath)
	if errRel != nil || cleanRel == "." || cleanRel == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid file path"})
		return
	}

	s.sessions.mu.Lock()
	sess, ok := s.sessions.sessions[id]
	var cwd string
	if ok {
		cwd = sess.CWD
	}
	s.sessions.mu.Unlock()
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": errSessionNotFound.Error()})
		return
	}

	resolvedWS, errWS := filepath.EvalSymlinks(cwd)
	if errWS != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "workspace unavailable"})
		return
	}
	candidate := filepath.Join(resolvedWS, filepath.FromSlash(cleanRel))
	resolvedFile, errFile := filepath.EvalSymlinks(candidate)
	if errFile != nil {
		if errors.Is(errFile, os.ErrNotExist) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "file not found"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": errFile.Error()})
		return
	}
	if !strings.HasPrefix(resolvedFile, resolvedWS+string(filepath.Separator)) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "file path escapes workspace"})
		return
	}
	info, errStat := os.Stat(resolvedFile)
	if errStat != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "file not found"})
		return
	}
	if !info.Mode().IsRegular() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "path is not a regular file"})
		return
	}
	if info.Size() > maxFileReadBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "file exceeds 2 MB limit"})
		return
	}
	data, errRead := os.ReadFile(resolvedFile)
	if errRead != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": errRead.Error()})
		return
	}
	w.Header().Set("Content-Type", http.DetectContentType(data))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}
