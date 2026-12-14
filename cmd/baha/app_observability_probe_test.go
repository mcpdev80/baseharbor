package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestObservabilityPrometheusProbeObservationRunsAndFailsClosed guards the
// bounded absent-route negative proof against the two ways it can silently stop
// proving anything:
//
//  1. the awk program and its /proc/net/tcp input file drifting onto separate
//     shell commands, so awk reads an empty stdin, reports EXTERNAL=0 from no
//     observation at all and the path is then executed as a shell command; and
//  2. a missing or unreadable observation still exiting successfully, which
//     would let the caller treat an absent observation as a passing one.
//
// The outbound action must therefore count exactly one external established
// connection in a fixture table built for this purpose, report a valid decimal
// count for the real connection table of the host running the test, and exit
// non-zero when the observation is missing or unreadable. The fixture keeps the
// expectation independent of how many connections the host happens to hold. The
// route action keeps reporting the effective notification route.
func TestObservabilityPrometheusProbeObservationRunsAndFailsClosed(t *testing.T) {
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skipf("no POSIX sh available to execute the observability probe: %v", err)
	}
	probe := observabilityPrometheusProbeScript()

	// The rendered script must hand /proc/net/tcp to the same awk command that
	// holds the program, never as a command of its own. This is the exact
	// regression: a line break there ends the awk command, so the observation
	// reports EXTERNAL=0 from an empty read and the path then fails as a
	// command, which the caller reads as "no observation" rather than a pass.
	if !observabilityProbePassesInputFileToAwk(probe) {
		t.Fatalf("outbound probe does not pass /proc/net/tcp as an awk file argument:\n%s", probe)
	}

	// Proof that the classification is right on real evidence: the fixture carries
	// the exact destinations both failing runs observed. The five Docker bridge
	// destinations and the five rootless Podman ones are the member's own runtime
	// traffic and must stay internal, while the single public destination must
	// still count as external so the negative claim stays fail-closed.
	fixture := filepath.Join(t.TempDir(), "fixture-tcp")
	if err := os.WriteFile(fixture, []byte(observabilityProbeFixtureTable), 0o644); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, runErr := observabilityProbeRun(t, shell,
		strings.ReplaceAll(probe, "/proc/net/tcp", fixture), "outbound")
	if runErr != nil {
		t.Fatalf("outbound probe failed on the fixture table: %v\nstdout=%q\nstderr=%q", runErr, stdout, stderr)
	}
	if got, want := observabilityProbeCountOf(stdout, "EXTERNAL"), "1"; got != want {
		t.Fatalf("outbound probe counted %q public destinations for the fixture; expected %q\nstdout=%q\nstderr=%q",
			got, want, stdout, stderr)
	}
	if got, want := observabilityProbeCountOf(stdout, "INTERNAL"), "12"; got != want {
		t.Fatalf("outbound probe counted %q internal destinations for the fixture; expected %q\nstdout=%q\nstderr=%q",
			got, want, stdout, stderr)
	}
	// The public destination is the one that could carry a notification, so it
	// must be reported with its decoded address.
	if !strings.Contains(stdout, "OUTBOUND 08080808:01BB 8.8.8.8") {
		t.Fatalf("outbound probe did not report the public destination 8.8.8.8:\n%s", stdout)
	}
	// Both runtime bridge families must be recognised, not merely counted.
	for _, address := range []string{"172.26.0.3", "172.30.0.2", "10.89.8.2", "10.89.11.3"} {
		if !strings.Contains(stdout, "INTERNAL "+address) {
			t.Fatalf("outbound probe did not classify the internal bridge destination %s:\n%s", address, stdout)
		}
	}

	// A real observation: run the probe unchanged on this host and require a valid
	// decimal count. EXTERNAL=0 is a valid host state, so only the format is
	// checked against live connection-table state.
	stdout, stderr, runErr = observabilityProbeRun(t, shell, probe, "outbound")
	if runErr != nil {
		t.Fatalf("outbound probe failed on the test host: %v\nstdout=%q\nstderr=%q", runErr, stdout, stderr)
	}
	count := observabilityProbeCountOf(stdout, "EXTERNAL")
	if count == "" {
		t.Fatalf("outbound probe reported no observation %q; expected EXTERNAL=<count>\nstderr=%q",
			strings.TrimSpace(stdout), stderr)
	}
	if !observabilityProbeCountIsNumeric(count) {
		t.Fatalf("outbound probe observation %q is not a decimal count", count)
	}

	// Fail closed: a missing or unreadable observation must not exit
	// successfully, so the caller still reports a missing observation.
	absent := filepath.Join(t.TempDir(), "absent-tcp")
	if stdout, stderr, runErr = observabilityProbeRun(t, shell,
		strings.ReplaceAll(probe, "/proc/net/tcp", absent), "outbound"); runErr == nil {
		t.Fatalf("outbound probe passed with a missing observation; stdout=%q stderr=%q", stdout, stderr)
	}

	unreadable := filepath.Join(t.TempDir(), "unreadable-tcp")
	if err := os.WriteFile(unreadable, []byte("  sl  local_address   rem_address   st\n"), 0o000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(unreadable, 0o644)
	if stdout, stderr, runErr = observabilityProbeRun(t, shell,
		strings.ReplaceAll(probe, "/proc/net/tcp", unreadable), "outbound"); runErr == nil {
		t.Fatalf("outbound probe passed with an unreadable observation; stdout=%q stderr=%q", stdout, stderr)
	}

	// The route action still distinguishes a configured notification route from
	// an absent one, and keeps failing on an unknown action.
	directory := t.TempDir()
	for testCase, want := range map[string]string{
		"alerting:\n  alertmanagers:\n":    "ALERTMANAGER",
		"alertmanagers:\n":                 "ALERTMANAGER",
		"global:\n  scrape_interval: 5s\n": "NO_ROUTE",
		"# alertmanagers:\n":               "NO_ROUTE",
	} {
		config := filepath.Join(directory, "prometheus.yml")
		if err := os.WriteFile(config, []byte(testCase), 0o644); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, runErr := observabilityProbeRun(t, shell,
			strings.ReplaceAll(probe, "/etc/prometheus/prometheus.yml", config), "routes")
		if runErr != nil {
			t.Fatalf("routes probe failed for configuration %q: %v\nstdout=%q", testCase, runErr, stdout)
		}
		if got := strings.TrimSpace(stdout); got != want {
			t.Fatalf("routes probe reported %q for configuration %q; expected %q\nstderr=%q", got, testCase, want, stderr)
		}
	}

	if _, _, runErr = observabilityProbeRun(t, shell, probe, "unknown"); runErr == nil {
		t.Fatal("probe passed on an unknown action; expected a non-zero status")
	}
}

