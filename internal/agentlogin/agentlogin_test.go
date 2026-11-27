package agentlogin

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// fakeAgy mimics agy's sign-in screen: a login menu, then a Google link printed both as a
// wrapped line and as a terminal hyperlink, then a prompt that accepts "4/good-code".
// `agy models` succeeds once a code was accepted.
const fakeAgy = `#!/bin/sh
if [ "$1" = "models" ]; then
  if [ -f "$FAKE_AGY_STATE/signed-in" ]; then echo "gemini-4-neon"; exit 0; fi
  echo "Error: Please sign in to view available models." >&2
  exit 1
fi
printf ' Welcome to the Antigravity CLI.\n Select login method:\n > 1. Google OAuth\n'
read -r choice
link='https://accounts.google.com/o/oauth2/auth?client_id=x&redirect_uri=https%3A%2F%2Fantigravity.google%2Foauth-callback&response_type=code&state=s123'
printf 'If not:\nhttps://accounts.google.com/o/oauth2/auth?client_id=x&r\n edirect_uri=https\n'
printf '\033]8;;%s\033\\Click here to authenticate\033]8;;\033\\\n' "$link"
printf ' paste the authorization code below:\n'
read -r code
if [ "$code" = "4/good-code" ]; then touch "$FAKE_AGY_STATE/signed-in"; fi
sleep 30
`

func newFakeService(t *testing.T) (*Service, string) {
	t.Helper()
	script, errLook := exec.LookPath("script")
	if errLook != nil {
		t.Skip("util-linux script(1) not installed")
	}
	dir := t.TempDir()
	agy := filepath.Join(dir, "agy")
	if errWrite := os.WriteFile(agy, []byte(fakeAgy), 0o755); errWrite != nil {
		t.Fatal(errWrite)
	}
	state := filepath.Join(dir, "state")
	if errMkdir := os.Mkdir(state, 0o700); errMkdir != nil {
		t.Fatal(errMkdir)
	}
	t.Setenv("FAKE_AGY_STATE", state)
	service := New(Config{Agy: agy, Script: script, StartWait: 10 * time.Second, VerifyWait: 3 * time.Second, PollEvery: 50 * time.Millisecond})
	t.Cleanup(service.Close)
	return service, state
}

func waitForState(t *testing.T, service *Service, want string) Login {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		login := service.login()
		if login.State == want {
			return login
		}
		if time.Now().After(deadline) {
			t.Fatalf("login state = %+v, want %s", login, want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestSignInRelaysLinkAndCode(t *testing.T) {
	service, _ := newFakeService(t)
	ctx := context.Background()
	if status := service.Status(ctx); !status.Installed || status.SignedIn || status.Detail == "" {
		t.Fatalf("status before sign-in = %+v", status)
	}

	if _, errStart := service.Start(ctx); errStart != nil {
		t.Fatal(errStart)
	}
	waiting := waitForState(t, service, StateWaiting)
	const wantURL = "https://accounts.google.com/o/oauth2/auth?client_id=x&redirect_uri=https%3A%2F%2Fantigravity.google%2Foauth-callback&response_type=code&state=s123"
	if waiting.URL != wantURL {
		t.Fatalf("sign-in link = %q, want the whole hyperlink %q", waiting.URL, wantURL)
	}

	// A pasted callback address works as well as the bare code.
	if _, errSubmit := service.Submit("https://antigravity.google/oauth-callback?code=4/good-code&state=s123"); errSubmit != nil {
		t.Fatal(errSubmit)
	}
	waitForState(t, service, StateDone)
	if status := service.Status(ctx); !status.SignedIn {
		t.Fatalf("status after sign-in = %+v", status)
	}
	// Signed in: starting again does not open another sign-in.
	if login, errStart := service.Start(ctx); errStart != nil || login.State != StateDone {
		t.Fatalf("start when signed in = %+v, %v", login, errStart)
	}
}

func TestSignInReportsRejectedCode(t *testing.T) {
	service, _ := newFakeService(t)
	if _, errSubmit := service.Submit("4/good-code"); errSubmit != errNoSession {
		t.Fatalf("code without a sign-in: %v", errSubmit)
	}
	if _, errStart := service.Start(context.Background()); errStart != nil {
		t.Fatal(errStart)
	}
	waitForState(t, service, StateWaiting)
	if _, errSubmit := service.Submit("4/wrong-code"); errSubmit != nil {
		t.Fatal(errSubmit)
	}
	if failed := waitForState(t, service, StateError); failed.Error == "" {
		t.Fatal("rejected code left no error")
	}
	if _, errSubmit := service.Submit("4/good-code"); errSubmit != errNoSession {
		t.Fatalf("code after a failed sign-in: %v", errSubmit)
	}
}

func TestNormalizeCode(t *testing.T) {
	for raw, want := range map[string]string{
		"  4/0AbCd-123 ": "4/0AbCd-123",
		"https://antigravity.google/oauth-callback?state=s&code=4%2F0Ab": "4/0Ab",
	} {
		if got, errCode := normalizeCode(raw); errCode != nil || got != want {
			t.Errorf("normalizeCode(%q) = %q, %v; want %q", raw, got, errCode, want)
		}
	}
	for _, raw := range []string{"", "https://antigravity.google/oauth-callback?state=s", "4/0Ab cd", "4/0Ab\x1b[A"} {
		if _, errCode := normalizeCode(raw); errCode == nil {
			t.Errorf("normalizeCode(%q) accepted bad input", raw)
		}
	}
}
