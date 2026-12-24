package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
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
