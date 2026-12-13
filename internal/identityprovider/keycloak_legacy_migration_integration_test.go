package identityprovider

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/observability"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// TestRegisterKeycloakSignalsPreservesLegacySourceForOwner is the end-to-end
// production-path test card 0428-168 review P1/P4 demands: a legacy appA
// "keycloak-metrics" source of record, a DIFFERENT Keycloak project/appB
// registering through the real registerKeycloakSignals path, with appB's
// metrics both ENABLED and DISABLED, and in both cases appA's source stays
// observable - asserted BEFORE and AFTER the migration - under its derived
// identity with its own owner verbatim, and remains removable by that
// identity.
func TestRegisterKeycloakSignalsPreservesLegacySourceForOwner(t *testing.T) {
	for _, appBMetricsEnabled := range []bool{true, false} {
		name := "appB-metrics-enabled"
		if !appBMetricsEnabled {
			name = "appB-metrics-disabled"
		}
		t.Run(name, func(t *testing.T) {
			dir := keycloakTestDataDir(t)
			t.Setenv("BASEHARBOR_STATE_DIR", dir)
			// The Keycloak placement is app-scoped so the source identities
			// carry their project grammar (the listing contract resolves the
			// environment from the source's own data, route 2).
			t.Setenv(application.ProviderScopeEnv(capability.ProviderKeycloak), string(capability.ScopeApplication))

			// 1. appA's legacy source of record, written exactly as appA's
			// registerKeycloakSignals did BEFORE the ID scoping: the unscoped
			// literal the old runtime wrote under appA's placement. appA
			// deployed before the scoping, so it left its placement state
			// directory, which the migration's owner->project map reads.
			appA := keycloakSignalTestApp(t, "alpha", true)
			writeKeycloakStateDirs(t, dir, appA)
			if err := observability.Update(observability.MetricsSource{
				ID:               observability.LegacyKeycloakMetricsID,
				Provider:         capability.ProviderKeycloak,
				Class:            observability.SourceApplicationProvider,
				Scope:            capability.ScopeApplication,
				OwnerApplication: appA.Name,
				Network:          "baseharbor-alpha-dev",
				Target:           "keycloak:9000",
				Path:             "/metrics",
				Scheme:           "http",
			}); err != nil {
				t.Fatalf("write legacy keycloak source of record: %v", err)
			}
			// P4: the source EXISTS in the registry before anything else runs,
			// yet is NOT listable for its owner under the unscoped literal -
			// the route-2 environment filter fails closed on a project-less
			// ID. That is the corpse the migration makes observable.
			if ok, err := observability.RegistryHasSignal(observability.LegacyKeycloakMetricsID, capability.ProviderKeycloak, observability.SignalMetrics); err != nil {
				t.Fatal(err)
			} else if !ok {
				t.Fatal("legacy source not present after its own write")
			}
			preList, err := observability.ListMetrics(appScopedPlacement(), []string{appA.Name}, true, true, appA.Environment)
			if err != nil {
				t.Fatalf("pre-migration ListMetrics: %v", err)
			}
			for _, source := range preList {
				if source.ID == observability.LegacyKeycloakMetricsID {
					t.Fatal("pre-migration witness broken: the unscoped literal must not be listable (route 2 fails closed)")
				}
			}

			// 2. The NEW production path runs for a DIFFERENT Keycloak project
			// (appB, application "bravo"). appB's registration must neither
			// drop nor overwrite appA's source of record.
			appB := keycloakSignalTestApp(t, "bravo", appBMetricsEnabled)
			bravoProject := bhruntime.ApplicationProjectName("target", appB.Name+"-identity", appB.Environment)
			rB := &localKeycloakRealization{
				app:                  appB,
				namespace:            "target",
				dataDir:              dir,
				files:                KeycloakFiles{Project: bravoProject, ConsumerNetwork: "baseharbor-bravo-dev"},
				ownershipAnchor:      observability.CanonicalRuntimeProjectName("", appB.Name, appB.Environment),
				ownershipNamespace:   "",
				ownershipEnvironment: appB.Environment,
			}
			if err := rB.registerKeycloakSignals(); err != nil {
				t.Fatalf("register new keycloak signals for appB: %v", err)
			}

			// 3. The legacy literal is gone (re-booked); appA's source stands
			// under its derived identity - its own canonical application
			// project with the legacy signal name - owner verbatim, disjoint
			// from appB's registration identity.
			migratedID := "keycloak:" + bhruntime.ApplicationProjectName("target", appA.Name, appA.Environment) + ":" + observability.LegacyKeycloakMetricsID
			if ok, err := observability.RegistryHasSignal(observability.LegacyKeycloakMetricsID, capability.ProviderKeycloak, observability.SignalMetrics); err != nil {
				t.Fatal(err)
			} else if ok {
				t.Fatal("legacy literal still present after the production path -> not migrated")
			}
			if ok, err := observability.RegistryHasSource(migratedID, capability.ProviderKeycloak, observability.SignalMetrics, appA.Name); err != nil {
				t.Fatal(err)
			} else if !ok {
				t.Fatalf("appA's migrated source vanished or lost its owner: %q", migratedID)
			}
			if appBMetricsEnabled {
				// appB's registration stands beside appA's migrated entry,
				// distinct identities.
				newID := keycloakMetricsSignalID(bravoProject, "target")
				if newID == migratedID {
					t.Fatalf("appA's migrated identity %q collapses onto appB's registration", newID)
				}
				if ok, err := observability.RegistryHasSignal(newID, capability.ProviderKeycloak, observability.SignalMetrics); err != nil {
					t.Fatal(err)
				} else if !ok {
					t.Fatalf("appB's scoping-ID source %q not present", newID)
				}
			}

			// 4. appA's source is observable for its owner through the list
			// contract - the derived identity resolves an environment from its
			// own data (route 2), which the unscoped literal never could.
			list, err := observability.ListMetrics(appScopedPlacement(), []string{appA.Name, appB.Name}, true, true, appB.Environment)
			if err != nil {
				t.Fatalf("ListMetrics for the registering app: %v", err)
			}
			found := false
			for _, source := range list {
				if source.ID == migratedID && source.Provider == capability.ProviderKeycloak && source.OwnerApplication == appA.Name {
					found = true
				}
			}
			if !found {
				t.Fatalf("the migrated keycloak source %q (owner appA verbatim) not visible through ListMetrics: %#v", migratedID, list)
			}
			if err := observability.Remove(migratedID); err != nil {
				t.Fatalf("Remove(appA identity %q): %v", migratedID, err)
			}
			if ok, err := observability.RegistryHasSignal(migratedID, capability.ProviderKeycloak, observability.SignalMetrics); err != nil {
				t.Fatal(err)
			} else if ok {
				t.Fatal("appA's source still present after removing its project identity")
			}
		})
	}
}

