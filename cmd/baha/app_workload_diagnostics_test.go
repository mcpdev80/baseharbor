package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/machine"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// Card 0429-052: the native Podman workload bug-hunt (2026-12-24) failed at
// the readiness timeout without any diagnosis because the timeout path
// returned a bare error and applyRepositoryWorkload cleaned the workload up
// before anything could inspect it. These regressions pin the two halves of
// the fix: the readiness timeout must route through withFailureDiagnostic,
// and the diagnostic channel must prefer the rich container/health/Quadlet
// capture over the historical logs-only fallback.

// workloadDiagnosticRecordingRuntime answers the rich fail-closed diagnostic
// channel (DiagnosticsProjectFilesEnv) consumed by the workload failure path.
type workloadDiagnosticRecordingRuntime struct {
	bhruntime.RuntimeProvider
	diagnostics      string
	diagProject      string
	diagEnvironment  map[string]string
	diagComposeFiles []string
}

func (r *workloadDiagnosticRecordingRuntime) DiagnosticsProjectFilesEnv(_ context.Context, project, _ string, environment map[string]string, composeFiles ...string) string {
	r.diagProject = project
	r.diagEnvironment = environment
	r.diagComposeFiles = composeFiles
	return r.diagnostics
}

// workloadLogsOnlyRuntime keeps the historical logs-only diagnostic shape.
type workloadLogsOnlyRuntime struct {
	bhruntime.RuntimeProvider
	logs string
}

func (r *workloadLogsOnlyRuntime) LogsProjectFilesEnv(_ context.Context, _, _ string, _ map[string]string, services []string, _ ...string) (string, error) {
	if len(services) == 0 {
		return "", errors.New("no services requested")
	}
	return r.logs, nil
}

func diagnosticExecution(t *testing.T, compose bhruntime.RuntimeProvider, secret string) *repositoryWorkloadExecution {
	t.Helper()
	return &repositoryWorkloadExecution{
		compose: compose,
		workload: application.WorkloadFiles{
			Project:        "diag-project",
			RepositoryRoot: t.TempDir(),
		},
		environment:      map[string]string{"DATABASE_PASSWORD": secret},
		composeFiles:     []string{"compose.yaml", "override.yaml"},
		expectedServices: []string{"pg-probe", "valkey-probe"},
	}
}

