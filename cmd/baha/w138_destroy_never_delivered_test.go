package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/evidence"
)

// TestW138DestroyAfterRefusedApplyReturnsZero is the permanent regression for
// t-20261104-r27 (w138c). It proves the fix: an application that was
// initialized but never delivered (refused by the candidate consent choke on
// apply, or simply never applied) retires cleanly with rc=0 instead of failing
// closed with an "incomplete deployment state" error.
//
// It drives the REAL CLI in an isolated XDG state:
//  1. app init (initialize the application identity, no runtime)
//  2. app apply WITHOUT --confirm-candidate (refused: fail-closed, nothing written)
//  3. app destroy --yes (must return rc=0: nothing was ever delivered)
//
// It avoids Docker entirely: the refusal happens at the consent choke before any
// runtime is realized, and the never-delivered destroy has no runtime to tear
// down. A separate helper exercises the healthy re-apply path with the correct
// digest in a Docker-backed test that the CI matrix runs.
func TestW138DestroyAfterRefusedApplyReturnsZero(t *testing.T) {
	root := t.TempDir()
	old, wdErr := os.Getwd()
	if wdErr != nil {
		t.Fatal(wdErr)
	}
	defer os.Chdir(old)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	target := configureTestTarget(t)
	targetStateRoot, err := deployment.TargetStateRoot(target.Name)
	if err != nil {
		t.Fatal(err)
	}
	registryPath := filepath.Join(targetStateRoot, "provider-registry.json")
	writeRepositorySQLApp(t, root)
	gitInitRepo(t, root)

	ctx := context.Background()
	var out bytes.Buffer

	// (1) app init: initialize the application identity.
	if err := runWithIOAsTestOperator(ctx, []string{"app", "init", "demo-db", "--sql", "--workload-component", "demo-app"}, &out, &out); err != nil {
		t.Fatalf("app init: %v", err)
	}

	// (2) app apply WITHOUT confirm-candidate: the candidate choke refuses and
	// writes no deployment record. This is the fail-closed invariant that must
	// stay unchanged.
	out.Reset()
	err = runWithIOAsTestOperator(ctx, []string{"app", "apply", "--no-input"}, &out, &out)
	if err == nil {
		t.Fatal("app apply without --confirm-candidate must fail closed")
	}
	if _, err := os.Stat(registryPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("consent-refused first apply must leave the provider registry absent: %v", err)
	}
	resolved, err := resolveApplication(ctx, application.DefaultStore(), nil, "destroy")
	if err != nil {
		t.Fatalf("resolve never-delivered owner before cleanup: %v", err)
	}

	// (3) app destroy --yes: nothing was ever delivered, so destroy must retire
	// the never-realized workload with rc=0 (the reported bug returned rc=1).
	out.Reset()
	derr := runWithIOAsTestOperator(ctx, []string{"app", "destroy", "--yes"}, &out, &out)
	if derr != nil {
		t.Fatalf("destroy of never-delivered application must return rc=0, got: %v\noutput:\n%s", derr, out.String())
	}
	events, err := evidence.Load(resolved.TargetStateRoot)
	if err != nil {
		t.Fatalf("load first-destroy audit: %v", err)
	}
	var latest *evidence.AuditEvent
	for i := range events {
		event := &events[i]
		if event.Target == resolved.Target.Name && event.Application == resolved.Manifest.Name && event.Environment == resolved.Manifest.Environment {
			latest = event
		}
	}
	if latest == nil || latest.Operation != "destroy" || latest.Outcome != "success" || latest.VerificationResult != "never delivered; local state removed" {
		t.Fatalf("first never-delivered cleanup lacks its exact successful non-retry receipt: %+v", latest)
	}
	if err := deployment.VerifyNeverDeliveredProof(resolved.DeploymentIdentity); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("successful full-reset plus durable audit must consume the exact proof, got: %v", err)
	}
	proofDir, err := deployment.NeverDeliveredProofDir(resolved.DeploymentIdentity.Target, resolved.DeploymentIdentity.ApplicationID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(proofDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("successful full-reset must remove only its now-empty proof directory: %v", err)
	}
	if latestSuccessfulApplicationDestroyAudit(events, resolved) {
		t.Fatal("never-delivered first cleanup must not qualify as a completed-destroy retry receipt")
	}
}

