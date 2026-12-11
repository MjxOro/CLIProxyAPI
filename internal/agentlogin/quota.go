package agentlogin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	log "github.com/sirupsen/logrus"
)

const (
	// quotaMaxAge is how old a quota reading may be before a read starts a new one.
	quotaMaxAge = 5 * time.Minute
	// quotaReadTimeout bounds one reading: agy reports quota a few seconds after start.
	quotaReadTimeout = 45 * time.Second
)

// QuotaBucket is one agy quota bucket as agy's status line reports it.
type QuotaBucket struct {
	RemainingFraction *float64 `json:"remaining_fraction,omitempty"`
	RemainingAmount   *float64 `json:"remaining_amount,omitempty"`
	ResetTime         string   `json:"reset_time,omitempty"`
	ResetInSeconds    int64    `json:"reset_in_seconds,omitempty"`
	Disabled          bool     `json:"disabled,omitempty"`
}

// Quota is the latest reading of the signed-in account's agy quota.
type Quota struct {
	Buckets  map[string]QuotaBucket `json:"buckets"`
	PlanTier string                 `json:"plan_tier,omitempty"`
	Email    string                 `json:"email,omitempty"`
	// ReadAt is when agy reported these values.
	ReadAt time.Time `json:"read_at"`
}

// QuotaState is what /agy/quota returns: the last good reading, and the last error if the
// most recent attempt failed.
type QuotaState struct {
	Quota    *Quota `json:"quota,omitempty"`
	Error    string `json:"error,omitempty"`
	Updating bool   `json:"updating,omitempty"`
}

// statusPayload is the part of agy's status line JSON that carries quota.
type statusPayload struct {
	Quota    map[string]QuotaBucket `json:"quota"`
	PlanTier string                 `json:"plan_tier"`
	Email    string                 `json:"email"`
}

// quotaCache holds readings; one reading runs at a time.
type quotaCache struct {
	mu       sync.Mutex
	last     *Quota
	lastErr  string
	updating bool
	done     chan struct{}
}

