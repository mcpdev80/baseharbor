package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/delivery"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/evidence"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// TestW128DestroyAfterInterruptedFirstApplyReconcilesRetainedOwners is the
// permanent red-first regression for card 0428-286
// (t-20261116-r28-bug-failed-apply-destroy).
//
// The J-Commerce live transcript shows the state this test reproduces:
//   - `baha app up` on a fresh application writes its "applying" deployment
//     record and retains the intended provider owners in the Target provider
//     registry BEFORE any runtime is realized (app_apply.go),
//   - preflight then rejects the candidate (the reported case: privileged
//     cadvisor and a docker.sock-mounted floci) and the apply fails,
//   - `baha app setup destroy --yes` afterwards failed closed with
//     "Retained provider ownership could not be verified through its canonical
//     deployment and native renderer" (machine.ErrorOwnershipAmbiguous,
//     cause retained_provider_ownership_unverified). On baseline the retained
//     owner can never be verified: the retention seam stores it without the
//     canonical provider descriptor, so it is unbindable, the consumer union
//     cannot resolve it, and the ownership preflight demands native evidence
//     for a realization that never existed,
//   - `baha app list` reported the failed record as DEGRADED while
//     `baha app status` reported NOT APPLIED, and the failed application was
//     never removed from the inventory.
//
// Historical note: this state is distinct from the accepted v0.4.27 card
// t-20261104-r27-destroy-after-aborted-apply (#1375, w154 tests): that state
// carries an applied intent with last_applied_ref after a provider change
// aborted mid-apply; this state is an interrupted FIRST apply whose retained
// provider owners were never bound. Do not reopen that card from here.
//
// The test drives the REAL pending-ownership retention seam and the REAL CLI
// destroy. It requires no Docker: nothing was ever realized, so the owned
// cleanup set is empty by verified absence.
func TestW128DestroyAfterInterruptedFirstApplyReconcilesRetainedOwners(t *testing.T) {
	configureTestTarget(t)
	root := httpsAdoptionFixture(t, false)
	t.Chdir(root)
	// The wizard-selected SQL/cache defaults never materialize in this
	// interrupted first apply; the only application-scoped retained owner is
	// the HTTP exposure backend (caddy), which is what the card's destroy
	// reconciliation reclaims. The broker (runtime PKI) and workload owners
	// stay shared or unregistered here; the fixture isolates exactly one
	// app-scoped, never-realized retained owner.
	m := application.WithHTTPExposure(application.WithWorkloadComponents(application.New("demo", "dev", false, false, false), "demo-app"), "demo-app", "demo-app", 8080, "http")
	mustWriteInitializedAuthoredManifest(t, application.RepositoryManifestName, m)

	resolved, err := resolveApplication(context.Background(), application.DefaultStore(), nil, "apply")
	if err != nil {
		t.Fatalf("resolve for apply: %v", err)
	}

	// (1) Reconstruct the interrupted-first-apply state exactly as the real
	// apply sequence leaves it:
	//   a. the "applying" deployment record written before any mutation,
	//   b. the retained provider owners from the same seam,
	//   c. NO materialized runtime (preflight rejected the candidate before
	//      EnsureRuntime; the reported failure is preflight itself, which no
	//      unit test can drive without an engine).
	if _, err := recordDeploymentBeforeMutation(context.Background(), resolved, "applying", candidateConsentDigest(t, resolved)); err != nil {
		t.Fatalf("record applying state: %v", err)
	}
	// Simulate the interrupted first apply: the abort cut off the apply before
	// it persisted the applied (last-applied) reference dimension, so the
	// recording applies only the intended reference. Strip the applied
	// reference the real apply wrote, leaving the aborted-first-apply shape
	// this card recovers: intended only, no last-applied ref, no runtime.
	if err := deployment.SetReference(resolved.DeploymentIdentity, deployment.ReferenceApplied, deployment.ReferenceDimension{}); err != nil {
		t.Fatalf("strip applied reference to reproduce interrupted apply: %v", err)
	}
	if err := application.RetainPendingProviderOwnersAt(resolved.TargetStateRoot, resolved.Manifest); err != nil {
		t.Fatalf("retain pending provider owners: %v", err)
	}
	record, err := deployment.LoadDeploymentRecord(resolved.DeploymentIdentity)
	if err != nil {
		t.Fatalf("load applying record: %v", err)
	}
	// The interrupted apply recorded its observation (the applying record), so
	// the destroy stale-guard must not refuse a record whose observation and
	// intent diverge from a missing last-applied reference. Bind the observed
	// reference to the intended digest; the absent applied reference stands on
	// its own under Stale().
	intended := ""
	if dim := record.References[deployment.ReferenceIntended]; dim != nil {
		intended = dim.Release
	}
	if err := deployment.SetReference(resolved.DeploymentIdentity, deployment.ReferenceObserved, deployment.ReferenceDimension{Kind: deployment.ReferenceObserved, Release: intended}); err != nil {
		t.Fatalf("bind observed reference to reproduce interrupted apply: %v", err)
	}
	if record.Observed.State != "applying" || record.Source.Kind != "repository" {
		t.Fatalf("precondition: interrupted first-apply record state=%q kind=%q", record.Observed.State, record.Source.Kind)
	}
	// The first-apply record carries no last-applied reference: a healthy
	// retry must first bind one, and the interrupted state never had one.
	if dimension := record.References[deployment.ReferenceApplied]; dimension != nil && strings.TrimSpace(dimension.Release) != "" {
		t.Fatalf("precondition: first-apply record already carries an applied reference %q", dimension.Release)
	}
	rtDir := application.RuntimeFilesFor(resolved.Store, resolved.Manifest).Dir
	if _, statErr := os.Lstat(rtDir); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("precondition: runtime dir must be unmaterialized, statErr=%v", statErr)
	}

	// (2) The interrupted apply retained exactly the app-scoped owners and
	// bound nothing: this is the "partial provider registration" the card
	// names, and it is what destroy must reconcile safely.
	registry, err := (capability.RegistryStore{Path: filepath.Join(resolved.TargetStateRoot, "provider-registry.json")}).Load()
	if err != nil {
		t.Fatalf("load provider registry: %v", err)
	}
	retained := 0
	for _, instance := range registry.Instances {
		if instance.Scope != capability.ScopeApplication || instance.OwnerApplicationID != resolved.Manifest.ApplicationID {
			continue
		}
		if len(registry.BindingsForProviderInstance(instance.ID)) != 0 {
			t.Fatalf("precondition: retained owner %s already has a binding; first-apply retention must bind nothing", instance.ID)
		}
		retained++
	}
	if retained == 0 {
		t.Fatal("precondition: the interrupted apply retained no provider owner")
	}

	// (3) An unavailable runtime inventory must not be mistaken for absence.
	// The failed apply's unbound registry owner is preserved until the exact
	// application project can be inventoried successfully.
	previousRuntime := retainedProviderRuntimeForApplication
	t.Cleanup(func() { retainedProviderRuntimeForApplication = previousRuntime })
	retainedProviderRuntimeForApplication = func(context.Context, resolvedApplication) (bhruntime.RuntimeProvider, error) {
		return nil, errors.New("runtime inventory unavailable")
	}
	if err := checkRetainedApplicationProviderOwnership(context.Background(), resolved); err == nil {
		t.Fatal("runtime detection failure must not verify an absent retained owner")
	} else {
		var structured *machine.Error
		if !errors.As(err, &structured) || structured.CauseCode != "retained_provider_ownership_unverified" {
			t.Fatalf("runtime detection failure lost the ownership refusal: %v", err)
		}
	}
	stillRetained, err := (capability.RegistryStore{Path: filepath.Join(resolved.TargetStateRoot, "provider-registry.json")}).Load()
	if err != nil {
		t.Fatalf("reload registry after failed inventory: %v", err)
	}
	if len(stillRetained.Instances) != len(registry.Instances) {
		t.Fatalf("failed inventory changed provider owners: before=%d after=%d", len(registry.Instances), len(stillRetained.Instances))
	}

	// (4) Successful inventory of the exact app project proves it is empty.
	// Planning and preflight must remain read-only even with that proof; the
	// owner is reclaimed only after the authorized destroy mutation rechecks it.
	var inventoriedProject string
	retainedProviderRuntimeForApplication = func(context.Context, resolvedApplication) (bhruntime.RuntimeProvider, error) {
		return &retainedOwnerInventoryRuntime{project: &inventoriedProject}, nil
	}
	if err := checkRetainedApplicationProviderOwnership(context.Background(), resolved); err != nil {
		t.Fatalf("retained provider ownership should verify after successful empty inventory, got: %v", err)
	}
	wantProject := application.RuntimeFilesFor(resolved.Store, resolved.Manifest).Project
	if inventoriedProject != wantProject {
		t.Fatalf("absence inventory project=%q, want exact app project %q", inventoriedProject, wantProject)
	}
	registryPath := filepath.Join(resolved.TargetStateRoot, "provider-registry.json")
	registryBefore, err := os.ReadFile(registryPath)
	if err != nil {
		t.Fatalf("read provider registry after read-only ownership proof: %v", err)
	}
	assertRegistryUnchanged := func(stage string) {
		t.Helper()
		after, readErr := os.ReadFile(registryPath)
		if readErr != nil || string(after) != string(registryBefore) {
			t.Fatalf("%s changed retained provider ownership before authorized mutation: read=%v", stage, readErr)
		}
	}
	if _, err := buildApplicationDestructionPlan(destroyOperatorContext(), resolved, true); err != nil {
		t.Fatalf("build read-only destruction plan: %v", err)
	}
	assertRegistryUnchanged("destruction plan")

	// A later preflight failure must not retain side effects from the earlier
	// successful ownership check. An unsafe repository-manifest mode gives a
	// deterministic failure after the retained-owner check has run.
	execution, err := newApplicationDestroyExecution(destroyOperatorContext(), application.DefaultStore(), []string{"--yes"}, io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("construct destroy execution for preflight regression: %v", err)
	}
	manifestInfo, err := os.Stat(resolved.ManifestPath)
	if err != nil {
		t.Fatalf("stat manifest before preflight regression: %v", err)
	}
	if err := os.Chmod(resolved.ManifestPath, manifestInfo.Mode().Perm()|0o002); err != nil {
		t.Fatalf("make manifest fail the permissions preflight: %v", err)
	}
	preflightErr := execution.runPreflight(destroyOperatorContext())
	if err := os.Chmod(resolved.ManifestPath, manifestInfo.Mode().Perm()); err != nil {
		t.Fatalf("restore manifest permissions: %v", err)
	}
	if preflightErr == nil || !strings.Contains(preflightErr.Error(), "manifest permissions") {
		t.Fatalf("expected the later manifest-permissions preflight failure, got %v", preflightErr)
	}
	assertRegistryUnchanged("failed preflight")

	// The real CLI route must also leave the registry untouched when the
	// operator has not supplied --yes, even though absence is established.
	var noConsentOut, noConsentErr bytes.Buffer
	if err := executeApplicationDestroyLifecycle(destroyOperatorContext(), application.DefaultStore(), nil, &noConsentOut, &noConsentErr); err != nil {
		t.Fatalf("unconfirmed destroy should stop cleanly after read-only preflight: %v\n%s%s", err, noConsentOut.String(), noConsentErr.String())
	}
	assertRegistryUnchanged("unconfirmed destroy")

	// (5) The interrupted FIRST apply left no last-applied reference, so the
	// stale-applied guard must not refuse the recovery destroy (a record that
	// never applied cannot be "stale").
	record, err = deployment.LoadDeploymentRecord(resolved.DeploymentIdentity)
	if err != nil {
		t.Fatalf("reload record before stale check: %v", err)
	}
	if err := record.Stale(); err != nil {
		var stateErr *deployment.DeploymentRecordStateError
		if errors.As(err, &stateErr) && stateErr.Kind == "stale" {
			t.Fatalf("baseline reproduction: first-apply state misread as stale: %v", err)
		}
		t.Fatalf("the interrupted first-apply record must not block recovery destroy: %v", err)
	}

	// (6) The real, explicitly consented CLI destroy must succeed. On baseline this is the exact
	// reported failure: "nothing was deleted (retained provider ownership:
	// Retained provider ownership could not be verified...)" with rc!=0.
	var out, errOut bytes.Buffer
	if err := executeApplicationDestroyLifecycle(destroyOperatorContextWithConsent(resolved), application.DefaultStore(), []string{"--yes"}, &out, &errOut); err != nil {
		var structured *machine.Error
		if errors.As(err, &structured) && structured.CauseCode == "retained_provider_ownership_unverified" {
			t.Fatalf("baseline reproduction of the reported destroy failure: %v", err)
		}
		t.Fatalf("destroy of the interrupted-first-apply state must return rc=0, got: %v\noutput:\n%s%s", err, out.String(), errOut.String())
	}

	// (5) Exclusively app-owned records are gone; the failed app no longer
	// appears in the inventory that reported DEGRADED on baseline.
	if _, statErr := deployment.LoadDeploymentRecord(resolved.DeploymentIdentity); !isMissingDeploymentRecord(statErr) {
		t.Fatalf("destroy left the failed deployment record in place: err=%v", statErr)
	}
	afterRegistry, err := (capability.RegistryStore{Path: filepath.Join(resolved.TargetStateRoot, "provider-registry.json")}).Load()
	if err != nil {
		t.Fatalf("reload provider registry: %v", err)
	}
	for _, instance := range afterRegistry.Instances {
		if instance.Scope == capability.ScopeApplication && instance.OwnerApplicationID == resolved.Manifest.ApplicationID {
			t.Fatalf("destroy left a retained provider owner %s registered", instance.ID)
		}
	}
	for _, binding := range afterRegistry.Bindings {
		if binding.ApplicationID == resolved.Manifest.ApplicationID {
			t.Fatalf("destroy left a provider binding for the failed application: %+v", binding)
		}
	}
	if appDirExists(resolved) {
		t.Fatal("destroy left the application state directory behind")
	}
	auditEvents, err := evidence.Load(resolved.TargetStateRoot)
	if err != nil {
		t.Fatalf("load destroy audit after first cleanup: %v", err)
	}
	if !latestSuccessfulApplicationDestroyAudit(auditEvents, resolved) {
		t.Fatal("first destroy did not record the exact app-scoped cleanup receipt needed for a safe retry")
	}

	// (6) A second real CLI destroy is a read-only no-op, backed by the exact
	// latest successful destroy audit event. It must not rewrite registry state.
	registryAfterDestroy, err := os.ReadFile(registryPath)
	if err != nil {
		t.Fatalf("read provider registry before idempotent retry: %v", err)
	}
	retryExecution, err := newApplicationDestroyExecution(destroyOperatorContextWithConsent(resolved), application.DefaultStore(), []string{"--yes"}, io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("resolve second destroy after deployment record removal: %v", err)
	}
	if retryExecution.resolved.DeploymentIdentity.DeploymentID == resolved.DeploymentIdentity.DeploymentID {
		t.Fatal("resolving after record removal must demonstrate the fresh deployment ID")
	}
	if retryExecution.resolved.DeploymentRecord != nil || retryExecution.resolved.IncompleteDeployment {
		t.Fatalf("retry precondition: repository resolver must show an unregistered, complete Target selection: record=%v incomplete=%t", retryExecution.resolved.DeploymentRecord != nil, retryExecution.resolved.IncompleteDeployment)
	}
	if err := os.Remove(registryPath); err != nil {
		t.Fatalf("remove registry for missing-current-registry retry negative: %v", err)
	}
	if done, verifyErr := applicationDestroyAuditCompletesNoRecord(context.Background(), retryExecution); verifyErr == nil || done || !errors.Is(verifyErr, os.ErrNotExist) {
		t.Fatalf("missing current provider registry must refuse a retry receipt: done=%t err=%v", done, verifyErr)
	}
	if err := os.WriteFile(registryPath, registryAfterDestroy, 0o600); err != nil {
		t.Fatalf("restore valid provider registry after read-only negative: %v", err)
	}
	previousRuntimeForRetry := retainedProviderRuntimeForApplication
	retainedProviderRuntimeForApplication = func(context.Context, resolvedApplication) (bhruntime.RuntimeProvider, error) {
		return &retainedOwnerInventoryRuntime{resources: []bhruntime.ProjectResource{{Kind: "container", Name: "late-owner"}}}, nil
	}
	if done, verifyErr := applicationDestroyAuditCompletesNoRecord(context.Background(), retryExecution); verifyErr != nil || done {
		t.Fatalf("current exact-project runtime resource must supersede a cleanup receipt: done=%t err=%v", done, verifyErr)
	}
	retainedProviderRuntimeForApplication = previousRuntimeForRetry
	var unconfirmedOut, unconfirmedErr bytes.Buffer
	if err := runWithIOAsTestOperator(destroyOperatorContext(), []string{"app", "setup", "destroy"}, &unconfirmedOut, &unconfirmedErr); err == nil {
		t.Fatalf("unconfirmed second destroy must not use the success receipt: %s%s", unconfirmedOut.String(), unconfirmedErr.String())
	}
	registryAfterUnconfirmedRetry, err := os.ReadFile(registryPath)
	if err != nil || !bytes.Equal(registryAfterDestroy, registryAfterUnconfirmedRetry) {
		t.Fatalf("unconfirmed destroy changed provider registry: read=%v", err)
	}
	out.Reset()
	errOut.Reset()
	if err := runWithIOAsTestOperator(destroyOperatorContextWithConsent(resolved), []string{"app", "setup", "destroy", "--yes"}, &out, &errOut); err != nil {
		t.Fatalf("second destroy must be idempotent, got: %v\noutput:\n%s%s", err, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "Application already destroyed. No changes were made.") {
		t.Fatalf("second destroy must report the verified no-op: %s", out.String())
	}
	registryAfterRetry, err := os.ReadFile(registryPath)
	if err != nil || !bytes.Equal(registryAfterDestroy, registryAfterRetry) {
		t.Fatalf("idempotent destroy changed provider registry: read=%v", err)
	}
	// Keep the successful cleanup receipt latest while independently proving
	// the real confirmed CLI retry still requires the current registry file.
	if err := os.Remove(registryPath); err != nil {
		t.Fatalf("remove current registry for latest-receipt CLI negative: %v", err)
	}
	out.Reset()
	errOut.Reset()
	if err := runWithIOAsTestOperator(destroyOperatorContextWithConsent(resolved), []string{"app", "setup", "destroy", "--yes"}, &out, &errOut); err == nil {
		t.Fatalf("confirmed destroy accepted a latest cleanup receipt without its current registry: %s%s", out.String(), errOut.String())
	}
	if strings.Contains(out.String(), "Application already destroyed. No changes were made.") {
		t.Fatalf("missing current registry was accepted while the cleanup receipt was latest: %s", out.String())
	}
	if _, err := os.Stat(registryPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed latest-receipt no-op recreated the missing provider registry: %v", err)
	}
	if err := os.WriteFile(registryPath, registryAfterDestroy, 0o600); err != nil {
		t.Fatalf("restore valid provider registry before partial-retirement probe: %v", err)
	}
	if err := recordApplicationAudit(destroyOperatorContextWithConsent(resolved), resolved, "retire", "success", "partial retirement", "shared provider resources were retained after partial retirement"); err != nil {
		t.Fatalf("append later partial-retirement audit event: %v", err)
	}
	out.Reset()
	errOut.Reset()
	if err := runWithIOAsTestOperator(destroyOperatorContextWithConsent(resolved), []string{"app", "setup", "destroy", "--yes"}, &out, &errOut); err == nil {
		t.Fatalf("destroy after later partial-retirement audit must fail closed: %s%s", out.String(), errOut.String())
	}
	if strings.Contains(out.String(), "Application already destroyed. No changes were made.") {
		t.Fatalf("later partial-retirement audit was accepted as an idempotent no-op: %s", out.String())
	}
	registryAfterPartialRetirement, err := os.ReadFile(registryPath)
	if err != nil || !bytes.Equal(registryAfterDestroy, registryAfterPartialRetirement) {
		t.Fatalf("partial-retirement no-op changed the current provider registry: read=%v", err)
	}
}

