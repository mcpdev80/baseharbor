package identityprovider

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/observability"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// The 0428-078 upgrade migration: the ID-scoping runtime (0428-168) wrote its
// Keycloak source of record under the interim "keycloak:<project>" identity
// until the Target-injective "@<target>" suffix landed. An upgrade that only
// registered the new target-scoped ID would leave the interim record beside
// it — both visible, and no removal ever reaches the interim record. These
// tests drive the real registerKeycloakSignals seam and prove the interim
// record converges onto the target-scoped identity in the same locked
// mutation, stays observable, and is removable by the new identity.

// TestRegisterKeycloakSignalsConvergesPreTargetInterimRecordOnUpgrade is the
// upgrade regression: an app whose interim "keycloak:<project>" record of
// record stands in the registry (written exactly as the pre-suffix runtime
// wrote it), the app re-registers through the production path — the interim
// record must be GONE, exactly one target-scoped record of the same owner
// must stand, it must be observable for its owner through the list contract,
// and a second registration must be a no-mutation idempotent pass.
func TestRegisterKeycloakSignalsConvergesPreTargetInterimRecordOnUpgrade(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", dir)
	t.Setenv(application.ProviderScopeEnv(capability.ProviderKeycloak), string(capability.ScopeApplication))
	const targetName = "docker-dev"
	app := keycloakSignalTestApp(t, "alpha", true)
	placement, err := application.ResolveProviderPlacement(app, capability.ProviderKeycloak)
	if err != nil {
		t.Fatalf("resolve application placement: %v", err)
	}
	project := bhruntime.ApplicationProjectName(targetName, app.Name+"-identity", app.Environment)
	network := keycloakSignalTestNetwork(t, app, targetName)
	interimID := keycloakPreTargetRegistrationID(project)
	registrationID := keycloakRegistrationID(project, targetName)
	if interimID == registrationID || strings.Contains(interimID, "@") {
		t.Fatalf("test fixture error: interim %q must stay the pre-suffix grammar", interimID)
	}

	// 1. The interim record of record, written exactly as the pre-suffix
	// runtime wrote it: the bare-endpoint target grammar, the project in the
	// ID, no Target suffix.
	if err := observability.UpdateSignal(observability.SignalSource{
		ID: interimID, Kind: observability.SignalMetrics, Provider: capability.ProviderKeycloak,
		Class: observability.SourceApplicationProvider, Scope: capability.ScopeApplication,
		OwnerApplication: app.Name, Network: network,
		Target: "keycloak:9000", Protocol: "openmetrics", Path: "/metrics", Scheme: "http",
	}); err != nil {
		t.Fatalf("write interim source: %v", err)
	}
	if ok, err := observability.RegistryHasSignal(interimID, capability.ProviderKeycloak, observability.SignalMetrics); err != nil || !ok {
		t.Fatalf("interim source not present after its own write: ok=%v err=%v", ok, err)
	}

	// 2. The upgraded production path re-registers the same installation.
	r := &localKeycloakRealization{
		app:                  app,
		namespace:            targetName,
		dataDir:              dir,
		files:                KeycloakFiles{Project: project, ConsumerNetwork: network},
		ownershipAnchor:      observability.CanonicalRuntimeProjectName("", app.Name, app.Environment),
		ownershipNamespace:   "",
		ownershipEnvironment: app.Environment,
	}
	if err := r.registerKeycloakSignals(); err != nil {
		t.Fatalf("registerKeycloakSignals after upgrade: %v", err)
	}

	// 3. The interim record is gone and exactly one target-scoped record of
	// the same owner stands — no duplicate, no orphan.
	if ok, err := observability.RegistryHasSignal(interimID, capability.ProviderKeycloak, observability.SignalMetrics); err != nil {
		t.Fatal(err)
	} else if ok {
		t.Fatal("the interim record survived the upgrade registration: it duplicates the target-scoped source and no removal ever reaches it")
	}
	sources, err := observability.ListAll()
	if err != nil {
		t.Fatal(err)
	}
	records := 0
	for _, source := range sources {
		if source.ID == registrationID && source.Provider == capability.ProviderKeycloak {
			records++
			if source.OwnerApplication != app.Name {
				t.Fatalf("the converged record lost its owner: %#v", source)
			}
		}
	}
	if records != 1 {
		t.Fatalf("want exactly one target-scoped record after the convergence, got %d: %#v", records, sources)
	}

	// 4. The converged record is observable for its owner through the list
	// contract — the environment derivation reads the project half behind the
	// "@<target>" suffix.
	list, err := observability.ListMetrics(placement, []string{app.Name}, true, true, app.Environment)
	if err != nil {
		t.Fatalf("ListMetrics: %v", err)
	}
	visible := false
	for _, source := range list {
		if source.ID == registrationID && source.OwnerApplication == app.Name {
			visible = true
		}
	}
	if !visible {
		t.Fatalf("the converged source %q is not observable for its owner: %#v", registrationID, list)
	}

	// 5. A second registration is the idempotent no-mutation pass: the
	// convergence found nothing left to converge and the replacement is a
	// byte-identical refresh.
	path := filepath.Join(dir, "observability", "signals.json")
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read registry: %v", err)
	}
	if err := r.registerKeycloakSignals(); err != nil {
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

// TestRegisterKeycloakSignalsRemovesConvergedRecordWithoutOrphan is the
// removal regression the 0428-078 finding names: after the upgrade
// convergence, removing the installation's target-scoped registration must
// reclaim the record completely — neither the interim grammar nor any other
// Keycloak identity of the installation may survive as an orphan.
func TestRegisterKeycloakSignalsRemovesConvergedRecordWithoutOrphan(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", dir)
	t.Setenv(application.ProviderScopeEnv(capability.ProviderKeycloak), string(capability.ScopeApplication))
	const targetName = "docker-dev"
	app := keycloakSignalTestApp(t, "alpha", true)
	project := bhruntime.ApplicationProjectName(targetName, app.Name+"-identity", app.Environment)
	network := keycloakSignalTestNetwork(t, app, targetName)
	interimID := keycloakPreTargetRegistrationID(project)
	registrationID := keycloakRegistrationID(project, targetName)
	if err := observability.UpdateSignal(observability.SignalSource{
		ID: interimID, Kind: observability.SignalMetrics, Provider: capability.ProviderKeycloak,
		Class: observability.SourceApplicationProvider, Scope: capability.ScopeApplication,
		OwnerApplication: app.Name, Network: network,
		Target: "keycloak:9000", Protocol: "openmetrics", Path: "/metrics", Scheme: "http",
	}); err != nil {
		t.Fatalf("write interim source: %v", err)
	}
	r := &localKeycloakRealization{
		app:                  app,
		namespace:            targetName,
		dataDir:              dir,
		files:                KeycloakFiles{Project: project, ConsumerNetwork: network},
		ownershipAnchor:      observability.CanonicalRuntimeProjectName("", app.Name, app.Environment),
		ownershipNamespace:   "",
		ownershipEnvironment: app.Environment,
	}
	if err := r.registerKeycloakSignals(); err != nil {
		t.Fatalf("registerKeycloakSignals after upgrade: %v", err)
	}

	// Removing the target-scoped registration reclaims the converged record.
	if err := observability.Remove(registrationID); err != nil {
		t.Fatalf("Remove(converged identity): %v", err)
	}
	sources, err := observability.ListAll()
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range sources {
		if source.Provider != capability.ProviderKeycloak {
			continue
		}
		if source.ID == interimID || source.ID == registrationID {
			t.Fatalf("an orphan survived the removal of the installation: %#v", source)
		}
	}
}

// TestRegisterKeycloakSignalsLeavesForeignInterimRecordVerbatim proves the
// fail-closed half of the convergence: a foreign installation's interim
// "keycloak:<project>" record (a different project) is NEVER re-booked onto
// the caller's target-scoped identity — the project grammar runs the Target
// name through the lossy projectToken, so no caller can safely derive a
// foreign record's "@<target>" suffix. The foreign record stands verbatim and
// converges when its own Target next registers.
func TestRegisterKeycloakSignalsLeavesForeignInterimRecordVerbatim(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", dir)
	t.Setenv(application.ProviderScopeEnv(capability.ProviderKeycloak), string(capability.ScopeApplication))
	const targetName = "docker-dev"
	app := keycloakSignalTestApp(t, "alpha", true)
	project := bhruntime.ApplicationProjectName(targetName, app.Name+"-identity", app.Environment)
	network := keycloakSignalTestNetwork(t, app, targetName)
	foreignProject := bhruntime.ApplicationProjectName(targetName, "bravo-identity", app.Environment)
	foreignInterimID := keycloakPreTargetRegistrationID(foreignProject)
	foreignBefore := observability.SignalSource{
		ID: foreignInterimID, Kind: observability.SignalMetrics, Provider: capability.ProviderKeycloak,
		Class: observability.SourceApplicationProvider, Scope: capability.ScopeApplication,
		OwnerApplication: "bravo", Network: "baseharbor-bravo-dev",
		Target: "keycloak:9000", Protocol: "openmetrics", Path: "/metrics", Scheme: "http",
	}
	if err := observability.UpdateSignal(foreignBefore); err != nil {
		t.Fatalf("write foreign interim source: %v", err)
	}
	r := &localKeycloakRealization{
		app:                  app,
		namespace:            targetName,
		dataDir:              dir,
		files:                KeycloakFiles{Project: project, ConsumerNetwork: network},
		ownershipAnchor:      observability.CanonicalRuntimeProjectName("", app.Name, app.Environment),
		ownershipNamespace:   "",
		ownershipEnvironment: app.Environment,
	}
	if err := r.registerKeycloakSignals(); err != nil {
		t.Fatalf("registerKeycloakSignals: %v", err)
	}
	sources, err := observability.ListAll()
	if err != nil {
		t.Fatal(err)
	}
	var foreignAfter *observability.SignalSource
	for i := range sources {
		if sources[i].ID == foreignInterimID && sources[i].Provider == capability.ProviderKeycloak {
			foreignAfter = &sources[i]
		}
	}
	if foreignAfter == nil {
		t.Fatalf("the foreign installation's interim record vanished: %#v", sources)
	}
	if *foreignAfter != foreignBefore {
		t.Fatalf("the foreign installation's interim record was altered by the caller's convergence:\nbefore=%+v\nafter =%+v", foreignBefore, *foreignAfter)
	}
	// The caller's own target-scoped record still stands beside it.
	if ok, err := observability.RegistryHasSignal(keycloakRegistrationID(project, targetName), capability.ProviderKeycloak, observability.SignalMetrics); err != nil || !ok {
		t.Fatalf("the caller's target-scoped record is missing: ok=%v err=%v", ok, err)
	}
}
