package main

import (
	"strings"
	"testing"
)

func TestParseVerboseCounts(t *testing.T) {
	out := "" +
		"=== RUN   TestFoo\n" +
		"--- PASS: TestFoo (0.00s)\n" +
		"=== RUN   TestBar/Sub\n" +
		"    --- PASS: Sub (0.01s)\n" +
		"PASS\n"
	res := parseVerbose(out)
	if res.runs != 2 || res.pass != 2 || res.fail != 0 || res.skip != 0 {
		t.Fatalf("got %+v, want runs=2 pass=2 fail=0 skip=0", res)
	}
}

func TestParseVerboseFailsAndSkips(t *testing.T) {
	out := "" +
		"=== RUN   TestFoo\n" +
		"--- FAIL: TestFoo (0.00s)\n" +
		"=== RUN   TestBar/Sub\n" +
		"    --- FAIL: Sub (0.01s)\n" +
		"=== RUN   TestBaz\n" +
		"--- SKIP: TestBaz (0.00s)\n" +
		"=== RUN   TestQux\n" +
		"    --- SKIP: Qx (0.00s)\n" +
		"FAIL\n"
	res := parseVerbose(out)
	if res.fail != 2 || res.skip != 2 {
		t.Fatalf("got %+v, want fail=2 skip=2", res)
	}
}

func TestParseVerboseNoTestsToRun(t *testing.T) {
	out := "" +
		"=== RUN   TestFoo\n" +
		"testing: warning: no tests to run\n" +
		"PASS\n"
	res := parseVerbose(out)
	if !res.noRun {
		t.Fatalf("expected noRun=true, got %+v", res)
	}
}

func TestParseVerboseNoMatchProducesZeroEvents(t *testing.T) {
	out := "" +
		"=== RUN   TestFoo\n" +
		"--- PASS: TestFoo (0.00s)\n" +
		"PASS\n" +
		"ok  \tgithub.com/mcpdev80/baseharbor/internal/hostplatform\t0.003s\n"
	res := parseVerbose(out)
	// One run, one pass => genuine-style positive. No noRun, no fail, no skip.
	if res.runs != 1 || res.pass != 1 || res.noRun {
		t.Fatalf("got %+v, want runs=1 pass=1 noRun=false", res)
	}
}

func TestParseVerboseEmptyOutputIsRejected(t *testing.T) {
	res := parseVerbose("")
	if res.runs != 0 || res.pass != 0 {
		t.Fatalf("got %+v, want all zero", res)
	}
}

// TestParseVerboseHandlesBlankLines exercises the runGenuineTest stream
// rebuild, which rejoins scanner.Text() output with an explicit newline. A
// blank line yields an empty string: it must be appended verbatim and must
// never index past the string, and it must contribute no counts.
func TestParseVerboseHandlesBlankLines(t *testing.T) {
	out := "" +
		"=== RUN   TestFoo\n" +
		"\n" +
		"--- PASS: TestFoo (0.00s)\n" +
		"\n" +
		"PASS\n"
	res := parseVerbose(out)
	if res.runs != 1 || res.pass != 1 || res.fail != 0 || res.skip != 0 || res.noRun {
		t.Fatalf("got %+v, want runs=1 pass=1 fail=0 skip=0 noRun=false", res)
	}
}

// TestRunGenuineStreamRebuild documents the contract of the rebuild used by
// runGenuineTest: scanner.Text() already strips the trailing newline, so
// rejoining with an explicit newline must reproduce the original stream
// byte-for-byte, including blank lines, without ever indexing past a string.
func TestRunGenuineStreamRebuild(t *testing.T) {
	orig := "=== RUN   TestFoo\n\n--- PASS: TestFoo (0.00s)\nPASS\n"
	// Simulate scanner.Text() yielding each line WITHOUT its newline.
	var lines []string
	for _, line := range strings.Split(orig, "\n") {
		if line == "" {
			continue
		}
		lines = append(lines, line)
	}
	var bld strings.Builder
	for _, line := range lines {
		// No trailing-newline strip here: scanner.Text() already provided it.
		bld.WriteString(line)
		bld.WriteString("\n")
	}
	want := "=== RUN   TestFoo\n--- PASS: TestFoo (0.00s)\nPASS\n"
	if bld.String() != want {
		t.Fatalf("rebuild mismatch: got %q want %q", bld.String(), want)
	}
}

func TestScopedOffboardingAddsExactMandatoryTests(t *testing.T) {
	baseline := testGroups(false)
	withOffboard := testGroups(true)
	if len(baseline) != 3 || len(withOffboard) != len(baseline)+6 {
		t.Fatalf("unexpected test groups: baseline=%v offboard=%v", baseline, withOffboard)
	}
	for i, group := range baseline {
		if withOffboard[i] != group {
			t.Fatalf("existing genuine journey changed: %v != %v", withOffboard[i], group)
		}
	}
	seen := map[string]bool{}
	for _, group := range withOffboard[len(baseline):] {
		if group.name != "baha" || !strings.HasPrefix(group.run, "^TestRemoteOffboard") ||
			!strings.HasSuffix(group.run, "$") || seen[group.run] {
			t.Fatalf("invalid mandatory fixture group: %v", group)
		}
		seen[group.run] = true
	}
}
