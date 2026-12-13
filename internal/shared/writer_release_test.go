package shared

import (
	"errors"
	"strings"
	"testing"
)

func TestNormalizeWriterRelease(t *testing.T) {
	for _, test := range []struct{ input, want string }{
		{"0.4.28", "v0.4.28"},
		{"v0.4.28", "v0.4.28"},
		{"  1.2.3-rc.2 ", "v1.2.3-rc.2"},
		{"v1.2.3+build.7", "v1.2.3+build.7"},
		{"", ""},
		{"dev", ""},
		{"not-a-version", ""},
		{"v1.2", ""},
		{"v" + strings.Repeat("9.", 40) + "0", ""},
	} {
		if got := NormalizeWriterRelease(test.input); got != test.want {
			t.Fatalf("NormalizeWriterRelease(%q) = %q, want %q", test.input, got, test.want)
		}
	}
}

func TestWriterReleaseRegistrationRoundTrips(t *testing.T) {
	previous := WriterRelease()
	t.Cleanup(func() { SetWriterRelease(previous) })

	SetWriterRelease("0.4.28-rc.2")
	if WriterRelease() != "v0.4.28-rc.2" {
		t.Fatalf("registered release not returned: %q", WriterRelease())
	}
	SetWriterRelease("dev")
	if WriterRelease() != "" {
		t.Fatalf("unusable build version must omit the stamp: %q", WriterRelease())
	}
}

func TestStateWriterReleaseFallsBackToUnrecorded(t *testing.T) {
	for _, stored := range []string{"", "junk", "dev"} {
		if got := StateWriterRelease(stored); got != "unrecorded" {
			t.Fatalf("StateWriterRelease(%q) = %q, want unrecorded", stored, got)
		}
	}
	if got := StateWriterRelease("v0.4.22"); got != "v0.4.22" {
		t.Fatalf("StateWriterRelease(%q) = %q", "v0.4.22", got)
	}
}

func TestWithStateWriterReleaseKeepsTypedMismatch(t *testing.T) {
	mismatch := NewVersionMismatch("provider registry", 99, 2)
	annotated := WithStateWriterRelease(mismatch, "v0.4.29")
	if !IsVersionMismatch(annotated) {
		t.Fatal("annotated mismatch must stay recognisable")
	}
	var found *VersionMismatch
	if !errors.As(annotated, &found) || found != mismatch {
		t.Fatal("annotation must keep the typed VersionMismatch in the chain")
	}
	if VersionMismatchNextAction(annotated) == "" {
		t.Fatal("annotation must keep the direction-aware next action")
	}
	if !strings.Contains(annotated.Error(), "(writer release: v0.4.29)") {
		t.Fatalf("missing writer release in %q", annotated.Error())
	}
	if !strings.Contains(WithStateWriterRelease(mismatch, "").Error(), "(writer release: unrecorded)") {
		t.Fatal("missing stamp must report unrecorded")
	}
}
