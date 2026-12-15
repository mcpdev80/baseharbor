package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/development"
	"github.com/mcpdev80/baseharbor/internal/machine"
)

func TestFirstSIGTERMUsesCancellationExit130(t *testing.T) {
	const helperEnv = "BASEHARBOR_TEST_FIRST_SIGTERM_HELPER"
	if os.Getenv(helperEnv) == "1" {
		ctx, stop := interruptibleProcessContext()
		_, _ = io.WriteString(os.Stdout, "signal handler ready\n")
		<-ctx.Done()
		err := ctx.Err()
		stop()
		if !errors.Is(err, context.Canceled) {
			os.Exit(1)
		}
		os.Exit(cli.ResolveProcessExitCode(err))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestFirstSIGTERMUsesCancellationExit130$")
	cmd.Env = append(os.Environ(), helperEnv+"=1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || line != "signal handler ready\n" {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("helper did not become ready: line=%q err=%v stderr=%s", line, err, stderr.String())
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatal(err)
	}
	err = cmd.Wait()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 130 {
		t.Fatalf("first SIGTERM exit = %v, want 130; stderr=%s", err, stderr.String())
	}
}

func TestCanonicalInitHelpUsesApplicationInitialization(t *testing.T) {
	var out bytes.Buffer
	if err := runWithIOAsTestOperator(context.Background(), []string{"app", "setup", "init", "--help"}, &out, &out); err != nil {
		t.Fatalf("init help failed: %v", err)
	}
	if !strings.Contains(out.String(), "baha app setup init") {
		t.Fatalf("canonical initialization help missing: %s", out.String())
	}
	if strings.Contains(out.String(), "Compatibility entrypoint") {
		t.Fatalf("legacy init presentation still exposed: %s", out.String())
	}
}

func TestRootAndNestedHelp(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"app", "--help"}, {"app", "setup", "register", "--help"}} {
		var out bytes.Buffer
		if err := runWithIOAsTestOperator(context.Background(), args, &out, &out); err != nil {
			t.Fatalf("help %v failed: %v", args, err)
		}
		if !strings.Contains(out.String(), "Usage:") {
			t.Fatalf("help %v missing usage: %s", args, out.String())
		}
	}
}

