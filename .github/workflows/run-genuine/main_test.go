package main

import "testing"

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
