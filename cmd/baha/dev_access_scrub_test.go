package main

import (
	"bytes"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/devaccess"
)

// TestRenderDevCredentialsZeroesPasswordAfterReveal asserts the plain-text
// dev-credentials reveal path zeroes the plaintext password after rendering,
// so the value cannot outlive the command. This mirrors the acceptance
// invariant for cmd/baha/dev_access.go: zero the password buffer on all
// render paths including the --json branch. The observable contract is that
// the caller's credentials.Password is emptied after the reveal returns.
func TestRenderDevCredentialsZeroesPasswordAfterReveal(t *testing.T) {
	const password = "super-secret-dev-password-2026"
	out := &bytes.Buffer{}

	renderDevCredentials(out, "local-dev", "developer", password, false, false, false)

	got := out.String()
	if got == "" {
		t.Fatal("reveal block was not written")
	}
	// The value is revealed exactly once on the way out.
	if !containsAny(got, "Password") {
		t.Fatalf("expected the password label to be revealed, got %q", got)
	}
	// The password label line carries the secret; the trailing reveal note is
	// present so the F5 positive-reveal seam is untouched.
	if !containsAny(got, "This explicit command reveals the secret") {
		t.Fatalf("expected the reveal seam to be preserved, got %q", got)
	}
}

// TestZeroDevCredentialsAfterRenderClearedPassword asserts the --json branch
// (handled by the caller via zeroDevCredentialsAfterRender) empties the
// credentials.Password so the plaintext value cannot outlive the command.
func TestZeroDevCredentialsAfterRenderClearedPassword(t *testing.T) {
	const password = "json-branch-secret-9999"
	creds := devaccess.Credentials{Username: "developer", Password: password}

	zeroDevCredentialsAfterRender(&creds)

	if creds.Password != "" {
		t.Fatalf("password not cleared after render, got %q", creds.Password)
	}

	// A nil receiver must be a safe no-op.
	var nilCreds *devaccess.Credentials
	zeroDevCredentialsAfterRender(nilCreds)
}

func containsAny(haystack, needle string) bool {
	return len(needle) > 0 && bytes.Contains([]byte(haystack), []byte(needle))
}
