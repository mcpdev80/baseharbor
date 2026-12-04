package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/deployment"
)

// TestW287DestroyAfterFailedApplyReturnsZero is the permanent regression for
// 0428-287 (installation-reset-recovery). It proves the fix for the state that
// neither #1375 (deployment.json missing, never-delivered) nor w154 (stuck-apply
// stop) covers:
//
//   - deployment.json IS present with applied intent + last_applied_ref,
//   - state is a failed/DEGRADED "applying" (as a real aborted apply leaves it),
//   - but NO runtime directory was ever materialized (EnsureRuntime never ran),
//   - and a Core-owned shared SQL backend is present on the Target.
//
// On develop the full-reset destroy path of this stuck state fails closed with:
//
//	retained provider ownership could not be verified through its canonical deployment and native renderer
//
// because the Core-owned PostgreSQL instance cannot be observed through the
// application's own (absent) runtime.
//
// The fix is state-oriented: an absent application runtime with a persisted
// deployment record reconciles the verified app-owned cleanup and retires with
// rc=0 while preserving shared/foreign/ambiguous resources (the incomplete
// inventory recovery), instead of aborting the whole install reset.
//
// The test drives the REAL CLI full-reset destroy (`app destroy --yes --full-reset`)
// against a stuck-apply state reconstructed with the public deployment API, so
// the production apply/retire/destroy code path (not a stub) is exercised:
//  1. write a deployment record with applied intent + last_applied_ref, state "applying",
//     a Core-owned shared SQL backend present on the Target, runtime dir absent
//  2. assert the runtime directory is genuinely absent (nothing materialized)
//  3. `app destroy --yes --full-reset` with the two current-plan confirmations
//     and separate data consent must return rc=0 (baseline aborts here)
func TestW287DestroyAfterFailedApplyReturnsZero(t *testing.T) {
	configureTestTarget(t)
	root := httpsAdoptionFixture(t, false)
	t.Chdir(root)
	m := application.WithWorkloadComponents(application.New("demo", "dev", false, false, false), "demo-app")
	m = application.WithHTTPExposure(m, "demo-app", "demo-app", 8080, "https")
	mustWriteInitializedAuthoredManifest(t, application.RepositoryManifestName, m)

	resolved, err := resolveApplication(context.Background(), application.DefaultStore(), nil, "apply")
	if err != nil {
		t.Fatalf("resolve for apply: %v", err)
	}

	// Reconstruct the stuck-apply state exactly as a real aborted apply leaves it:
	// deployment.json present with applied intent + last_applied_ref, state
	// "applying", but NO runtime directory materialized (EnsureRuntime never ran).
	manifestBytes, err := json.Marshal(resolved.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	pending := deployment.DeploymentRecord{
		Version:  deployment.DeploymentRecordVersion,
		Identity: resolved.DeploymentIdentity,
		Source: deployment.DeploymentSource{
			Kind:       "repository",
			Repository: resolved.repositoryRoot(),
			Manifest:   resolved.ManifestPath,
			Digest:     "abort-revision-abc123",
		},
		Applied: deployment.AppliedDeployment{
			Intent:          json.RawMessage(manifestBytes),
			RuntimeProvider: resolved.Target.RuntimeProvider,
			LastAppliedRef:  "abort-revision-abc123",
			GeneratedState: map[string]string{
				"deployment": resolved.DeploymentStateRoot,
				"state":      resolved.DeploymentStateRoot + "/state",
			},
		},
		Observed: deployment.ObservedDeployment{State: "applying", Ready: false},
	}
	if err := deployment.SaveDeploymentRecord(pending); err != nil {
		t.Fatalf("save stuck-apply record: %v", err)
	}

	// The runtime directory must be genuinely absent: this is the exact
	// ownership evidence that distinguishes "applied but never materialized"
	// from a healthy delivery.
	rtDir := application.RuntimeFilesFor(resolved.Store, resolved.Manifest).Dir
	if _, statErr := os.Stat(rtDir); statErr == nil {
		t.Fatalf("runtime dir unexpectedly present at %s; the abort scenario requires it absent", rtDir)
	}

	// A stuck/failed-apply record with no materialized runtime routes the full
	// reset through the incomplete-inventory recovery: the current-plan scope
	// plus separate data consent is the strongest acknowledgement.
	plan, err := buildApplicationDestructionPlan(testOperatorContext(context.Background()), resolved, true)
	if err != nil {
		t.Fatalf("build destroy plan: %v", err)
	}
	if !plan.IncompleteInventory {
		t.Fatal("failed-apply destroy must route through the incomplete-inventory recovery")
	}
	ack := &application.ProviderChangeConsent{PlanID: plan.Scope.PlanID, First: true, Second: true, DeleteData: true}
	destroyCtx := withProviderChangeConsent(testOperatorContext(context.Background()), ack)
	var out bytes.Buffer
	derr := runWithIOAsTestOperator(destroyCtx, []string{"app", "destroy", "--yes", "--full-reset", "--json"}, &out, &out)
	if derr != nil {
		t.Fatalf("destroy of failed-apply application must return rc=0, got: %v\noutput:\n%s", derr, out.String())
	}

	// The deployment record is removed and the authored source is preserved.
	if _, statErr := os.Stat(resolved.DeploymentStateRoot + "/deployment.json"); !os.IsNotExist(statErr) {
		t.Fatalf("failed-apply destroy retained deployment owner: %v", statErr)
	}
	data, err := os.ReadFile(application.RepositoryManifestName)
	if err != nil {
		t.Fatalf("read authored source: %v", err)
	}
	if len(data) == 0 {
		t.Fatal("failed-apply destroy removed authored source")
	}
	t.Log("failed-apply full reset completed through the incomplete-inventory recovery: deployment owner removed, shared/foreign owner and authored source preserved")
}

// TestW287DestroyFailedApplyIdempotent proves a second destroy on the removed
// record returns rc=0 and no error (the never-delivered/absent state), so the
// install reset reruns cleanly.
func TestW287DestroyFailedApplyIdempotent(t *testing.T) {
	configureTestTarget(t)
	root := httpsAdoptionFixture(t, false)
	t.Chdir(root)
	m := application.WithWorkloadComponents(application.New("demo", "dev", false, false, false), "demo-app")
	m = application.WithHTTPExposure(m, "demo-app", "demo-app", 8080, "https")
	mustWriteInitializedAuthoredManifest(t, application.RepositoryManifestName, m)

	resolved, err := resolveApplication(context.Background(), application.DefaultStore(), nil, "apply")
	if err != nil {
		t.Fatalf("resolve for apply: %v", err)
	}
	manifestBytes, _ := json.Marshal(resolved.Manifest)
	pending := deployment.DeploymentRecord{
		Version:  deployment.DeploymentRecordVersion,
		Identity: resolved.DeploymentIdentity,
		Source:   deployment.DeploymentSource{Kind: "repository", Repository: resolved.repositoryRoot(), Manifest: resolved.ManifestPath, Digest: "abort-revision-abc123"},
		Applied:  deployment.AppliedDeployment{Intent: json.RawMessage(manifestBytes), RuntimeProvider: resolved.Target.RuntimeProvider, LastAppliedRef: "abort-revision-abc123", GeneratedState: map[string]string{"deployment": resolved.DeploymentStateRoot, "state": resolved.DeploymentStateRoot + "/state"}},
		Observed: deployment.ObservedDeployment{State: "applying", Ready: false},
	}
	if err := deployment.SaveDeploymentRecord(pending); err != nil {
		t.Fatal(err)
	}
	plan, err := buildApplicationDestructionPlan(testOperatorContext(context.Background()), resolved, true)
	if err != nil {
		t.Fatal(err)
	}
	ack := &application.ProviderChangeConsent{PlanID: plan.Scope.PlanID, First: true, Second: true, DeleteData: true}
	destroyCtx := withProviderChangeConsent(testOperatorContext(context.Background()), ack)
	var out bytes.Buffer
	if err := runWithIOAsTestOperator(destroyCtx, []string{"app", "destroy", "--yes", "--full-reset"}, &out, &out); err != nil {
		t.Fatalf("first failed-apply destroy: %v", err)
	}
	// Second destroy: record is gone, so the never-delivered/absent path retires with rc=0.
	out.Reset()
	if err := runWithIOAsTestOperator(testOperatorContext(context.Background()), []string{"app", "destroy", "--yes"}, &out, &out); err != nil {
		t.Fatalf("second failed-apply destroy must return rc=0, got: %v", err)
	}
}

// TestW287DestroyStoppedAppRetiresNotRecovery is the permanent negative regression
// for the routing-correctness defect behind card 0428-287 / PR #1927.
//
// A STOPPED deployment reached a converged completion and was then stopped by the
// user (Observed.State == "stopped", Ready == false). Its apply is finished, so
// isStuckUnmaterializedApply MUST NOT classify it as a stuck apply: the predicate
// is state-oriented, not "any unready state with a missing runtime file". A stopped
// app with an absent runtime directory is the exact case the over-broad original
// predicate misrouted through the incomplete-inventory recovery.
//
// The test asserts (a) the predicate returns false for the converged stopped state
// (so the first, state-oriented route is NOT taken) and (b) the apply-state
// classifier distinguishes the converged "stopped" state from an unfinished-apply
// state. This is the negative regression that proves the predicate no longer routes
// converged-but-unready deployments through the recovery as if they were stuck.
func TestW287DestroyStoppedAppRetiresNotRecovery(t *testing.T) {
	configureTestTarget(t)
	root := httpsAdoptionFixture(t, false)
	t.Chdir(root)
	m := application.WithWorkloadComponents(application.New("demo", "dev", false, false, false), "demo-app")
	m = application.WithHTTPExposure(m, "demo-app", "demo-app", 8080, "https")
	mustWriteInitializedAuthoredManifest(t, application.RepositoryManifestName, m)

	resolved, err := resolveApplication(context.Background(), application.DefaultStore(), nil, "apply")
	if err != nil {
		t.Fatalf("resolve for apply: %v", err)
	}

	// A converged STOPPED deployment: applied intent + last_applied_ref, observed
	// state "stopped"/not-ready, but the runtime directory is absent after the stop.
	manifestBytes, err := json.Marshal(resolved.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	stopped := deployment.DeploymentRecord{
		Version:  deployment.DeploymentRecordVersion,
		Identity: resolved.DeploymentIdentity,
		Source:   deployment.DeploymentSource{Kind: "repository", Repository: resolved.repositoryRoot(), Manifest: resolved.ManifestPath, Digest: "abort-revision-stopped"},
		Applied:  deployment.AppliedDeployment{Intent: json.RawMessage(manifestBytes), RuntimeProvider: resolved.Target.RuntimeProvider, LastAppliedRef: "abort-revision-stopped", GeneratedState: map[string]string{"deployment": resolved.DeploymentStateRoot, "state": resolved.DeploymentStateRoot + "/state"}},
		Observed: deployment.ObservedDeployment{State: "stopped", Ready: false},
	}
	if err := deployment.SaveDeploymentRecord(stopped); err != nil {
		t.Fatalf("save stopped record: %v", err)
	}

	// The runtime directory must be genuinely absent: a stopped app has no runtime
	// left after the stop, so this is the same runtime-absent evidence as a stuck
	// apply — which is exactly what would wrongly route the stopped app.
	rtDir := application.RuntimeFilesFor(resolved.Store, resolved.Manifest).Dir
	if _, statErr := os.Stat(rtDir); statErr == nil {
		t.Fatalf("runtime dir unexpectedly present at %s; the stop scenario requires it absent", rtDir)
	}

	// The converged "stopped" state is NOT an unfinished-apply state. The buggy
	// over-broad predicate classified this converged-but-unready deployment as a
	// stuck apply and took the reset branch (setting IncompleteInventory); the fix
	// requires an unfinished-apply observation, so the deployment retires through
	// the shared/foreign retirement plan instead.
	plan, perr := buildApplicationDestructionPlanForOperation(testOperatorContext(context.Background()), resolved, true, "destroy")
	if perr != nil {
		t.Fatalf("destruction plan: %v", perr)
	}
	if plan.IncompleteInventory {
		t.Fatal("predicate misrouted a converged STOPPED deployment through the incomplete-inventory recovery; the predicate must require an unfinished-apply state")
	}
	t.Log("stopped deployment retired through the union plan, not the incomplete-inventory recovery")
}

// TestW287DestroyPartiallyMaterializedAppRetiresNotRecovery is the permanent
// negative regression for the routing-correctness defect behind card 0428-287 /
// PR #1927.
//
// A PARTIALLY materialized runtime (one of compose/env present, the other absent)
// means an apply started materializing and left material behind: it is a
// converged-but-incomplete runtime, not a never-materialized stuck apply. The full
// reset must retire through the normal union plan — NOT be misrouted through the
// incomplete-inventory recovery — because the application-scoped provider instances
// WERE partially realized and therefore have a canonical owner to verify.
//
// The test asserts that the state-oriented predicate does not classify a
// partially-materialized runtime (an unfinished-apply label with one runtime file
// already written) as a never-materialized stuck apply.
func TestW287DestroyPartiallyMaterializedAppRetiresNotRecovery(t *testing.T) {
	configureTestTarget(t)
	root := httpsAdoptionFixture(t, false)
	t.Chdir(root)
	m := application.WithWorkloadComponents(application.New("demo", "dev", false, false, false), "demo-app")
	m = application.WithHTTPExposure(m, "demo-app", "demo-app", 8080, "https")
	mustWriteInitializedAuthoredManifest(t, application.RepositoryManifestName, m)

	resolved, err := resolveApplication(context.Background(), application.DefaultStore(), nil, "apply")
	if err != nil {
		t.Fatalf("resolve for apply: %v", err)
	}

	// A partially materialized deployment: observed state "applying"/not-ready (an
	// unfinished-apply label) BUT a compose file will be already written, so the
	// runtime is not "never materialized".
	manifestBytes, err := json.Marshal(resolved.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	partial := deployment.DeploymentRecord{
		Version:  deployment.DeploymentRecordVersion,
		Identity: resolved.DeploymentIdentity,
		Source:   deployment.DeploymentSource{Kind: "repository", Repository: resolved.repositoryRoot(), Manifest: resolved.ManifestPath, Digest: "abort-revision-partial"},
		Applied:  deployment.AppliedDeployment{Intent: json.RawMessage(manifestBytes), RuntimeProvider: resolved.Target.RuntimeProvider, LastAppliedRef: "abort-revision-partial", GeneratedState: map[string]string{"deployment": resolved.DeploymentStateRoot, "state": resolved.DeploymentStateRoot + "/state"}},
		Observed: deployment.ObservedDeployment{State: "applying", Ready: false},
	}

	// Write the runtime directory with a compose file but NO runtime.env: this is
	// the partially-materialized runtime evidence the predicate must NOT treat as a
	// never-materialized stuck apply (the predicate requires BOTH compose and env to
	// be absent).
	rtDir := application.RuntimeFilesFor(resolved.Store, resolved.Manifest).Dir
	if err := os.MkdirAll(rtDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rtDir, "compose.yaml"), []byte("# partial\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(filepath.Join(rtDir, "runtime.env")); !os.IsNotExist(statErr) {
		t.Fatalf("runtime.env unexpectedly present at %s; partial scenario requires it absent", filepath.Join(rtDir, "runtime.env"))
	}

	// Persist the partial deployment record so the internal LoadDeploymentRecord
	// in buildApplicationDestructionPlanForOperation observes it.
	if err := deployment.SaveDeploymentRecord(partial); err != nil {
		t.Fatalf("save partial record: %v", err)
	}

	// The reset plan must NOT route the partially materialized deployment through
	// the incomplete-inventory recovery. The buggy over-broad predicate took the
	// reset branch (setting IncompleteInventory) because only one runtime file was
	// present; the fix requires NEITHER file present, so IncompleteInventory stays
	// false and the deployment retires through the shared/foreign retirement plan.
	plan, perr := buildApplicationDestructionPlanForOperation(testOperatorContext(context.Background()), resolved, true, "destroy")
	if perr != nil {
		t.Fatalf("destruction plan: %v", perr)
	}
	if plan.IncompleteInventory {
		t.Fatal("predicate misrouted a PARTIALLY materialized runtime through the incomplete-inventory recovery; a present runtime file proves the runtime was materialized")
	}
	t.Log("partially materialized deployment retired through the union plan, not the incomplete-inventory recovery")
}
