package application

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/observability"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// noopRuntimeEmbeds bhruntime.RuntimeProvider and overrides only the methods the
// shared-destroy path calls. It never builds or tears down containers.
type noopRuntimeEmbeds struct {
	bhruntime.RuntimeProvider
}

func (noopRuntimeEmbeds) DestroyProjectRemoveOrphans(context.Context, string, string, string) error {
	return nil
}

// registerSharedPlatformSource goes through the productive RegisterProviderSignals
// path (the owner's 0428-166 collision/owner-guard in provider_registration.go),
// with a real provider-kind and a real shared SharingBoundary, so the regression
// proves the shared-destroy prune against the same registration key a real
// deploy writes - not a registry write that bypasses that guard. owner names the
// canonical registered OwnerApplication (0428-078) this source belongs to; an
// empty owner reproduces a source with no canonical product identity.
func registerSharedPlatformSource(t *testing.T, env string, descriptor capability.IntegrationDescriptor, owner string) {
	t.Helper()
	kind := descriptor.Provider.Kind
	id := string(kind) + ":shared:" + env
	if owner != "" {
		id = id + ":" + owner
	}
	if err := observability.RegisterProviderSignals(observability.ProviderSignalRegistration{
		ID:               id,
		Descriptor:       descriptor,
		Class:            observability.SourcePlatformProvider,
		Scope:            capability.ScopeShared,
		SharingBoundary:  "environment:" + env,
		OwnerApplication: owner,
		Enabled:          map[observability.SignalKind]bool{observability.SignalLogs: true, observability.SignalTraces: true},
		Signals:          map[string]observability.ProviderSignalRuntime{"logs": {Target: "shared"}, "traces": {Target: "shared"}},
	}); err != nil {
		t.Fatalf("register shared platform source env %q provider %q owner %q: %v", env, kind, owner, err)
	}
}

func sharedPlatformCounts(t *testing.T, boundary string) map[string]int {
	t.Helper()
	logs, err := observability.ListLogs(
		capability.ProviderPlacement{Scope: capability.ScopeShared, SharingBoundary: boundary},
		nil, true, true, "",
	)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, s := range logs {
		counts[string(s.Provider)]++
	}
	return counts
}

// TestSharedDestroyRemovesOwnedPlatformSources asserts that DestroyAllSharedBackendsAt
// tears down exactly the platform-scoped observability rows it owns (the one
// environment directory present) for BOTH postgres and valkey, and that a
// following re-registration with a fresh owner succeeds through the productive
// registration path.
func TestSharedDestroyRemovesOwnedPlatformSources(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())

	// "core" owns one postgres + one valkey platform source; "other" owns the
	// same pair under a different boundary. Only "core" is on disk.
	registerSharedPlatformSource(t, "core", capability.PostgreSQLIntegration, "")
	registerSharedPlatformSource(t, "core", capability.ValkeyIntegration, "")
	registerSharedPlatformSource(t, "other", capability.PostgreSQLIntegration, "")
	registerSharedPlatformSource(t, "other", capability.ValkeyIntegration, "")

	before := sharedPlatformCounts(t, "environment:core")
	if before["postgresql"] != 1 || before["valkey"] != 1 {
		t.Fatalf("precondition: expected 1 postgres + 1 valkey under core, got %v", before)
	}

	dataDir := t.TempDir()
	if err := setupSharedBackendDir(t, dataDir, "core"); err != nil {
		t.Fatal(err)
	}

	if err := DestroyAllSharedBackendsAt(context.Background(), noopRuntimeEmbeds{}, dataDir, "orphan"); err != nil {
		t.Fatal(err)
	}

	if after := sharedPlatformCounts(t, "environment:core"); len(after) != 0 {
		t.Fatalf("owned platform sources (both providers) not removed by shared destroy: %#v", after)
	}

	// Re-registration with a fresh owner now succeeds for the same boundary,
	// through the productive RegisterProviderSignals guard.
	registerSharedPlatformSource(t, "core", capability.PostgreSQLIntegration, "")
	registerSharedPlatformSource(t, "core", capability.ValkeyIntegration, "")
	after := sharedPlatformCounts(t, "environment:core")
	if after["postgresql"] != 1 || after["valkey"] != 1 {
		t.Fatalf("re-registration did not recover (stale owner survived): %#v", after)
	}
}