func TestApplicationDestroyAuditNoOpRequiresLatestExactSuccessfulEvent(t *testing.T) {
	resolved := resolvedApplication{
		Target: deployment.ResolvedTarget{Name: "docker-dev"},
		Manifest: application.Manifest{
			Name: "demo", Environment: "dev", ApplicationID: "11111111-1111-4111-8111-111111111111",
		},
		DeploymentIdentity: deployment.DeploymentIdentity{
			Target: "docker-dev", Application: "demo", Environment: "dev",
			ApplicationID: "11111111-1111-4111-8111-111111111111", DeploymentID: "22222222-2222-4222-8222-222222222222",
		},
	}
	newEvent := func(target, applicationID, environment, deploymentID, operation, outcome, verification, detail string) evidence.AuditEvent {
		event := evidence.NewAuditEvent(context.Background(), target, "demo", environment, operation, outcome)
		event.ApplicationID = applicationID
		event.DeploymentID = deploymentID
		event.LifecycleResult = outcome
		event.VerificationResult = verification
		event.Ownership = "baseharbor"
		event.Detail = detail
		return event
	}
	// The completed destroy's deployment ID differs from the fresh ID produced
	// when resolving the now recordless application.
	destroy := newEvent("docker-dev", resolved.Manifest.ApplicationID, "dev", "99999999-9999-4999-8999-999999999999",
		"destroy", "success", "full cleanup verified", "all selected application runtime and provider resources removed; application state and deployment registration removed")
	appCleanup := newEvent("docker-dev", resolved.Manifest.ApplicationID, "dev", "99999999-9999-4999-8999-999999999999",
		"destroy", "success", applicationDestroyReceiptVerification, applicationDestroyReceiptDetail)
	apply := newEvent("docker-dev", resolved.Manifest.ApplicationID, "dev", "88888888-8888-4888-8888-888888888888",
		"apply", "success", "verified", "desired application state converged and verified")
	validate := newEvent("docker-dev", resolved.Manifest.ApplicationID, "dev", "77777777-7777-4777-8777-777777777777",
		"validate", "success", "verified", "application intent validated")
	partialRetirement := newEvent("docker-dev", resolved.Manifest.ApplicationID, "dev", "55555555-5555-4555-8555-555555555555",
		"retire", "success", "partial retirement", "shared provider resources were retained after partial retirement")
	foreign := newEvent("podman-dev", resolved.Manifest.ApplicationID, "dev", resolved.DeploymentIdentity.DeploymentID,
		"destroy", "success", "ownership verified", "BaseHarbor-owned application runtime resources and state removed")
	genericDestroy := newEvent("docker-dev", resolved.Manifest.ApplicationID, "dev", resolved.DeploymentIdentity.DeploymentID,
		"destroy", "success", "ownership verified", "BaseHarbor-owned application runtime resources and state removed")
	wrongApp := newEvent("docker-dev", "33333333-3333-4333-8333-333333333333", "dev", resolved.DeploymentIdentity.DeploymentID,
		"destroy", "success", "ownership verified", "BaseHarbor-owned application runtime resources and state removed")
	newApplication := newEvent("docker-dev", "33333333-3333-4333-8333-333333333333", "dev", "66666666-6666-4666-8666-666666666666",
		"apply", "success", "verified", "desired application state converged and verified")
	tests := []struct {
		name   string
		events []evidence.AuditEvent
		want   bool
	}{
		{name: "same target/application/environment accepts full cleanup despite fresh deployment ID", events: []evidence.AuditEvent{destroy}, want: true},
		{name: "exact app-scoped cleanup receipt accepts only current absence", events: []evidence.AuditEvent{appCleanup}, want: true},
		{name: "foreign target does not prove selected destroy", events: []evidence.AuditEvent{foreign}, want: false},
		{name: "foreign application ID does not prove selected destroy", events: []evidence.AuditEvent{wrongApp}, want: false},
		{name: "historical generic ownership event is not full cleanup proof", events: []evidence.AuditEvent{genericDestroy}, want: false},
		{name: "new apply activity supersedes older destroy", events: []evidence.AuditEvent{destroy, apply}, want: false},
		{name: "new validation activity cannot be pardoned by old destroy", events: []evidence.AuditEvent{destroy, validate}, want: false},
		{name: "later partial-retirement audit supersedes completed destroy", events: []evidence.AuditEvent{destroy, partialRetirement}, want: false},
		{name: "new application identity activity supersedes older destroy", events: []evidence.AuditEvent{destroy, newApplication}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := latestSuccessfulApplicationDestroyAudit(tt.events, resolved); got != tt.want {
				t.Fatalf("latest successful destroy match = %t, want %t", got, tt.want)
			}
		})
	}
}

