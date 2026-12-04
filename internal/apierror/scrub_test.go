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

func TestScrubSecretsRedactsKnownValuesAndPreservesContext(t *testing.T) {
	got := ScrubSecrets(" compose failed for service api: password=alpha token=beta; retry with --project-name demo ", "alpha", "beta", "")
	for _, value := range []string{"alpha", "beta"} {
		if strings.Contains(got, value) {
			t.Fatalf("ScrubSecrets leaked %q in %q", value, got)
		}
	}
	for _, context := range []string{"compose failed for service api", "password=***", "token=***", "--project-name demo"} {
		if !strings.Contains(got, context) {
			t.Fatalf("ScrubSecrets lost useful context %q in %q", context, got)
		}
	}
	overlap := ScrubSecrets("token=abcdef password=abc", "abc", "abcdef")
	if overlap != "token=*** password=***" {
		t.Fatalf("ScrubSecrets with overlapping values = %q", overlap)
	}
}