// TestSharedDestroyPreservesForeignPlatformSources is the cross-tenant wipe
// guard: destroying "core" must NOT remove the postgres + valkey platform rows
// owned by a different boundary ("other"). The most dangerous variant; must stay
// green for BOTH providers.
func TestSharedDestroyPreservesForeignPlatformSources(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())

	registerSharedPlatformSource(t, "core", capability.PostgreSQLIntegration, "")
	registerSharedPlatformSource(t, "core", capability.ValkeyIntegration, "")
	registerSharedPlatformSource(t, "other", capability.PostgreSQLIntegration, "")
	registerSharedPlatformSource(t, "other", capability.ValkeyIntegration, "")

	dataDir := t.TempDir()
	if err := setupSharedBackendDir(t, dataDir, "core"); err != nil {
		t.Fatal(err)
	}

	if err := DestroyAllSharedBackendsAt(context.Background(), noopRuntimeEmbeds{}, dataDir, "orphan"); err != nil {
		t.Fatal(err)
	}

	after := sharedPlatformCounts(t, "environment:other")
	if after["postgresql"] != 1 || after["valkey"] != 1 {
		t.Fatalf("foreign platform sources were wiped by shared destroy (cross-tenant, both providers): %#v", after)
	}
}

func TestSharedDestroyKeepsEnvironmentForRegistryPruneRetry(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", stateDir)
	registerSharedPlatformSource(t, "core", capability.PostgreSQLIntegration, "")
	registerSharedPlatformSource(t, "core", capability.ValkeyIntegration, "")

	dataDir := t.TempDir()
	if err := setupSharedBackendDir(t, dataDir, "core"); err != nil {
		t.Fatal(err)
	}
	// Let the PostgreSQL prune succeed, then inject a Valkey failure. This is
	// the partial-progress case that used to lose the environment identity.
	valkeyFailure := errors.New("injected valkey prune failure")
	prune := func(provider capability.ProviderKind, class observability.SourceClass, scope capability.ProviderScope, boundary string, keepIDs map[string]struct{}) error {
		if provider == capability.ProviderValkey {
			return valkeyFailure
		}
		return observability.PrunePlatformSourcesAtBoundary(provider, class, scope, boundary, keepIDs)
	}
	if err := destroyAllSharedBackendsAt(context.Background(), noopRuntimeEmbeds{}, dataDir, "orphan", prune); !errors.Is(err, valkeyFailure) {
		t.Fatalf("expected injected Valkey prune failure, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "providers", "shared-backends", "core")); err != nil {
		t.Fatalf("environment identity removed after partial registry prune: %v", err)
	}
	if after := sharedPlatformCounts(t, "environment:core"); len(after) != 1 || after["valkey"] != 1 {
		t.Fatalf("expected successful PostgreSQL prune and retained Valkey source before retry, got %#v", after)
	}
	if err := DestroyAllSharedBackendsAt(context.Background(), noopRuntimeEmbeds{}, dataDir, "orphan"); err != nil {
		t.Fatalf("retry after registry recovery: %v", err)
	}
	if after := sharedPlatformCounts(t, "environment:core"); len(after) != 0 {
		t.Fatalf("retry left owned sources behind: %#v", after)
	}
}

// TestSharedDestroyPrunesOnlyRegisteredProductSources is the owner-isolation
// regression for card 0428-194: destroying product A on environment:core must
// remove exactly A's non-kept PostgreSQL and Valkey platform sources, keep A's
// explicitly kept IDs, and leave product B's equivalent sources on the exact
// same boundary untouched. It also proves that a source with no canonical
// OwnerApplication is never a prune target in per-product mode.
func TestSharedDestroyPrunesOnlyRegisteredProductSources(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())

	// Product A and product B each own a PostgreSQL + Valkey platform source on
	// the same environment:core boundary, plus A owns an explicitly kept source.
	registerSharedPlatformSource(t, "core", capability.PostgreSQLIntegration, "product-a")
	registerSharedPlatformSource(t, "core", capability.ValkeyIntegration, "product-a")
	registerSharedPlatformSource(t, "core", capability.PostgreSQLIntegration, "product-b")
	registerSharedPlatformSource(t, "core", capability.ValkeyIntegration, "product-b")
	keptID := string(capability.ProviderPostgreSQL) + ":shared:core:product-a:kept"
	if err := observability.RegisterProviderSignals(observability.ProviderSignalRegistration{
		ID:               keptID,
		Descriptor:       capability.PostgreSQLIntegration,
		Class:            observability.SourcePlatformProvider,
		Scope:            capability.ScopeShared,
		SharingBoundary:  "environment:core",
		OwnerApplication: "product-a",
		Enabled:          map[observability.SignalKind]bool{observability.SignalLogs: true},
		Signals:          map[string]observability.ProviderSignalRuntime{"logs": {Target: "shared"}},
	}); err != nil {
		t.Fatalf("register kept source: %v", err)
	}

	dataDir, namespace, app := sharedReleaseIdentityFixture(t, "product-a")
	keepIDs := map[string]struct{}{keptID: {}}
	if err := releaseSharedBackendApplication(context.Background(), noopRuntimeEmbeds{}, dataDir, namespace, app, keepIDs); err != nil {
		t.Fatalf("release product-a: %v", err)
	}
	boundary := "environment:core"

	logs, err := observability.ListLogs(
		capability.ProviderPlacement{Scope: capability.ScopeShared, SharingBoundary: boundary},
		nil, true, true, "",
	)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, s := range logs {
		ids[s.ID] = true
	}
	// Product A's non-kept PostgreSQL and Valkey sources are removed.
	if ids["postgresql:shared:core:product-a"] {
		t.Fatalf("product-a unkept PostgreSQL source survived release: %#v", ids)
	}
	if ids["valkey:shared:core:product-a"] {
		t.Fatalf("product-a unkept Valkey source survived release: %#v", ids)
	}
	// Product B's equivalent sources on the same boundary are untouched.
	if !ids["postgresql:shared:core:product-b"] || !ids["valkey:shared:core:product-b"] {
		t.Fatalf("product-b same-boundary sources were wiped: %#v", ids)
	}
	// The explicitly kept ID survives within the owner scope.
	if !ids[keptID] {
		t.Fatalf("explicitly kept ID was pruned: %#v", ids)
	}
}

