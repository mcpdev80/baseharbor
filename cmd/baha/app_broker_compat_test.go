package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/preflight"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/runtimebroker"
)

func TestVerifyRuntimeBrokerBuildIdentity(t *testing.T) {
	oldVersion, oldCommit := version, commit
	t.Cleanup(func() {
		version, commit = oldVersion, oldCommit
	})

	version = "0.4.15"
	commit = "abc123"
	state, err := verifyRuntimeBrokerBuildIdentity("0.4.15", "abc123")
	if err != nil || state != runtimeBrokerBuildIdentityMatched {
		t.Fatalf("matching runtime identity rejected: %v", err)
	}
	state, err = verifyRuntimeBrokerBuildIdentity("v0.4.15", "abc123")
	if err != nil || state != runtimeBrokerBuildIdentityMatched {
		t.Fatalf("v-prefixed matching runtime identity rejected: %v", err)
	}
	if _, err := verifyRuntimeBrokerBuildIdentity("0.4.14", "abc123"); err == nil {
		t.Fatal("mismatched runtime version was accepted")
	}
	if _, err := verifyRuntimeBrokerBuildIdentity("", ""); err == nil {
		t.Fatal("missing runtime build identity was accepted")
	}

	version = "dev"
	commit = "none"
	state, err = verifyRuntimeBrokerBuildIdentity("edge", "some-edge-commit")
	if err != nil || state != runtimeBrokerBuildIdentityUnavailable {
		t.Fatalf("development CLI should accept edge runtime identity: %v", err)
	}

	commit = ""
	state, err = verifyRuntimeBrokerBuildIdentity("edge", "")
	if err != nil || state != runtimeBrokerBuildIdentityUnavailable {
		t.Fatalf("dev/edge pair with empty commits must remain compatible: %v", err)
	}
}

func TestVerifyRuntimeBrokerBuildIdentityReportsDifferentConcreteCommits(t *testing.T) {
	oldVersion, oldCommit := version, commit
	t.Cleanup(func() {
		version, commit = oldVersion, oldCommit
	})

	version = "0.4.15"
	commit = "cli-commit-123"
	state, err := verifyRuntimeBrokerBuildIdentity("0.4.15", "cli-commit-123")
	if err != nil || state != runtimeBrokerBuildIdentityMatched {
		t.Fatalf("matching runtime commit rejected: %v", err)
	}
	state, err = verifyRuntimeBrokerBuildIdentity("0.4.15", "broker-commit-456")
	if err != nil || state != runtimeBrokerBuildIdentityDiverged {
		t.Fatalf("different concrete commits must be reported without blocking: state=%q err=%v", state, err)
	}
	state, err = verifyRuntimeBrokerBuildIdentity("0.4.15", "")
	if err != nil || state != runtimeBrokerBuildIdentityUnavailable {
		t.Fatalf("missing broker commit must be reported as unverified without blocking: state=%q err=%v", state, err)
	}
}

type brokerBuildIdentityRuntimeFixture struct {
	bhruntime.RuntimeProvider
	kind       bhruntime.ProviderKind
	containers []bhruntime.RuntimeContainer
	readyz     string
	execCalls  int
}

func (f *brokerBuildIdentityRuntimeFixture) Kind() bhruntime.ProviderKind { return f.kind }

func (f *brokerBuildIdentityRuntimeFixture) ListRuntimeContainers(context.Context) ([]bhruntime.RuntimeContainer, error) {
	return f.containers, nil
}

func (f *brokerBuildIdentityRuntimeFixture) ExecProject(context.Context, string, string, string, string, ...string) (string, error) {
	f.execCalls++
	return f.readyz, nil
}

func TestVerifyRuntimeBrokerRunningReportsDockerCommitDivergence(t *testing.T) {
	oldVersion, oldCommit := version, commit
	t.Cleanup(func() { version, commit = oldVersion, oldCommit })
	version, commit = "0.4.15", "cli-commit-123"

	manifest := application.New("broker", "prod", false, false, true)
	root := t.TempDir()
	files := application.RuntimeFiles{Dir: root, Env: filepath.Join(root, "runtime.env")}
	for name, content := range map[string]string{
		"broker.compose.yaml": "services: {}\n",
		"broker-image":        "runtime-image:0.4.15\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	fixture := &brokerBuildIdentityRuntimeFixture{
		kind: bhruntime.ProviderDocker,
		containers: []bhruntime.RuntimeContainer{{
			Project: runtimebroker.ProjectNameForRuntime(manifest, files),
			Service: runtimebroker.ServiceName, Running: true, Health: "healthy",
		}},
		readyz: `{"status":"ready","version":"0.4.15","commit":"broker-commit-456"}`,
	}
	verification, err := verifyRuntimeBrokerRunning(context.Background(), fixture, manifest, files)
	if err != nil || verification.buildIdentity != runtimeBrokerBuildIdentityDiverged {
		t.Fatalf("Docker commit divergence must be surfaced without blocking: state=%q err=%v", verification.buildIdentity, err)
	}
	if fixture.execCalls != 1 {
		t.Fatalf("Docker readiness probe calls = %d, want 1", fixture.execCalls)
	}
}

