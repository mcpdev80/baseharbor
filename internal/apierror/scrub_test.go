package apierror

import (
	"strings"
	"testing"
)

func TestScrubSecretRemovesSecretToken(t *testing.T) {
	const poisoned = "podman: secret value is super-secret-999 here"
	got := ScrubSecret(poisoned)
	if got == poisoned {
		t.Fatal("scrub returned the original message")
	}
	if strings.Contains(got, "super-secret-999") {
		t.Fatalf("poisoned secret survived scrub: %q", got)
	}
	if !strings.Contains(got, ScrubbedMarker) {
		t.Fatalf("expected a scrubbed marker, got %q", got)
	}
	// Short context words ("podman", "value", "here") are preserved.
	if !strings.Contains(got, "podman") {
		t.Fatalf("context should be preserved, got %q", got)
	}
}

func TestScrubSecretKeepsShortContextAndArgs(t *testing.T) {
	const message = "compose up: service failed to start"
	got := ScrubSecret(message)
	// "compose up: service failed to start" has no secret-like value: the short
	// context words survive untouched and nothing is scrubbed to the marker.
	if got != message {
		t.Fatalf("short context words must be preserved unchanged, got %q", got)
	}
	if strings.Contains(got, ScrubbedMarker) {
		t.Fatalf("short context must not be scrubbed, got %q", got)
	}
}

func TestScrubSecretEmptyAndWhitespace(t *testing.T) {
	if ScrubSecret("") != "" {
		t.Fatal("empty input must scrub to empty")
	}
	if ScrubSecret("   ") != "" {
		t.Fatal("whitespace-only input must scrub to empty")
	}
}

func TestScrubSecretQuotedValueAndKeyValueAssignment(t *testing.T) {
	cases := []string{
		`exit: "super-secret-quoted"`,
		`token=super-secret-assignment-98765`,
		`error: abcdef0123456789abcdef0123456789 hex digest`,
		`base64 payload abcdefghijABCDEFGHIJ0123456789+/abcdefghijklmnop`,
	}
	for _, in := range cases {
		got := ScrubSecret(in)
		if strings.Contains(got, ScrubbedMarker) == false {
			t.Fatalf("expected a scrubbed marker for %q, got %q", in, got)
		}
		// No run of 16+ secret-like characters should survive.
		for _, tok := range strings.Fields(got) {
			if len(tok) >= 16 {
				t.Fatalf("long secret-like token survived scrub in %q -> %q", in, got)
			}
		}
	}
}