// observabilityProbeCountOf returns the value the probe reported for the given
// counter, or an empty string when it reported no such counter.
func observabilityProbeCountOf(output, counter string) string {
	prefix := counter + "="
	for _, line := range strings.Split(output, "\n") {
		if count, found := strings.CutPrefix(strings.TrimSpace(line), prefix); found {
			return count
		}
	}
	return ""
}

func observabilityProbeRun(t *testing.T, shell, script, action string) (string, string, error) {
	t.Helper()
	command := exec.Command(shell, "-ec", script, "sh", action)
	var stdout, stderr strings.Builder
	command.Stdout = &stdout
	command.Stderr = &stderr
	err := command.Run()
	return stdout.String(), stderr.String(), err
}

// observabilityProbePassesInputFileToAwk reports whether the probe hands
// /proc/net/tcp to the awk command that holds its program. A line break between
// the closing quote and the path would make the shell execute the path as a
// command instead of feeding it to awk.
func observabilityProbePassesInputFileToAwk(probe string) bool {
	for _, line := range strings.Split(probe, "\n") {
		if strings.HasSuffix(strings.TrimSpace(line), "internal + 0 }' /proc/net/tcp") {
			return true
		}
	}
	return false
}

// observabilityProbeFixtureTable is a /proc/net/tcp shaped connection table that
// carries the exact remote destinations the failing acceptance runs observed,
// so the classification is proven against real evidence instead of a guess.
//
// Rows 0 to 4 are the five Docker bridge destinations that run reported: the
// shared observability backends and gateways on 172.16.0.0/12. Rows 5 to 9 are
// the five rootless Podman destinations: the same services on 10.89.0.0/16. Both
// are internal runtime traffic and must stay internal, otherwise the proof fails
// on the member's own scraped and gateway connections. Row 10 is a public
// destination and must still count as external, which is what keeps the negative
// claim fail-closed. Rows 11 to 13 cover loopback, link-local and a listening
// socket, none of which may be counted.
const observabilityProbeFixtureTable = "  sl  local_address                         rem_address                         st   tx_queue:rx_queue tr:tm->when retrnsmt   uid  timeout inode\n" +
	"   0: 0A010203:1F90                          03001AAC:22B8                        01   00000000:00000000 00:00000000  00000000   0        0 100001 1 0000000000000000 100 0 0 10 0\n" +
	"   1: 0A010203:1F91                          02001EAC:0C1C                        01   00000000:00000000 00:00000000  00000000   0        0 100002 1 0000000000000000 100 0 0 10 0\n" +
	"   2: 0A010203:1F92                          02001BAC:24E3                        01   00000000:00000000 00:00000000  00000000   0        0 100003 1 0000000000000000 100 0 0 10 0\n" +
	"   3: 0A010203:1F93                          02001CAC:20FB                        01   00000000:00000000 00:00000000  00000000   0        0 100004 1 0000000000000000 100 0 0 10 0\n" +
	"   4: 0A010203:1F94                          020019AC:0C80                        01   00000000:00000000 00:00000000  00000000   0        0 100005 1 0000000000000000 100 0 0 10 0\n" +
	"   5: 0A010203:1F95                          0208590A:22B8                        01   00000000:00000000 00:00000000  00000000   0        0 100006 1 0000000000000000 100 0 0 10 0\n" +
	"   6: 0A010203:1F96                          030B590A:0C1C                        01   00000000:00000000 00:00000000  00000000   0        0 100007 1 0000000000000000 100 0 0 10 0\n" +
	"   7: 0A010203:1F97                          0509590A:24E3                        01   00000000:00000000 00:00000000  00000000   0        0 100008 1 0000000000000000 100 0 0 10 0\n" +
	"   8: 0A010203:1F98                          030A590A:20FB                        01   00000000:00000000 00:00000000  00000000   0        0 100009 1 0000000000000000 100 0 0 10 0\n" +
	"   9: 0A010203:1F99                          0307590A:0C80                        01   00000000:00000000 00:00000000  00000000   0        0 100010 1 0000000000000000 100 0 0 10 0\n" +
	"  10: 0A010203:1F9A                          08080808:01BB                        01   00000000:00000000 00:00000000  00000000   0        0 100011 1 0000000000000000 100 0 0 10 0\n" +
	"  11: 0A010203:1F9B                          0100007F:C0DE                        01   00000000:00000000 00:00000000  00000000   0        0 100012 1 0000000000000000 100 0 0 10 0\n" +
	"  12: 0A010203:1F9C                          0101FEA9:01BB                        01   00000000:00000000 00:00000000  00000000   0        0 100013 1 0000000000000000 100 0 0 10 0\n" +
	"  13: 0A010203:80EF                          00000000:0000                        0A   00000000:00000000 00:00000000  00000000   0        0 100014 1 0000000000000000 100 0 0 10 0\n"

// observabilityProbeCountIsNumeric reports whether count is a decimal count
// rather than arbitrary probe output.
func observabilityProbeCountIsNumeric(count string) bool {
	if count == "" {
		return true
	}
	for _, digit := range count {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return true
}
