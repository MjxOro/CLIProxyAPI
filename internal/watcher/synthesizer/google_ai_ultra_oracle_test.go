package synthesizer

import (
	"path/filepath"
	"testing"
	"time"
)

func TestFileSynthesizerAcceptsGoogleAIUltra(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "google-ai-ultra-user@example.com.json")
	payload := []byte(`{
		"type": "google-ai-ultra",
		"auth_kind": "oauth",
		"email": "user@example.com",
		"sub": "1234567890",
		"access_token": "ya29.access",
		"refresh_token": "1//refresh",
		"dpop_key": {"kty":"EC","crv":"P-256","x":"aa","y":"bb","d":"cc"},
		"dpop_nonce": "nonce-1",
		"base_url": "https://generativelanguage.googleapis.com",
		"expired": "2027-01-01T00:00:00Z"
	}`)

	ctx := &SynthesisContext{
		AuthDir: dir,
		Now:     time.Unix(1_800_000_000, 0).UTC(),
	}
	auths, err := SynthesizeAuthFile(ctx, path, payload)
	if err != nil {
		t.Fatalf("SynthesizeAuthFile() error = %v", err)
	}
	if len(auths) != 1 {
		t.Fatalf("len(auths) = %d, want 1", len(auths))
	}
	a := auths[0]
	if a.Provider != "google-ai-ultra" {
		t.Fatalf("Provider = %q, want google-ai-ultra", a.Provider)
	}
	if a.Attributes["auth_kind"] != "oauth" {
		t.Fatalf("Attributes[auth_kind] = %q, want oauth", a.Attributes["auth_kind"])
	}
	if a.Attributes["base_url"] != "https://generativelanguage.googleapis.com" {
		t.Fatalf("Attributes[base_url] = %q, want https://generativelanguage.googleapis.com", a.Attributes["base_url"])
	}
	if a.Metadata["dpop_key"] == nil || a.Metadata["dpop_nonce"] != "nonce-1" {
		t.Fatalf("dpop metadata not preserved: %#v", a.Metadata)
	}
}
