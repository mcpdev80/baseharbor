package application

import (
	"errors"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/deployment"
)

// gcFakeInventory is a test deployment inventory that records how many times it
// was consulted and returns a caller-supplied result. It lets a test drive the
// two inventory outcomes the binding garbage collection must distinguish: a
// successful empty inventory (deployment absent) and a lookup failure (Target
// unavailable).
type gcFakeInventory struct {
	records []deployment.DeploymentRecord
	err     error
	reads   int
	targets []string
}

func (f *gcFakeInventory) targetDeploymentIDs(target string) ([]deployment.DeploymentRecord, error) {
	f.reads++
	f.targets = append(f.targets, target)
	return f.records, f.err
}

func gcTargetRoot(t *testing.T, name string) string {
	t.Helper()
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	root, err := deployment.TargetStateRoot(name)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// withFakeInventory installs a test deployment inventory for the duration of a
// test and restores the production inventory afterwards. It must be paired with
// a deferred restore so other tests in the package never observe the fake.
func withFakeInventory(t *testing.T, inv *gcFakeInventory) {
	t.Helper()
	prev := inventory
	inventory = inv
	t.Cleanup(func() { inventory = prev })
}

func newTestBinding(m Manifest, instanceID string) capability.ProviderBinding {
	return capability.ProviderBinding{
		ApplicationID:      m.ApplicationID,
		Resource:           capability.Resource{Application: m.Name, Kind: capability.SQL, Name: "default", Provider: capability.ProviderPostgreSQL},
		Environment:        "dev",
		ProviderInstanceID: instanceID,
	}
}

// TestDanglingGCEmptyInventoryRemovesBinding verifies the core acceptance case:
// a successful empty deployment inventory proves the Target carries no
// deployment, so a binding whose provider instance still exists but whose
// deployment is absent is dangling and is collected in the same pass.
func TestDanglingGCEmptyInventoryRemovesBinding(t *testing.T) {
	targetRoot := gcTargetRoot(t, "default")
	m := New("demo", "dev", true, false, false)
	inv := &gcFakeInventory{records: nil, err: nil}
	withFakeInventory(t, inv)

	registry := capability.NewRegistry()
	shared := capability.ProviderInstance{
		ID:               sharedProviderInstanceID(capability.ProviderPostgreSQL, "environment:dev"),
		Provider:         capability.Provider{Kind: capability.ProviderPostgreSQL, Capabilities: []capability.Kind{capability.SQL}},
		Scope:            capability.ScopeShared,
		SharingBoundary:  "environment:dev",
		Ownership:        capability.OwnershipBaseHarbor,
		ProviderID:       "baseharbor/postgresql",
		ProviderVersion:  "0.1.0",
		ProviderProtocol: capability.ProviderProtocolV1,
	}
	if err := registry.Register(shared); err != nil {
		t.Fatal(err)
	}
	registry.Bindings = append(registry.Bindings,
		newTestBinding(m, shared.ID),
		newTestBinding(m, "postgresql/shared/missing-instance"),
	)

	collectDanglingBindingsAt(&registry, targetRoot)

	if inv.reads == 0 {
		t.Fatal("deployment inventory was not consulted")
	}
	if len(registry.Bindings) != 0 {
		t.Fatalf("empty successful inventory and missing-instance GC must remove dangling bindings: %#v", registry.Bindings)
	}
	// GC is binding-only: a successful empty inventory never prunes a live
	// provider instance.
	if len(registry.Instances) != 1 {
		t.Fatalf("GC must not prune the still-existing provider instance: %#v", registry.Instances)
	}
}

// TestDanglingGCUnavailableInventoryPreservesBinding verifies that a lookup
// failure (an unavailable Target) never drops a binding that still names a live
// instance. The inventory lookup error is distinct from an empty inventory and
// must fail closed: the binding is retained.
func TestDanglingGCUnavailableInventoryPreservesBinding(t *testing.T) {
	targetRoot := gcTargetRoot(t, "default")
	m := New("demo", "dev", true, false, false)
	inv := &gcFakeInventory{records: nil, err: errors.New("target unreachable")}
	withFakeInventory(t, inv)

	registry := capability.NewRegistry()
	shared := capability.ProviderInstance{
		ID:               sharedProviderInstanceID(capability.ProviderPostgreSQL, "environment:dev"),
		Provider:         capability.Provider{Kind: capability.ProviderPostgreSQL, Capabilities: []capability.Kind{capability.SQL}},
		Scope:            capability.ScopeShared,
		SharingBoundary:  "environment:dev",
		Ownership:        capability.OwnershipBaseHarbor,
		ProviderID:       "baseharbor/postgresql",
		ProviderVersion:  "0.1.0",
		ProviderProtocol: capability.ProviderProtocolV1,
	}
	if err := registry.Register(shared); err != nil {
		t.Fatal(err)
	}
	registry.Bindings = append(registry.Bindings,
		newTestBinding(m, shared.ID),
		newTestBinding(m, "postgresql/shared/missing-instance"),
	)

	collectDanglingBindingsAt(&registry, targetRoot)

	if inv.reads == 0 {
		t.Fatal("deployment inventory was not consulted")
	}
	if len(registry.Bindings) != 1 {
		t.Fatalf("lookup failure must preserve the binding whose instance still exists: %#v", registry.Bindings)
	}
}

// TestDanglingGCInventoryPresentKeepsBinding verifies that a successful inventory
// that names the binding's deployment identity keeps that binding live.
func TestDanglingGCInventoryPresentKeepsBinding(t *testing.T) {
	targetRoot := gcTargetRoot(t, "default")
	m := New("demo", "dev", true, false, false)
	inv := &gcFakeInventory{records: []deployment.DeploymentRecord{
		{Identity: deployment.DeploymentIdentity{ApplicationID: m.ApplicationID, Environment: "dev"}},
	}}
	withFakeInventory(t, inv)

	registry := capability.NewRegistry()
	shared := capability.ProviderInstance{
		ID:               sharedProviderInstanceID(capability.ProviderPostgreSQL, "environment:dev"),
		Provider:         capability.Provider{Kind: capability.ProviderPostgreSQL, Capabilities: []capability.Kind{capability.SQL}},
		Scope:            capability.ScopeShared,
		SharingBoundary:  "environment:dev",
		Ownership:        capability.OwnershipBaseHarbor,
		ProviderID:       "baseharbor/postgresql",
		ProviderVersion:  "0.1.0",
		ProviderProtocol: capability.ProviderProtocolV1,
	}
	if err := registry.Register(shared); err != nil {
		t.Fatal(err)
	}
	scoped := newTestBinding(m, shared.ID)
	wrongEnvironment := scoped
	wrongEnvironment.Environment = "staging"
	registry.Bindings = append(registry.Bindings, scoped, wrongEnvironment)
	legacyResource := capability.Resource{Application: m.Name, Kind: capability.SQL, Name: "legacy", Provider: capability.ProviderPostgreSQL}
	if err := registry.Bind(legacyResource, m.ApplicationID, shared.ID); err != nil {
		t.Fatal(err)
	}
	legacy := registry.Bindings[len(registry.Bindings)-1]
	removed := New("removed", "dev", true, false, false)
	legacyResource.Application = removed.Name
	if err := registry.Bind(legacyResource, removed.ApplicationID, shared.ID); err != nil {
		t.Fatal(err)
	}

	collectDanglingBindingsAt(&registry, targetRoot)

	if len(registry.Bindings) != 2 || registry.Bindings[0] != scoped || registry.Bindings[1] != legacy {
		t.Fatalf("expected the exact dev binding and the live legacy binding, got %#v", registry.Bindings)
	}
}

// TestDanglingGCNoncanonicalRootFailsClosed ensures temporary and global
// registries never inherit an assumed Target. Missing-instance cleanup still
// applies, while a live instance binding is preserved without an inventory read.
func TestDanglingGCNoncanonicalRootFailsClosed(t *testing.T) {
	gcTargetRoot(t, "staging")
	inv := &gcFakeInventory{}
	withFakeInventory(t, inv)
	m := New("demo", "dev", true, false, false)
	shared := capability.ProviderInstance{
		ID:               sharedProviderInstanceID(capability.ProviderPostgreSQL, "environment:dev"),
		Provider:         capability.Provider{Kind: capability.ProviderPostgreSQL, Capabilities: []capability.Kind{capability.SQL}},
		Scope:            capability.ScopeShared,
		SharingBoundary:  "environment:dev",
		Ownership:        capability.OwnershipBaseHarbor,
		ProviderID:       "baseharbor/postgresql",
		ProviderVersion:  "0.1.0",
		ProviderProtocol: capability.ProviderProtocolV1,
	}
	registry := capability.NewRegistry()
	if err := registry.Register(shared); err != nil {
		t.Fatal(err)
	}
	registry.Bindings = append(registry.Bindings,
		newTestBinding(m, shared.ID),
		newTestBinding(m, "postgresql/shared/missing-instance"),
	)

	collectDanglingBindingsAt(&registry, t.TempDir())

	if inv.reads != 0 {
		t.Fatalf("noncanonical root must not query a guessed Target, got %#v", inv.targets)
	}
	if len(registry.Bindings) != 1 || registry.Bindings[0].ProviderInstanceID != shared.ID {
		t.Fatalf("noncanonical root must retain the live instance and remove the phantom binding: %#v", registry.Bindings)
	}
}

// TestReconcileUsesRegistryTargetForDeploymentInventory exercises the public
// Target-scoped reconcile route and proves it queries the exact non-default
// Target encoded by the canonical state root.
func TestReconcileUsesRegistryTargetForDeploymentInventory(t *testing.T) {
	targetRoot := gcTargetRoot(t, "staging")
	inv := &gcFakeInventory{}
	withFakeInventory(t, inv)
	m := New("demo", "dev", true, false, false)
	if err := ReconcileReferenceProviderRegistryAt(targetRoot, m); err != nil {
		t.Fatalf("ReconcileReferenceProviderRegistryAt(%q): %v", targetRoot, err)
	}
	if inv.reads != 1 || len(inv.targets) != 1 || inv.targets[0] != "staging" {
		t.Fatalf("Target inventory scope = %#v (reads %d), want exactly staging", inv.targets, inv.reads)
	}
}

func TestReconcileGarbageCollectsDanglingBindings(t *testing.T) {
	m := New("demo", "dev", true, false, false)
	shared := capability.ProviderInstance{
		ID:               sharedProviderInstanceID(capability.ProviderPostgreSQL, "environment:production"),
		Provider:         capability.Provider{Kind: capability.ProviderPostgreSQL, Capabilities: []capability.Kind{capability.SQL}},
		Scope:            capability.ScopeShared,
		SharingBoundary:  "environment:production",
		Ownership:        capability.OwnershipBaseHarbor,
		ProviderID:       "baseharbor/postgresql",
		ProviderVersion:  "0.1.0",
		ProviderProtocol: capability.ProviderProtocolV1,
	}
	// A live binding for this manifest against the live shared instance.
	live := capability.NewRegistry()
	if err := live.Register(shared); err != nil {
		t.Fatal(err)
	}
	if err := live.Bind(
		capability.Resource{Application: m.Name, Kind: capability.SQL, Name: "default", Provider: capability.ProviderPostgreSQL},
		m.ApplicationID, shared.ID,
	); err != nil {
		t.Fatal(err)
	}
	// With no Target identity, the live provider instance is enough to retain
	// its binding.
	collectDanglingBindings(&live)
	if len(live.Bindings) != 1 {
		t.Fatalf("live binding unexpectedly dropped: %#v", live.Bindings)
	}
	if live.Bindings[0].ProviderInstanceID != shared.ID {
		t.Fatalf("live binding identity changed during garbage collection: %#v", live.Bindings[0])
	}

	// A binding whose provider instance was pruned in an interrupted destroy
	// references a ghost instance that no longer exists and can be dropped
	// without a Target inventory.
	phantom := capability.NewRegistry()
	phantom.Bindings = append(phantom.Bindings, capability.ProviderBinding{
		ApplicationID:      m.ApplicationID,
		Resource:           capability.Resource{Application: m.Name, Kind: capability.SQL, Name: "default", Provider: capability.ProviderPostgreSQL},
		Environment:        "dev",
		ProviderInstanceID: "postgresql/shared/ghost",
	})
	collectDanglingBindings(&phantom)
	if len(phantom.Bindings) != 0 {
		t.Fatalf("phantom-instance binding was not garbage collected: %#v", phantom.Bindings)
	}
}