// TestSharedReleaseMissingOwnerFailsClosed proves that a source with no
// canonical OwnerApplication is never a prune target in per-product mode: the
// owner-scoped prune leaves it intact rather than treating the missing owner as
// an all-owner wildcard.
func TestSharedReleaseMissingOwnerFailsClosed(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())

	registerSharedPlatformSource(t, "core", capability.PostgreSQLIntegration, "")
	registerSharedPlatformSource(t, "core", capability.ValkeyIntegration, "")

	boundary := "environment:core"
	for _, descriptor := range []capability.IntegrationDescriptor{capability.PostgreSQLIntegration, capability.ValkeyIntegration} {
		if err := observability.PruneOwnedPlatformSources(descriptor.Provider.Kind, observability.SourcePlatformProvider, capability.ScopeShared, boundary, "product-a", nil); err != nil {
			t.Fatalf("prune product-a %s: %v", descriptor.Provider.Kind, err)
		}
	}

	after := sharedPlatformCounts(t, boundary)
	if after["postgresql"] != 1 || after["valkey"] != 1 {
		t.Fatalf("unattributed sources were pruned in per-product mode: %#v", after)
	}
}

func sharedReleaseIdentityFixture(t *testing.T, recordedOwner string) (string, string, Manifest) {
	t.Helper()
	t.Setenv(ProviderScopeEnv(capability.ProviderPostgreSQL), "shared")
	t.Setenv(ProviderScopeEnv(capability.ProviderValkey), "shared")
	dataDir := t.TempDir()
	const namespace = "test"
	app := New("product-a", "core", true, true, false)
	if err := ReconcileReferenceProviderRegistryAt(dataDir, app); err != nil {
		t.Fatal(err)
	}
	shared := SharedBackendFilesAt(dataDir, namespace, app.Environment)
	if err := os.MkdirAll(shared.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	state := sharedBackendState{
		Version:     sharedBackendStateVersion,
		Environment: app.Environment,
		Applications: map[string]sharedBackendAppState{
			sharedBackendApplicationKey(app): {Application: recordedOwner, Environment: app.Environment},
		},
	}
	if err := writeSharedBackendState(shared.State, state); err != nil {
		t.Fatal(err)
	}
	return dataDir, namespace, app
}

func TestSharedDestroyRejectsUnprovenProductIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, owner string
		duplicate   bool
	}{
		{name: "missing"},
		{name: "foreign", owner: "product-b"},
		{name: "ambiguous", owner: "product-a", duplicate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
			registerSharedPlatformSource(t, "core", capability.PostgreSQLIntegration, "product-a")
			registerSharedPlatformSource(t, "core", capability.ValkeyIntegration, "product-a")
			dataDir, namespace, app := sharedReleaseIdentityFixture(t, tc.owner)
			if tc.duplicate {
				shared := SharedBackendFilesAt(dataDir, namespace, app.Environment)
				state, err := loadSharedBackendState(shared.State, app.Environment)
				if err != nil {
					t.Fatal(err)
				}
				state.Applications["duplicate"] = state.Applications[sharedBackendApplicationKey(app)]
				if err := writeSharedBackendState(shared.State, state); err != nil {
					t.Fatal(err)
				}
			}
			if err := ReleaseSharedBackendApplication(context.Background(), noopRuntimeEmbeds{}, dataDir, namespace, app); err == nil {
				t.Fatal("destroy accepted an unproven consumer identity")
			}
			if after := sharedPlatformCounts(t, "environment:core"); after["postgresql"] != 1 || after["valkey"] != 1 {
				t.Fatalf("unproven consumer changed registry: %#v", after)
			}
		})
	}
}

// setupSharedBackendDir writes one environment directory (with state.json +
// compose.yaml) so DestroyAllSharedBackendsAt processes it.
func setupSharedBackendDir(t *testing.T, dataDir, environment string) error {
	t.Helper()
	root := filepath.Join(filepath.Clean(dataDir), "providers", "shared-backends")
	dir := filepath.Join(root, environment)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte("{}"), 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services: {}\n"), 0o600); err != nil {
		return err
	}
	return nil
}