func appScopedPlacement() capability.ProviderPlacement {
	return capability.ProviderPlacement{Scope: capability.ScopeApplication}
}

// writeKeycloakStateDirs creates the on-disk placement state (providers/
// keycloak/applications/<name>/<environment>) a deployed application
// placement leaves behind, so ListKeycloakOwnerProjects resolves the owner's
// canonical project.
func writeKeycloakStateDirs(t *testing.T, dir string, app application.Manifest) {
	t.Helper()
	state := filepath.Join(dir, "providers", "keycloak", "applications", app.Name, app.Environment)
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatalf("state dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(state, "compose.yaml"), []byte("version: '3'\n"), 0o600); err != nil {
		t.Fatalf("compose: %v", err)
	}
}

// keycloakTestDataDir is a shared per-run temp dir for the realization state
// and the observability registry, so the legacy write, the migration and the
// listing all address ONE state root.
func keycloakTestDataDir(t *testing.T) string {
	t.Helper()
	if dir := keycloakTestDataDirCache[t.Name()]; dir != "" {
		return dir
	}
	dir := t.TempDir()
	keycloakTestDataDirCache[t.Name()] = dir
	return dir
}

var keycloakTestDataDirCache = map[string]string{}

// TestRegisterKeycloakSignalsSecondRegistrationIsNoMutationOnFirst proves P2
// end-to-end on the production path: after appA's legacy record has been
// migrated and appB registered, a SECOND registration by the same appB leaves
// the registry file byte-identical (no rewrite, no second copy of anything).
func TestRegisterKeycloakSignalsSecondRegistrationIsNoMutationOnFirst(t *testing.T) {
	dir := keycloakTestDataDir(t)
	t.Setenv("BASEHARBOR_STATE_DIR", dir)
	t.Setenv(application.ProviderScopeEnv(capability.ProviderKeycloak), string(capability.ScopeApplication))
	appA := keycloakSignalTestApp(t, "alpha", true)
	writeKeycloakStateDirs(t, dir, appA)
	if err := observability.Update(observability.MetricsSource{
		ID:               observability.LegacyKeycloakMetricsID,
		Provider:         capability.ProviderKeycloak,
		Class:            observability.SourceApplicationProvider,
		Scope:            capability.ScopeApplication,
		OwnerApplication: appA.Name,
		Network:          "baseharbor-alpha-dev",
		Target:           "keycloak:9000",
		Path:             "/metrics",
		Scheme:           "http",
	}); err != nil {
		t.Fatalf("write legacy source: %v", err)
	}
	appB := keycloakSignalTestApp(t, "bravo", true)
	bravoProject := bhruntime.ApplicationProjectName("target", appB.Name+"-identity", appB.Environment)
	rB := &localKeycloakRealization{
		app:                  appB,
		namespace:            "target",
		dataDir:              dir,
		files:                KeycloakFiles{Project: bravoProject, ConsumerNetwork: "baseharbor-bravo-dev"},
		ownershipAnchor:      observability.CanonicalRuntimeProjectName("", appB.Name, appB.Environment),
		ownershipNamespace:   "",
		ownershipEnvironment: appB.Environment,
	}
	if err := rB.registerKeycloakSignals(); err != nil {
		t.Fatalf("first registration: %v", err)
	}
	path := filepath.Join(dir, "observability", "signals.json")
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read registry: %v", err)
	}
	if err := rB.registerKeycloakSignals(); err != nil {
		t.Fatalf("second registration: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read registry after second registration: %v", err)
	}
	if string(first) != string(after) {
		t.Fatalf("an idempotent re-registration rewrote the registry:\nfirst=%s\nafter=%s", first, after)
	}
}

// TestRegisterKeycloakSignalsAbortsOnPartialOwnerStateScan closes the r2
// review blocker: when the Target's Keycloak owner-state scan PARTIALLY fails
// — an application directory that cannot be read, or one that carries no
// environment entry — registration must return an error BEFORE the registry
// mutation, leaving the legacy record and all registry bytes untouched. A
// foreign owner's record may never be re-booked under the caller's project by
// guesswork: that identity's grammar lacks the owner anchor, so the record
// would fail closed in listing and be unobservable again.
func TestRegisterKeycloakSignalsAbortsOnPartialOwnerStateScan(t *testing.T) {
	for _, mode := range []string{"unreadable-owner-dir", "owner-dir-without-environment"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("BASEHARBOR_STATE_DIR", dir)
			t.Setenv(application.ProviderScopeEnv(capability.ProviderKeycloak), string(capability.ScopeApplication))
			appA := keycloakSignalTestApp(t, "alpha", true)
			writeKeycloakStateDirs(t, dir, appA)
			if err := observability.Update(observability.MetricsSource{
				ID:               observability.LegacyKeycloakMetricsID,
				Provider:         capability.ProviderKeycloak,
				Class:            observability.SourceApplicationProvider,
				Scope:            capability.ScopeApplication,
				OwnerApplication: appA.Name,
				Network:          "baseharbor-alpha-dev",
				Target:           "keycloak:9000",
				Path:             "/metrics",
				Scheme:           "http",
			}); err != nil {
				t.Fatalf("write legacy source: %v", err)
			}
			// A second owner's application directory makes the scan PARTIAL.
			foreign := filepath.Join(dir, "providers", "keycloak", "applications", "charlie")
			var before []byte
			switch mode {
			case "unreadable-owner-dir":
				if err := os.MkdirAll(foreign, 0o000); err != nil {
					t.Fatalf("unreadable owner dir: %v", err)
				}
				if _, err := os.ReadDir(foreign); err == nil {
					t.Skip("the current user may read 0o000 directories (root): no deterministic unreadable seam")
				}
			case "owner-dir-without-environment":
				if err := os.MkdirAll(foreign, 0o700); err != nil {
					t.Fatalf("empty owner dir: %v", err)
				}
			}
			t.Cleanup(func() { _ = os.Chmod(foreign, 0o700) })

			appB := keycloakSignalTestApp(t, "bravo", true)
			bravoProject := bhruntime.ApplicationProjectName("target", appB.Name+"-identity", appB.Environment)
			rB := &localKeycloakRealization{
				app:                  appB,
				namespace:            "target",
				dataDir:              dir,
				files:                KeycloakFiles{Project: bravoProject, ConsumerNetwork: "baseharbor-bravo-dev"},
				ownershipAnchor:      observability.CanonicalRuntimeProjectName("", appB.Name, appB.Environment),
				ownershipNamespace:   "",
				ownershipEnvironment: appB.Environment,
			}
			path := filepath.Join(dir, "observability", "signals.json")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read registry before: %v", err)
			}
			if err := rB.registerKeycloakSignals(); err == nil {
				t.Fatal("a partial owner-state scan must abort registration, not guess")
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read registry after: %v", err)
			}
			if string(before) != string(after) {
				t.Fatalf("the aborted registration changed registry bytes:\nbefore=%s\nafter =%s", before, after)
			}
			if ok, err := observability.RegistryHasSignal(observability.LegacyKeycloakMetricsID, capability.ProviderKeycloak, observability.SignalMetrics); err != nil {
				t.Fatal(err)
			} else if !ok {
				t.Fatal("the legacy record must stand verbatim after the abort")
			}
		})
	}
}