// TestW128SharedOnlyFailedApplyDestroyNeedsNoRuntime (negative guard, part of
// the same regression file): an application whose only retained owner is the
// shared SQL module has NOTHING application-scoped to reclaim, and the shared
// provider infrastructure must survive a failed-apply destroy untouched.
func TestW128SharedOnlyFailedApplyDestroyNeedsNoRuntime(t *testing.T) {
	configureTestTarget(t)
	root := t.TempDir()
	t.Chdir(root)
	m := application.WithWorkloadComponents(application.New("demo", "dev", true, false, false), "demo-app")
	m = application.WithSQLInstances(m, "primary")
	mustWriteInitializedAuthoredManifest(t, application.RepositoryManifestName, m)

	resolved, err := resolveApplication(context.Background(), application.DefaultStore(), nil, "apply")
	if err != nil {
		t.Fatalf("resolve for apply: %v", err)
	}
	if _, err := recordDeploymentBeforeMutation(context.Background(), resolved, "applying", candidateConsentDigest(t, resolved)); err != nil {
		t.Fatalf("record applying state: %v", err)
	}
	if err := application.RetainPendingProviderOwnersAt(resolved.TargetStateRoot, resolved.Manifest); err != nil {
		t.Fatalf("retain pending provider owners: %v", err)
	}
	registry, err := (capability.RegistryStore{Path: filepath.Join(resolved.TargetStateRoot, "provider-registry.json")}).Load()
	if err != nil {
		t.Fatalf("load provider registry: %v", err)
	}
	for _, instance := range registry.Instances {
		if instance.Scope == capability.ScopeApplication && instance.OwnerApplicationID == resolved.Manifest.ApplicationID {
			t.Fatalf("precondition: shared-only application retained an application-scoped owner %s", instance.ID)
		}
	}

	// The shared-module owner must never be reclaimed by the ownership seam.
	if err := checkRetainedApplicationProviderOwnership(context.Background(), resolved); err != nil {
		t.Fatalf("shared-only failed apply must not hit the retained-ownership refusal: %v", err)
	}
	after, err := (capability.RegistryStore{Path: filepath.Join(resolved.TargetStateRoot, "provider-registry.json")}).Load()
	if err != nil {
		t.Fatalf("reload provider registry: %v", err)
	}
	shared := false
	for _, instance := range after.Instances {
		if instance.Scope == capability.ScopeShared {
			shared = true
		}
	}
	if !shared {
		t.Fatal("ownership reconciliation removed the shared provider infrastructure owner")
	}
}