func TestAppCreateListShowPlan(t *testing.T) {
	target := configureTestTarget(t)
	dir := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := runWithIOAsTestOperator(context.Background(), []string{"app", "setup", "register", "demo", "--environment", "dev", "--sql", "--cache"}, &out, &out); err != nil {
		t.Fatalf("create failed: %v\n%s", err, out.String())
	}
	records, err := deployment.ListDeployments(target.Name)
	if err != nil {
		t.Fatalf("list deployments: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("deployments = %#v, want one managed deployment", records)
	}
	record := records[0]
	if record.Identity.Application != "demo" || record.Identity.Environment != "dev" {
		t.Fatalf("unexpected deployment identity: %#v", record.Identity)
	}
	m, err := application.LoadManifestFile(record.Source.Manifest)
	if err != nil {
		t.Fatalf("managed target manifest missing: %v", err)
	}

	out.Reset()
	if err := runWithIOAsTestOperator(context.Background(), []string{"app", "list"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "demo") || !strings.Contains(out.String(), "dev") {
		t.Fatalf("unexpected list: %s", out.String())
	}

	out.Reset()
	if err := runWithIOAsTestOperator(context.Background(), []string{"app", "show", "demo"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	show := out.String()
	for _, wanted := range []string{"Application: demo", "Environment: dev", "Status: NOT READY", "PostgreSQL default", "Valkey     default", "not applied"} {
		if !strings.Contains(show, wanted) {
			t.Fatalf("unexpected show, missing %q: %s", wanted, show)
		}
	}

	m.ApplicationID = record.Identity.ApplicationID
	if err := writeInitializedAuthoredManifest(t, filepath.Join(dir, "baseharbor.yaml"), m, 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runWithIOAsTestOperator(context.Background(), []string{"app", "plan"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "ensure database.sql:default") || !strings.Contains(out.String(), "No changes were made") {
		t.Fatalf("unexpected plan: %s", out.String())
	}
}

func TestUnknownCommandFails(t *testing.T) {
	if err := run([]string{"does-not-exist"}); err == nil {
		t.Fatal("expected unknown command to fail")
	}
}

func TestSystemVersionCommand(t *testing.T) {
	oldVersion, oldCommit, oldDate := version, commit, date
	version, commit, date = "0.4.11-test", "abc123", "2026-09-20"
	t.Cleanup(func() {
		version, commit, date = oldVersion, oldCommit, oldDate
	})
	var out bytes.Buffer
	if err := runWithIOAsTestOperator(context.Background(), []string{"system", "version"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	for _, wanted := range []string{"baha 0.4.11-test", "commit abc123", "built 2026-09-20"} {
		if !strings.Contains(out.String(), wanted) {
			t.Fatalf("version output missing %q: %s", wanted, out.String())
		}
	}
}

func TestBrokenPipeErrorIsSilent(t *testing.T) {
	var out bytes.Buffer
	formatCLIError(&out, syscall.EPIPE)
	if out.Len() != 0 {
		t.Fatalf("broken pipe produced user-facing noise: %q", out.String())
	}
}

func TestUnknownCommandUnderRunnableParentFailsExit2(t *testing.T) {
	// baha <garbage> must still fail with exit code 2 plus guidance even though the
	// real root carries a Run func alongside children.
	var out bytes.Buffer
	err := runWithIOAsTestOperator(context.Background(), []string{"garbage-not-here"}, &out, &out)
	var usage *cli.UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("expected UsageError, got %T: %v", err, err)
	}
	if cli.ExitCode(err) != 2 {
		t.Fatalf("expected exit code 2, got %d", cli.ExitCode(err))
	}
}

func TestRootHasRunAndChildrenContractSatisfied(t *testing.T) {
	// The runnable-parent guard rejects a Command with both children and a Run
	// func. The real root carries both, so its dispatch must route through the
	// guard rather than being treated as a leaf. This test asserts that the
	// root's unknown-command path still yields a UsageError (exit 2), not a
	// direct-run panic or a generic "does not accept arguments" message.
	var out bytes.Buffer
	err := runWithIOAsTestOperator(context.Background(), []string{"nope-not-real"}, &out, &out)
	var usage *cli.UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("expected UsageError under runnable root, got %T: %v", err, err)
	}
	if strings.Contains(err.Error(), "does not accept arguments") {
		t.Fatalf("runnable-parent unknown command fell through to generic argument error: %v", err)
	}
}

func TestBlankUsageHintDoesNotReachRendererSilently(t *testing.T) {
	// A trimmed-empty UsageError hint must never render as visible "Next:" noise.
	var out bytes.Buffer
	formatCLIError(&out, &cli.UsageError{Message: "unknown command", Hint: "   "})
	if strings.Contains(out.String(), "Next:") {
		t.Fatalf("whitespace-only hint reached the renderer: %q", out.String())
	}
}

func TestUnknownCommandSuggestsNearestMatch(t *testing.T) {
	var out bytes.Buffer
	err := runWithIOAsTestOperator(context.Background(), []string{"app", "statsu"}, &out, &out)
	if err == nil {
		t.Fatal("expected typo to fail")
	}
	var usage *cli.UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("expected usage error, got %T: %v", err, err)
	}
	if !strings.Contains(usage.Hint, "status") {
		t.Fatalf("expected status suggestion, got %q", usage.Hint)
	}
}

func TestClassifyMachineCLIErrorWorkspaceNotInitialized(t *testing.T) {
	err := classifyMachineCLIError(development.ErrWorkspaceModelMissing)
	var machineErr *machine.Error
	if !errors.As(err, &machineErr) {
		t.Fatalf("expected machine error, got %T: %v", err, err)
	}
	if machineErr.Code != machine.ErrorSourceMissing || machineErr.CauseCode != "workspace_not_initialized" {
		t.Fatalf("unexpected machine error: %#v", machineErr)
	}
	if !strings.Contains(machineErr.Next, "baha app source init") {
		t.Fatalf("next action is not workspace init: %q", machineErr.Next)
	}
}

func TestVersionCommandStructuredOutput(t *testing.T) {
	oldVersion, oldCommit, oldDate := version, commit, date
	version, commit, date = "0.4.21-test", "abc123", "2026-10-02"
	t.Cleanup(func() {
		version, commit, date = oldVersion, oldCommit, oldDate
	})

	for _, args := range [][]string{
		{"system", "version", "--json"},
		{"system", "version", "-o", "json"},
		{"system", "version", "--output=json"},
		{"system", "version", "-ojson"},
	} {
		var out bytes.Buffer
		if err := runWithIOAsTestOperator(context.Background(), args, &out, &out); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		var payload map[string]string
		if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
			t.Fatalf("%v invalid JSON: %v\n%s", args, err, out.String())
		}
		if payload["version"] != "0.4.21-test" || payload["commit"] != "abc123" || payload["built"] != "2026-10-02" {
			t.Fatalf("%v unexpected payload: %#v", args, payload)
		}
	}
}
