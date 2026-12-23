// Command run-genuine proves the genuine WSL2 guest before any test binary
// executes inside it, then runs the genuine-WSL2 journey test binaries.
//
// It is built as a static linux/amd64 binary in CI and placed into the minimal
// rootfs (which has no shell interpreter), so it must not rely on /bin/sh.
//
// The run is one flow: gate the guest, run the filtered genuine-WSL2 tests of
// hostplatform, onboardingbundle and cmd/baha, and fail loud on any non-zero
// exit, any SKIP, any FAIL, or zero test executions (a real WSL2 guest must
// produce at least one PASS event).
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// testEvent represents a single JSON line from go test -test.json output.
type testEvent struct {
	Action string `json:"Action"` // "pass", "fail", "skip", "output", "run"
	Test   string `json:"Test"`
	// Elapsed is present on pass/fail/skip events.
	Elapsed float64 `json:"Elapsed"`
}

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
	for _, t := range tests {
		runGenuineTest(t.name, t.run)
	}
	stderr("GENUINE_WSL2_PASS: all genuine-WSL2 tests passed with no skip inside the WSL2 guest")
}

// runGenuineTest executes a single test binary with -test.json, parses the
// output, and hard-rejects on any FAIL, SKIP, or zero PASS events.
func runGenuineTest(name, pattern string) {
	cmd := exec.Command("/"+name+".test",
		"-test.v",
		"-test.run="+pattern,
		"-test.count=1",
		"-test.json",
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		fail("cannot create stdout pipe for /%s.test: %v", name, err)
	}
	// Capture stderr separately so it doesn't pollute JSON parsing.
	var stderrBuf strings.Builder
	cmd.Stderr = &stderrBuf

	stderr("=== running WSL2 journey tests: /" + name + ".test -run " + pattern + " ===")

	if err := cmd.Start(); err != nil {
		fail("cannot start /%s.test: %v", name, err)
	}

	// Parse JSON lines and collect test results.
	passCount := 0
	failCount := 0
	skipCount := 0
	runCount := 0
	var failTests []string

	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var event testEvent
		if err := json.Unmarshal(line, &event); err != nil {
			// Non-JSON line (shouldn't happen with -test.json, but be safe).
			continue
		}
		switch event.Action {
		case "run":
			runCount++
		case "pass":
			passCount++
			stderr("  PASS: " + event.Test)
		case "fail":
			failCount++
			failTests = append(failTests, event.Test)
			stderr("  FAIL: " + event.Test)
		case "skip":
			skipCount++
			stderr("  SKIP: " + event.Test)
		case "output":
			// Log output lines for debugging but don't count them.
		}
	}

	if err := scanner.Err(); err != nil {
		fail("error reading /%s.test output: %v", name, err)
	}

	waitErr := cmd.Wait()

	// Log any stderr output from the test binary.
	if stderrBuf.Len() > 0 {
		stderr(stderrBuf.String())
	}

	// Hard-reject conditions:
	// 1. Process exited non-zero.
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			fail("/%s.test exited with code %d", name, exitErr.ExitCode())
		}
		fail("/%s.test failed: %v", name, waitErr)
	}

	// 2. Any FAIL events.
	if failCount > 0 {
		fail("/%s.test had %d FAIL event(s): %s", name, failCount, strings.Join(failTests, ", "))
	}

	// 3. Any SKIP events — a genuine WSL2 guest must PASS, not SKIP.
	if skipCount > 0 {
		fail("/%s.test had %d SKIP event(s); genuine WSL2 guest must PASS, not SKIP", name, skipCount)
	}

	// 4. Zero test executions — the filter matched nothing.
	if runCount == 0 || passCount == 0 {
		fail("/%s.test produced 0 PASS events (run=%d, pass=%d); test pattern %q matched no tests",
			name, runCount, passCount, pattern)
	}

	stderr("  /" + name + ".test: " + fmt.Sprintf("%d PASS, 0 FAIL, 0 SKIP", passCount))
}

func writeReport(s string) {
	// Persist the report inside the guest rootfs so the evidence survives the
	// ephemeral WSL2 distro and the CI can surface it as an artifact. The rootfs
	// root is writable after import; never depend on /mnt/c, which the import
	// may not expose reliably.
	if report := s + "\n"; report != "" {
		_ = os.WriteFile("/run-genuine.out", []byte(report), 0o644)
	}
}

func fail(format string, args ...any) {
	msg := "GENUINE_WSL2_PROOF_FAILED: " + fmt.Sprintf(format, args...)
	stderr(msg)
	writeReport(msg)
	os.Exit(1)
}

func stderr(s string) { os.Stderr.WriteString(s + "\n") }
