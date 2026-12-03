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
