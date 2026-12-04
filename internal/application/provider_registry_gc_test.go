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
}

func (f *gcFakeInventory) targetDeploymentIDs(target string) ([]deployment.DeploymentRecord, error) {
	f.reads++
	return f.records, f.err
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
	registry.Bindings = append(registry.Bindings, newTestBinding(m, shared.ID))

	collectDanglingBindings(&registry)

	if inv.reads == 0 {
		t.Fatal("deployment inventory was not consulted")
	}
	if len(registry.Bindings) != 0 {
		t.Fatalf("empty successful inventory must collect the binding whose deployment is absent: %#v", registry.Bindings)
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
	registry.Bindings = append(registry.Bindings, newTestBinding(m, shared.ID))

	collectDanglingBindings(&registry)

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
	registry.Bindings = append(registry.Bindings, newTestBinding(m, shared.ID))

	collectDanglingBindings(&registry)

	if len(registry.Bindings) != 1 {
		t.Fatalf("a binding whose deployment still exists must be retained: %#v", registry.Bindings)
	}
}

// TestReconcileGarbageCollectsDanglingBindings verifies that the reconcile seam
// drops provider bindings that describe a deployment which no longer exists, in
// one pass, without any lifecycle event. The garbage-collection seam has two
// rules: a binding whose provider instance is gone (an interrupted destroy that
// never reconciled again) is dropped as a phantom reference, and a binding whose
// instance still exists but whose deployment identity has no record on the
// Target is dropped as residue from an interrupted destroy. This test drives the
// seam directly for the instance-gone rule and the live-app retention rule,
// which are the paths a pure unit test can exercise without a seeded Target.
//
// This regression lives in internal/application/provider_registry_test.go
// (owned by the same PR); this file adds only the empty-versus-unavailable
// inventory cases that the shared test file defers to the #1901 writer.
