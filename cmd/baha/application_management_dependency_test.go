package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/coreinstallation"
	"github.com/mcpdev80/baseharbor/internal/identityprovider"
	"github.com/mcpdev80/baseharbor/internal/machine"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

func managementDependencyFixture(t *testing.T) (resolvedApplication, map[string]application.ProviderFact) {
	t.Helper()
	files := coreStopFixture(t)
	target, err := effectiveTarget(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	root, err := targetDataRoot(target)
	if err != nil {
		t.Fatal(err)
	}
	resolved := resolvedApplication{Target: target, TargetStateRoot: root, Manifest: application.WithWorkloadComponents(application.New("plain", "dev", false, false, false), "api")}
	spec := coreinstallation.Spec{Target: target.Name, Runtime: target.RuntimeProvider, MachineRole: coreinstallation.Development}
	state := coreinstallation.State{Version: "baseharbor.core-installation/v1", ID: application.MustNewApplicationID(), Owner: "baseharbor", Spec: spec, Defaults: spec.MachineRole.Defaults(), Placement: "shared", Phase: "preflight", Capabilities: map[string]bool{"sql": false, "secrets": false, "identity": false}}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(files.Compose), "installation.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	identity, owner, err := identityprovider.CoreIdentityDependency(root, target.Name)
	if err != nil {
		t.Fatal(err)
	}
	storage := application.RuntimeStorageDependency(target.Name)
	facts := map[string]application.ProviderFact{}
	for _, item := range []struct {
		id, owner string
		deps      []string
	}{{identity.ID, owner, []string{storage.ID}}, {managementSecretsDependency(target.Name).ID, filepath.Dir(files.Compose), []string{storage.ID}}, {storage.ID, filepath.Dir(files.Compose), []string{}}} {
		facts[item.id] = application.ProviderFact{Target: target.Name, State: application.ProviderRunning, Core: application.CoreRequired, Ancillary: true, OwnerReference: item.owner, Dependencies: item.deps}
	}
	return resolved, facts
}

func TestIndependentManagementHasPhysicalDependenciesWithoutAppRegistryOffers(t *testing.T) {
	resolved, facts := managementDependencyFixture(t)
	root, err := targetRuntimeStateRoot(resolved.Target)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "installation.json")
	before, _ := os.ReadFile(path)
	snapshot, preferences, err := applicationLifecycleSnapshot(resolved, facts)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := resolveApplicationProviderPlanFromSnapshot(resolved, snapshot, preferences)
	if err != nil || !plan.Complete {
		t.Fatalf("independent owner union: %+v %v", plan, err)
	}
	if len(plan.Required) != 3 || len(snapshot.Registry.Instances) != 0 || len(snapshot.Registry.Bindings) != 0 {
		t.Fatalf("missing native roots or invented selectable offers: %+v %+v", plan.Required, snapshot.Registry)
	}
	for _, change := range plan.Changes {
		if change.Action != "reuse" && change.Action != "stop" {
			t.Fatalf("management runtime retired: %+v", change)
		}
	}
	if footprint := plan.Consumers["application/"+resolved.Manifest.ApplicationID+"/dev"]; footprint.Core != application.CoreNotRequired {
		t.Fatalf("independent management forced Core on plain app: %+v", footprint)
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatal("read mutated installation owner")
	}
	if _, err := os.Lstat(filepath.Join(resolved.TargetStateRoot, "provider-registry.json")); !os.IsNotExist(err) {
		t.Fatal("read allocated application registry")
	}
}