func TestWithFailureDiagnosticPrefersRuntimeDiagnosticsChannel(t *testing.T) {
	const secret = "super-secret-value"
	runtime := &workloadDiagnosticRecordingRuntime{
		diagnostics: "Quadlet status:\npg-probe\trunning\ttrue\nPodman health pg-probe: {\"Status\":\"unhealthy\"}\npassword=" + secret + "\n",
	}
	execution := diagnosticExecution(t, runtime, secret)
	cause := errors.New("application workload did not reach readiness within 2m0s")
	err := execution.withFailureDiagnostic(context.Background(), cause, nil)
	if !errors.Is(err, cause) {
		t.Fatalf("diagnostic error does not wrap the readiness cause: %v", err)
	}
	if !strings.Contains(err.Error(), "runtime diagnostic:") {
		t.Fatalf("timeout diagnostic channel missing: %v", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatal("runtime diagnostic leaked an environment value")
	}
	if !strings.Contains(err.Error(), "<redacted>") || !strings.Contains(err.Error(), "unhealthy") {
		t.Fatalf("runtime diagnostic lost observed state or redaction: %v", err)
	}
	if runtime.diagProject != "diag-project" {
		t.Fatalf("diagnostics project = %q, want diag-project", runtime.diagProject)
	}
	if len(runtime.diagComposeFiles) != 2 || runtime.diagComposeFiles[0] != "compose.yaml" {
		t.Fatalf("diagnostics compose files = %v", runtime.diagComposeFiles)
	}
	if runtime.diagEnvironment["DATABASE_PASSWORD"] != secret {
		t.Fatal("diagnostics environment not forwarded for sanitization")
	}
}

func TestWithFailureDiagnosticLogsFallbackKeepsHistoricalOutput(t *testing.T) {
	runtime := &workloadLogsOnlyRuntime{logs: "pg-probe | FATAL: database system is starting up\n"}
	execution := diagnosticExecution(t, runtime, "unused-secret-value")
	cause := errors.New("terminal workload service failure")
	err := execution.withFailureDiagnostic(context.Background(), cause, nil)
	if !errors.Is(err, cause) {
		t.Fatalf("fallback error does not wrap the cause: %v", err)
	}
	if !strings.Contains(err.Error(), "runtime output:") || !strings.Contains(err.Error(), "FATAL") {
		t.Fatalf("logs-only fallback changed for providers without the diagnostic channel: %v", err)
	}
}

func TestWithFailureDiagnosticWithoutProviderChannelReturnsCause(t *testing.T) {
	// Use a minimal runtime that does NOT implement DiagnosticsProjectFilesEnv
	// to test the fallback path when no diagnostic channel is available.
	execution := diagnosticExecution(t, &minimalRuntime{}, "unused-secret-value")
	cause := errors.New("readiness cause")
	if err := execution.withFailureDiagnostic(context.Background(), cause, nil); !errors.Is(err, cause) || err.Error() != cause.Error() {
		t.Fatalf("a provider without diagnostic channels must return the bare cause, got %v", err)
	}
}

// minimalRuntime implements only the required RuntimeProvider methods without
// any diagnostic channels. It is used to test the fallback behavior when a
// provider does not implement DiagnosticsProjectFilesEnv.
type minimalRuntime struct {
	bhruntime.RuntimeProvider
}

// TestWaitReadyTimeoutAttachesRuntimeDiagnostic is the wiring regression for
// the bug-hunt failure: an expired readiness context must still fail with the
// pre-cleanup runtime diagnostic attached, not a bare timeout error.
func TestWaitReadyTimeoutAttachesRuntimeDiagnostic(t *testing.T) {
	runtime := &workloadDiagnosticRecordingRuntime{
		diagnostics: "Quadlet status:\npg-probe\trunning\ttrue\nPodman health pg-probe: {\"Status\":\"starting\"}\n",
	}
	execution := diagnosticExecution(t, runtime, "synthetic-wiring-secret")
	expired, cancel := context.WithCancel(context.Background())
	cancel()
	out := &bytes.Buffer{}
	err := execution.waitReady(expired, out)
	if err == nil {
		t.Fatal("waitReady with an expired readiness context must fail")
	}
	if !strings.Contains(err.Error(), "did not reach readiness") {
		t.Fatalf("unexpected readiness error: %v", err)
	}
	if !strings.Contains(err.Error(), "runtime diagnostic:") || !strings.Contains(err.Error(), "starting") {
		t.Fatalf("readiness timeout did not carry the pre-cleanup runtime diagnostic: %v", err)
	}
	if strings.Contains(err.Error(), "synthetic-wiring-secret") {
		t.Fatal("readiness timeout diagnostic leaked an environment value")
	}
}

// workloadStartFailingRuntime fails the workload start call and answers the
// rich diagnostic channel. It pins the card 0429-052 wiring regression: a
// failed execution.start (for example a Quadlet unit whose Notify=healthy
// never reports readiness) must carry the pre-cleanup runtime diagnostic,
// the same contract waitReady already has, because applyRepositoryWorkload
// removes the runtime state right after a failed start.
type workloadStartFailingRuntime struct {
	bhruntime.RuntimeProvider
	upErr       error
	diagnostics string
}

func (r *workloadStartFailingRuntime) UpProjectFilesSelectedNoBuildProgress(_ context.Context, _, _ string, _ map[string]string, _ []string, _ func(string), _ ...string) error {
	return r.upErr
}

func (r *workloadStartFailingRuntime) DiagnosticsProjectFilesEnv(_ context.Context, _, _ string, _ map[string]string, _ ...string) string {
	return r.diagnostics
}

func TestStartFailureAttachesRuntimeDiagnostic(t *testing.T) {
	const secret = "synthetic-start-secret"
	runtime := &workloadStartFailingRuntime{
		upErr:       errors.New("quadlet unit baseharbor-pg-probe.service never reported readiness (Notify=healthy)"),
		diagnostics: "Quadlet status:\npg-probe\tbaseharbor-pg-probe\tfalse\nPodman health pg-probe: {\"Status\":\"unhealthy\"}\npassword=" + secret + "\n",
	}
	execution := diagnosticExecution(t, runtime, secret)
	composeFile := filepath.Join(execution.workload.RepositoryRoot, "compose.yaml")
	if err := os.WriteFile(composeFile, []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	execution.workload.Compose = composeFile
	out := &bytes.Buffer{}
	err := execution.start(context.Background(), out)
	if err == nil {
		t.Fatal("execution.start with a failing provider must fail")
	}
	if !strings.Contains(err.Error(), "start application workload") {
		t.Fatalf("unexpected start error: %v", err)
	}
	if !strings.Contains(err.Error(), "runtime diagnostic:") || !strings.Contains(err.Error(), "unhealthy") {
		t.Fatalf("start failure did not carry the pre-cleanup runtime diagnostic: %v", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatal("start failure diagnostic leaked an environment value")
	}
	if !strings.Contains(err.Error(), "<redacted>") {
		t.Fatalf("start failure diagnostic lost redaction: %v", err)
	}
}

// TestClassifiedFailureVerboseCLIKeepsDiagnosticAndMasksSecret pins the last
// lossy hop of the card 0429-052 bug-hunt: a workload failure classified by
// classifyOperationalFailure becomes a *machine.Error whose Error() renders
// only the canonical message — the attached Cause (with the sanitized
// pre-cleanup runtime diagnostic) appears solely through the CLI verbose
// channel (formatCLIErrorVerbose). The test-fixture channel must therefore
// render that channel too, and the withFailureDiagnostic secret masking must
// survive all the way into the rendered verbose output. contract.go is
// untouched: this only pins the existing rendering contract.
func TestClassifiedFailureVerboseCLIKeepsDiagnosticAndMasksSecret(t *testing.T) {
	const secret = "synthetic-cli-verbose-secret"
	runtime := &workloadDiagnosticRecordingRuntime{
		diagnostics: "Quadlet status:\npg-probe\tfalse\nPodman health pg-probe: {\"Status\":\"unhealthy\"}\npassword=" + secret + "\n",
	}
	execution := diagnosticExecution(t, runtime, secret)
	cause := errors.New("application workload did not reach readiness within 2m0s")
	classified := classifyOperationalFailure(execution.withFailureDiagnostic(context.Background(), cause, nil), "repository workload")
	var typed *machine.Error
	if !errors.As(classified, &typed) || typed == nil || typed.Cause == nil {
		t.Fatalf("classified failure lost its cause: %v", classified)
	}
	if strings.Contains(classified.Error(), "runtime diagnostic:") {
		t.Fatal("machine.Error.Error() must not render the cause outside the verbose channel")
	}
	verbose := &bytes.Buffer{}
	formatCLIErrorVerbose(verbose, classified, true)
	rendered := verbose.String()
	if !strings.Contains(rendered, "Details") || !strings.Contains(rendered, "runtime diagnostic:") || !strings.Contains(rendered, "unhealthy") {
		t.Fatalf("verbose CLI output lost the classified pre-cleanup diagnostic:\n%s", rendered)
	}
	if !strings.Contains(rendered, "<redacted>") {
		t.Fatalf("verbose CLI output lost diagnostic redaction:\n%s", rendered)
	}
	if strings.Contains(rendered, secret) {
		t.Fatal("verbose CLI output leaked an environment secret")
	}
	plain := &bytes.Buffer{}
	formatCLIErrorVerbose(plain, classified, false)
	if strings.Contains(plain.String(), "Details") || strings.Contains(plain.String(), "runtime diagnostic:") {
		t.Fatalf("non-verbose CLI output must keep the canonical error shape:\n%s", plain.String())
	}
}