// TestListKeycloakOwnerProjectsReportsPartialScan proves the scan surface
// itself: no state directory is NO error (nil, nil — the legacy migration
// case), a complete scan maps owners, and a per-owner read failure or an
// owner directory without any environment entry returns an error instead of
// silently omitting the owner.
func TestListKeycloakOwnerProjectsReportsPartialScan(t *testing.T) {
	dir := t.TempDir()
	// No state at all: nil, nil, nil.
	if got, ambiguous, err := ListKeycloakOwnerProjects(dir, "target"); err != nil || got != nil || ambiguous != nil {
		t.Fatalf("absent state: got=%v ambiguous=%v err=%v, want nil,nil,nil", got, ambiguous, err)
	}
	// Complete scan.
	appA := keycloakSignalTestApp(t, "alpha", true)
	writeKeycloakStateDirs(t, dir, appA)
	got, ambiguous, err := ListKeycloakOwnerProjects(dir, "target")
	if err != nil {
		t.Fatalf("complete scan: %v", err)
	}
	if len(ambiguous) != 0 {
		t.Fatalf("complete scan reported ambiguity %v, want none", ambiguous)
	}
	if want := bhruntime.ApplicationProjectName("target", "alpha-identity", appA.Environment); got["alpha"] != want {
		t.Fatalf("complete scan alpha=%q, want %q", got["alpha"], want)
	}
	// Partial scan: an owner directory with no environment entry errors.
	if err := os.MkdirAll(filepath.Join(dir, "providers", "keycloak", "applications", "charlie"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ListKeycloakOwnerProjects(dir, "target"); err == nil {
		t.Fatal("an owner directory without an environment entry must error, not be omitted")
	}
}

// TestRegisterKeycloakSignalsFailsClosedOnLegacyOwnerWithoutDerivableEnvironment
// is the r3 review P1 blocker's mixed state, re-scoped by card 0428-078: a
// pre-scoping legacy holder (appA) whose state directory is GONE while another
// application's state directory (the registering appB) exists — the recorded
// scan map is non-empty. The legacy record carries a BARE "keycloak:9000"
// Target and an unscoped ID, so it carries NO derivable environment. Card
// 0428-078 requires the migration to fail closed here: the holder's
// environment cannot be derived from its own data, so the registration must
// abort BEFORE the registry mutation instead of guessing from the caller's
// manifest or the global data directory.
func TestRegisterKeycloakSignalsFailsClosedOnLegacyOwnerWithoutDerivableEnvironment(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", dir)
	t.Setenv(application.ProviderScopeEnv(capability.ProviderKeycloak), string(capability.ScopeApplication))

	// appA deployed BEFORE the ID scoping and its state directory is gone:
	// only its legacy registry record remains, with a bare Target and no
	// derivable environment.
	appA := keycloakSignalTestApp(t, "alpha", true)
	if err := observability.Update(observability.MetricsSource{
		ID:               observability.LegacyKeycloakMetricsID,
		Provider:         capability.ProviderKeycloak,
		Class:            observability.SourceApplicationProvider,
		Scope:            capability.ScopeApplication,
		OwnerApplication: appA.Name,
		Network:          "baseharbor-alpha-dev",
		Target:           "keycloak:9000",
		Path:             "/metrics",
		Scheme:           "http",
	}); err != nil {
		t.Fatalf("write legacy source: %v", err)
	}
	// The registering appB's placement state directory EXISTS — the scan map
	// is non-empty, exactly the mixed state the r3 blocker names.
	appB := keycloakSignalTestApp(t, "bravo", true)
	writeKeycloakStateDirs(t, dir, appB)
	bravoProject := bhruntime.ApplicationProjectName("target", appB.Name+"-identity", appB.Environment)
	rB := &localKeycloakRealization{
		app:                  appB,
		namespace:            "target",
		dataDir:              dir,
		files:                KeycloakFiles{Project: bravoProject, ConsumerNetwork: "baseharbor-bravo-dev"},
		ownershipAnchor:      observability.CanonicalRuntimeProjectName("", appB.Name, appB.Environment),
		ownershipNamespace:   "",
		ownershipEnvironment: appB.Environment,
	}
	registryPath := filepath.Join(dir, "observability", "signals.json")
	before, err := os.ReadFile(registryPath)
	if err != nil {
		t.Fatalf("read registry before: %v", err)
	}
	if err := rB.registerKeycloakSignals(); err == nil {
		t.Fatal("a legacy holder with no derivable environment must fail closed")
	}
	after, err := os.ReadFile(registryPath)
	if err != nil {
		t.Fatalf("read registry after: %v", err)
	}
	if string(before) != string(after) {
		t.Fatalf("the aborted registration changed registry bytes:\nbefore=%s\nafter =%s", before, after)
	}
	// appA's legacy record still stands verbatim.
	if ok, err := observability.RegistryHasSignal(observability.LegacyKeycloakMetricsID, capability.ProviderKeycloak, observability.SignalMetrics); err != nil {
		t.Fatal(err)
	} else if !ok {
		t.Fatal("appA's legacy literal was dropped by the aborted registration")
	}
	// No derived identity was created for appA.
	derivedID := "keycloak:" + bhruntime.ApplicationProjectName("target", appA.Name, appA.Environment) + ":" + observability.LegacyKeycloakMetricsID
	if ok, err := observability.RegistryHasSource(derivedID, capability.ProviderKeycloak, observability.SignalMetrics, appA.Name); err != nil {
		t.Fatal(err)
	} else if ok {
		t.Fatalf("the aborted registration created a derived identity %q for appA", derivedID)
	}
}

// TestRegisterKeycloakSignalsCommitsLegacyRebookBeforeRejectingCollision
// protects the combined 0428-168 migration + 0428-166 collision path. The
// second registration must fail without changing the existing scoped owner,
// but a legacy source successfully rebooked by that same locked mutation must
// still be persisted and remain usable under its derived identity.
func TestRegisterKeycloakSignalsCommitsLegacyRebookBeforeRejectingCollision(t *testing.T) {
	dir := keycloakTestDataDir(t)
	t.Setenv("BASEHARBOR_STATE_DIR", dir)
	t.Setenv(application.ProviderScopeEnv(capability.ProviderKeycloak), string(capability.ScopeApplication))

	appA := keycloakSignalTestApp(t, "my.identity", true)
	appB := keycloakSignalTestApp(t, "my-identity", true)
	legacyOwner := keycloakSignalTestApp(t, "legacy", true)
	for _, app := range []application.Manifest{appA, legacyOwner} {
		writeKeycloakStateDirs(t, dir, app)
	}

	// The dotted and dashed names normalize to the same real project and
	// registration ID. First install the original, scoped owner.
	projectA := bhruntime.ApplicationProjectName("target", appA.Name+"-identity", appA.Environment)
	projectB := bhruntime.ApplicationProjectName("target", appB.Name+"-identity", appB.Environment)
	if projectA != projectB {
		t.Fatalf("test fixture must collide after normalization: %q != %q", projectA, projectB)
	}
	rA := &localKeycloakRealization{app: appA, namespace: "target", dataDir: dir, files: KeycloakFiles{Project: projectA, ConsumerNetwork: "baseharbor-identity"}, ownershipAnchor: observability.CanonicalRuntimeProjectName("", appA.Name, appA.Environment), ownershipNamespace: "", ownershipEnvironment: appA.Environment}
	if err := rA.registerKeycloakSignals(); err != nil {
		t.Fatalf("register initial scoped owner: %v", err)
	}
	scopedID := keycloakMetricsSignalID(projectA, "target")
	scopedBefore, err := sourceByIDAndProvider(scopedID, capability.ProviderKeycloak)
	if err != nil {
		t.Fatalf("capture scoped owner before collision: %v", err)
	}

	// Add an independent pre-scoping record after the scoped owner exists. Its
	// own state entry lets the registration migration derive the correct ID.
	if err := observability.Update(observability.MetricsSource{
		ID: observability.LegacyKeycloakMetricsID, Provider: capability.ProviderKeycloak,
		Class: observability.SourceApplicationProvider, Scope: capability.ScopeApplication,
		OwnerApplication: legacyOwner.Name, Network: "baseharbor-legacy-dev",
		Target: "keycloak:9000", Path: "/metrics", Scheme: "http",
	}); err != nil {
		t.Fatalf("write legacy source: %v", err)
	}

	rB := &localKeycloakRealization{app: appB, namespace: "target", dataDir: dir, files: KeycloakFiles{Project: projectB, ConsumerNetwork: "baseharbor-identity"}, ownershipAnchor: observability.CanonicalRuntimeProjectName("", appB.Name, appB.Environment), ownershipNamespace: "", ownershipEnvironment: appB.Environment}
	if err := rB.registerKeycloakSignals(); err == nil {
		t.Fatal("colliding registration must be rejected")
	}

	// The existing scoped source must remain exactly equal across every field;
	// no partial replacement by appB is allowed.
	sources, err := observability.ListAll()
	if err != nil {
		t.Fatalf("ListAll after rejected registration: %v", err)
	}
	foundScoped := false
	for _, source := range sources {
		if source.ID == scopedID && source.Provider == capability.ProviderKeycloak {
			foundScoped = true
			if !reflect.DeepEqual(source, scopedBefore) {
				t.Fatalf("existing scoped owner changed:\nbefore: %#v\nafter:  %#v", scopedBefore, source)
			}
		}
	}
	if !foundScoped {
		t.Fatalf("existing scoped source %q disappeared: %#v", scopedID, sources)
	}

	derivedID := "keycloak:" + bhruntime.ApplicationProjectName("target", legacyOwner.Name, legacyOwner.Environment) + ":" + observability.LegacyKeycloakMetricsID
	if ok, err := observability.RegistryHasSignal(observability.LegacyKeycloakMetricsID, capability.ProviderKeycloak, observability.SignalMetrics); err != nil {
		t.Fatal(err)
	} else if ok {
		t.Fatal("legacy source remains under its literal ID after rejected registration")
	}
	if ok, err := observability.RegistryHasSource(derivedID, capability.ProviderKeycloak, observability.SignalMetrics, legacyOwner.Name); err != nil {
		t.Fatal(err)
	} else if !ok {
		t.Fatalf("legacy source was not committed under derived ID %q", derivedID)
	}
	list, err := observability.ListMetrics(appScopedPlacement(), []string{legacyOwner.Name}, true, true, legacyOwner.Environment)
	if err != nil {
		t.Fatalf("ListMetrics for migrated owner: %v", err)
	}
	listable := false
	for _, source := range list {
		if source.ID == derivedID && source.OwnerApplication == legacyOwner.Name {
			listable = true
		}
	}
	if !listable {
		t.Fatalf("migrated source %q is not listable for owner: %#v", derivedID, list)
	}
	if err := observability.Remove(derivedID); err != nil {
		t.Fatalf("Remove derived legacy source: %v", err)
	}
	if ok, err := observability.RegistryHasSignal(derivedID, capability.ProviderKeycloak, observability.SignalMetrics); err != nil {
		t.Fatal(err)
	} else if ok {
		t.Fatal("derived legacy source remains after removal")
	}
}

// TestRegisterKeycloakSignalsPreservesCanonicalLegacyOwnerOnCollision guards
// the self-owner variant of the collision path. AppB's legacy record ordinarily
// migrates to the registration ID, but that ID is already occupied by appA.
// The registration must be rejected while preserving the legacy record under
// its literal ID and avoiding a duplicate appB source at the colliding ID.
func TestRegisterKeycloakSignalsPreservesCanonicalLegacyOwnerOnCollision(t *testing.T) {
	dir := keycloakTestDataDir(t)
	t.Setenv("BASEHARBOR_STATE_DIR", dir)
	t.Setenv(application.ProviderScopeEnv(capability.ProviderKeycloak), string(capability.ScopeApplication))

	appA := keycloakSignalTestApp(t, "my.identity", true)
	appB := keycloakSignalTestApp(t, "my-identity", true)
	for _, app := range []application.Manifest{appA, appB} {
		writeKeycloakStateDirs(t, dir, app)
	}
	projectA := bhruntime.ApplicationProjectName("target", appA.Name+"-identity", appA.Environment)
	projectB := bhruntime.ApplicationProjectName("target", appB.Name+"-identity", appB.Environment)
	if projectA != projectB {
		t.Fatalf("test fixture must collide after normalization: %q != %q", projectA, projectB)
	}
	rA := &localKeycloakRealization{app: appA, namespace: "target", dataDir: dir, files: KeycloakFiles{Project: projectA, ConsumerNetwork: "baseharbor-identity"}, ownershipAnchor: observability.CanonicalRuntimeProjectName("", appA.Name, appA.Environment), ownershipNamespace: "", ownershipEnvironment: appA.Environment}
	if err := rA.registerKeycloakSignals(); err != nil {
		t.Fatalf("register existing scoped owner: %v", err)
	}

	legacyBefore := observability.MetricsSource{
		ID: observability.LegacyKeycloakMetricsID, Provider: capability.ProviderKeycloak,
		Class: observability.SourceApplicationProvider, Scope: capability.ScopeApplication,
		OwnerApplication: appB.Name, Network: "baseharbor-my-identity-dev",
		Target: "keycloak:9000", Path: "/metrics", Scheme: "http",
	}
	if err := observability.Update(legacyBefore); err != nil {
		t.Fatalf("write appB legacy source: %v", err)
	}
	legacySnapshot, err := sourceByIDAndProvider(observability.LegacyKeycloakMetricsID, capability.ProviderKeycloak)
	if err != nil {
		t.Fatalf("capture appB legacy source: %v", err)
	}

	rB := &localKeycloakRealization{app: appB, namespace: "target", dataDir: dir, files: KeycloakFiles{Project: projectB, ConsumerNetwork: "baseharbor-identity"}, ownershipAnchor: observability.CanonicalRuntimeProjectName("", appB.Name, appB.Environment), ownershipNamespace: "", ownershipEnvironment: appB.Environment}
	if err := rB.registerKeycloakSignals(); err == nil {
		t.Fatal("appB registration must be rejected because appA owns the colliding registration ID")
	}

	sources, err := observability.ListAll()
	if err != nil {
		t.Fatalf("ListAll after rejected registration: %v", err)
	}
	registrationID := keycloakMetricsSignalID(projectA, "target")
	registrationSources := 0
	for _, source := range sources {
		if source.ID == registrationID && source.Provider == capability.ProviderKeycloak {
			registrationSources++
			if source.OwnerApplication != appA.Name {
				t.Fatalf("registration ID owner changed to %q, want %q: %#v", source.OwnerApplication, appA.Name, source)
			}
		}
	}
	if registrationSources != 1 {
		t.Fatalf("want exactly one source under registration ID %q, got %d: %#v", registrationID, registrationSources, sources)
	}
	legacyAfter, err := sourceByIDAndProvider(observability.LegacyKeycloakMetricsID, capability.ProviderKeycloak)
	if err != nil {
		t.Fatalf("read preserved appB legacy source: %v", err)
	}
	if !reflect.DeepEqual(legacyAfter, legacySnapshot) {
		t.Fatalf("appB legacy source was not conserved under its literal ID:\nbefore: %#v\nafter:  %#v", legacySnapshot, legacyAfter)
	}
	derivedB := observability.LegacySource{ID: observability.LegacyKeycloakMetricsID, Providers: []capability.ProviderKind{capability.ProviderKeycloak}}.
		ScopedID(capability.ProviderKeycloak, bhruntime.ApplicationProjectName("target", appB.Name, appB.Environment))
	if ok, err := observability.RegistryHasSignal(derivedB, capability.ProviderKeycloak, observability.SignalMetrics); err != nil {
		t.Fatal(err)
	} else if ok {
		t.Fatalf("rejected appB registration created a second scoped source %q", derivedB)
	}
}

// writeKeycloakStateDirsMulti creates placement state for a set of environments
// of one owner: the state path per (name, environment) pair.
func writeKeycloakStateDirsMulti(t *testing.T, dir, owner string, environments ...string) {
	t.Helper()
	for _, env := range environments {
		state := filepath.Join(dir, "providers", "keycloak", "applications", owner, env)
		if err := os.MkdirAll(state, 0o700); err != nil {
			t.Fatalf("state dir for %s/%s: %v", owner, env, err)
		}
		if err := os.WriteFile(filepath.Join(state, "compose.yaml"), []byte("version: '3'\n"), 0o600); err != nil {
			t.Fatalf("compose for %s/%s: %v", owner, env, err)
		}
	}
}

// TestListKeycloakOwnerProjectsFailsOnAmbiguousOwnerEnv is the card 0428-078
// negative, re-scoped by the review finding: an owner that holds the legacy
// Keycloak source under MORE THAN ONE environment directory resolves to TWO
// different canonical projects, and the scan must never collapse it onto the
// last environment (envs[len-1] was the bug). The scan now reports the owner
// as AMBIGUOUS instead of erroring the whole scan (a multi-environment owner
// with no legacy record is a clean deployment), and the migration fails closed
// only for an ambiguous owner that actually holds the legacy source.
func TestListKeycloakOwnerProjectsFailsOnAmbiguousOwnerEnv(t *testing.T) {
	dir := t.TempDir()
	writeKeycloakStateDirsMulti(t, dir, "alpha", "dev", "prod")
	got, ambiguous, err := ListKeycloakOwnerProjects(dir, "target")
	if err != nil {
		t.Fatalf("scan must not error the whole scan on one ambiguous owner: %v", err)
	}
	if _, ok := got["alpha"]; ok {
		t.Fatal("an ambiguous owner must not be collapsed onto a single project")
	}
	if len(ambiguous) != 1 || !strings.Contains(ambiguous[0], "alpha") {
		t.Fatalf("the ambiguous owner must be reported, got %v", ambiguous)
	}
}

// TestListKeycloakOwnerProjectsSingleEnvStillResolves proves the ambiguity
// check only fires on more than one environment: a lone environment directory
// still maps the owner to its canonical project, exactly as before.
func TestListKeycloakOwnerProjectsSingleEnvStillResolves(t *testing.T) {
	dir := t.TempDir()
	appA := keycloakSignalTestApp(t, "alpha", true)
	writeKeycloakStateDirs(t, dir, appA)
	got, ambiguous, err := ListKeycloakOwnerProjects(dir, "target")
	if err != nil {
		t.Fatalf("single-env scan: %v", err)
	}
	if len(ambiguous) != 0 {
		t.Fatalf("single-env scan reported ambiguity %v, want none", ambiguous)
	}
	want := bhruntime.ApplicationProjectName("target", "alpha-identity", appA.Environment)
	if got["alpha"] != want {
		t.Fatalf("single-env alpha=%q, want %q", got["alpha"], want)
	}
}

// TestRegisterKeycloakSignalsFailsClosedOnTwoEnvironmentsForOwner is the end-to-end
// negative: appA holds the legacy source under BOTH dev and prod state dirs.
// The owner-state scan now fails on that ambiguity, so the registering appB
// registration returns an error BEFORE the registry mutation and re-books
// nothing. The legacy record stands verbatim and no foreign identity appears.
func TestRegisterKeycloakSignalsFailsClosedOnTwoEnvironmentsForOwner(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", dir)
	t.Setenv(application.ProviderScopeEnv(capability.ProviderKeycloak), string(capability.ScopeApplication))

	appA := keycloakSignalTestApp(t, "alpha", true)
	// appA's legacy record exists under two environments of its own placement.
	writeKeycloakStateDirsMulti(t, dir, appA.Name, appA.Environment, "prod")
	if err := observability.Update(observability.MetricsSource{
		ID:               observability.LegacyKeycloakMetricsID,
		Provider:         capability.ProviderKeycloak,
		Class:            observability.SourceApplicationProvider,
		Scope:            capability.ScopeApplication,
		OwnerApplication: appA.Name,
		Network:          "baseharbor-alpha-dev",
		Target:           "keycloak:9000",
		Path:             "/metrics",
		Scheme:           "http",
	}); err != nil {
		t.Fatalf("write legacy source: %v", err)
	}
	legacyBefore, err := sourceByIDAndProvider(observability.LegacyKeycloakMetricsID, capability.ProviderKeycloak)
	if err != nil || legacyBefore.OwnerApplication != appA.Name {
		t.Fatalf("cannot capture appA legacy source: ok=%v err=%v", legacyBefore.OwnerApplication == appA.Name, err)
	}

	appB := keycloakSignalTestApp(t, "bravo", true)
	bravoProject := bhruntime.ApplicationProjectName("target", appB.Name+"-identity", appB.Environment)
	rB := &localKeycloakRealization{
		app:                  appB,
		namespace:            "target",
		dataDir:              dir,
		files:                KeycloakFiles{Project: bravoProject, ConsumerNetwork: "baseharbor-bravo-dev"},
		ownershipAnchor:      observability.CanonicalRuntimeProjectName("", appB.Name, appB.Environment),
		ownershipNamespace:   "",
		ownershipEnvironment: appB.Environment,
	}
	path := filepath.Join(dir, "observability", "signals.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read registry before: %v", err)
	}
	if err := rB.registerKeycloakSignals(); err == nil {
		t.Fatal("an owner with two environments must fail closed, aborting registration")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read registry after: %v", err)
	}
	if string(before) != string(after) {
		t.Fatalf("the aborted registration changed registry bytes:\nbefore=%s\nafter =%s", before, after)
	}
	// The legacy record still stands verbatim, and NO derived identity was
	// created for appA under either environment.
	afterSources, _ := observability.ListAll()
	for _, source := range afterSources {
		if strings.Contains(source.ID, "-identity-") {
			t.Fatalf("an ambiguous owner created a derived identity %q: %#v", source.ID, source)
		}
	}
	ok, err := observability.RegistryHasSource(observability.LegacyKeycloakMetricsID, capability.ProviderKeycloak, observability.SignalMetrics, appA.Name)
	if err != nil || !ok {
		t.Fatalf("appA legacy record lost after ambiguous-owner abort: ok=%v err=%v", ok, err)
	}
}

// TestRegisterKeycloakSignalsFailsClosedOnNonDevTargetWithoutOwnerState is the
// card 0428-078 negative regression: a non-dev Target-state override with a
// legacy holder that carries NO environment directory (its state was never
// written under scoping) and a bare "keycloak:9000" Target. With the old
// global-DataDir/basename heuristic + `dev` fallback the record would have been
// re-booked under a WRONG environment grammar. The migration now fails closed:
// the holder's environment cannot be derived from its own data, so the
// registration aborts and no registry mutation occurs.
func TestRegisterKeycloakSignalsFailsClosedOnNonDevTargetWithoutOwnerState(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", dir)
	t.Setenv(application.ProviderScopeEnv(capability.ProviderKeycloak), string(capability.ScopeApplication))

	// A legacy holder with NO placement state directory at all (pre-scoping,
	// its state was never written), so the scan map is empty and only the
	// registry grammar can resolve it — but the record's bare Target carries
	// no derivable environment.
	appA := keycloakSignalTestApp(t, "alpha", true)
	if err := observability.Update(observability.MetricsSource{
		ID:               observability.LegacyKeycloakMetricsID,
		Provider:         capability.ProviderKeycloak,
		Class:            observability.SourceApplicationProvider,
		Scope:            capability.ScopeApplication,
		OwnerApplication: appA.Name,
		Network:          "baseharbor-alpha-dev",
		Target:           "keycloak:9000",
		Path:             "/metrics",
		Scheme:           "http",
	}); err != nil {
		t.Fatalf("write legacy source: %v", err)
	}

	// appB registers under a NON-DEV environment. The legacy holder's bare
	// Target carries no derivable environment, so the migration must fail
	// closed instead of re-booking under the caller's (or a `dev` fallback)
	// environment.
	appB := keycloakSignalTestApp(t, "bravo", true)
	appB.Environment = "prod"
	bravoProject := bhruntime.ApplicationProjectName("target", appB.Name+"-identity", appB.Environment)
	rB := &localKeycloakRealization{
		app:                  appB,
		namespace:            "target",
		dataDir:              dir,
		files:                KeycloakFiles{Project: bravoProject, ConsumerNetwork: "baseharbor-bravo-dev"},
		ownershipAnchor:      observability.CanonicalRuntimeProjectName("", appB.Name, appB.Environment),
		ownershipNamespace:   "",
		ownershipEnvironment: appB.Environment,
	}
	// observability.Update above created the registry file through the same
	// state root; never re-write it here, that would drop the legacy record
	// the abort must preserve.
	path := filepath.Join(dir, "observability", "signals.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read registry before: %v", err)
	}
	if err := rB.registerKeycloakSignals(); err == nil {
		t.Fatal("a legacy holder with no derivable environment must fail closed under a non-dev caller")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read registry after: %v", err)
	}
	if string(before) != string(after) {
		t.Fatalf("the aborted registration changed registry bytes:\nbefore=%s\nafter =%s", before, after)
	}
	// appA's legacy record still stands verbatim; no derived identity was
	// created under any environment.
	if ok, err := observability.RegistryHasSignal(observability.LegacyKeycloakMetricsID, capability.ProviderKeycloak, observability.SignalMetrics); err != nil {
		t.Fatal(err)
	} else if !ok {
		t.Fatal("appA's legacy literal was dropped by the aborted registration")
	}
	for _, env := range []string{"dev", "prod", "staging"} {
		derivedID := "keycloak:" + bhruntime.ApplicationProjectName("target", appA.Name, env) + ":" + observability.LegacyKeycloakMetricsID
		if ok, err := observability.RegistryHasSource(derivedID, capability.ProviderKeycloak, observability.SignalMetrics, appA.Name); err != nil {
			t.Fatal(err)
		} else if ok {
			t.Fatalf("the aborted registration created a derived identity %q for appA", derivedID)
		}
	}
}

