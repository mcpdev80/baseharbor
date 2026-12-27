package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/machine"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// Card 0429-036: the backend-readiness verification of 'baha app up' and
// 'baha app apply' must not end in an unexplained wait. A genuine deadline
// produces a typed timeout with the bounded budget, the last observed runtime
// service states and a concrete next step; every other failure keeps its
// existing message and classification.

type readinessStateRuntime struct {
	bhruntime.RuntimeProvider
	states []bhruntime.ServiceState
	err    error
}

func (r readinessStateRuntime) ServiceStatesProjectFilesEnv(context.Context, string, string, map[string]string, ...string) ([]bhruntime.ServiceState, error) {
	if r.err != nil {
		return nil, r.err
	}
	return r.states, nil
}

func backendReadinessManifest(t *testing.T) application.Manifest {
	t.Helper()
	// PostgreSQL defaults to the shared placement; the application-scoped
	// runtime project is verified with the explicit application scope.
	t.Setenv(application.ProviderScopeEnv(capability.ProviderPostgreSQL), string(capability.ScopeApplication))
	m := application.New("demo", "dev", false, false, false)
	return application.WithSQLInstances(m, "primary")
}

// backendReadinessFiles points the runtime environment at a minimal env file so
// the diagnostic inspection can resolve its compose environment without any
// real credentials.
func backendReadinessFiles(t *testing.T, project string) application.RuntimeFiles {
	t.Helper()
	dir := t.TempDir()
	envPath := filepath.Join(dir, "runtime.env")
	if err := os.WriteFile(envPath, []byte("# test fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return application.RuntimeFiles{Dir: dir, Project: project, Env: envPath}
}

func TestClassifyManagedRuntimeVerificationFailureKeepsNonDeadlineErrors(t *testing.T) {
	underlying := errors.New("application verification failed: verify postgres: connection refused")
	execution := &applicationApplyExecution{compose: readinessStateRuntime{}}
	err := execution.classifyManagedRuntimeVerificationFailure(underlying)
	if !errors.Is(err, underlying) {
		t.Fatalf("non-deadline error was replaced: %v", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("classification invented a deadline")
	}
}

func TestClassifyManagedRuntimeVerificationFailureReportsTypedTimeout(t *testing.T) {
	m := backendReadinessManifest(t)
	execution := &applicationApplyExecution{
		manifest: m,
		compose: readinessStateRuntime{states: []bhruntime.ServiceState{
			{Service: "postgres-primary", State: "running", Health: "starting"},
			{Service: "api", State: "exited", ExitCode: 137},
		}},
		files: backendReadinessFiles(t, "baseharbor-demo-dev"),
	}
	err := execution.classifyManagedRuntimeVerificationFailure(
		errors.Join(errors.New("application verification failed: probe"), context.DeadlineExceeded))
	var typed *machine.Error
	if !errors.As(err, &typed) {
		t.Fatalf("expected typed machine error, got %T: %v", err, err)
	}
	if typed.Code != machine.ErrorTimeout {
		t.Fatalf("code = %q, want %q", typed.Code, machine.ErrorTimeout)
	}
	if typed.CauseCode != "backend_readiness_timeout" {
		t.Fatalf("cause code = %q", typed.CauseCode)
	}
	if typed.Remediation != string(machine.RemediationOperatorReview) {
		t.Fatalf("remediation = %q", typed.Remediation)
	}
	if !typed.Retryable {
		t.Fatal("backend readiness timeout must stay retryable")
	}
	if !strings.Contains(typed.Message, managedRuntimeVerificationTimeout.String()) {
		t.Fatalf("message missing the bounded budget: %q", typed.Message)
	}
	if !strings.Contains(typed.Message, "postgres-primary=running health=starting") {
		t.Fatalf("message missing observed service states: %q", typed.Message)
	}
	if !strings.Contains(typed.Message, "api=exited exit_code=137") {
		t.Fatalf("message missing exited service state: %q", typed.Message)
	}
	if !strings.Contains(typed.Next, "baha app doctor") {
		t.Fatalf("next step missing the concrete doctor command: %q", typed.Next)
	}
}

func TestClassifyManagedRuntimeVerificationFailureWithoutObservableStates(t *testing.T) {
	m := backendReadinessManifest(t)
	execution := &applicationApplyExecution{
		manifest: m,
		compose:  readinessStateRuntime{err: errors.New("compose ps unavailable")},
	}
	err := execution.classifyManagedRuntimeVerificationFailure(context.DeadlineExceeded)
	var typed *machine.Error
	if !errors.As(err, &typed) {
		t.Fatalf("expected typed machine error, got %T: %v", err, err)
	}
	if typed.Code != machine.ErrorTimeout || typed.CauseCode != "backend_readiness_timeout" {
		t.Fatalf("classification changed when states are unavailable: code=%q cause=%q", typed.Code, typed.CauseCode)
	}
	if strings.Contains(typed.Message, "Last observed runtime state") {
		t.Fatalf("diagnostic invented service states: %q", typed.Message)
	}
}

func TestClassifyUpManagedRuntimeVerificationFailureReportsTypedTimeout(t *testing.T) {
	m := backendReadinessManifest(t)
	execution := &applicationUpExecution{
		manifest: m,
		compose: readinessStateRuntime{states: []bhruntime.ServiceState{
			{Service: "postgres-primary", State: "running", Health: "unhealthy"},
		}},
		files: backendReadinessFiles(t, "baseharbor-demo-dev"),
	}
	err := execution.classifyUpManagedRuntimeVerificationFailure(
		errors.Join(errors.New("application verification timed out"), context.DeadlineExceeded))
	var typed *machine.Error
	if !errors.As(err, &typed) {
		t.Fatalf("expected typed machine error, got %T: %v", err, err)
	}
	if typed.Code != machine.ErrorTimeout || typed.CauseCode != "backend_readiness_timeout" {
		t.Fatalf("code=%q cause=%q", typed.Code, typed.CauseCode)
	}
	if !strings.Contains(typed.Message, "postgres-primary=running health=unhealthy") {
		t.Fatalf("message missing observed service states: %q", typed.Message)
	}
	if !strings.Contains(typed.Next, "baha app doctor") {
		t.Fatalf("next step missing the concrete doctor command: %q", typed.Next)
	}
}

func TestClassifyUpManagedRuntimeVerificationFailureKeepsNonDeadlineErrors(t *testing.T) {
	underlying := errors.New("application verification failed: required application secret API_KEY is missing or unusable")
	execution := &applicationUpExecution{compose: readinessStateRuntime{}}
	err := execution.classifyUpManagedRuntimeVerificationFailure(underlying)
	if !errors.Is(err, underlying) {
		t.Fatalf("non-deadline error was replaced: %v", err)
	}
	var typed *machine.Error
	if errors.As(err, &typed) && typed.Code == machine.ErrorTimeout {
		t.Fatal("non-deadline verification failure was misclassified as timeout")
	}
}

func TestManagedRuntimeVerificationStatesSkipsWorkloadOnlyManifests(t *testing.T) {
	m := application.New("workload", "dev", false, false, false)
	m = application.WithWorkloadComponents(m, "api")
	states, err := managedRuntimeVerificationStates(readinessStateRuntime{err: errors.New("must not be called")}, m, application.RuntimeFiles{})
	if err != nil {
		t.Fatalf("workload-only manifests must skip the state inspection: %v", err)
	}
	if len(states) != 0 {
		t.Fatalf("workload-only manifests must not report states: %v", states)
	}
}
