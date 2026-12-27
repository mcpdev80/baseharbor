package main

import (
	"strings"
	"testing"
)

// TestHostSupportCheckMatchesPlatformMatrix pins the Doctor's host-OS support
// claim (card 0429-006) to the published platform support matrix in
// docs/reference/platform-support.md: Linux is the supported runtime host;
// Darwin is a published, portability-verified client host; native Windows has
// no BaseHarbor release binary and must fail closed toward a WSL2 Linux guest
// instead of claiming support.
func TestHostSupportCheckMatchesPlatformMatrix(t *testing.T) {
	linux := hostSupportCheck("linux", "amd64")
	if !linux.OK || linux.Name != "os" {
		t.Fatalf("linux host claim = %+v, want an OK os check", linux)
	}
	if linux.Message != "linux/amd64" {
		t.Fatalf("linux host claim message = %q, want the exact OS/arch", linux.Message)
	}

	darwin := hostSupportCheck("darwin", "arm64")
	if !darwin.OK {
		t.Fatalf("darwin host claim = %+v, want OK for the portability-verified client host", darwin)
	}
	if darwin.Message != "darwin/arm64" {
		t.Fatalf("darwin host claim message = %q, want the exact OS/arch", darwin.Message)
	}

	windows := hostSupportCheck("windows", "amd64")
	if windows.OK {
		t.Fatalf("windows host claim = %+v, want fail-closed: no native Windows release binary", windows)
	}
	if !strings.Contains(windows.Message, "WSL2") {
		t.Fatalf("windows host claim message = %q, want actionable WSL2 Linux guest guidance", windows.Message)
	}

	unknown := hostSupportCheck("freebsd", "amd64")
	if unknown.OK {
		t.Fatalf("unknown host claim = %+v, want fail-closed for an unpublished platform", unknown)
	}
}
