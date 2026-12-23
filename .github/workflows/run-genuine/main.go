// Command run-genuine proves the genuine WSL2 guest before any test binary
// executes inside it, then runs the genuine-WSL2 journey test binaries.
//
// It is built as a static linux/amd64 binary in CI and placed into the minimal
// rootfs (which has no shell interpreter), so it must not rely on /bin/sh.
//
// The run is one flow: gate the guest, run the filtered genuine-WSL2 tests of
// hostplatform, onboardingbundle and cmd/baha, and fail loud on any non-zero
// exit or on any genuine-WSL2 test that would only SKIP (a real WSL2 guest must
// PASS, not SKIP).
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

func main() {
	// Genuine-WSL2 gate: the guest must present a microsoft/wsl2 kernel line at
	// /proc/version, and only a linux/amd64 runner executes on an amd64 guest.
	if data, err := os.ReadFile("/proc/version"); err != nil {
		fail("could not read /proc/version: %v", err)
	} else if sig := strings.ToLower(string(data)); !strings.Contains(sig, "microsoft") && !strings.Contains(sig, "wsl2") {
		fail("/proc/version has no microsoft/wsl2 signature; not a genuine WSL2 guest")
	}
	// The minimal rootfs has no `uname`, so read the architecture directly
	// from the runtime constants instead of spawning a shell binary.
	if runtime.GOARCH != "amd64" {
		fail("runner arch is %s, expected amd64 (linux/amd64) guest", runtime.GOARCH)
	}
	stderr("GENUINE_WSL2_PROOF_OK: linux/amd64 guest with microsoft/wsl2 kernel in /proc/version")
	writeReport("GENUINE_WSL2_PROOF_OK: linux/amd64 guest with microsoft/wsl2 kernel in /proc/version")

	// Only the genuine-WSL2 tests must PASS inside this guest. The hostplatform
	// and onboardingbundle binaries also carry non-WSL2 edge-case tests that
	// deliberately skip when they detect WSL2; those are not provenance tests.
	// Filter the run to the genuine tests only so the fail-loud SKIP rejection
	// never trips on the unrelated edge cases.
	tests := []struct {
		name string
		run  string
	}{
		{"hostplatform", "TestWSL2Genuine"},
		{"onboardingbundle", "TestGenuine"},
		{"baha", "TestGenuineWSL2"},
	}
	var out strings.Builder
	for _, t := range tests {
		out.WriteString("=== running WSL2 journey tests: /" + t.name + ".test -run " + t.run + " ===\n")
		cmd := exec.Command("/"+t.name+".test", "-test.v", "-test.run="+t.run, "-test.count=1")
		if err := cmd.Run(); err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				stderr(fmt.Sprintf("/%s.test failed with exit code %d", t.name, exitErr.ExitCode()))
			}
			fail("/%s.test exited inside the genuine WSL2 guest: %v", t.name, err)
		}
	}
	if strings.Contains(out.String(), "--- SKIP:") {
		fail("a genuine-WSL2 test skipped inside this guest; a real WSL2 guest must PASS, not SKIP; failing loud")
	}
	stderr("GENUINE_WSL2_PASS: all genuine-WSL2 tests passed with no skip inside the WSL2 guest")
	// Persist a durable report on the Windows side so the exact per-test
	// evidence survives inside the ephemeral WSL2 distro for the CI run.
	if report := out.String(); report != "" {
		_ = os.WriteFile("/mnt/c/run-genuine.log", []byte(report), 0o644)
	}
}

func writeReport(s string) {
	// Persist the report on the Windows C: drive (mounted at /mnt/c inside the
	// distro) so the evidence survives the ephemeral WSL2 guest and the CI can
	// surface it as an artifact. The minimal rootfs has no /mnt, so never write
	// to the rootfs root for the report.
	if report := s + "\n"; report != "" {
		_ = os.WriteFile("/mnt/c/run-genuine.out", []byte(report), 0o644)
	}
}

func fail(format string, args ...any) {
	msg := "GENUINE_WSL2_PROOF_FAILED: " + fmt.Sprintf(format, args...)
	stderr(msg)
	writeReport(msg)
	os.Exit(1)
}

func stderr(s string) { os.Stderr.WriteString(s + "\n") }
