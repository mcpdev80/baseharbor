package darwin

import "testing"

// TestDarwinHostSourceLabel verifies the portable darwin observation source
// label stays stable and machine-independent on every host.
func TestDarwinHostSourceLabel(t *testing.T) {
	if got := darwinHostSourceLabel("vm_statistics"); got != "darwin.vm_statistics" {
		t.Errorf("darwin observation source label = %q, want %q", got, "darwin.vm_statistics")
	}
	if got := darwinHostSourceLabel("load_average"); got != "darwin.load_average" {
		t.Errorf("darwin observation source label = %q, want %q", got, "darwin.load_average")
	}
}

// TestDarwinHostIdentityProvenance verifies the portable identity decision
// accepts the hardware UUID and hostname-provenance labels, and rejects empty,
// whitespace and malformed candidates without any system call.
func TestDarwinHostIdentityProvenance(t *testing.T) {
	if got := classifyDarwinIdentity("darwin-host:macbook-pro.local"); got != darwinIdentityHostname {
		t.Errorf("hostname-provenance identity = %v, want %v", got, darwinIdentityHostname)
	}
	if got := classifyDarwinIdentity("00000000-0000-0000-0000-000000000000"); got != darwinIdentityHardware {
		t.Errorf("hardware UUID = %v, want %v", got, darwinIdentityHardware)
	}
	if got := classifyDarwinIdentity(""); got != darwinIdentityNone {
		t.Errorf("empty = %v, want %v", got, darwinIdentityNone)
	}
	if got := classifyDarwinIdentity("   "); got != darwinIdentityNone {
		t.Errorf("whitespace = %v, want %v", got, darwinIdentityNone)
	}
	if got := classifyDarwinIdentity("darwin-host:caf\u00e9"); got != darwinIdentityNone {
		t.Errorf("non-ASCII = %v, want %v", got, darwinIdentityNone)
	}
	// A malformed UUID keeps a non-zero length in the wrong layout.
	if got := classifyDarwinIdentity("00000000-0000-0000-0000-00000000000"); got != darwinIdentityNone {
		t.Errorf("short UUID = %v, want %v", got, darwinIdentityNone)
	}
	// The prefix without a hostname suffix is rejected.
	if got := classifyDarwinIdentity("darwin-host:"); got != darwinIdentityNone {
		t.Errorf("bare prefix = %v, want %v", got, darwinIdentityNone)
	}
}

// TestDarwinHardwareIdentityLayout confirms the length-based UUID parser rejects
// a correct-length but non-hex candidate and accepts the hex layout.
func TestDarwinHardwareIdentityLayout(t *testing.T) {
	if !isDarwinHardwareIdentity("abcdef12-3456-7890-abcd-ef1234567890") {
		t.Error("well-formed UUID must be accepted")
	}
	if isDarwinHardwareIdentity("gggggggg-gggg-gggg-gggg-gggggggggggg") {
		t.Error("non-hex UUID must be rejected")
	}
	if isDarwinHardwareIdentity("abcdef12-3456-7890-ef1234567890") {
		t.Error("wrong-length UUID must be rejected")
	}
}

// TestDarwinIdentitySegments confirms the length splitter agrees with the UUID
// layout used by the identity decision.
func TestDarwinIdentitySegments(t *testing.T) {
	limits := splitDarwinIdentityLengths("8-4-4-4-12")
	if len(limits) != 5 {
		t.Fatalf("expected 5 parts, got %d: %v", len(limits), limits)
	}
	want := []int{8, 4, 4, 4, 12}
	for i := range want {
		if limits[i] != want[i] {
			t.Errorf("part %d = %d, want %d", i, limits[i], want[i])
		}
	}
}
