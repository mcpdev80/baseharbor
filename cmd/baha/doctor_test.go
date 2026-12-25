package main

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/health"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

func TestClassifyDoctorFindings(t *testing.T) {
	checks := []health.Check{
		{Name: "os", OK: true, Message: "linux/amd64"},
		{Name: "postgres", OK: false, Message: "connection failed on 127.0.0.1:5432"},
		{Name: "openbao", OK: false, Message: "initialized but sealed; run 'baha platform secrets unseal --recovery-file PATH'"},
		{Name: "container-runtime", OK: false, Message: "docker/podman daemon not reachable"},
	}

	findings := classifyDoctorFindings(checks)
	if len(findings) != 3 {
		t.Fatalf("len(findings) = %d, want 3", len(findings))
	}

	byName := make(map[string]doctorFinding, len(findings))
	for _, finding := range findings {
		byName[finding.Check.Name] = finding
	}
	if got := byName["postgres"].Class; got != doctorAutoFixable {
		t.Fatalf("postgres class = %q, want %q", got, doctorAutoFixable)
	}
	if got := byName["openbao"].Class; got != doctorNeedsInput {
		t.Fatalf("openbao class = %q, want %q", got, doctorNeedsInput)
	}
	if got := byName["container-runtime"].Class; got != doctorManualAction {
		t.Fatalf("container-runtime class = %q, want %q", got, doctorManualAction)
	}
}

// TestDoctorEmptyHostExposesSelectedEngine proves the not-deployed
// `baha platform local doctor --json` path reports the verified selected
// Docker engine so the Docker acceptance preflight can read docker_engine
// before any Core is installed. It also preserves the invariant that
// inspectCoreBeforeOperatorSetup itself exposes no engine: only the Doctor
// JSON report adds it.
func TestDoctorEmptyHostExposesSelectedEngine(t *testing.T) {
	target := configureTestTargetEmpty(t)
	for _, name := range []string{operatorauth.EnvIssuer, operatorauth.EnvClientID, operatorauth.EnvScopes, operatorauth.EnvCallbackPort} {
		t.Setenv(name, "")
	}
	ctx := withLocalInvocation(t.Context(), "cli")

	// The bootstrap report must stay readiness-only (no engine leak).
	if report, limited, err := inspectCoreBeforeOperatorSetup(ctx, target); err != nil || !limited || report.DockerEngine != nil {
		t.Fatalf("inspectCoreBeforeOperatorSetup leaked engine: %+v %t %v", report, limited, err)
	}

	var out bytes.Buffer
	if err := doctorCommand(ctx, []string{"--json"}, &out, &out); err != nil {
		t.Fatalf("platform local doctor --json failed on empty host: %v", err)
	}
	var report controlPlaneDoctorReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("empty-host doctor JSON not parseable: %v\n%s", err, out.String())
	}
	if report.DockerEngine == nil {
		t.Fatalf("empty-host doctor did not expose the selected engine contract")
	}

	// The acceptance workflow contract requires:
	//   1. report.ready == false (Core is not deployed on an empty host)
	//   2. checks contain at least {'os', 'Docker engine', 'core-deployment'}
	//   3. all checks have ready == true (they are prerequisites, not the Core itself)
	if report.Ready {
		t.Fatalf("empty-host doctor must report ready=false (Core not deployed), got ready=true")
	}
	checkNames := make(map[string]bool)
	for _, check := range report.Checks {
		checkNames[check.Name] = true
		if !check.Ready {
			t.Fatalf("empty-host doctor check %q must be ready=true (prerequisite), got ready=false", check.Name)
		}
	}
	for _, required := range []string{"os", "Docker engine", "core-deployment"} {
		if !checkNames[required] {
			t.Fatalf("empty-host doctor checks must contain %q, got %v", required, checkNames)
		}
	}

	// When a verified rootless engine is actually reachable, the report must
	// match it exactly, mirroring the acceptance preflight contract.
	rootless, err := bhruntime.ResolveDockerEngine(context.Background(), "docker")
	if err != nil || !rootless.Verified || rootless.Mode != "rootless" {
		t.Skip("no verified rootless Docker engine in this host; cannot assert endpoint parity")
	}
	if report.DockerEngine.Endpoint != rootless.Endpoint {
		t.Fatalf("doctor engine endpoint %q does not match verified rootless %q", report.DockerEngine.Endpoint, rootless.Endpoint)
	}
	if !report.DockerEngine.Verified {
		t.Fatalf("doctor engine must report the verified selected rootless engine, not a fallback")
	}
}

func TestClassifyUnreachableOpenBaoAsAutoFixable(t *testing.T) {
	findings := classifyDoctorFindings([]health.Check{{
		Name:    "openbao",
		OK:      false,
		Message: "not reachable at 127.0.0.1:8200",
	}})
	if len(findings) != 1 {
		t.Fatalf("len(findings) = %d, want 1", len(findings))
	}
	if findings[0].Class != doctorAutoFixable {
		t.Fatalf("class = %q, want %q", findings[0].Class, doctorAutoFixable)
	}
}
