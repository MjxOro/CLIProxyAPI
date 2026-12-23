// Package agentlogin signs the host's Antigravity CLI (agy) in from the hub dashboard.
//
// It drives agy's own sign-in screen in a pseudo-terminal (util-linux script(1)): the user
// opens the Google page agy prints, and the one-time code Google shows is typed back into
// agy, which exchanges it and stores the login itself. Tokens never pass through this
// package or the hub; it only relays the link out and the code in, as a terminal would.
package agentlogin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	log "github.com/sirupsen/logrus"
)

// Sign-in session states reported to the dashboard.
const (
	StateIdle      = "idle"
	StateStarting  = "starting"
	StateWaiting   = "waiting_code"
	StateVerifying = "verifying"
	StateDone      = "done"
	StateError     = "error"
)

// maxOutput bounds the captured terminal output of one sign-in session.
const maxOutput = 1 << 20

var (
	authURLPattern = regexp.MustCompile(`https://accounts\.google\.com/o/oauth2/[^\s\x1b\x07"'<>\\]+`)
	ansiPattern    = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b[()][A-Z0-9]|\x1b[=>]`)
	// errNoSession is returned when a code arrives without a sign-in waiting for one.
	errNoSession = errors.New("no sign-in is waiting for a code; start one first")
)

// Config locates the programs and bounds the waits. Zero durations take defaults.
type Config struct {
	// Agy is the agy binary.
	Agy string
	// Script is util-linux script(1), which gives agy the terminal its sign-in needs.
	Script string
	// StartWait bounds the wait for agy to print the Google sign-in link.
	StartWait time.Duration
	// VerifyWait bounds the wait for agy to save the login after the code is entered.
	VerifyWait time.Duration
	// SessionTTL stops a sign-in nobody finished.
	SessionTTL time.Duration
	// PollEvery is how often output and sign-in state are checked.
	PollEvery time.Duration
	// StatusTimeout bounds one `agy models` sign-in check.
	StatusTimeout time.Duration
	// StateDir stores persistent /agy/sessions metadata and managed workspaces.
	StateDir string
	// AllowedRoots restricts host cwd paths accepted by POST /agy/sessions.
	AllowedRoots []string
	// HubSessionIdleTTL prunes idle hub-managed sessions (title "hub-sess:*") after this duration.
	HubSessionIdleTTL time.Duration
	// SessionIdleTTL prunes idle non-hub sessions after this duration.
	SessionIdleTTL time.Duration
	// MaxIdleHubSessions caps the number of retained idle hub-managed sessions.
	MaxIdleHubSessions int
	// PruneInterval controls how often the background session reaper runs.
	PruneInterval time.Duration
}

func (c Config) withDefaults() Config {
	if c.StartWait <= 0 {
		c.StartWait = 60 * time.Second
	}
	if c.VerifyWait <= 0 {
		c.VerifyWait = 90 * time.Second
	}
	if c.SessionTTL <= 0 {
		c.SessionTTL = 10 * time.Minute
	}
	if c.PollEvery <= 0 {
		c.PollEvery = 2 * time.Second
	}
	if c.StatusTimeout <= 0 {
		c.StatusTimeout = 30 * time.Second
	}
	if c.HubSessionIdleTTL <= 0 {
		c.HubSessionIdleTTL = 24 * time.Hour
	}
	if c.SessionIdleTTL <= 0 {
		c.SessionIdleTTL = 7 * 24 * time.Hour
	}
	if c.MaxIdleHubSessions <= 0 {
		c.MaxIdleHubSessions = 20
	}
	if c.PruneInterval <= 0 {
		c.PruneInterval = 15 * time.Minute
	}
	if strings.TrimSpace(c.StateDir) == "" {
		if home, errHome := os.UserHomeDir(); errHome == nil && home != "" {
			c.StateDir = filepath.Join(home, ".local", "state", "cliproxy-agy")
		}
	}
	if len(c.AllowedRoots) == 0 {
		if home, errHome := os.UserHomeDir(); errHome == nil && home != "" {
			c.AllowedRoots = append(c.AllowedRoots, home)
		}
		c.AllowedRoots = append(c.AllowedRoots, "/tmp")
		if td := os.TempDir(); td != "" && td != "/tmp" {
			c.AllowedRoots = append(c.AllowedRoots, td)
		}
	}
	return c
}

// Login is the state of the current or last sign-in.
type Login struct {
	State string `json:"state"`
	URL   string `json:"url,omitempty"`
	Error string `json:"error,omitempty"`
}

// Status reports whether agy is installed and signed in on the host.
type Status struct {
	Installed bool   `json:"installed"`
	SignedIn  bool   `json:"signed_in"`
	Detail    string `json:"detail,omitempty"`
	Login     Login  `json:"login"`
}

// Service runs sign-ins, tracks quota readings, and manages persistent agy terminal-agent sessions.
type Service struct {
	cfg      Config
	startMu  sync.Mutex
	mu       sync.Mutex
	cur      *session
	quotas   quotaCache
	models   modelCache
	sessions *sessionStore
}

// New returns a Service for the given programs.
func New(cfg Config) *Service {
	c := cfg.withDefaults()
	return &Service{
		cfg:      c,
		sessions: newSessionStore(c),
	}
}

// Close stops any running sign-in and active agy session turns.
func (s *Service) Close() {
	s.mu.Lock()
	sess := s.cur
	s.mu.Unlock()
	if sess != nil {
		sess.stop()
	}
	if s.sessions != nil {
		s.sessions.closeAll()
	}
}

// Status checks the host's agy sign-in with `agy models`, which fails when signed out.
func (s *Service) Status(ctx context.Context) Status {
	status := Status{Login: s.login()}
	if _, errStat := os.Stat(s.cfg.Agy); errStat != nil {
		status.Detail = "agy is not installed at " + s.cfg.Agy
		return status
	}
	status.Installed = true
	signedIn, detail, errCheck := s.signedIn(ctx)
	status.SignedIn = signedIn
	status.Detail = detail
	if errCheck != nil {
		status.Detail = errCheck.Error()
	}
	return status
}

// Start begins a sign-in. It returns at once; the link appears in Login when agy prints it.
func (s *Service) Start(ctx context.Context) (Login, error) {
	s.startMu.Lock()
	defer s.startMu.Unlock()
	s.Close()
	if _, errStat := os.Stat(s.cfg.Agy); errStat != nil {
		return Login{}, fmt.Errorf("agy is not installed at %s", s.cfg.Agy)
	}
	signedIn, _, errCheck := s.signedIn(ctx)
	if errCheck != nil {
		return Login{}, errCheck
	}
	if signedIn {
		return Login{State: StateDone}, nil
	}
	sess, errSession := startSession(s.cfg)
	if errSession != nil {
		return Login{}, errSession
	}
	s.mu.Lock()
	s.cur = sess
	s.mu.Unlock()
	go s.awaitLink(sess)
	return sess.login(), nil
}

// Submit types the code Google showed (or the code= of a pasted callback address) into agy.
func (s *Service) Submit(raw string) (Login, error) {
	code, errCode := normalizeCode(raw)
	if errCode != nil {
		return Login{}, errCode
	}
	s.mu.Lock()
	sess := s.cur
	s.mu.Unlock()
	if sess == nil || !sess.transition(StateWaiting, StateVerifying) {
		return Login{}, errNoSession
	}
	if errType := sess.typeLine(code); errType != nil {
		sess.fail("could not type the code into agy: " + errType.Error())
		return sess.login(), nil
	}
	go s.awaitSignIn(sess)
	return sess.login(), nil
}

// Cancel stops the running sign-in, if any.
func (s *Service) Cancel() {
	s.Close()
	s.mu.Lock()
	s.cur = nil
	s.mu.Unlock()
}

func (s *Service) login() Login {
	s.mu.Lock()
	sess := s.cur
	s.mu.Unlock()
	if sess == nil {
		return Login{State: StateIdle}
	}
	return sess.login()
}

func (s *Service) signedIn(ctx context.Context) (bool, string, error) {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.StatusTimeout)
	defer cancel()
	out, errRun := exec.CommandContext(ctx, s.cfg.Agy, "models").CombinedOutput()
	if errRun == nil {
		return true, "", nil
	}
	var exitErr *exec.ExitError
	if errors.As(errRun, &exitErr) && ctx.Err() == nil {
		return false, lastLines(string(out), 1), nil
	}
	return false, "", fmt.Errorf("checking agy sign-in: %w", errRun)
}

// awaitLink selects Google sign-in on agy's menu and waits for the link it prints.
func (s *Service) awaitLink(sess *session) {
	deadline := time.Now().Add(s.cfg.StartWait)
	menuAnswered := false
	for {
		raw := sess.output()
		if link := findAuthURL(raw); link != "" {
			sess.transitionWithURL(StateStarting, StateWaiting, link)
			return
		}
		if !menuAnswered && strings.Contains(clean(raw), "Select login method") {
			// The first entry, Google OAuth (personal Google account), is preselected.
			if errType := sess.write("\r"); errType != nil {
				sess.fail("could not choose Google sign-in: " + errType.Error())
				return
			}
			menuAnswered = true
		}
		select {
		case <-sess.exited:
			sess.fail("agy exited before showing a sign-in link: " + lastLines(raw, 3))
			return
		case <-time.After(s.cfg.PollEvery):
		}
		if time.Now().After(deadline) {
			sess.fail("agy did not show a Google sign-in link in time: " + lastLines(sess.output(), 3))
			sess.stop()
			return
		}
	}
}

// awaitSignIn waits until agy reports a saved login, then closes the sign-in session.
func (s *Service) awaitSignIn(sess *session) {
	deadline := time.Now().Add(s.cfg.VerifyWait)
	for {
		signedIn, _, _ := s.signedIn(context.Background())
		if signedIn {
			sess.transition(StateVerifying, StateDone)
			sess.stop()
			s.forgetQuota() // a different account may have signed in
			return
		}
		if time.Now().After(deadline) {
			sess.fail("agy did not finish signing in; check the code and try again. agy shows: " + lastLines(sess.output(), 3))
			sess.stop()
			return
		}
		select {
		case <-sess.exited:
			if signedIn, _, _ = s.signedIn(context.Background()); signedIn {
				sess.transition(StateVerifying, StateDone)
				s.forgetQuota()
				return
			}
			sess.fail("agy exited without signing in: " + lastLines(sess.output(), 3))
			return
		case <-time.After(s.cfg.PollEvery):
		}
	}
}

// session is one agy process in a pseudo-terminal.
type session struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	dir    string
	exited chan struct{}
	ttl    *time.Timer

	mu    sync.Mutex
	out   []byte
	state Login
}

func startSession(cfg Config) (*session, error) {
	// agy prepares skill folders in its working directory, so give it a throwaway one.
	dir, errDir := os.MkdirTemp("", "agy-login-")
	if errDir != nil {
		return nil, fmt.Errorf("create agy working directory: %w", errDir)
	}
	cmd := exec.Command(cfg.Script, "-qfec", shellQuote(cfg.Agy), "/dev/null")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "TERM=xterm-256color", "COLUMNS=250", "LINES=60")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	sess := &session{cmd: cmd, dir: dir, exited: make(chan struct{}), state: Login{State: StateStarting}}
	cmd.Stdout = sess
	cmd.Stderr = sess
	stdin, errPipe := cmd.StdinPipe()
	if errPipe != nil {
		removeDir(dir)
		return nil, fmt.Errorf("open agy input: %w", errPipe)
	}
	sess.stdin = stdin
	if errStart := cmd.Start(); errStart != nil {
		removeDir(dir)
		return nil, fmt.Errorf("start agy: %w", errStart)
	}
	go func() {
		if errWait := cmd.Wait(); errWait != nil {
			log.Debugf("agent login: agy exited: %v", errWait)
		}
		removeDir(dir)
		close(sess.exited)
	}()
	sess.ttl = time.AfterFunc(cfg.SessionTTL, func() {
		sess.fail("the sign-in expired; start it again")
		sess.stop()
	})
	return sess, nil
}

// Write captures agy's terminal output.
func (s *session) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if room := maxOutput - len(s.out); room > 0 {
		s.out = append(s.out, p[:min(len(p), room)]...)
	}
	return len(p), nil
}

func (s *session) output() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.out)
}

func (s *session) login() Login {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

func (s *session) transition(from, to string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.State != from {
		return false
	}
	s.state.State = to
	return true
}

func (s *session) transitionWithURL(from, to, link string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.State == from {
		s.state = Login{State: to, URL: link}
	}
}

// fail records an error unless the sign-in already finished.
func (s *session) fail(message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.State != StateDone && s.state.State != StateError {
		s.state = Login{State: StateError, Error: message}
	}
}

func (s *session) write(text string) error {
	_, errWrite := io.WriteString(s.stdin, text)
	return errWrite
}

// typeLine types text, then presses Enter separately so the input is not read as a paste
// that swallows the Enter.
func (s *session) typeLine(text string) error {
	if errWrite := s.write(text); errWrite != nil {
		return errWrite
	}
	time.Sleep(300 * time.Millisecond)
	return s.write("\r")
}

// stop ends the agy process group: script(1), agy and anything agy started.
func (s *session) stop() {
	if s.ttl != nil {
		s.ttl.Stop()
	}
	select {
	case <-s.exited:
		return
	default:
	}
	pid := s.cmd.Process.Pid
	if errKill := syscall.Kill(-pid, syscall.SIGTERM); errKill != nil && !errors.Is(errKill, syscall.ESRCH) {
		log.Debugf("agent login: stop agy: %v", errKill)
	}
	select {
	case <-s.exited:
	case <-time.After(3 * time.Second):
		if errKill := syscall.Kill(-pid, syscall.SIGKILL); errKill != nil && !errors.Is(errKill, syscall.ESRCH) {
			log.Debugf("agent login: kill agy: %v", errKill)
		}
	}
}

// findAuthURL returns the longest complete Google sign-in link in raw terminal output.
// The visible copy is wrapped across lines; the hyperlink escape carries it whole.
func findAuthURL(raw string) string {
	best := ""
	for _, match := range authURLPattern.FindAllString(raw, -1) {
		if strings.Contains(match, "state=") && strings.Contains(match, "redirect_uri=") && len(match) > len(best) {
			best = match
		}
	}
	return best
}

// normalizeCode accepts the code Google shows, or a whole callback address with code=.
func normalizeCode(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		parsed, errParse := url.Parse(raw)
		if errParse != nil {
			return "", fmt.Errorf("that address could not be read: %w", errParse)
		}
		raw = parsed.Query().Get("code")
		if raw == "" {
			return "", errors.New("that address has no code= in it; paste the code Google shows")
		}
	}
	if raw == "" {
		return "", errors.New("paste the code Google shows after you approve")
	}
	if len(raw) > 2048 {
		return "", errors.New("that code is too long")
	}
	for _, r := range raw {
		if r <= ' ' || r == 0x7f {
			return "", errors.New("the code contains spaces or control characters")
		}
	}
	return raw, nil
}

// clean strips terminal escapes and carriage returns.
func clean(raw string) string {
	return strings.ReplaceAll(ansiPattern.ReplaceAllString(raw, ""), "\r", "\n")
}

// lastLines returns the last n distinct non-empty lines of terminal output, joined.
func lastLines(raw string, n int) string {
	var picked []string
	lines := strings.Split(clean(raw), "\n")
	for i := len(lines) - 1; i >= 0 && len(picked) < n; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" || strings.Trim(line, "▄▀─ ") == "" || (len(picked) > 0 && picked[len(picked)-1] == line) {
			continue
		}
		picked = append(picked, line)
	}
	for i, j := 0, len(picked)-1; i < j; i, j = i+1, j-1 {
		picked[i], picked[j] = picked[j], picked[i]
	}
	return strings.Join(picked, " / ")
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func removeDir(dir string) {
	if errRemove := os.RemoveAll(dir); errRemove != nil {
		log.Debugf("agent login: remove %s: %v", dir, errRemove)
	}
}

// Handler serves the sign-in API the hub forwards to:
//
//	GET    /agy        sign-in status
//	GET    /agy/login  current sign-in session
//	POST   /agy/login  start a sign-in
//	DELETE /agy/login  cancel it
//	POST   /agy/code   {"code": "..."} finish it
//	GET    /agy/quota  latest quota reading (?refresh=1 waits for a new one)
//	GET    /agy/acp    agy's ACP server over a WebSocket, using the client's tools
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /agy", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, s.Status(r.Context()))
	})
	mux.HandleFunc("GET /agy/login", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, s.login())
	})
	mux.HandleFunc("POST /agy/login", func(w http.ResponseWriter, r *http.Request) {
		login, errStart := s.Start(r.Context())
		if errStart != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": errStart.Error()})
			return
		}
		writeJSON(w, http.StatusOK, login)
	})
	mux.HandleFunc("DELETE /agy/login", func(w http.ResponseWriter, _ *http.Request) {
		s.Cancel()
		writeJSON(w, http.StatusOK, Login{State: StateIdle})
	})
	mux.HandleFunc("POST /agy/code", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Code string `json:"code"`
		}
		if errDecode := json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&body); errDecode != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
			return
		}
		login, errSubmit := s.Submit(body.Code)
		switch {
		case errors.Is(errSubmit, errNoSession):
			writeJSON(w, http.StatusConflict, map[string]string{"error": errSubmit.Error()})
		case errSubmit != nil:
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": errSubmit.Error()})
		default:
			writeJSON(w, http.StatusOK, login)
		}
	})
	mux.HandleFunc("GET /agy/quota", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, s.Quota(r.Context(), r.URL.Query().Get("refresh") != ""))
	})
	mux.HandleFunc("GET /agy/acp", s.handleACP)
	s.registerSessionRoutes(mux)
	return mux
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if errEncode := json.NewEncoder(w).Encode(body); errEncode != nil {
		log.Debugf("agent login: write response: %v", errEncode)
	}
}