type retainedOwnerInventoryRuntime struct {
	bhruntime.RuntimeProvider
	project   *string
	resources []bhruntime.ProjectResource
}

func (r *retainedOwnerInventoryRuntime) Kind() bhruntime.ProviderKind {
	return bhruntime.ProviderDocker
}

func (r *retainedOwnerInventoryRuntime) Descriptor() bhruntime.ProviderDescriptor {
	return bhruntime.ProviderDescriptor{
		Kind:            bhruntime.ProviderDocker,
		ContractVersion: bhruntime.RuntimeProviderContractVersion,
		Capabilities:    bhruntime.ProviderCapabilities{ResourceOwnership: true},
	}
}

func (r *retainedOwnerInventoryRuntime) Capabilities() bhruntime.ProviderCapabilities {
	return r.Descriptor().Capabilities
}

func (r *retainedOwnerInventoryRuntime) ListOwnedProjectResources(_ context.Context, project string) ([]bhruntime.ProjectResource, error) {
	if r.project != nil {
		*r.project = project
	}
	return r.resources, nil
}

func isMissingDeploymentRecord(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), "is missing") {
		return true
	}
	state, ok := deployment.DeploymentRecordState(err)
	return ok && (state.Kind == "incomplete" || state.Kind == "missing")
}

// destroyOperatorContext layers a verified test operator principal onto the
// non-interactive machine context so managed-environment destroy passes the
// operator-authentication boundary without weakening it. The real CLI binds
// this principal through 'baha access login'; the test supplies the canonical test
// operator so the production seam runs, not a stub.
func destroyOperatorContext() context.Context {
	ctx := machineNoninteractiveContext(context.Background())
	ctx = operatorauth.WithVerifiedTestOperatorPrincipalForced(ctx, nil)
	return ctx
}