func TestManagementProtectsPhysicalSharedIdentityAliasesButNotIndependentProviders(t *testing.T) {
	resolved, _ := managementDependencyFixture(t)
	registry := capability.NewRegistry()
	registry.Instances = []capability.ProviderInstance{
		{ID: "shared-identity", Provider: capability.Keycloak, Scope: capability.ScopeShared, Ownership: capability.OwnershipBaseHarbor, SharingBoundary: "team-a"},
		{ID: "application-identity", Provider: capability.Keycloak, Scope: capability.ScopeApplication, Ownership: capability.OwnershipBaseHarbor},
		{ID: "external-identity", Provider: capability.Keycloak, Scope: capability.ScopeShared, Ownership: capability.OwnershipExternal},
		{ID: "canonical-secrets", Provider: capability.OpenBao, Scope: capability.ScopeShared, Ownership: capability.OwnershipBaseHarbor},
		{ID: "separate-secrets", Provider: capability.OpenBao, Scope: capability.ScopeShared, Ownership: capability.OwnershipBaseHarbor, SharingBoundary: "another-module"},
	}
	roots, err := managementProviderDependencyRoots(resolved, application.ResolutionSnapshot{Registry: registry, ProtectCoreForConnection: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"shared-identity", "canonical-secrets"} {
		if !slices.Contains(roots, id) {
			t.Fatalf("physical alias unprotected: %s", id)
		}
	}
	for _, id := range []string{"application-identity", "external-identity", "separate-secrets"} {
		if slices.Contains(roots, id) {
			t.Fatalf("unrelated provider became management root: %s", id)
		}
	}
}

// readyOwnedInstallationWithoutCoreIdentityFixture rewrites the fixture
// installation as a verified Ready owner for the exact selected Target. The
// fixture never materializes the Core Identity runtime directory, so a
// caller observes a genuine ENOENT absence for the installation's identity
// module. materializeIdentity optionally creates that state directory.
func readyOwnedInstallationWithoutCoreIdentityFixture(t *testing.T, tenantID string, materializeIdentity bool) resolvedApplication {
	t.Helper()
	resolved, _ := managementDependencyFixture(t)
	resolved.Target.TenantID = tenantID
	root, err := targetRuntimeStateRoot(resolved.Target)
	if err != nil {
		t.Fatal(err)
	}
	spec := coreinstallation.Spec{Target: resolved.Target.Name, Runtime: resolved.Target.RuntimeProvider, MachineRole: coreinstallation.Development}
	state := coreinstallation.State{Version: "baseharbor.core-installation/v1", ID: application.MustNewApplicationID(), Owner: "baseharbor", Spec: spec, Defaults: spec.MachineRole.Defaults(), Placement: "shared", Phase: "ready", Ready: true, Capabilities: map[string]bool{"sql": true, "secrets": true, "identity": true}, IdentityIssuer: "https://identity.localhost:8443/realms/baseharbor"}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "installation.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if materializeIdentity {
		_, dir, err := identityprovider.CoreIdentityDependency(resolved.TargetStateRoot, resolved.Target.Name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	return resolved
}

func TestReadyOwnedInstallationWithoutCoreIdentityRuntimeClaimsNoIdentityModule(t *testing.T) {
	// A tenant-bearing Target keeps the unreadable connection inventory
	// conservatively protected, but the genuinely absent Core Identity module
	// must not become an unverifiable management root (0429-060).
	resolved := readyOwnedInstallationWithoutCoreIdentityFixture(t, "11111111-1111-4111-8111-111111111111", false)
	snapshot, _, err := applicationLifecycleSnapshot(resolved, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !snapshot.ProtectCoreForConnection {
		t.Fatal("unreadable connection inventory lost conservative Core protection")
	}
	identity, _, err := identityprovider.CoreIdentityDependency(resolved.TargetStateRoot, resolved.Target.Name)
	if err != nil {
		t.Fatal(err)
	}
	if _, claimed := snapshot.Facts[identity.ID]; claimed {
		t.Fatal("absent Core Identity runtime claimed as an unverifiable module")
	}
	if _, claimed := snapshot.Facts[managementSecretsDependency(resolved.Target.Name).ID]; !claimed {
		t.Fatal("management Secrets module lost its fail-closed fact")
	}
	roots, err := managementProviderDependencyRoots(resolved, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{application.RuntimeStorageDependencyID(resolved.Target.Name), managementSecretsDependency(resolved.Target.Name).ID} {
		if !slices.Contains(roots, id) {
			t.Fatalf("protected management root lost: %s roots=%v", id, roots)
		}
	}
	if slices.Contains(roots, identity.ID) {
		t.Fatalf("absent Core Identity runtime became a management root: %v", roots)
	}
}

func TestReadyOwnedInstallationWithPresentCoreIdentityRuntimeClaimsIdentityModule(t *testing.T) {
	resolved := readyOwnedInstallationWithoutCoreIdentityFixture(t, "11111111-1111-4111-8111-111111111111", true)
	snapshot, _, err := applicationLifecycleSnapshot(resolved, nil)
	if err != nil {
		t.Fatal(err)
	}
	identity, _, err := identityprovider.CoreIdentityDependency(resolved.TargetStateRoot, resolved.Target.Name)
	if err != nil {
		t.Fatal(err)
	}
	fact, claimed := snapshot.Facts[identity.ID]
	if !claimed || fact.State != application.ProviderUnverifiable {
		t.Fatalf("present Core Identity runtime not fail-closed claimed: %+v %t", fact, claimed)
	}
	roots, err := managementProviderDependencyRoots(resolved, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(roots, identity.ID) {
		t.Fatalf("present Core Identity runtime lost its management root: %v", roots)
	}
}

func TestReadyOwnedInstallationWithActiveConnectionKeepsIdentityProtection(t *testing.T) {
	// A positively enrolled client consumes the Core Identity login surface, so
	// an absent-looking Core Identity runtime must keep its unverifiable
	// protection and management root instead of being released (0429-060
	// architect condition). Only the conservative !known fallback must not
	// suppress the claim; a positive connection does.
	resolved := readyOwnedInstallationWithoutCoreIdentityFixture(t, "11111111-1111-4111-8111-111111111111", false)
	original := activeCoreConnectionProbe
	activeCoreConnectionProbe = func(context.Context, resolvedApplication) (bool, error) { return true, nil }
	defer func() { activeCoreConnectionProbe = original }()
	snapshot, _, err := applicationLifecycleSnapshot(resolved, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !snapshot.ProtectCoreForConnection {
		t.Fatal("active connection lost Core protection")
	}
	identity, _, err := identityprovider.CoreIdentityDependency(resolved.TargetStateRoot, resolved.Target.Name)
	if err != nil {
		t.Fatal(err)
	}
	fact, claimed := snapshot.Facts[identity.ID]
	if !claimed || fact.State != application.ProviderUnverifiable {
		t.Fatalf("absent Core Identity runtime with active connection not protected: %+v %t", fact, claimed)
	}
	roots, err := managementProviderDependencyRoots(resolved, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(roots, identity.ID) {
		t.Fatalf("active connection lost the Core Identity management root: %v", roots)
	}
}

func TestReadyOwnedInstallationWithoutTenantRetainsConservativeCoreProtection(t *testing.T) {
	// Connector and workstation enrollment is strictly tenant-scoped, so a
	// tenantless Target's connection inventory is structurally unresolvable.
	// An unresolvable inventory must fail closed for the Core protection flag:
	// the live management modules keep their installation consumer, otherwise
	// the provider plan retires a running control plane (0429-060 regression).
	// The identity claim is the only consumer of the positive structural
	// absence: the genuinely absent Core Identity runtime is still not claimed
	// as an unverifiable module, because no enrolled client positively
	// consumes its login surface.
	resolved := readyOwnedInstallationWithoutCoreIdentityFixture(t, "", false)
	snapshot, _, err := applicationLifecycleSnapshot(resolved, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !snapshot.ProtectCoreForConnection {
		t.Fatal("tenantless Ready installation lost conservative Core protection")
	}
	identity, _, err := identityprovider.CoreIdentityDependency(resolved.TargetStateRoot, resolved.Target.Name)
	if err != nil {
		t.Fatal(err)
	}
	if _, claimed := snapshot.Facts[identity.ID]; claimed {
		t.Fatal("tenantless installation claimed the absent Core Identity module")
	}
	roots, err := managementProviderDependencyRoots(resolved, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{application.RuntimeStorageDependencyID(resolved.Target.Name), managementSecretsDependency(resolved.Target.Name).ID} {
		if !slices.Contains(roots, id) {
			t.Fatalf("protected management root lost: %s roots=%v", id, roots)
		}
	}
	if slices.Contains(roots, identity.ID) {
		t.Fatalf("absent Core Identity runtime became a management root: %v", roots)
	}
}

func TestTenantlessReadyInstallationKeepsManagementConsumerInProviderPlan(t *testing.T) {
	// Regression pin (0429-060): the installation consumer carries the
	// management dependency roots into the provider plan. Dropping it for a
	// tenantless Target leaves a genuinely running control plane without any
	// consumer, so the plan resolves stop changes and retires live modules;
	// an application sharing that Target then converges to DEGRADED.
	resolved := readyOwnedInstallationWithoutCoreIdentityFixture(t, "", false)
	storage := application.RuntimeStorageDependencyID(resolved.Target.Name)
	secrets := managementSecretsDependency(resolved.Target.Name).ID
	root, err := targetRuntimeStateRoot(resolved.Target)
	if err != nil {
		t.Fatal(err)
	}
	facts := map[string]application.ProviderFact{
		storage: {Target: resolved.Target.Name, State: application.ProviderRunning, Core: application.CoreRequired, Ancillary: true, OwnerReference: root, Dependencies: []string{}},
		secrets: {Target: resolved.Target.Name, State: application.ProviderRunning, Core: application.CoreRequired, Ancillary: true, OwnerReference: root, Dependencies: []string{storage}},
	}
	snapshot, preferences, err := applicationLifecycleSnapshot(resolved, facts)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := resolveApplicationProviderPlanFromSnapshot(resolved, snapshot, preferences)
	if err != nil {
		t.Fatal(err)
	}
	state, err := coreinstallation.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if !snapshot.ProtectCoreForConnection {
		t.Fatalf("tenantless Ready installation lost conservative Core protection: %+v", snapshot)
	}
	installation := "installation/" + state.ID
	if _, ok := plan.Consumers[installation]; !ok {
		t.Fatalf("tenantless Ready installation lost its provider plan consumer; a live control plane would be retired: %+v", plan.Consumers)
	}
	for _, id := range []string{storage, secrets} {
		if !slices.Contains(plan.Required, id) {
			t.Fatalf("running management module is no longer required: %s", id)
		}
		if !slices.ContainsFunc(plan.Changes, func(change application.ProviderChange) bool {
			return change.InstanceID == id && change.Action == "reuse" && slices.Contains(change.Consumers, installation)
		}) {
			t.Fatalf("plan does not reuse protected running module %s: %+v", id, plan.Changes)
		}
	}
}

func TestManagementWithoutConnectionsHasNoRuntimeRoots(t *testing.T) {
	resolved, _ := managementDependencyFixture(t)
	roots, err := managementProviderDependencyRoots(resolved, application.ResolutionSnapshot{})
	if err != nil || len(roots) != 0 {
		t.Fatalf("unused Core retained runtime roots: %v %v", roots, err)
	}
}

func TestSQLOnlyApplicationDoesNotRequireOpenBao(t *testing.T) {
	m := application.New("sql-only", "dev", true, false, false)
	if requiresManagedOpenBao(m) {
		t.Fatal("SQL-only application unexpectedly requires OpenBao")
	}
	m.Services.Secrets = true
	if !requiresManagedOpenBao(m) {
		t.Fatal("managed-secret application did not require OpenBao")
	}
}

func TestManagementUnknownNativeDependencyIsPreservedNotDeclaredRunning(t *testing.T) {
	resolved, _ := managementDependencyFixture(t)
	snapshot, preferences, err := applicationLifecycleSnapshot(resolved, nil)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := resolveApplicationProviderPlanFromSnapshot(resolved, snapshot, preferences)
	if err != nil || plan.Complete {
		t.Fatalf("unknown native owner became complete: %+v %v", plan, err)
	}
	for _, change := range plan.Changes {
		if change.Action != "preserve" {
			t.Fatalf("unknown native owner mutated: %+v", change)
		}
	}
}

func TestPlainApplicationWithoutManagementAllocatesNoInstallationDependencies(t *testing.T) {
	resolved := corelessResolvedFixture(t)
	snapshot, _, err := applicationLifecycleSnapshot(resolved, nil)
	if err != nil || len(snapshot.Ancillary) != 0 {
		t.Fatalf("implicit management: %+v %v", snapshot.Ancillary, err)
	}
	if _, err := os.Lstat(resolved.TargetStateRoot); !os.IsNotExist(err) {
		t.Fatal("plain read wrote Target state")
	}
}

func TestOnlyVerifiedAppProjectionReleasesUnknownManagementConsumer(t *testing.T) {
	for _, test := range []struct {
		name       string
		mutate     func(*testing.T, *resolvedApplication, string)
		keepCore   bool
		skipOrigin bool
	}{
		{name: "verified application materialization"},
		{name: "old state without origin", keepCore: true, skipOrigin: true},
		{name: "Core takeover", keepCore: true, mutate: func(t *testing.T, _ *resolvedApplication, root string) {
			t.Setenv("PATH", t.TempDir())
			ctx := testOperatorContext(t.Context())
			_, err := installCore(ctx, strings.NewReader(""), io.Discard, runtimeUpOptions{Yes: true})
			if err == nil {
				t.Fatal("expected unavailable runtime after Core takes ownership")
			}
		}},
		{name: "changed Target binding", keepCore: true, mutate: func(t *testing.T, app *resolvedApplication, _ string) {
			app.Target.UID = mustNewTargetUIDFixture(t)
		}},
		{name: "changed native owner", keepCore: true, mutate: func(t *testing.T, _ *resolvedApplication, root string) {
			path := filepath.Join(root, "runtime.env")
			file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := file.WriteString("\n# changed owner source\n"); err != nil {
				t.Fatal(err)
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "damaged provenance", keepCore: true, mutate: func(t *testing.T, _ *resolvedApplication, root string) {
			if err := os.WriteFile(filepath.Join(root, "topology.json"),
				[]byte(`{"version":1,"ha":false,"application_materialization":{"installation_id":"invalid"}}`), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "Core Identity present", keepCore: true, mutate: func(t *testing.T, app *resolvedApplication, _ string) {
			_, dir, err := identityprovider.CoreIdentityDependency(app.TargetStateRoot, app.Target.Name)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "positive client connection", keepCore: true, mutate: func(t *testing.T, _ *resolvedApplication, _ string) {
			original := activeCoreConnectionProbe
			activeCoreConnectionProbe = func(context.Context, resolvedApplication) (bool, error) { return true, nil }
			t.Cleanup(func() { activeCoreConnectionProbe = original })
		}},
		{name: "tenant with unreadable connections", keepCore: true, mutate: func(t *testing.T, app *resolvedApplication, _ string) {
			app.Target.TenantID = "11111111-1111-4111-8111-111111111111"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			app := readyOwnedInstallationWithoutCoreIdentityFixture(t, "", false)
			root, err := targetRuntimeStateRoot(app.Target)
			if err != nil {
				t.Fatal(err)
			}
			owner, err := coreinstallation.Load(root)
			if err != nil {
				t.Fatal(err)
			}
			if !test.skipOrigin {
				origin := appControlPlaneOrigin{
					InstallationID: owner.ID, TargetBinding: appControlPlaneTargetBinding(app.Target),
					DeploymentID: application.MustNewApplicationID(), ConsentDigest: strings.Repeat("a", 64),
				}
				if err := recordAppControlPlaneOrigin(root, targetRuntimeProjectName(app.Target), origin); err != nil {
					t.Fatal(err)
				}
			}
			if test.mutate != nil {
				test.mutate(t, &app, root)
			}
			storage := application.RuntimeStorageDependencyID(app.Target.Name)
			secrets := managementSecretsDependency(app.Target.Name).ID
			facts := map[string]application.ProviderFact{
				storage: {Target: app.Target.Name, State: application.ProviderRunning, Core: application.CoreRequired, Ancillary: true, OwnerReference: root, Dependencies: []string{}},
				secrets: {Target: app.Target.Name, State: application.ProviderRunning, Core: application.CoreRequired, Ancillary: true, OwnerReference: root, Dependencies: []string{storage}},
			}
			snapshot, preferences, err := applicationLifecycleSnapshot(app, facts)
			if err != nil {
				t.Fatal(err)
			}
			if snapshot.ProtectCoreForConnection != test.keepCore {
				t.Fatalf("Core protection = %t, want %t", snapshot.ProtectCoreForConnection, test.keepCore)
			}
			plan, err := resolveApplicationProviderPlanFromSnapshot(app, snapshot, preferences)
			if err != nil {
				t.Fatal(err)
			}
			if _, kept := plan.Consumers["installation/"+owner.ID]; kept != test.keepCore {
				t.Fatalf("Core consumer present = %t, want %t", kept, test.keepCore)
			}
			if !test.keepCore {
				if !plan.Complete {
					t.Fatalf("verified application projection gave an incomplete retirement plan: %+v", plan.Changes)
				}
				for _, id := range []string{storage, secrets} {
					if !slices.ContainsFunc(plan.Changes, func(change application.ProviderChange) bool {
						return change.InstanceID == id && change.Action == "stop" && len(change.Consumers) == 0
					}) {
						t.Fatalf("last application release did not retire %s: %+v", id, plan.Changes)
					}
				}
			}
		})
	}
}

func TestAppControlPlaneOriginInvalidationDoesNotAllocateFreshCore(t *testing.T) {
	root := filepath.Join(t.TempDir(), "runtime")
	if err := clearAppControlPlaneOrigin(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("origin invalidation allocated fresh Core state: %v", err)
	}
}

type controlPlaneOriginInventory struct {
	bhruntime.RuntimeProvider
	kind         bhruntime.ProviderKind
	owned        map[string][]bhruntime.ProjectResource
	resource     []bhruntime.ProjectResource
	foreign      bhruntime.ProjectResource
	inspectError error
	inspected    []bhruntime.ProjectResource
}

func (runtime *controlPlaneOriginInventory) Kind() bhruntime.ProviderKind {
	return runtime.kind
}

func (runtime *controlPlaneOriginInventory) ListOwnedProjectResources(_ context.Context, project string) ([]bhruntime.ProjectResource, error) {
	return runtime.owned[project], nil
}

func (runtime *controlPlaneOriginInventory) InspectProjectResources(_ context.Context, _ string, expected []bhruntime.ProjectResource) ([]bhruntime.ProjectResource, error) {
	runtime.inspected = expected
	if runtime.foreign.Name != "" && !slices.Contains(expected, runtime.foreign) {
		return nil, nil
	}
	return runtime.resource, runtime.inspectError
}

func TestAppControlPlaneOriginRequiresFreshNativeProjection(t *testing.T) {
	planned := bhruntime.Files{Project: "bh-example-shared", ResourceProject: "baseharbor-example"}
	ports := bhruntime.Ports{Postgres: 15438, OpenBao: 18208}
	identityProject := bhruntime.TargetInstallationProject("example")
	volume := bhruntime.ProjectResource{Kind: "volume", Name: "old-data"}
	unverifiable := errors.New("native ownership could not be verified")
	for _, test := range []struct {
		name      string
		inventory controlPlaneOriginInventory
		ha        bool
		absent    bool
	}{
		{name: "fresh Docker", absent: true},
		{name: "fresh Podman HA", ha: true, absent: true, inventory: controlPlaneOriginInventory{kind: bhruntime.ProviderPodman}},
		{name: "old control-plane data", inventory: controlPlaneOriginInventory{
			owned: map[string][]bhruntime.ProjectResource{planned.Project: {volume}},
		}},
		{name: "old Core Identity data", inventory: controlPlaneOriginInventory{
			owned: map[string][]bhruntime.ProjectResource{identityProject: {volume}},
		}},
		{name: "pre-existing canonical resource", inventory: controlPlaneOriginInventory{
			resource: []bhruntime.ProjectResource{volume},
		}},
		{name: "unverifiable native inventory", inventory: controlPlaneOriginInventory{
			inspectError: unverifiable,
		}},
		{name: "foreign container at the exact Quadlet name", inventory: controlPlaneOriginInventory{
			kind: bhruntime.ProviderPodman, inspectError: unverifiable,
			foreign: bhruntime.ProjectResource{Kind: "container", Name: planned.Project + "-openbao"},
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			targetRoot := t.TempDir()
			root := filepath.Join(targetRoot, "runtime")
			if err := os.Mkdir(root, 0700); err != nil {
				t.Fatal(err)
			}
			plan := planned
			plan.HA = test.ha
			files, err := ensureFreshAppControlPlaneFiles(t.Context(), &test.inventory, root, plan, ports, identityProject)
			if (err == nil) != test.absent || (test.inventory.inspectError != nil && !errors.Is(err, test.inventory.inspectError)) {
				t.Fatalf("canonical projection error = %v, want absence %t and inspection error %v", err, test.absent, test.inventory.inspectError)
			}
			targetEntries, err := os.ReadDir(targetRoot)
			if err != nil || len(targetEntries) != 1 || targetEntries[0].Name() != "runtime" {
				t.Fatalf("preview files remained under Target root: %v, %v", targetEntries, err)
			}
			if !test.absent {
				entries, err := os.ReadDir(root)
				if err != nil || len(entries) != 0 {
					t.Fatalf("rejected native inventory wrote canonical runtime files: %v, %v", entries, err)
				}
				return
			}
			inventory, err := bhruntime.ExistingControlPlaneRuntimeInventory(root, plan.Project)
			if err != nil || inventory.Files != files || files.HA != plan.HA {
				t.Fatalf("canonical projection differs from the preview plan: %v", err)
			}
			for _, resource := range inventory.Resources {
				if !slices.Contains(test.inventory.inspected, resource) {
					t.Fatalf("preview missed canonical resource %s %s", resource.Kind, resource.Name)
				}
			}
		})
	}
}

func TestCorelessSecretsWorkloadStopPreservesSharedPhysicalOpenBao(t *testing.T) {
	resolved := readyOwnedInstallationWithoutCoreIdentityFixture(t, "", false)
	root, err := targetRuntimeStateRoot(resolved.Target)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := coreinstallation.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	origin := appControlPlaneOrigin{
		InstallationID: owner.ID, TargetBinding: appControlPlaneTargetBinding(resolved.Target),
		DeploymentID: application.MustNewApplicationID(), ConsentDigest: strings.Repeat("a", 64),
	}
	if err := recordAppControlPlaneOrigin(root, targetRuntimeProjectName(resolved.Target), origin); err != nil {
		t.Fatal(err)
	}
	active := application.WithWorkloadComponents(application.New("active-secrets-sibling", "dev", false, false, true), "api")
	deploymentRecord := registerTestDeployment(t, resolved.Target, active, t.TempDir(), "baseharbor.yaml")
	if err := application.ReconcileReferenceProviderRegistryAt(resolved.TargetStateRoot, active); err != nil {
		t.Fatal(err)
	}
	registry, err := (capability.RegistryStore{Path: filepath.Join(resolved.TargetStateRoot, "provider-registry.json")}).Load()
	if err != nil {
		t.Fatal(err)
	}
	ids, err := application.RuntimeDependencyRoots(active, registry)
	if err != nil || len(ids) != 1 {
		t.Fatalf("load active sibling OpenBao binding: %v %v", ids, err)
	}
	storage := application.RuntimeStorageDependencyID(resolved.Target.Name)
	physical := managementSecretsDependency(resolved.Target.Name).ID
	broker := application.RuntimeBrokerDependency(resolved.Target.Name, active).ID
	running := int64(1)
	fact := application.ProviderFact{
		Target: resolved.Target.Name, State: application.ProviderRunning,
		Core:        application.CoreRequired,
		Containers:  application.Quantity{Value: &running, Classification: "measured", Source: "canonical native owner fixture"},
		MemoryBytes: application.Quantity{Classification: "unknown"},
	}
	observed := map[string]application.ProviderFact{}
	for id, deps := range map[string][]string{
		ids[0]: {storage}, storage: {}, physical: {storage}, broker: ids,
	} {
		entry := fact
		entry.Dependencies = deps
		entry.Ancillary = id != ids[0]
		if entry.Ancillary {
			entry.OwnerReference = root
		}
		observed[id] = entry
	}

	// Select the plain application, while the other persisted deployment
	// still actually consumes the target's OpenBao and its SQL dependency.
	resolved.Manifest = applicationRuntimeRetirementIntent(resolved.Manifest)
	snapshot, preferences, err := applicationLifecycleSnapshot(resolved, observed)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := resolveApplicationProviderPlanFromSnapshot(resolved, snapshot, preferences)
	if err != nil || !plan.Complete || snapshot.ProtectCoreForConnection {
		t.Fatalf("expected complete app-only retirement plan: %+v %v", plan, err)
	}
	if err := verifyApplicationRuntimeRetirement(resolved, plan, observed); err != nil {
		var failure *machine.Error
		if errors.As(err, &failure) {
			t.Fatalf("verified sibling provider reuse failed for %s (%s)", failure.Resource, failure.CauseCode)
		}
		t.Fatal(err)
	}
	for _, id := range []string{physical, ids[0], storage, broker} {
		if !slices.ContainsFunc(plan.Changes, func(change application.ProviderChange) bool {
			return change.InstanceID == id && change.Action == "reuse" && len(change.Consumers) == 1
		}) {
			t.Fatalf("active sibling did not retain %s: %+v", id, plan.Changes)
		}
	}
	aliasCount := snapshot.Facts[ids[0]].Containers.Value
	physicalCount := snapshot.Facts[physical].Containers.Value
	if aliasCount == nil || *aliasCount != 0 || physicalCount == nil || *physicalCount != running {
		t.Fatal("OpenBao logical offer double-counted the physical runtime")
	}

	// Selecting the final consumer must still plan the physical retirement.
	resolved.Manifest = applicationRuntimeRetirementIntent(active)
	resolved.DeploymentIdentity = deploymentRecord.Identity
	snapshot, preferences, err = applicationLifecycleSnapshot(resolved, observed)
	if err != nil {
		t.Fatal(err)
	}
	last, err := resolveApplicationProviderPlanFromSnapshot(resolved, snapshot, preferences)
	if err != nil || !last.Complete {
		t.Fatalf("expected complete last-consumer retirement: %+v %v", last, err)
	}
	zero := int64(0)
	for _, id := range []string{physical, ids[0], storage, broker} {
		if !slices.ContainsFunc(last.Changes, func(change application.ProviderChange) bool {
			return change.InstanceID == id && change.Action == "stop" && len(change.Consumers) == 0
		}) {
			t.Fatalf("last consumer did not release %s: %+v", id, last.Changes)
		}
		fact := observed[id]
		fact.State = application.ProviderStoppedOwned
		fact.Containers.Value = &zero
		observed[id] = fact
	}
	if err := verifyApplicationRuntimeRetirement(resolved, last, observed); err != nil {
		t.Fatalf("verify measured retirement of the last consumer: %v", err)
	}
}