// Quota returns the cached reading at once. A missing or stale one starts a new reading in
// the background; refresh waits for a new reading instead.
func (s *Service) Quota(ctx context.Context, refresh bool) QuotaState {
	c := &s.quotas
	c.mu.Lock()
	stale := c.last == nil || time.Since(c.last.ReadAt) > quotaMaxAge
	if (stale || refresh) && !c.updating {
		c.updating = true
		c.done = make(chan struct{})
		go s.readQuota(c.done)
	}
	done := c.done
	c.mu.Unlock()
	if refresh && done != nil {
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return QuotaState{Quota: c.last, Error: c.lastErr, Updating: c.updating}
}

// forgetQuota drops the cached reading, e.g. after a sign-in that may change the account.
func (s *Service) forgetQuota() {
	s.quotas.mu.Lock()
	s.quotas.last, s.quotas.lastErr = nil, ""
	s.quotas.mu.Unlock()
}

func (s *Service) readQuota(done chan struct{}) {
	ctx, cancel := context.WithTimeout(context.Background(), quotaReadTimeout)
	defer cancel()
	var quota *Quota
	// `agy models` fails fast when signed out; an interactive agy would sit on its sign-in menu.
	signedIn, _, errRead := s.signedIn(ctx)
	switch {
	case errRead != nil:
	case !signedIn:
		errRead = errors.New("agy is not signed in: sign in from the hub's Subscriptions page")
	default:
		quota, errRead = readAgyQuota(ctx, s.cfg)
	}
	c := &s.quotas
	c.mu.Lock()
	if errRead != nil {
		c.lastErr = errRead.Error()
		log.Debugf("agent login: read agy quota: %v", errRead)
	} else {
		c.last, c.lastErr = quota, ""
	}
	c.updating = false
	c.mu.Unlock()
	close(done)
}

// readAgyQuota starts the interactive agy without a prompt, with its documented status line
// hook pointed (for this run only; --settings is never saved) at a script that keeps the JSON
// agy pipes to it. agy reports the account's quota there within seconds of starting; no
// request is made, so reading it uses no quota.
func readAgyQuota(ctx context.Context, cfg Config) (*Quota, error) {
	dir, errDir := os.MkdirTemp("", "agy-quota-")
	if errDir != nil {
		return nil, fmt.Errorf("create agy working directory: %w", errDir)
	}
	defer removeDir(dir)
	payloadPath := filepath.Join(dir, "status.json")
	capture := filepath.Join(dir, "capture.sh")
	script := "#!/bin/sh\ncat > " + shellQuote(payloadPath+".tmp") + " && mv -f " + shellQuote(payloadPath+".tmp") + " " + shellQuote(payloadPath) + "\n"
	if errWrite := os.WriteFile(capture, []byte(script), 0o700); errWrite != nil {
		return nil, fmt.Errorf("write status line capture: %w", errWrite)
	}
	settings, _ := json.Marshal(map[string]any{"statusLine": map[string]any{"type": "command", "command": shellQuote(capture)}})
	workspace := filepath.Join(dir, "workspace")
	if errMkdir := os.Mkdir(workspace, 0o700); errMkdir != nil {
		return nil, fmt.Errorf("create agy workspace: %w", errMkdir)
	}

	cmd := exec.Command(cfg.Script, "-qfec", shellQuote(cfg.Agy)+" --settings "+shellQuote(string(settings)), "/dev/null")
	cmd.Dir = workspace
	cmd.Env = append(os.Environ(), "TERM=xterm-256color", "COLUMNS=200", "LINES=50")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	// Keep agy's input open (and empty) so the interactive session stays up while it reports.
	stdin, errPipe := cmd.StdinPipe()
	if errPipe != nil {
		return nil, fmt.Errorf("open agy input: %w", errPipe)
	}
	if errStart := cmd.Start(); errStart != nil {
		return nil, fmt.Errorf("start agy: %w", errStart)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	defer func() {
		_ = stdin.Close()
		stopGroup(cmd.Process.Pid, exited)
	}()

	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	// agy reports quota a moment before the plan tier; give the plan a few seconds more.
	var found *Quota
	var planDeadline time.Time
	for {
		select {
		case <-ctx.Done():
			if found != nil {
				return found, nil
			}
			return nil, errors.New("agy did not report its quota in time")
		case <-exited:
			if found != nil {
				return found, nil
			}
			return nil, errors.New("agy exited before reporting its quota")
		case <-ticker.C:
		}
		if found != nil && time.Now().After(planDeadline) {
			return found, nil
		}
		data, errRead := os.ReadFile(payloadPath)
		if errRead != nil {
			continue
		}
		var payload statusPayload
		if errDecode := json.Unmarshal(data, &payload); errDecode != nil || len(payload.Quota) == 0 {
			continue
		}
		reading := &Quota{Buckets: payload.Quota, PlanTier: payload.PlanTier, Email: payload.Email, ReadAt: time.Now().UTC()}
		if reading.PlanTier != "" {
			return reading, nil
		}
		if found == nil {
			planDeadline = time.Now().Add(4 * time.Second)
		}
		found = reading
	}
}

// stopGroup ends a process group (script(1), agy and its children) and waits for it.
func stopGroup(pid int, exited <-chan struct{}) {
	select {
	case <-exited:
		return
	default:
	}
	if errKill := syscall.Kill(-pid, syscall.SIGTERM); errKill != nil && !errors.Is(errKill, syscall.ESRCH) {
		log.Debugf("agent login: stop agy: %v", errKill)
	}
	select {
	case <-exited:
	case <-time.After(3 * time.Second):
		if errKill := syscall.Kill(-pid, syscall.SIGKILL); errKill != nil && !errors.Is(errKill, syscall.ESRCH) {
			log.Debugf("agent login: kill agy: %v", errKill)
		}
		<-exited
	}
}