// destroyOperatorContextWithConsent resolves the production destruction plan for
// the resolved application, then layers a verified test operator principal and
// the exact provider-change consent that mirrors a real '--yes --full-reset'
// confirmation. The interactive two-stage impact acknowledgement the CLI would
// prompt for is supplied here so the production destroy entry runs to
// completion; it never weakens the consent seam, it supplies the value a real
// operator confirms after reading the plan.
func destroyOperatorContextWithConsent(resolved resolvedApplication) context.Context {
	ctx := destroyOperatorContext()
	plan, err := buildApplicationDestructionPlan(ctx, resolved, true)
	if err == nil {
		ack := &application.ProviderChangeConsent{PlanID: plan.Scope.PlanID, First: true}
		if plan.Scope.ConfirmationsRequired == 2 {
			ack.Second = true
		}
		if plan.Scope.Destructive {
			ack.DeleteData = true
		}
		ctx = withProviderChangeConsent(ctx, ack)
	}
	return ctx
}

// candidateConsentDigest returns the exact operator confirm digest the apply
// choke point (recordDeploymentBeforeMutation) binds for this repository
// application, so the interrupted-first-apply fixture can record the "applying"
// state without tripping the immutable candidate-consent fail-closed gate. The
// digest is computed from the same submission the real write binds; it never
// weakens the consent seam, it supplies the value a real operator confirms.
func candidateConsentDigest(t *testing.T, resolved resolvedApplication) string {
	t.Helper()
	fingerprint, fingerprintErr := repositoryDesiredStateFingerprint(context.Background(), resolved)
	revision := ""
	if fingerprintErr == nil && fingerprint != "" {
		revision = fingerprint
	} else if fingerprintErr != nil {
		t.Fatalf("fingerprint repository source for consent: %v", fingerprintErr)
	}
	sub := delivery.CandidateSubmission{
		ContractVersion:  delivery.CandidateContractVersion,
		ApplicationID:    resolved.Manifest.ApplicationID,
		TargetName:       resolved.Target.Name,
		SourceRepository: resolved.repositoryRoot(),
		SourceRevision:   revision,
	}
	return delivery.CandidateConsentDigest(sub)
}