func sourceByIDAndProvider(id string, provider capability.ProviderKind) (observability.SignalSource, error) {
	sources, err := observability.ListAll()
	if err != nil {
		return observability.SignalSource{}, err
	}
	for _, source := range sources {
		if source.ID == id && source.Provider == provider {
			return source, nil
		}
	}
	return observability.SignalSource{}, fmt.Errorf("source %q for provider %q not found", id, provider)
}

// TestRegisterKeycloakSignalsAbortsOnUnreadableLegacyRegistry proves the
// fail-closed half of the r3 recipe end to end: the owner derivation reads
// the registry (legacyLiteralOwners) and the unresolved-owner check reads it
// again (unresolvedLegacyOwners); when either read FAILS (here: corrupt
// registry bytes), registration must abort BEFORE RegisterProviderSignals and
// leave the bytes verbatim — never substitute the caller's project from
// partial knowledge and re-book onto an anchorless identity.
func TestRegisterKeycloakSignalsAbortsOnUnreadableLegacyRegistry(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", dir)
	t.Setenv(application.ProviderScopeEnv(capability.ProviderKeycloak), string(capability.ScopeApplication))
	path := filepath.Join(dir, "observability", "signals.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	const corrupt = "not-a-registry"
	if err := os.WriteFile(path, []byte(corrupt), 0o600); err != nil {
		t.Fatal(err)
	}
	appB := keycloakSignalTestApp(t, "bravo", true)
	writeKeycloakStateDirs(t, dir, appB)
	bravoProject := bhruntime.ApplicationProjectName("target", appB.Name+"-identity", appB.Environment)
	rB := &localKeycloakRealization{
		app:                  appB,
		namespace:            "target",
		dataDir:              dir,
		files:                KeycloakFiles{Project: bravoProject, ConsumerNetwork: "baseharbor-bravo-dev"},
		ownershipAnchor:      observability.CanonicalRuntimeProjectName("", appB.Name, appB.Environment),
		ownershipNamespace:   "",
		ownershipEnvironment: appB.Environment,
	}
	if err := rB.registerKeycloakSignals(); err == nil {
		t.Fatal("an unreadable legacy registry must abort registration, not guess")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read registry after abort: %v", err)
	}
	if string(after) != corrupt {
		t.Fatalf("the aborted registration replaced the registry bytes: %q", after)
	}
}

// TestRegisterKeycloakSignalsSkipsOwnerScanWithoutLegacyEntry is the 0428-078
// review finding's positive regression: the persisted owner-state scan is only
// consulted for the pre-scoping legacy migration. With NO application-scoped
// legacy entry in the registry, materialized multi-environment state
// directories for ONE app (dev + staging) plus a second app on the same target
// must NOT break registration: the scan is never run, so the multi-environment
// ambiguity of the first app cannot strand a clean multi-environment
// deployment or an unrelated app.
func TestRegisterKeycloakSignalsSkipsOwnerScanWithoutLegacyEntry(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", dir)
	t.Setenv(application.ProviderScopeEnv(capability.ProviderKeycloak), string(capability.ScopeApplication))

	// Materialized multi-environment state for ONE app on the target.
	writeKeycloakStateDirsMulti(t, dir, "alpha", "dev", "staging")
	// A second app on the same target registers through the production path.
	appB := keycloakSignalTestApp(t, "bravo", true)
	writeKeycloakStateDirs(t, dir, appB)
	bravoProject := bhruntime.ApplicationProjectName("target", appB.Name+"-identity", appB.Environment)
	rB := &localKeycloakRealization{
		app:                  appB,
		namespace:            "target",
		dataDir:              dir,
		files:                KeycloakFiles{Project: bravoProject, ConsumerNetwork: "baseharbor-bravo-dev"},
		ownershipAnchor:      observability.CanonicalRuntimeProjectName("", appB.Name, appB.Environment),
		ownershipNamespace:   "",
		ownershipEnvironment: appB.Environment,
	}
	if err := rB.registerKeycloakSignals(); err != nil {
		t.Fatalf("a clean multi-environment deployment with no legacy entry must not strand registration: %v", err)
	}
	newID := keycloakMetricsSignalID(bravoProject, "target")
	if ok, err := observability.RegistryHasSignal(newID, capability.ProviderKeycloak, observability.SignalMetrics); err != nil {
		t.Fatal(err)
	} else if !ok {
		t.Fatalf("the registering app's target-scoped source %q was not written", newID)
	}
	// No legacy record was re-booked and no migrated legacy identity appeared.
	for _, source := range mustListAll(t) {
		if source.ID == observability.LegacyKeycloakMetricsID {
			t.Fatalf("the legacy literal appeared without any legacy record: %#v", source)
		}
		if parts := strings.Split(source.ID, ":"); len(parts) == 3 && strings.Contains(parts[1], "-identity-") {
			t.Fatalf("the registration created a migrated legacy identity %q without a legacy entry", source.ID)
		}
	}
}

// TestRegisterKeycloakSignalsFailsClosedOnAmbiguousLegacyOwnerWithMultiEnvStates
// is the review finding's negative regression: the multi-environment ambiguity
// fails closed ONLY for the affected legacy owner. Alpha materializes dev +
// staging state dirs AND holds the application-scoped legacy record; bravo on
// the same target must still abort BEFORE the registry mutation, because its
// migration would otherwise have to resolve alpha's legacy record onto one of
// the two ambiguous environments.
func TestRegisterKeycloakSignalsFailsClosedOnAmbiguousLegacyOwnerWithMultiEnvStates(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", dir)
	t.Setenv(application.ProviderScopeEnv(capability.ProviderKeycloak), string(capability.ScopeApplication))

	// Alpha: materialized multi-environment state AND the legacy record.
	writeKeycloakStateDirsMulti(t, dir, "alpha", "dev", "staging")
	appA := keycloakSignalTestApp(t, "alpha", true)
	if err := observability.Update(observability.MetricsSource{
		ID:               observability.LegacyKeycloakMetricsID,
		Provider:         capability.ProviderKeycloak,
		Class:            observability.SourceApplicationProvider,
		Scope:            capability.ScopeApplication,
		OwnerApplication: appA.Name,
		Network:          "baseharbor-alpha-dev",
		Target:           "keycloak:9000",
		Path:             "/metrics",
		Scheme:           "http",
	}); err != nil {
		t.Fatalf("write legacy source: %v", err)
	}
	legacyBefore, err := sourceByIDAndProvider(observability.LegacyKeycloakMetricsID, capability.ProviderKeycloak)
	if err != nil || legacyBefore.OwnerApplication != appA.Name {
		t.Fatalf("cannot capture alpha legacy source: err=%v", err)
	}

	// Bravo registers on the same target: the ambiguous legacy owner makes
	// the migration fail closed before the registry mutation.
	appB := keycloakSignalTestApp(t, "bravo", true)
	writeKeycloakStateDirs(t, dir, appB)
	bravoProject := bhruntime.ApplicationProjectName("target", appB.Name+"-identity", appB.Environment)
	rB := &localKeycloakRealization{
		app:                  appB,
		namespace:            "target",
		dataDir:              dir,
		files:                KeycloakFiles{Project: bravoProject, ConsumerNetwork: "baseharbor-bravo-dev"},
		ownershipAnchor:      observability.CanonicalRuntimeProjectName("", appB.Name, appB.Environment),
		ownershipNamespace:   "",
		ownershipEnvironment: appB.Environment,
	}
	path := filepath.Join(dir, "observability", "signals.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read registry before: %v", err)
	}
	err = rB.registerKeycloakSignals()
	if err == nil {
		t.Fatal("an ambiguous multi-environment owner holding the legacy record must fail closed")
	}
	if !strings.Contains(err.Error(), "alpha") {
		t.Fatalf("the fail-closed error must name the affected legacy owner, got: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read registry after: %v", err)
	}
	if string(before) != string(after) {
		t.Fatalf("the aborted registration changed registry bytes:\nbefore=%s\nafter =%s", before, after)
	}
	if !reflect.DeepEqual(mustSourceByID(t, observability.LegacyKeycloakMetricsID), legacyBefore) {
		t.Fatal("alpha's legacy record was altered by the aborted registration")
	}
	for _, source := range mustListAll(t) {
		if parts := strings.Split(source.ID, ":"); len(parts) == 3 && strings.Contains(parts[1], "-identity-") {
			t.Fatalf("the aborted registration created a derived identity %q for the ambiguous owner", source.ID)
		}
	}
}

func mustListAll(t *testing.T) []observability.SignalSource {
	t.Helper()
	sources, err := observability.ListAll()
	if err != nil {
		t.Fatalf("ListAll: %v", err)
	}
	return sources
}

func mustSourceByID(t *testing.T, id string) observability.SignalSource {
	t.Helper()
	source, err := sourceByIDAndProvider(id, capability.ProviderKeycloak)
	if err != nil {
		t.Fatalf("read source %q: %v", id, err)
	}
	return source
}
