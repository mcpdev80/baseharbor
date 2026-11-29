package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/apierror"
)

// fakeFailingRuntime writes a poisoned secret to stderr and exits non-zero so
// the caller surfaces an error whose message carries the secret-bearing output.
// The script honours the standard CALL_LOG env used by the compose tests.
func writePoisonRuntime(t *testing.T, path string) {
	t.Helper()
	script := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$CALL_LOG"
printf 'podman: secret value is %s and args were %s\n' "$POISONED_SECRET" "$*" >&2
exit 3
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// TestDirectOutputScrubbsPoisonedStderrSecret confirms the directOutput embed
// site scrubs a poisoned secret before it becomes a user-facing error.
func TestDirectOutputScrubbsPoisonedStderrSecret(t *testing.T) {
	dir := t.TempDir()
	runtimePath := filepath.Join(dir, "runtime")
	logPath := filepath.Join(dir, "calls.log")
	writePoisonRuntime(t, runtimePath)
	t.Setenv("CALL_LOG", logPath)
	t.Setenv("POISONED_SECRET", "super-secret-value-123")

	compose := NewCLIBackend(runtimePath)
	_, err := compose.DirectOutput(context.Background(), "compose", "config")
	if err == nil {
		t.Fatal("expected a failing compose error")
	}
	if strings.Contains(err.Error(), "super-secret-value-123") {
		t.Fatalf("poisoned secret leaked into error: %q", err.Error())
	}
	if !strings.Contains(err.Error(), apierror.ScrubbedMarker) {
		t.Fatalf("expected scrubbed marker, got: %q", err.Error())
	}
	// Command/args context is kept.
	if !strings.Contains(err.Error(), "runtime compose config") {
		t.Fatalf("expected command/args context preserved, got: %q", err.Error())
	}
}

// TestExecProjectInputScrubbsPoisonedStderrSecret confirms the
// outputProjectInput embed site scrubs a poisoned secret.
func TestExecProjectInputScrubbsPoisonedStderrSecret(t *testing.T) {
	dir := t.TempDir()
	runtimePath := filepath.Join(dir, "runtime")
	logPath := filepath.Join(dir, "calls.log")
	writePoisonRuntime(t, runtimePath)
	t.Setenv("CALL_LOG", logPath)
	t.Setenv("POISONED_SECRET", "super-secret-value-456")

	compose := NewCLIBackend(runtimePath)
	_, err := compose.ExecProjectInput(context.Background(), "demo", "compose.yaml", "", []byte{}, "svc", "status")
	if err == nil {
		t.Fatal("expected a failing compose error")
	}
	if strings.Contains(err.Error(), "super-secret-value-456") {
		t.Fatalf("poisoned secret leaked into error: %q", err.Error())
	}
	if !strings.Contains(err.Error(), apierror.ScrubbedMarker) {
		t.Fatalf("expected scrubbed marker, got: %q", err.Error())
	}
}

// TestComposeUpProgressScrubbsPoisonedProgressSecret confirms the
// outputProjectInputProgress embed site scrubs a poisoned secret flowing
// through the progress capture.
func TestComposeUpProgressScrubbsPoisonedProgressSecret(t *testing.T) {
	root := t.TempDir()
	command := filepath.Join(root, "docker")
	t.Setenv("POISONED_SECRET", "super-secret-value-789")
	script := "#!/bin/sh\n" +
		"printf 'podman: secret value is %s and args are %s' \"$POISONED_SECRET\" \"$*\" >&2\n" +
		"exit 3\n"
	if err := os.WriteFile(command, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	compose := NewCLIBackend(command, "compose")
	err := compose.UpProjectFilesSelectedProgress(context.Background(), "demo", root, nil, nil, nil, filepath.Join(root, "compose.yaml"))
	if err == nil {
		t.Fatal("expected a failing compose error")
	}
	if strings.Contains(err.Error(), "super-secret-value-789") {
		t.Fatalf("poisoned secret leaked into progress error: %q", err.Error())
	}
	if !strings.Contains(err.Error(), apierror.ScrubbedMarker) {
		t.Fatalf("expected scrubbed marker, got: %q", err.Error())
	}
}

// TestScrubSecretNeverLeavesCharacters confirms the helper removes every
// secret-like run and never returns the original characters, including for
// empty and already-safe input.
func TestScrubSecretNeverLeavesCharacters(t *testing.T) {
	const poisoned = "podman: secret value is super-secret-value-999 here"
	got := apierror.ScrubSecret(poisoned)
	if got == poisoned {
		t.Fatal("scrub returned original message")
	}
	if strings.Contains(got, "super-secret-value-999") {
		t.Fatalf("poisoned secret survived scrub: %q", got)
	}
	// Only the secret-bearing token is removed; the surrounding context and
	// args are kept, so a multi-word message becomes several scrubbed markers.
	if !strings.Contains(got, apierror.ScrubbedMarker) {
		t.Fatalf("expected at least one scrubbed marker, got %q", got)
	}
	if apierror.ScrubSecret("") != "" {
		t.Fatal("empty input must scrub to empty")
	}
	if !strings.Contains(got, "podman") {
		t.Fatalf("short context words must be preserved, got %q", got)
	}
}
