package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/health"
)

func TestTrustUninstallCommandRegisteredAndExplicitConsent(t *testing.T) {
	cmd := trustCommand()
	var uninstall bool
	for _, child := range cmd.Children {
		if child.Name != "uninstall" {
			continue
		}
		uninstall = true
		if !strings.Contains(child.Usage, "--yes") {
			t.Fatalf("missing explicit consent in help: %q", child.Usage)
		}
		if !strings.Contains(child.Long, "only") {
			t.Fatalf("missing ownership boundary: %q", child.Long)
		}
		if err := child.Run(context.Background(), []string{"--unknown"}, &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
			t.Fatal("unknown arguments silently accepted")
		}
	}
	if !uninstall {
		t.Fatal("trust uninstall not registered")
	}
}

func TestTrustUninstallMachineResultSchema(t *testing.T) {
	payload, err := json.Marshal(trustUninstallResult{ContractVersion: "v1", Removed: 0})
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{`"contract_version":"v1"`, `"removed":0`} {
		if !strings.Contains(string(payload), expected) {
			t.Fatalf("missing %s: %s", expected, payload)
		}
	}
}

func TestDoctorHostTrustInvalidStateRequiresManualAction(t *testing.T) {
	findings := classifyDoctorFindings([]health.Check{{Name: "host-trust-ownership", OK: false, Message: "invalid ownership state"}})
	if len(findings) != 1 || findings[0].Class != doctorManualAction || !strings.Contains(findings[0].Action, "baha system trust uninstall") {
		t.Fatalf("missing explicit trust cleanup guidance: %+v", findings)
	}
}

