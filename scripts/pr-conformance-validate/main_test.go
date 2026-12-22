package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// evidenceRecord builds a platform-bound conformance evidence record; the
// mutate hook models the fail-closed rejection cases (missing, empty or
// foreign fields) without duplicating the valid-record fixture.
func evidenceRecord(t *testing.T, platform string, mutate func(map[string]any)) []byte {
	t.Helper()
	record := map[string]any{
		"class":        "host-platform-conformance",
		"platform":     platform,
		"architecture": "arm64",
		"goVersion":    "go version go1.26.9 " + platform + "/arm64",
		"lane":         platform,
		"sourceSha":    "0123456789abcdef0123456789abcdef01234567",
	}
	if mutate != nil {
		mutate(record)
	}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("build the evidence record: %v", err)
	}
	return data
}

func TestValidateEvidenceAcceptsLaneBoundRecords(t *testing.T) {
	for _, goos := range []string{"darwin", "windows"} {
		t.Run(goos, func(t *testing.T) {
			if err := validateEvidence(evidenceRecord(t, goos, nil), goos); err != nil {
				t.Fatalf("valid %s evidence was rejected: %v", goos, err)
			}
		})
	}
}

func TestValidateEvidenceFailClosed(t *testing.T) {
	drop := func(field string) func(map[string]any) {
		return func(record map[string]any) { delete(record, field) }
	}
	empty := func(field string) func(map[string]any) {
		return func(record map[string]any) { record[field] = "" }
	}
	foreign := func(field string, value string) func(map[string]any) {
		return func(record map[string]any) { record[field] = value }
	}

	cases := []struct {
		name   string
		data   []byte
		goos   string
		reason string
	}{
		{name: "invalid JSON", data: []byte(`{"class":`), goos: "darwin", reason: "not valid JSON"},
		{name: "empty document", data: nil, goos: "darwin", reason: "not valid JSON"},
		{name: "empty object", data: []byte(`{}`), goos: "darwin", reason: "no conformance class"},
		{name: "non-string field", data: []byte(`{"class":"host-platform-conformance","architecture":5}`), goos: "darwin", reason: "not valid JSON"},
		{name: "foreign class", data: evidenceRecord(t, "darwin", foreign("class", "host-runtime-conformance")), goos: "darwin", reason: "no conformance class"},
		{name: "missing class", data: evidenceRecord(t, "darwin", drop("class")), goos: "darwin", reason: "no conformance class"},
		{name: "foreign platform", data: evidenceRecord(t, "linux", nil), goos: "darwin", reason: "does not bind to the darwin lane"},
		{name: "missing platform", data: evidenceRecord(t, "darwin", drop("platform")), goos: "darwin", reason: "does not bind to the darwin lane"},
		{name: "foreign lane", data: evidenceRecord(t, "darwin", foreign("lane", "windows")), goos: "darwin", reason: "lane binding is missing"},
		{name: "missing lane", data: evidenceRecord(t, "darwin", drop("lane")), goos: "darwin", reason: "lane binding is missing"},
		{name: "empty architecture", data: evidenceRecord(t, "darwin", empty("architecture")), goos: "darwin", reason: "architecture is missing or invalid"},
		{name: "missing architecture", data: evidenceRecord(t, "darwin", drop("architecture")), goos: "darwin", reason: "architecture is missing or invalid"},
		{name: "empty goVersion", data: evidenceRecord(t, "darwin", empty("goVersion")), goos: "darwin", reason: "goVersion is missing or invalid"},
		{name: "missing goVersion", data: evidenceRecord(t, "darwin", drop("goVersion")), goos: "darwin", reason: "goVersion is missing or invalid"},
		{name: "empty sourceSha", data: evidenceRecord(t, "darwin", empty("sourceSha")), goos: "darwin", reason: "sourceSha is missing or invalid"},
		{name: "missing sourceSha", data: evidenceRecord(t, "darwin", drop("sourceSha")), goos: "darwin", reason: "sourceSha is missing or invalid"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateEvidence(tc.data, tc.goos)
			if err == nil {
				t.Fatalf("fail-closed case %q was accepted", tc.name)
			}
			if !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("rejection for %q does not name the broken binding: %v", tc.name, err)
			}
		})
	}
}

func buildValidator(t *testing.T) string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("the Go toolchain is required to build the validator CLI")
	}
	bin := filepath.Join(t.TempDir(), "validator")
	if out, err := exec.Command(goBin, "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build the validator CLI: %v\n%s", err, out)
	}
	return bin
}

func runValidator(t *testing.T, bin string, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return 0, stderr.String()
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("run the validator: %v", err)
	}
	return exitErr.ExitCode(), stderr.String()
}

// TestValidatorCLIContract pins the exit-code and REJECT contract the lane
// script relies on: a fabricated or foreign record can never pass silently.
func TestValidatorCLIContract(t *testing.T) {
	bin := buildValidator(t)
	dir := t.TempDir()

	t.Run("usage without arguments fails closed", func(t *testing.T) {
		code, stderr := runValidator(t, bin)
		if code != 2 || !strings.Contains(stderr, "usage:") {
			t.Fatalf("expected usage exit 2, got %d: %s", code, stderr)
		}
	})

	t.Run("missing evidence file is rejected", func(t *testing.T) {
		code, stderr := runValidator(t, bin, filepath.Join(dir, "absent.json"), "darwin")
		if code != 1 || !strings.HasPrefix(stderr, "REJECT:") {
			t.Fatalf("expected REJECT exit 1, got %d: %s", code, stderr)
		}
	})

	evidence := filepath.Join(dir, "evidence.json")
	if err := os.WriteFile(evidence, evidenceRecord(t, "darwin", nil), 0o600); err != nil {
		t.Fatalf("write the evidence fixture: %v", err)
	}

	t.Run("lane-bound evidence passes", func(t *testing.T) {
		code, stderr := runValidator(t, bin, evidence, "darwin")
		if code != 0 {
			t.Fatalf("expected exit 0 for the bound lane, got %d: %s", code, stderr)
		}
	})

	t.Run("evidence for a foreign lane is rejected", func(t *testing.T) {
		code, stderr := runValidator(t, bin, evidence, "windows")
		if code != 1 || !strings.Contains(stderr, "REJECT: evidence platform does not bind to the windows lane") {
			t.Fatalf("expected the foreign-platform REJECT, got %d: %s", code, stderr)
		}
	})
}