func appDirExists(resolved resolvedApplication) bool {
	_, err := os.Stat(filepath.Join(resolved.Store.Root, resolved.Manifest.Name))
	return err == nil
}

// withdrawSharedBackends removes this application's bindings from the Target
// provider registry and reclaims the shared-module references it alone
// carried, so the fixture isolates the application-scoped retention seam.
// withoutSharedBackends deselects the shared SQL/cache modules an interrupted
// first apply never realized, so this fixture isolates the application-scoped
// retention seam (the broker and workload owners stay application-scoped).
func withoutSharedBackends(m application.Manifest) application.Manifest {
	m.Services.SQL = false
	m.Services.Cache = false
	m.Services.SQLInstances = nil
	m.Services.CacheInstances = nil
	return m
}

func withdrawSharedBackends(t *testing.T, targetStateRoot string, m application.Manifest) {
	t.Helper()
	store := capability.RegistryStore{Path: filepath.Join(targetStateRoot, "provider-registry.json")}
	err := store.Update(func(registry *capability.Registry) error {
		referenced := map[string]int{}
		for _, binding := range registry.Bindings {
			referenced[binding.ProviderInstanceID]++
		}
		registry.ReleaseApplicationDeployment(m.ApplicationID, m.Environment)
		var retained []capability.ProviderInstance
		for _, instance := range registry.Instances {
			if instance.Ownership != capability.OwnershipBaseHarbor {
				retained = append(retained, instance)
				continue
			}
			// Keep providers that are still in use and instances the
			// reconciliation never touched; reclaim only the shared-module
			// reference this fixture application alone carried.
			if referenced[instance.ID] == 0 || len(registry.BindingsForProviderInstance(instance.ID)) != 0 {
				retained = append(retained, instance)
				continue
			}
			if instance.Scope == capability.ScopeApplication && instance.OwnerApplicationID == m.ApplicationID {
				retained = append(retained, instance)
				continue
			}
		}
		registry.Instances = retained
		return registry.Validate()
	})
	if err != nil {
		t.Fatalf("withdraw shared-backend fixture references: %v", err)
	}
}