func TestVerifyRuntimeBrokerRunningMarksPodmanIdentityUnchecked(t *testing.T) {
	manifest := application.New("broker", "prod", false, false, true)
	files := application.RuntimeFiles{}
	fixture := &brokerBuildIdentityRuntimeFixture{
		kind: bhruntime.ProviderPodman,
		containers: []bhruntime.RuntimeContainer{{
			Project: runtimebroker.ProjectNameForRuntime(manifest, files),
			Service: runtimebroker.ServiceName, Running: true, Health: "healthy",
		}},
	}
	verification, err := verifyRuntimeBrokerRunning(context.Background(), fixture, manifest, files)
	if err != nil || verification.buildIdentity != runtimeBrokerBuildIdentityUnchecked {
		t.Fatalf("Podman health must remain ready while identity stays explicitly unverified: state=%q err=%v", verification.buildIdentity, err)
	}
	if fixture.execCalls != 0 {
		t.Fatalf("Podman identity path unexpectedly executed a probe %d times", fixture.execCalls)
	}
	if got := verification.detail(); got != "runtime healthcheck passed; broker version and build commit were not checked by the Podman path" {
		t.Fatalf("Podman detail must state the exact unchecked boundary: %q", got)
	}
	if got := verification.resultState(); got != "WARN" {
		t.Fatalf("Podman healthcheck must remain non-blocking but visibly warn, state=%q", got)
	}
}

func TestRuntimeBrokerUncheckedIdentityRemainsVisibleAndNonBlocking(t *testing.T) {
	verification := runtimeBrokerVerification{buildIdentity: runtimeBrokerBuildIdentityUnchecked}
	const podmanDetail = "runtime healthcheck passed; broker version and build commit were not checked by the Podman path"
	containsDetail := func(output string) bool {
		return strings.Contains(strings.Join(strings.Fields(output), " "), podmanDetail)
	}

	// Apply and up share this result path; WARN is informational and does not
	// turn the successful broker readiness result into a command error.
	var lifecycleOutput bytes.Buffer
	reportRuntimeBrokerVerification(cli.NewTerminal(context.Background(), &lifecycleOutput, &lifecycleOutput), verification)
	if got := lifecycleOutput.String(); !strings.Contains(got, "WARN") || !containsDetail(got) {
		t.Fatalf("apply/up did not show the non-blocking Podman identity warning: %q", got)
	}

	statusCheck := runtimeBrokerStatusObservation(verification)
	status := application.StatusResult{Application: "demo", Environment: "dev", State: "running", Ready: true}
	status.AddObservation(statusCheck.Name, statusCheck.State, statusCheck.Detail)
	if !status.Ready || len(status.Checks) != 1 || !status.Checks[0].OK || status.Checks[0].Detail != podmanDetail {
		t.Fatalf("status must remain ready and retain the unchecked detail: %+v", status)
	}
	var statusOutput bytes.Buffer
	renderApplicationStatus(context.Background(), &statusOutput, &statusOutput, status)
	if got := statusOutput.String(); !strings.Contains(got, "READY") || !containsDetail(got) {
		t.Fatalf("status hid the unchecked identity warning or blocked readiness: %q", got)
	}

	doctorCheck := runtimeBrokerDoctorResult(verification)
	if !doctorCheck.OK || doctorCheck.Detail != podmanDetail {
		t.Fatalf("doctor result must remain successful and retain unchecked detail: %+v", doctorCheck)
	}
	var doctorOutput bytes.Buffer
	renderApplicationDoctor(context.Background(), &doctorOutput, &doctorOutput,
		application.Manifest{Name: "demo", Environment: "dev"}, []preflight.Result{doctorCheck},
		repositoryWorkloadStatus{}, nil, application.WorkloadSecurityReport{}, true, nil, nil, nil, nil)
	if got := doctorOutput.String(); !strings.Contains(got, "OK") || !containsDetail(got) {
		t.Fatalf("doctor hid the unchecked identity warning or marked healthy broker failed: %q", got)
	}
}
