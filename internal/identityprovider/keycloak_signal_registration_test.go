package identityprovider

import (
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/observability"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// keycloakMetricsSignalID is the per-Target registry identity for the native
// OpenMetrics signal declared in capability/reference.go: the production
// grammar "keycloak:<project>@<target>" (identityprovider
// keycloakRegistrationID, review 20cb0051 P1) — the Target-injective suffix
// keeps normalization-colliding Targets ("a.b" vs "a-b") distinct.
func keycloakMetricsSignalID(project string, target string) string {
	return "keycloak:" + project + "@" + target
}

func keycloakSignalTestApp(t *testing.T, name string, metricsEnabled bool) application.Manifest {
	t.Helper()
	app := application.New(name, "dev", false, false, false)
	app = application.WithIdentity(app)
	if metricsEnabled {
		app.Metrics.Sources = []application.MetricsSourceRequirement{{Name: "app", Service: "api", Port: 8080, Path: "/metrics"}}
	} else {
		t.Setenv("BASEHARBOR_METRICS_ENABLED", "false")
	}
	return app
}

// keycloakSignalTestAnchor derives the TRANSIENT, non-persisted ownership
// anchor of card 0428-190 for a test realization exactly the way the resolved
// production caller edge does: observability.CanonicalRuntimeProjectName —
// the SAME shared builder the registry validator reconstructs with. Fixtures
// that register runtime:// targets must carry the anchor together with the
// store namespace and the manifest environment (keycloakSignalTestOwnership),
// while the stored signal target grammar stays unchanged.
func keycloakSignalTestAnchor(store application.Store, app application.Manifest) string {
	return observability.CanonicalRuntimeProjectName(store.Namespace, app.Name, app.Environment)
}

// keycloakSignalTestOwnership returns the full TRANSIENT, non-persisted
// ownership context of card 0428-190 for a test realization: the canonical
// anchor plus the store namespace and the manifest environment of the same
// runtime configuration, exactly the trio the resolved production caller edge
// passes through the constructor.
func keycloakSignalTestOwnership(store application.Store, app application.Manifest) (anchor, namespace, environment string) {
	return observability.CanonicalRuntimeProjectName(store.Namespace, app.Name, app.Environment), store.Namespace, app.Environment
}

func keycloakSignalTestNetwork(t *testing.T, app application.Manifest, targetName string) string {
	t.Helper()
	placement, err := application.ResolveProviderPlacement(app, capability.ProviderKeycloak)
	if err != nil {
		t.Fatalf("resolve producer identity placement: %v", err)
	}
	producer := app
	if placement.Scope == capability.ScopeShared {
		producer.Name = "core"
		producer.Environment = "prod"
	}
	network, err := application.IdentityProviderNetworkNameForPlacement(producer, targetName, placement)
	if err != nil {
		t.Fatalf("resolve producer identity network: %v", err)
	}
	return network
}

// TestKeycloakSignalRegistrationRegistersNativeMetricsSignal proves the positive
// path: with the identity provider selected and metrics collection enabled,
// registerKeycloakSignals writes the keycloak-metrics native signal into the
// observability signal registry so the runtime fan-in (and identity
// eligibility gate) can resolve a real Keycloak metrics source.
func TestKeycloakSignalRegistrationRegistersNativeMetricsSignal(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", dir)
	app := keycloakSignalTestApp(t, "alpha", true)

	r := &localKeycloakRealization{
		app:                  app,
		namespace:            "target",
		files:                KeycloakFiles{Project: "identity-provider", ConsumerNetwork: "baseharbor-identity"},
		ownershipAnchor:      observability.CanonicalRuntimeProjectName("", app.Name, app.Environment),
		ownershipNamespace:   "",
		ownershipEnvironment: app.Environment,
	}
	if err := r.registerKeycloakSignals(); err != nil {
		t.Fatalf("registerKeycloakSignals: %v", err)
	}

	placement, err := application.ResolveProviderPlacement(app, capability.ProviderKeycloak)
	if err != nil {
		t.Fatalf("ResolveProviderPlacement: %v", err)
	}
	sources, err := observability.List(
		observability.SignalMetrics,
		placement,
		[]string{app.Name},
		false,
		true,
		true,
		app.Environment,
	)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	found := false
	for _, source := range sources {
		if source.Provider != capability.ProviderKeycloak || source.ID != keycloakMetricsSignalID(r.files.Project, r.namespace) {
			continue
		}
		found = true
		if source.Kind != observability.SignalMetrics || source.Protocol != "openmetrics" || source.Path != "/metrics" {
			t.Fatalf("registered keycloak-metrics source mismatch: %#v", source)
		}
	}
	if !found {
		t.Fatalf("keycloak-metrics native signal not registered; sources = %#v", sources)
	}
}

// TestKeycloakSignalRegistrationApplicationScopeEnvironmentIsolation drives the
// real application-scoped registration seam and the central List environment
// filter. The canonical identity project ends in the environment, while the
// foreign environment must not see the source.
func TestKeycloakSignalRegistrationApplicationScopeEnvironmentIsolation(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("BASEHARBOR_TARGET", "")
	t.Setenv(application.ProviderScopeEnv(capability.ProviderKeycloak), string(capability.ScopeApplication))
	const targetName = "docker-dev"
	stateRoot, err := deployment.TargetStateRoot(targetName)
	if err != nil {
		t.Fatalf("resolve target state root: %v", err)
	}
	app := keycloakSignalTestApp(t, "alpha", true)
	placement, err := application.ResolveProviderPlacement(app, capability.ProviderKeycloak)
	if err != nil {
		t.Fatalf("resolve application placement: %v", err)
	}
	project := bhruntime.ApplicationProjectName(targetName, app.Name+"-identity", app.Environment)
	network := keycloakSignalTestNetwork(t, app, targetName)
	r := &localKeycloakRealization{
		app:                  app,
		namespace:            targetName,
		dataDir:              stateRoot,
		files:                KeycloakFiles{Project: project, ConsumerNetwork: network},
		ownershipAnchor:      observability.CanonicalRuntimeProjectName("", app.Name, app.Environment),
		ownershipNamespace:   "",
		ownershipEnvironment: app.Environment,
	}
	if err := r.registerKeycloakSignals(); err != nil {
		t.Fatalf("registerKeycloakSignals: %v", err)
	}

	matching, err := observability.ListMetrics(placement, []string{app.Name}, true, true, app.Environment)
	if err != nil {
		t.Fatalf("ListMetrics matching environment: %v", err)
	}
	if len(matching) != 1 || matching[0].ID != keycloakMetricsSignalID(project, targetName) || matching[0].Network != network {
		t.Fatalf("matching environment sources = %#v, want one producer record %q on %q", matching, keycloakMetricsSignalID(project, targetName), network)
	}
	foreign, err := observability.ListMetrics(placement, []string{app.Name}, true, true, "prod")
	if err != nil {
		t.Fatalf("ListMetrics foreign environment: %v", err)
	}
	if len(foreign) != 0 {
		t.Fatalf("foreign environment must not see application identity source, got %#v", foreign)
	}
}

// TestKeycloakSignalRegistrationFailsClosedWithoutMetrics proves the fail-closed
// regression: with metrics collection disabled, registerKeycloakSignals must not
// register any keycloak-metrics source, so every identity gate stays unavailable
// (no regression of the 080 non-forgeability invariant).
func TestKeycloakSignalRegistrationFailsClosedWithoutMetrics(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", dir)
	app := keycloakSignalTestApp(t, "alpha", false)

	r := &localKeycloakRealization{
		app:                  app,
		namespace:            "target",
		files:                KeycloakFiles{Project: "identity-provider", ConsumerNetwork: "baseharbor-identity"},
		ownershipAnchor:      observability.CanonicalRuntimeProjectName("", app.Name, app.Environment),
		ownershipNamespace:   "",
		ownershipEnvironment: app.Environment,
	}
	if err := r.registerKeycloakSignals(); err != nil {
		t.Fatalf("registerKeycloakSignals: %v", err)
	}

	placement, err := application.ResolveProviderPlacement(app, capability.ProviderKeycloak)
	if err != nil {
		t.Fatalf("ResolveProviderPlacement: %v", err)
	}
	sources, err := observability.List(
		observability.SignalMetrics,
		placement,
		[]string{app.Name},
		false,
		true,
		true,
		app.Environment,
	)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, source := range sources {
		if source.Provider == capability.ProviderKeycloak && source.ID == keycloakMetricsSignalID(r.files.Project, r.namespace) {
			t.Fatalf("keycloak-metrics signal registered while metrics collection is disabled (fail-closed broken): %#v", source)
		}
	}
}

func TestKeycloakSignalRegistrationDoesNotValidateTargetRootWithoutMetrics(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	app := keycloakSignalTestApp(t, "alpha", false)
	r := &localKeycloakRealization{
		app:                  app,
		namespace:            "target",
		dataDir:              "/",
		files:                KeycloakFiles{Project: "identity-provider", ConsumerNetwork: "baseharbor-identity"},
		ownershipAnchor:      observability.CanonicalRuntimeProjectName("", app.Name, app.Environment),
		ownershipNamespace:   "",
		ownershipEnvironment: app.Environment,
	}
	if _, err := keycloakSignalTargetRoot(r.dataDir); err == nil {
		t.Fatal("the test must use a root that would fail when metrics are enabled")
	}
	if err := r.registerKeycloakSignals(); err != nil {
		t.Fatalf("disabled metrics registration must not validate an unused signal target root: %v", err)
	}
}

func TestKeycloakSignalRegistrationKeepsProjectsDistinct(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	apps := []application.Manifest{
		keycloakSignalTestApp(t, "alpha", true),
		keycloakSignalTestApp(t, "beta", true),
	}
	projects := []string{"identity-alpha", "identity-beta"}
	for i, app := range apps {
		r := &localKeycloakRealization{
			app:                  app,
			namespace:            "target",
			files:                KeycloakFiles{Project: projects[i], ConsumerNetwork: "baseharbor-identity"},
			ownershipAnchor:      observability.CanonicalRuntimeProjectName("", app.Name, app.Environment),
			ownershipNamespace:   "",
			ownershipEnvironment: app.Environment,
		}
		if err := r.registerKeycloakSignals(); err != nil {
			t.Fatalf("registerKeycloakSignals for %s: %v", app.Name, err)
		}
	}

	ids := make(map[string]bool, len(apps))
	for i, app := range apps {
		placement, err := application.ResolveProviderPlacement(app, capability.ProviderKeycloak)
		if err != nil {
			t.Fatalf("ResolveProviderPlacement for %s: %v", app.Name, err)
		}
		sources, err := observability.List(
			observability.SignalMetrics,
			placement,
			[]string{app.Name},
			false,
			true,
			true,
			app.Environment,
		)
		if err != nil {
			t.Fatalf("List for %s: %v", app.Name, err)
		}
		wantID := keycloakMetricsSignalID(projects[i], "target")
		if ids[wantID] {
			t.Fatalf("project IDs unexpectedly collide: %q", wantID)
		}
		ids[wantID] = true
		found := false
		for _, source := range sources {
			if source.Provider == capability.ProviderKeycloak && source.ID == wantID {
				found = true
			}
		}
		if !found {
			t.Fatalf("Keycloak metrics source for project %q missing after registering both projects: %#v", projects[i], sources)
		}
	}
}
