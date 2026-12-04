package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/deployment"
)

// neverDeliveredProofDirFor resolves the never-delivered/<applicationID> directory
// for an identity via the deployment API.
func neverDeliveredProofDirFor(t *testing.T, id deployment.DeploymentIdentity) string {
	t.Helper()
	root, err := deployment.TargetStateRoot(id.Target)
	if err != nil {
		t.Fatalf("target state root for %s: %v", id.Target, err)
	}
	return filepath.Join(root, "never-delivered", id.ApplicationID)
}

// neverDeliveredRetireFixture builds an application that is initialized (identity
// in the .baseharbor/apps store, valid one-shot proof present) but has NEVER had
// a deployment record persisted on disk: the deployment.json was lost after the
// identity was created. This is the exact never-delivered state that
// verifyOwnershipWhenNoDeploymentRecord recognises. The fixture keeps the
// repository identity initialized so the registered app down route exercises
// the same no-record ownership gate as production.
func neverDeliveredRetireFixture(t *testing.T) (resolvedApplication, string, string) {
	t.Helper()
	configureTestTarget(t)
	root := httpsAdoptionFixture(t, false)
	t.Chdir(root)
	m := application.WithWorkloadComponents(application.New("demo", "dev", false, false, false), "demo-app")
	m = application.WithHTTPExposure(m, "demo-app", "demo-app", 8080, "https")
	mustWriteInitializedAuthoredManifest(t, application.RepositoryManifestName, m)

	// Initialize the identity. resolveApplication writes the application store
	// entry (matching the guided-adoption choke) but NOT the one-shot proof,
	// which the production adoption flow writes separately. Simulate the exact
	// never-delivered bug state here — identity created, proof written, but no
	// deployment record ever persisted — by seeding the proof as adoption does.
	resolved, err := resolveApplication(context.Background(), application.DefaultStore(), nil, "apply")
	if err != nil {
		t.Fatalf("resolve for init: %v", err)
	}
	if err := deployment.CreateNeverDeliveredProof(
		resolved.DeploymentIdentity.Target,
		resolved.DeploymentIdentity.ApplicationID,
		resolved.DeploymentIdentity.Application,
		resolved.DeploymentIdentity.Environment,
	); err != nil {
		t.Fatalf("seed never-delivered proof: %v", err)
	}
	proofFile := filepath.Join(neverDeliveredProofDirFor(t, resolved.DeploymentIdentity), resolved.DeploymentIdentity.Environment+".json")
	if _, statErr := os.Stat(proofFile); statErr != nil {
		t.Fatalf("expected never-delivered proof to exist after init: %v", statErr)
	}
	// No deployment record was ever persisted: this identity was initialized but
	// never delivered, so the proof must still be present.
	if _, statErr := os.Stat(proofFile); statErr != nil {
		t.Fatalf("proof must exist for the never-delivered fixture: %v", statErr)
	}
	return resolved, neverDeliveredProofDirFor(t, resolved.DeploymentIdentity), proofFile
}

// TestW341NeverDeliveredStopThenFullReset protects the down-to-full-reset
// contract: stop retains the ownership witness, and only the later confirmed
// full reset consumes that same proof after its cleanup succeeds.
func TestW341NeverDeliveredStopThenFullReset(t *testing.T) {
	ctx := context.Background()
	ctx = context.WithValue(ctx, applicationStopModeKey{}, true)
	resolved, proofDir, proofFile := neverDeliveredRetireFixture(t)

	var out bytes.Buffer
	if err := runWithIOAsTestOperator(ctx, []string{"app", "down", "--yes"}, &out, &out); err != nil {
		t.Fatalf("never-delivered app down must return rc=0, got: %v\noutput:\n%s", err, out.String())
	}

	// Stop retains the exact proof for later ownership verification.
	if err := deployment.VerifyNeverDeliveredProof(resolved.DeploymentIdentity); err != nil {
		t.Fatalf("successful never-delivered stop must retain its proof: %v", err)
	}
	if _, statErr := os.Stat(proofFile); statErr != nil {
		t.Fatalf("successful never-delivered stop must leave the proof file in place: %v", statErr)
	}
	if _, statErr := os.Stat(proofDir); statErr != nil {
		t.Fatalf("successful never-delivered stop must leave its proof directory in place: %v", statErr)
	}

	out.Reset()
	if err := runWithIOAsTestOperator(context.Background(), []string{"app", "destroy", "--full-reset", "--yes"}, &out, &out); err != nil {
		t.Fatalf("confirmed full reset after never-delivered app down must succeed: %v\noutput:\n%s", err, out.String())
	}
	if err := deployment.VerifyNeverDeliveredProof(resolved.DeploymentIdentity); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("successful full reset must consume the same proof retained by app down: %v", err)
	}
	if _, statErr := os.Lstat(proofFile); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("successful full reset must remove the proof file: %v", statErr)
	}
	if _, statErr := os.Lstat(proofDir); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("successful full reset must remove only the now-empty proof directory: %v", statErr)
	}
}

// TestW341NeverDeliveredRetireFailsClosedOnMismatchedProof proves the negative:
// a mismatched/foreign proof written at this identity's path (wrong application
// content) keeps the stop path fail-closed and remains untouched.
func TestW341NeverDeliveredRetireFailsClosedOnMismatchedProof(t *testing.T) {
	ctx := context.Background()
	ctx = context.WithValue(ctx, applicationStopModeKey{}, true)
	resolved, proofDir, proofFile := neverDeliveredRetireFixture(t)

	// Overwrite THIS identity's proof with a mismatched payload (foreign app
	// content at this identity's proof path). The verify gate must fail closed.
	mismatched, derr := deployment.NewDeploymentIdentity(
		resolved.DeploymentIdentity.Target,
		"00000000-0000-4000-8000-000000000000",
		"foreign-app",
		resolved.DeploymentIdentity.Environment,
	)
	if derr != nil {
		t.Fatalf("build mismatched identity: %v", derr)
	}
	if statErr := os.MkdirAll(proofDir, 0o700); statErr != nil {
		t.Fatalf("mkdir never-delivered dir: %v", statErr)
	}
	mismatchData, _ := json.Marshal(deployment.NeverDeliveredProof{
		Version: 1, ApplicationID: mismatched.ApplicationID, Application: mismatched.Application,
		Environment: resolved.DeploymentIdentity.Environment, Target: mismatched.Target,
	})
	if statErr := os.WriteFile(proofFile, append(mismatchData, '\n'), 0o600); statErr != nil {
		t.Fatalf("seed mismatched proof: %v", statErr)
	}
	if err := deployment.VerifyNeverDeliveredProof(resolved.DeploymentIdentity); err == nil {
		t.Fatal("verify gate should fail closed on a mismatched proof at this identity's path")
	}

	var out bytes.Buffer
	if derr := runWithIOAsTestOperator(ctx, []string{"app", "down", "--yes"}, &out, &out); derr == nil {
		t.Fatalf("destroy against a mismatched proof must fail closed, got rc=0\n%s", out.String())
	}

	// The mismatched proof is still present and unchanged: the verify gate never
	// trusted it, and refusal must not alter foreign state.
	after, statErr := os.ReadFile(proofFile)
	if statErr != nil {
		t.Fatalf("mismatched proof must be left intact by a failed retire: %v", statErr)
	}
	if !bytes.Equal(after, append(mismatchData, '\n')) {
		t.Fatal("mismatched proof bytes changed during refusal")
	}
}
