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
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// parseResult collects the verdict the runner derives from one test binary's
// verbose output.
type parseResult struct {
	runs  int
	pass  int
	fail  int
	skip  int
	noRun bool
}

// parseVerbose scans a go test -test.v stream and counts run/pass/fail/skip
// events. --- FAIL and --- SKIP are rejected for a genuine guest, so both the
// top-level and any indented subtest lines are counted.
func parseVerbose(output string) parseResult {
	res := parseResult{}
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		// The lines above have been trimmed, so the indented subtest forms
		// (four leading spaces) can never match. Only the top-level go test
		// markers survive trimming; every counted event is therefore reachable.
		switch {
		case strings.HasPrefix(line, "=== RUN"):
			res.runs++
		case strings.HasPrefix(line, "--- PASS:"):
			res.pass++
		case strings.HasPrefix(line, "--- FAIL:"):
			res.fail++
		case strings.HasPrefix(line, "--- SKIP:"):
			res.skip++
		case strings.HasPrefix(line, "testing: warning: no tests to run"):
			res.noRun = true
		}
	}
	return res
}

type testGroup struct {
	name string
	run  string
}

// testGroups preserves every existing genuine journey. An implementation
// containing remote offboarding must additionally pass each scoped contract
// fixture inside the same verified WSL2 guest. Require exact test names so an
// absent or renamed regression fails rather than another test masking it.
func testGroups(offboardRequired bool) []testGroup {
	groups := []testGroup{
		{"hostplatform", "TestWSL2Genuine"},
		{"onboardingbundle", "TestGenuine"},
		{"baha", "TestGenuineWSL2"},
	}
	if offboardRequired {
		for _, name := range []string{
			"TestRemoteOffboardRevokesOwnProfileAndLeavesPeerIntact",
			"TestRemoteOffboardRefusesWithoutConfirmation",
			"TestRemoteOffboardRefusesLocalTarget",
			"TestRemoteOffboardAbortsWhenCoreRefusesRevoke",
			"TestRemoteOffboardConfirmDeviceRevokedSkipsLiveRevoke",
			"TestRemoteOffboardRejectsForeignProfileVersion",
		} {
			groups = append(groups, testGroup{"baha", "^" + name + "$"})
		}
	}
	return groups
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
	_, markerErr := os.Stat("/require-workstation-offboard")
	if markerErr != nil && !errors.Is(markerErr, os.ErrNotExist) {
		fail("cannot inspect scoped offboarding requirement: %v", markerErr)
	}
	for _, t := range testGroups(markerErr == nil) {
		runGenuineTest(t.name, t.run)
	}
	stderr("GENUINE_WSL2_PASS: all genuine-WSL2 tests passed with no skip inside the WSL2 guest")
}

// runGenuineTest executes a single test binary with -test.v, parses the plain
// verbose output directly, and hard-rejects on any non-zero exit, any --- FAIL
// or --- SKIP line (including indented subtests), the "no tests to run"
// warning, or a run without at least one --- PASS followed by a final PASS.
//
// Compiled go-test-c binaries do not understand -test.json, so the JSON
// decoder is dropped and the human-readable -test.v stream is parsed instead.
func runGenuineTest(name, pattern string) {
	cmd := exec.Command("/"+name+".test",
		"-test.v",
		"-test.run="+pattern,
		"-test.count=1",
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		fail("cannot create stdout pipe for /%s.test: %v", name, err)
	}
	// Capture stderr separately so it can be logged for diagnosis without
	// polluting the parsed stdout stream.
	var stderrBuf strings.Builder
	cmd.Stderr = &stderrBuf

	stderr("=== running WSL2 journey tests: /" + name + ".test -run " + pattern + " ===")

	if err := cmd.Start(); err != nil {
		fail("cannot start /%s.test: %v", name, err)
	}

	// Collect the raw verbose stream for diagnosis, then parse it.
	var bld strings.Builder
	scanner := bufio.NewScanner(stdout)
	// scanner.Text() already strips the trailing newline, so the stream is
	// re-joined with an explicit newline. A blank line yields an empty
	// string; appending it verbatim keeps the reconstructed stream identical
	// to the original test output and never indexes past the string.
	for scanner.Scan() {
		bld.WriteString(scanner.Text())
		bld.WriteString("\n")
	}

	if err := scanner.Err(); err != nil {
		fail("error reading /%s.test output: %v", name, err)
	}

	waitErr := cmd.Wait()

	// Log any stderr output from the test binary.
	if stderrBuf.Len() > 0 {
		stderr(stderrBuf.String())
	}

	// Log captured stdout for diagnosis even when a later gate rejects the run.
	if bld.Len() > 0 {
		stderr(bld.String())
	}

	res := parseVerbose(bld.String())

	// Hard-reject conditions:
	// 1. Process exited non-zero.
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			fail("/%s.test exited with code %d", name, exitErr.ExitCode())
		}
		fail("/%s.test failed: %v", name, waitErr)
	}

	// 2. The run filter matched nothing: nothing was proven.
	if res.noRun {
		fail("/%s.test reported 'no tests to run' for pattern %q; nothing was proven", name, pattern)
	}

	// 3. Any FAIL events.
	if res.fail > 0 {
		fail("/%s.test had %d FAIL event(s); pattern %q", name, res.fail, pattern)
	}

	// 4. Any SKIP events — a genuine WSL2 guest must PASS, not SKIP.
	if res.skip > 0 {
		fail("/%s.test had %d SKIP event(s); genuine WSL2 guest must PASS, not SKIP", name, res.skip)
	}

	// 5. Zero test executions, or a run that produced no --- PASS: the filter
	// matched nothing real. A genuine guest must show at least one PASS event.
	if res.runs == 0 || res.pass == 0 {
		fail("/%s.test produced %d PASS events (runs=%d); test pattern %q matched no tests",
			name, res.pass, res.runs, pattern)
	}

	stderr("  /" + name + ".test: " + fmt.Sprintf("%d PASS, 0 FAIL, 0 SKIP", res.pass))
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
