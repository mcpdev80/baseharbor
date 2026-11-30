package apierror

import (
	"strings"
	"testing"
)

func TestScrubSecretReplacesPoisonedValue(t *testing.T) {
	const secret = "s3cr3t-p@ss"
	got := ScrubSecret("compose: password "+secret+" rejected", secret)
	if got == "compose: password "+secret+" rejected" {
		t.Fatalf("ScrubSecret did not redact: %q", got)
	}
	if strings.Contains(got, secret) {
		t.Fatalf("ScrubSecret leaked the secret in %q", got)
	}
	if !strings.Contains(got, "***") {
		t.Fatalf("ScrubSecret did not emit the redaction sentinel in %q", got)
	}
}

func TestScrubSecretEmptyInputsAreNoOp(t *testing.T) {
	if got := ScrubSecret("message", ""); got != "message" {
		t.Fatalf("ScrubSecret(message, \"\") = %q, want unchanged", got)
	}
	if got := ScrubSecret("", "secret"); got != "" {
		t.Fatalf("ScrubSecret(\"\", secret) = %q, want empty", got)
	}
}

func TestScrubSecretTrimsWhitespace(t *testing.T) {
	got := ScrubSecret("  compose error   ", "x")
	if got != "compose error" {
		t.Fatalf("ScrubSecret trimmed = %q, want %q", got, "compose error")
	}
}