func TestTrustUninstallNoOwnershipIsSafeJSON(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	configureTestTarget(t)
	var out, errOut bytes.Buffer
	err := trustUninstallCommand().Run(testOperatorContext(context.Background()), []string{"--json"}, &out, &errOut)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"removed":0`) {
		t.Fatalf("invalid empty machine result: %s", out.String())
	}
}

func TestTrustUninstallRefusesUnapprovedJSONWithOwnedRecord(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", root)
	configureTestTarget(t)
	record := `{"version":1,"anchors":[{"fingerprint":"abcdef","backend":"linux-update-ca-certificates","path":"/tmp/nonexistent-ca-test.crt","installed_at":"2026-10-08T12:00:00Z"}]}`
	if err := os.WriteFile(filepath.Join(root, "host-trust.json"), []byte(record), 0600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	err := trustUninstallCommand().Run(testOperatorContext(context.Background()), []string{"--json"}, &out, &errOut)
	if err == nil {
		t.Fatal("machine uninstall accepted without approval")
	}
	if !strings.Contains(err.Error(), "approval") {
		t.Fatalf("missing approval guidance: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "host-trust.json")); err != nil {
		t.Fatalf("unapproved call removed ownership state: %v", err)
	}
}

func TestTrustUninstallWizardDeclinePreservesOwnedState(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", root)
	configureTestTarget(t)
	record := `{"version":1,"anchors":[{"fingerprint":"abcdef","backend":"linux-update-ca-certificates","path":"/tmp/nonexistent-ca-test.crt","installed_at":"2026-10-08T12:00:00Z"}]}`
	if err := os.WriteFile(filepath.Join(root, "host-trust.json"), []byte(record), 0600); err != nil {
		t.Fatal(err)
	}
	saved := guidedTrustInput
	guidedTrustInput = strings.NewReader("no\n")
	defer func() { guidedTrustInput = saved }()
	var out, errOut bytes.Buffer
	if err := trustUninstallCommand().Run(testOperatorContext(context.Background()), nil, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "unchanged") {
		t.Fatalf("missing cancellation notice: %s", out.String())
	}
	if _, err := os.Stat(filepath.Join(root, "host-trust.json")); err != nil {
		t.Fatalf("declined wizard mutated host trust ownership: %v", err)
	}
}

// trustEOFOutcomeProblem is test-only. Both the real command tests and the
// synthetic negative controls use the same acceptance predicate.
func trustEOFOutcomeProblem(runErr error, output, prompt string, stateErr error, stateUnchanged bool) string {
	switch {
	case runErr != nil:
		return "unexpected error instead of clean EOF abort"
	case !strings.Contains(prompt, "[y/N]: "):
		return "interactive prompt was not reached"
	case !strings.Contains(output, "Host trust unchanged."):
		return "clean EOF abort notice missing"
	case stateErr != nil || !stateUnchanged:
		return "host trust ownership changed after EOF"
	}
	return ""
}

func assertTrustEOFOutcome(t *testing.T, runErr error, out, errOut *bytes.Buffer, root, original string) {
	t.Helper()
	got, stateErr := os.ReadFile(filepath.Join(root, "host-trust.json"))
	if problem := trustEOFOutcomeProblem(runErr, out.String(), errOut.String(), stateErr,
		bytes.Equal(got, []byte(original))); problem != "" {
		t.Fatalf("%s (command error: %v; state read error: %v; output: %q; prompt: %q)",
			problem, runErr, stateErr, out.String(), errOut.String())
	}
}

// TestTrustUninstallPromptUnterminatedAffirmativeEOFRejects covers the BF-26
// restbefund: an aborted affirmative such as "y" WITHOUT a trailing newline
// yields bufio Reader.ReadString '\n' as ("y", io.EOF). The reader must treat
// that EOF as a clean cancel, never as an approval, so only complete lines
// count (karte-138). It must not remove the owned anchor.
//
// Targeted (no False-Green): the run must take the EOF abort path exactly, never
// a raw read error and never an affirmative removal of the owned anchor. We
// therefore require the prompt to be shown on errOut, the abort notice to follow,
// and the anchor to remain. A bare "err == nil" would still pass if a buggy fix
// read "y" as an approval and removed the anchor while returning nil.
func TestTrustUninstallPromptUnterminatedAffirmativeEOFRejects(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", root)
	configureTestTarget(t)
	record := `{"version":1,"anchors":[{"fingerprint":"abcdef","backend":"linux-update-ca-certificates","path":"/tmp/nonexistent-ca-test.crt","installed_at":"2026-10-08T12:00:00Z"}]}`
	if err := os.WriteFile(filepath.Join(root, "host-trust.json"), []byte(record), 0600); err != nil {
		t.Fatal(err)
	}
	saved := guidedTrustInput
	guidedTrustInput = strings.NewReader("y") // no newline -> EOF with partial "y"
	defer func() { guidedTrustInput = saved }()
	var out, errOut bytes.Buffer
	runErr := trustUninstallCommand().Run(testOperatorContext(context.Background()), nil, &out, &errOut)
	assertTrustEOFOutcome(t, runErr, &out, &errOut, root, record)
}

// TestTrustUninstallPromptEOFRejects covers reines EOF / Strg-D at the prompt:
// the reader must cancel cleanly and keep the owned anchor.
func TestTrustUninstallPromptEOFRejects(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", root)
	configureTestTarget(t)
	record := `{"version":1,"anchors":[{"fingerprint":"abcdef","backend":"linux-update-ca-certificates","path":"/tmp/nonexistent-ca-test.crt","installed_at":"2026-10-08T12:00:00Z"}]}`
	if err := os.WriteFile(filepath.Join(root, "host-trust.json"), []byte(record), 0600); err != nil {
		t.Fatal(err)
	}
	saved := guidedTrustInput
	guidedTrustInput = strings.NewReader("") // immediate EOF
	defer func() { guidedTrustInput = saved }()
	var out, errOut bytes.Buffer
	runErr := trustUninstallCommand().Run(testOperatorContext(context.Background()), nil, &out, &errOut)
	assertTrustEOFOutcome(t, runErr, &out, &errOut, root, record)

	// Keep the counterexamples in this same hosted shard. These are synthetic
	// observations, not mutations of the command or its authorization.
	for _, tc := range []struct {
		name      string
		runErr    error
		output    string
		prompt    string
		unchanged bool
		want      string
	}{
		{"rejects-unrelated-error", errors.New("synthetic unrelated error"), "Host trust unchanged.", "[y/N]: ", true, "unexpected error instead of clean EOF abort"},
		{"rejects-unreached-prompt", nil, "Host trust unchanged.", "", true, "interactive prompt was not reached"},
		{"rejects-missing-abort-notice", nil, "", "[y/N]: ", true, "clean EOF abort notice missing"},
		{"rejects-changed-state", nil, "Host trust unchanged.", "[y/N]: ", false, "host trust ownership changed after EOF"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := trustEOFOutcomeProblem(tc.runErr, tc.output, tc.prompt, nil, tc.unchanged); got != tc.want {
				t.Fatalf("negative control: got %q; want %q", got, tc.want)
			}
		})
	}
}

// TestTrustUninstallPromptCompleteAffirmativeApproves covers the happy path:
// a complete "y\n" line authorizes the uninstall and removes the owned anchor.
//
// Targeted (no False-Green): the run must take the affirmative removal path
// exactly, never the EOF abort. A bare "err == nil" would still pass if a buggy
// fix dropped the prompt entirely and removed the anchor without a complete line.
func TestTrustUninstallPromptCompleteAffirmativeApproves(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", root)
	configureTestTarget(t)
	// A complete "y\n" line authorizes the uninstall and removes the owned anchor.
	// The fingerprint must be a valid 64-char hex string so the anchor survives
	// the ownership/fingerprint validation and actually gets removed.
	// The fingerprint must be a valid 64-char hex string so the anchor survives
	// the ownership/fingerprint validation and actually gets removed. The
	// recorded path must equal baseharbor-<first 16 of fingerprint>.crt under the
	// system anchor dir, else RemoveOwnedDetailed retains it (PRESERVED).
	record := `{"version":1,"anchors":[{"fingerprint":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","backend":"linux-update-ca-certificates","path":"/usr/local/share/ca-certificates/baseharbor-0123456789abcdef.crt","installed_at":"2026-10-08T12:00:00Z"}]}`
	if err := os.WriteFile(filepath.Join(root, "host-trust.json"), []byte(record), 0600); err != nil {
		t.Fatal(err)
	}
	saved := guidedTrustInput
	guidedTrustInput = strings.NewReader("y\n") // complete line -> approved
	defer func() { guidedTrustInput = saved }()
	var out, errOut bytes.Buffer
	if err := trustUninstallCommand().Run(testOperatorContext(context.Background()), nil, &out, &errOut); err != nil {
		t.Fatalf("complete affirmative should approve: %v", err)
	}
	errOutStr := errOut.String()
	if !strings.Contains(errOutStr, "[y/N]: ") {
		t.Fatalf("affirmative prompt not reached: removal prompt not shown: %s", errOutStr)
	}
	if strings.Contains(out.String(), "Host trust unchanged.") {
		t.Fatalf("complete affirmative aborted via EOF instead of approving: %s", out.String())
	}
	if _, err := os.Stat(filepath.Join(root, "host-trust.json")); !os.IsNotExist(err) {
		t.Fatalf("complete affirmative should have removed host trust ownership: %v", err)
	}
}

// TestTrustUninstallPromptEOFAbortsCleanly covers BF-26: an EOF/Strg-D at the
// [y/N]-removal prompt must abort cleanly with "Host trust unchanged." (nil
// error) rather than surfacing a raw read error. This mirrors the install-path
// io.EOF guard and the karte-138 unification. The existing decline test drives
// "no\n"; this one drives an empty reader (immediate EOF) and must have failed
// before the guard was added.
//
// Targeted (no False-Green): the run must take the EOF abort path exactly, never
// a raw read error and never an affirmative removal of the owned anchor. We
// therefore require the prompt to be shown on errOut and the abort notice to
// follow. A bare "err == nil" would still pass if a buggy fix skipped the prompt
// and removed the anchor while returning nil.
func TestTrustUninstallPromptEOFAbortsCleanly(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", root)
	configureTestTarget(t)
	record := `{"version":1,"anchors":[{"fingerprint":"abcdef","backend":"linux-update-ca-certificates","path":"/tmp/nonexistent-ca-test.crt","installed_at":"2026-10-08T12:00:00Z"}]}`
	if err := os.WriteFile(filepath.Join(root, "host-trust.json"), []byte(record), 0600); err != nil {
		t.Fatal(err)
	}
	saved := guidedTrustInput
	guidedTrustInput = strings.NewReader("") // immediate EOF / Strg-D
	defer func() { guidedTrustInput = saved }()
	var out, errOut bytes.Buffer
	runErr := trustUninstallCommand().Run(testOperatorContext(context.Background()), nil, &out, &errOut)
	assertTrustEOFOutcome(t, runErr, &out, &errOut, root, record)
}