func TestW138NeverDeliveredCleanupFailureRetainsProof(t *testing.T) {
	root := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	target := configureTestTarget(t)
	targetStateRoot, err := deployment.TargetStateRoot(target.Name)
	if err != nil {
		t.Fatal(err)
	}
	writeRepositorySQLApp(t, root)
	gitInitRepo(t, root)
	ctx := context.Background()
	var out bytes.Buffer
	if err := runWithIOAsTestOperator(ctx, []string{"app", "init", "demo-db", "--sql", "--workload-component", "demo-app"}, &out, &out); err != nil {
		t.Fatalf("app init: %v", err)
	}
	resolved, err := resolveApplication(ctx, application.DefaultStore(), nil, "destroy")
	if err != nil {
		t.Fatal(err)
	}
	// A malformed registry makes the existing provider-registry cleanup fail
	// after application-state removal but before the success audit. It is an
	// isolated fixture and must not consume the verified ownership witness.
	registryPath := filepath.Join(targetStateRoot, "provider-registry.json")
	if err := os.WriteFile(registryPath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runWithIOAsTestOperator(ctx, []string{"app", "destroy", "--yes"}, &out, &out); err == nil {
		t.Fatal("destroy must report the provider-registry cleanup error")
	}
	if err := deployment.VerifyNeverDeliveredProof(resolved.DeploymentIdentity); err != nil {
		t.Fatalf("failed full-reset cleanup must retain the exact proof: %v", err)
	}
}

func TestW138NeverDeliveredAuditFailureRetainsProof(t *testing.T) {
	root := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	target := configureTestTarget(t)
	targetStateRoot, err := deployment.TargetStateRoot(target.Name)
	if err != nil {
		t.Fatal(err)
	}
	writeRepositorySQLApp(t, root)
	gitInitRepo(t, root)
	ctx := context.Background()
	var out bytes.Buffer
	if err := runWithIOAsTestOperator(ctx, []string{"app", "init", "demo-db", "--sql", "--workload-component", "demo-app"}, &out, &out); err != nil {
		t.Fatalf("app init: %v", err)
	}
	resolved, err := resolveApplication(ctx, application.DefaultStore(), nil, "destroy")
	if err != nil {
		t.Fatal(err)
	}
	// evidence.Load still reads the existing audit file; Append then fails
	// because its temporary-file path is occupied by a directory.
	auditDir := filepath.Join(targetStateRoot, "evidence")
	if err := os.MkdirAll(auditDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(auditDir, "audit.jsonl.tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := runWithIOAsTestOperator(ctx, []string{"app", "destroy", "--yes"}, &out, &out); err == nil {
		t.Fatal("destroy must report the audit append error")
	}
	if err := deployment.VerifyNeverDeliveredProof(resolved.DeploymentIdentity); err != nil {
		t.Fatalf("failed success audit must retain the exact proof: %v", err)
	}
}

func TestW138NeverDeliveredForeignProofIsUnchanged(t *testing.T) {
	root := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	writeRepositorySQLApp(t, root)
	gitInitRepo(t, root)
	ctx := context.Background()
	var out bytes.Buffer
	if err := runWithIOAsTestOperator(ctx, []string{"app", "init", "demo-db", "--sql", "--workload-component", "demo-app"}, &out, &out); err != nil {
		t.Fatalf("app init: %v", err)
	}
	resolved, err := resolveApplication(ctx, application.DefaultStore(), nil, "destroy")
	if err != nil {
		t.Fatal(err)
	}
	proofDir, err := deployment.NeverDeliveredProofDir(resolved.DeploymentIdentity.Target, resolved.DeploymentIdentity.ApplicationID)
	if err != nil {
		t.Fatal(err)
	}
	proofFile := filepath.Join(proofDir, resolved.DeploymentIdentity.Environment+".json")
	foreign, err := deployment.NewDeploymentIdentity(resolved.DeploymentIdentity.Target, "00000000-0000-4000-8000-000000000000", "foreign-app", resolved.DeploymentIdentity.Environment)
	if err != nil {
		t.Fatal(err)
	}
	foreignProof, err := json.Marshal(deployment.NeverDeliveredProof{
		Version: 1, ApplicationID: foreign.ApplicationID, Application: foreign.Application,
		Environment: foreign.Environment, Target: foreign.Target,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(proofFile, append(foreignProof, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(proofFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := runWithIOAsTestOperator(ctx, []string{"app", "destroy", "--yes"}, &out, &out); err == nil {
		t.Fatal("destroy must fail closed on a foreign proof")
	}
	after, err := os.ReadFile(proofFile)
	if err != nil {
		t.Fatalf("foreign proof must remain in place after refusal: %v", err)
	}
	if string(after) != string(before) {
		t.Fatal("foreign proof bytes changed during refusal")
	}
}

// TestW138DestroyNeverDeliveredNoComposeReturnsZero covers a workload that was
// initialized via `app init` but never delivered and has no compose source: the
// environment is in a well-defined "never delivered" state and destroy must
// retire it with rc=0 rather than failing closed.
func TestW138DestroyNeverDeliveredNoComposeReturnsZero(t *testing.T) {
	root := t.TempDir()
	old, wdErr := os.Getwd()
	if wdErr != nil {
		t.Fatal(wdErr)
	}
	defer os.Chdir(old)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	var out bytes.Buffer
	// app init creates the identity without any runtime (no compose to adopt).
	if err := runWithIOAsTestOperator(context.Background(), []string{"app", "init", "solo", "--sql", "--no-input"}, &out, &out); err != nil {
		t.Fatalf("app init: %v", err)
	}
	if err := runWithIOAsTestOperator(context.Background(), []string{"app", "destroy", "--yes"}, &out, &out); err != nil {
		t.Fatalf("destroy of never-delivered application must return rc=0, got: %v", err)
	}
}

func gitInitRepo(t *testing.T, root string) {
	t.Helper()
	if err := runGit(t, root, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	if err := runGit(t, root, "config", "user.email", "test@example.com"); err != nil {
		t.Fatal(err)
	}
	if err := runGit(t, root, "config", "user.name", "test"); err != nil {
		t.Fatal(err)
	}
	if err := runGit(t, root, "add", "-A"); err != nil {
		t.Fatal(err)
	}
	if err := runGit(t, root, "commit", "-q", "-m", "init app"); err != nil {
		t.Fatal(err)
	}
}

func runGit(t *testing.T, dir string, args ...string) error {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		return joinErr(err, out)
	}
	return nil
}

func joinErr(err error, out []byte) error {
	if len(out) == 0 {
		return err
	}
	return &wrappedErr{err: err, detail: string(out)}
}

type wrappedErr struct {
	err    error
	detail string
}

func (e *wrappedErr) Error() string { return e.err.Error() + ": " + e.detail }
func (e *wrappedErr) Unwrap() error { return e.err }

func writeRepositorySQLApp(t *testing.T, root string) {
	t.Helper()
	// Only write the compose source here; `app init` creates the repository
	// manifest (and initializes the application identity). Writing the manifest
	// up front would make `app init` refuse because the manifest already exists.
	compose := "services:\n  demo-app:\n    build: .\n    labels:\n      io.baseharbor.workload.protocol: https\n    ports:\n      - '8080:8080'\n"
	if err := os.WriteFile(filepath.Join(root, "compose.yaml"), []byte(compose), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeRepositoryWorkloadOnlyApp(t *testing.T, root string) {
	t.Helper()
	compose := "services:\n  demo-app:\n    build: .\n    labels:\n      io.baseharbor.workload.protocol: https\n    ports:\n      - '8080:8080'\n"
	if err := os.WriteFile(filepath.Join(root, "compose.yaml"), []byte(compose), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestW138MissingRecordAfterPersistenceMustNotClaimNeverDelivered(t *testing.T) {
	root := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	writeRepositorySQLApp(t, root)
	gitInitRepo(t, root)
	ctx := context.Background()
	var out bytes.Buffer
	if err := runWithIOAsTestOperator(ctx, []string{"app", "init", "demo-db", "--sql", "--workload-component", "demo-app"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	// This case deliberately persists a deployment before deleting its record.
	// Provision the actual managed-state owner ONLY for this persisted-record
	// scenario; the separate never-delivered Coreless cases remain Core-free.
	if err := registerInstallationForTarget(t, "local"); err != nil {
		t.Fatal(err)
	}
	resolved, err := resolveApplication(ctx, application.DefaultStore(), nil, "apply")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := recordPendingDeployment(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	if err := deployment.VerifyNeverDeliveredProof(resolved.DeploymentIdentity); !os.IsNotExist(err) {
		t.Fatalf("first deployment write must consume initialization proof, got %v", err)
	}
	// Simulate lost deployment.json with potentially still-owned runtime: no
	// fabricated RETIRED result and no provider/registry mutation permitted.
	record := filepath.Join(resolved.DeploymentStateRoot, "deployment.json")
	if err := os.Remove(record); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runWithIOAsTestOperator(ctx, []string{"app", "destroy", "--yes"}, &out, &out); err == nil {
		t.Fatal("lost deployment record must fail closed even if the app identity remains")
	}
}

func TestW138DestroyWithoutYesPreservesNeverDeliveredProof(t *testing.T) {
	root := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	writeRepositorySQLApp(t, root)
	gitInitRepo(t, root)
	ctx := context.Background()
	var out bytes.Buffer
	if err := runWithIOAsTestOperator(ctx, []string{"app", "init", "demo-db", "--sql", "--workload-component", "demo-app"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	resolved, err := resolveApplication(ctx, application.DefaultStore(), nil, "destroy")
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	_ = runWithIOAsTestOperator(ctx, []string{"app", "destroy"}, &out, &out)
	if err := deployment.VerifyNeverDeliveredProof(resolved.DeploymentIdentity); err != nil {
		t.Fatalf("destroy without --yes must not consume initialization proof: %v", err)
	}
}
