package application

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/capability"
)

func TestRegisterReferenceProvidersMapsCurrentOwnership(t *testing.T) {
	registry := capability.NewRegistry()
	alpha := New("alpha", "production", true, true, true)
	beta := New("beta", "production", false, false, true)

	if err := registerReferenceProviders(&registry, alpha); err != nil {
		t.Fatal(err)
	}
	if err := registerReferenceProviders(&registry, beta); err != nil {
		t.Fatal(err)
	}

	if len(registry.Instances) != 3 {
		t.Fatalf("instances=%#v", registry.Instances)
	}
	shared, err := registry.Resolve(capability.ProviderOpenBao, capability.ScopeShared, beta.ApplicationID, "")
	if err != nil {
		t.Fatal(err)
	}
	if shared.ID != "openbao/control-plane" {
		t.Fatalf("shared=%#v", shared)
	}
	pgBoundary := "environment:production"
	pg, err := registry.ResolvePlacement(
		capability.ProviderPostgreSQL,
		capability.ProviderPlacement{
			Scope:           capability.ScopeShared,
			SharingBoundary: pgBoundary,
			Ownership:       capability.OwnershipBaseHarbor,
		},
		alpha.ApplicationID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if pg.ID != sharedProviderInstanceID(capability.ProviderPostgreSQL, pgBoundary) || pg.OwnerApplication != "" {
		t.Fatalf("postgres=%#v", pg)
	}
	if pg.ProviderID != "baseharbor/postgresql" || pg.ProviderVersion != "0.1.0" || pg.ProviderProtocol != capability.ProviderProtocolV1 {
		t.Fatalf("postgres provider distribution identity=%#v", pg)
	}
	for _, binding := range registry.Bindings {
		if binding.Resource.Application == "beta" && binding.Resource.Provider == capability.ProviderPostgreSQL {
			t.Fatalf("beta unexpectedly has PostgreSQL binding %#v", binding)
		}
	}
}

func TestCheckReferenceProviderRegistryRejectsCorruptStateBeforeReconcile(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", stateDir)
	if err := os.WriteFile(filepath.Join(stateDir, "provider-registry.json"), []byte(`{
  "version": 99,
  "instances": [],
  "bindings": []
}
`), 0o600); err != nil {
		t.Fatal(err)
	}

	err := CheckReferenceProviderRegistry(New("demo", "dev", true, false, false))
	if err == nil || !strings.Contains(err.Error(), "unsupported provider registry version 99") {
		t.Fatalf("expected corrupt registry rejection, got %v", err)
	}
}

func TestCheckControlPlaneDestroySafeRejectsApplicationBindings(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", stateDir)
	registry := capability.NewRegistry()
	m := New("demo", "dev", true, false, false)
	if err := registerReferenceProviders(&registry, m); err != nil {
		t.Fatal(err)
	}
	store := capability.RegistryStore{Path: filepath.Join(stateDir, "provider-registry.json")}
	if err := store.Save(registry); err != nil {
		t.Fatal(err)
	}

	err := CheckControlPlaneDestroySafe()
	if err == nil || !strings.Contains(err.Error(), "application binding") {
		t.Fatalf("expected application binding guard, got %v", err)
	}

	registry.ReleaseApplication(m.ApplicationID)
	if err := store.Save(registry); err != nil {
		t.Fatal(err)
	}
	if err := CheckControlPlaneDestroySafe(); err != nil {
		t.Fatalf("shared-only registry should be safe to destroy: %v", err)
	}
}

func TestRegisterReferenceProvidersTracksApplicationScopedCaddy(t *testing.T) {
	registry := capability.NewRegistry()
	m := Manifest{
		Version:       CurrentVersion,
		ApplicationID: MustNewApplicationID(),
		Name:          "frontend",
		Environment:   "production",
		Workload:      WorkloadConfig{Components: []string{"web"}},
		Exposures:     []HTTPExposureRequirement{{Name: "public", Service: "web", Port: 8080, Protocol: "http"}},
	}
	if err := registerReferenceProviders(&registry, m); err != nil {
		t.Fatal(err)
	}
	instance, err := registry.Resolve(capability.ProviderCaddy, capability.ScopeApplication, m.ApplicationID, "")
	if err != nil {
		t.Fatal(err)
	}
	if instance.ID != applicationProviderInstanceID(capability.ProviderCaddy, m, "public") ||
		instance.OwnerApplicationID != m.ApplicationID ||
		instance.OwnerApplication != "frontend" {
		t.Fatalf("unexpected Caddy instance %#v", instance)
	}
	found := false
	for _, binding := range registry.Bindings {
		if binding.Resource.Kind == capability.ExposureHTTP && binding.Resource.Name == "public" && binding.ProviderInstanceID == instance.ID {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("exposure provider binding missing: %#v", registry.Bindings)
	}
}

func TestRegisterReferenceProvidersMetricsRespectsDeploymentPolicy(t *testing.T) {
	m := New("demo", "production", false, false, false)
	m.Services.SQL = false
	m = WithWorkloadComponents(m, "api")
	m = WithMetricsSource(m, "application", "api", 8080, "/metrics")

	t.Setenv(MetricsEnabledEnv, "false")
	disabled := capability.NewRegistry()
	if err := registerReferenceProviders(&disabled, m); err != nil {
		t.Fatal(err)
	}
	if _, err := disabled.Resolve(capability.ProviderPrometheus, capability.ScopeShared, m.Name, ""); err == nil {
		t.Fatal("Prometheus registered while metrics collection policy is disabled")
	}

	t.Setenv(MetricsEnabledEnv, "true")
	enabled := capability.NewRegistry()
	if err := registerReferenceProviders(&enabled, m); err != nil {
		t.Fatal(err)
	}
	instance, err := enabled.Resolve(capability.ProviderPrometheus, capability.ScopeShared, m.Name, "")
	if err != nil {
		t.Fatal(err)
	}
	if instance.ID != "prometheus/shared" {
		t.Fatalf("Prometheus instance = %#v", instance)
	}
}

func TestRegisterReferenceProvidersPersistsRuntimeOnlyMetricsPlacement(t *testing.T) {
	t.Setenv(MetricsEnabledEnv, "true")
	m := New("runtime-metrics", "dev", false, false, false)
	m.Services.SQL = false
	m = WithWorkloadComponents(m, "api")
	m = WithRuntimePermission(m, string(capability.MetricsV1.ID), []string{"api"}, "runtime.create", "runtime.get", "runtime.delete")

	registry := capability.NewRegistry()
	if err := registerReferenceProviders(&registry, m); err != nil {
		t.Fatal(err)
	}

	if len(registry.Instances) != 2 {
		t.Fatalf("instances=%#v", registry.Instances)
	}
	roots, err := RuntimeDependencyRoots(m, registry)
	if err != nil || len(roots) != 1 || roots[0] != "openbao/control-plane" {
		t.Fatalf("runtime broker roots=%v err=%v", roots, err)
	}
	if len(registry.Bindings) != 1 {
		t.Fatalf("bindings=%#v", registry.Bindings)
	}
	binding := registry.Bindings[0]
	if binding.Resource.Kind != capability.Metrics ||
		binding.Resource.Name != runtimeMetricsRegistryResource ||
		binding.ProviderInstanceID != "prometheus/shared" {
		t.Fatalf("runtime metrics binding=%#v", binding)
	}
}

func TestRegisteredProviderPlacementSurvivesDesiredOverrideChange(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", stateDir)
	t.Setenv(MetricsEnabledEnv, "true")

	m := New("demo", "dev", false, false, false)
	m.Services.SQL = false
	m = WithWorkloadComponents(m, "api")
	m = WithMetricsSource(m, "application", "api", 8080, "/metrics")

	if err := ReconcileReferenceProviderRegistry(m); err != nil {
		t.Fatal(err)
	}

	t.Setenv(ProviderScopeEnv(capability.ProviderPrometheus), "application")
	desired, err := ResolveProviderPlacement(m, capability.ProviderPrometheus)
	if err != nil {
		t.Fatal(err)
	}
	if desired.Scope != capability.ScopeApplication {
		t.Fatalf("desired placement=%#v", desired)
	}

	registered, found, err := RegisteredProviderPlacement(m, capability.ProviderPrometheus)
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("registered Prometheus placement not found")
	}
	if registered.Scope != capability.ScopeShared {
		t.Fatalf("registered placement changed with desired override: %#v", registered)
	}
}

func TestRegisterReferenceProvidersIgnoresMetricsPolicyWithoutMetricsIntent(t *testing.T) {
	t.Setenv(MetricsEnabledEnv, "definitely-not-a-bool")
	t.Setenv(MetricsCollectSourcesEnv, "not-a-source-class")

	m := New("database-only", "production", true, false, false)
	registry := capability.NewRegistry()
	if err := registerReferenceProviders(&registry, m); err != nil {
		t.Fatalf("unrelated metrics policy broke database-only provider registration: %v", err)
	}
	if _, err := registry.ResolvePlacement(
		capability.ProviderPostgreSQL,
		capability.ProviderPlacement{
			Scope:           capability.ScopeShared,
			SharingBoundary: "environment:production",
			Ownership:       capability.OwnershipBaseHarbor,
		},
		m.ApplicationID,
	); err != nil {
		t.Fatalf("shared PostgreSQL provider not registered: %v", err)
	}
}

func TestReferenceProviderInstancePreservesExternalReference(t *testing.T) {
	t.Setenv(ProviderExternalReferenceEnv(capability.ProviderExternalOTLP), "otel-prod")

	m := Manifest{ApplicationID: MustNewApplicationID(), Name: "demo", Environment: "production"}
	resource := capability.Resource{
		Application: m.Name,
		Kind:        capability.TelemetryOTLP,
		Name:        "default",
		Provider:    capability.ProviderExternalOTLP,
	}
	instance, err := referenceProviderInstance(m, resource)
	if err != nil {
		t.Fatal(err)
	}
	if instance.Scope != capability.ScopeExternal ||
		instance.Ownership != capability.OwnershipExternal ||
		instance.Reference != "otel-prod" {
		t.Fatalf("external provider instance=%#v", instance)
	}
}

func TestAdditionalApplicationScopedLogResourcesShareOneLokiInstance(t *testing.T) {
	t.Setenv(ProviderScopeEnv(capability.ProviderLoki), string(capability.ScopeApplication))

	m := New("logs-demo", "dev", false, false, false)
	resources := []capability.Resource{
		{Application: m.Name, Kind: capability.Logs, Name: "api", Provider: capability.ProviderLoki},
		{Application: m.Name, Kind: capability.Logs, Name: "worker", Provider: capability.ProviderLoki},
	}
	registry := capability.NewRegistry()
	if err := registerAdditionalProviderResources(&registry, m, resources); err != nil {
		t.Fatal(err)
	}
	if len(registry.Instances) != 1 {
		t.Fatalf("application-scoped Loki should be one provider instance, got %#v", registry.Instances)
	}
	instance := registry.Instances[0]
	if instance.ID != applicationProviderInstanceID(capability.ProviderLoki, m, "api") ||
		instance.OwnerApplicationID != m.ApplicationID ||
		instance.OwnerApplication != m.Name {
		t.Fatalf("unexpected Loki provider instance %#v", instance)
	}
	if len(registry.Bindings) != 2 {
		t.Fatalf("expected two logical log-resource bindings, got %#v", registry.Bindings)
	}
	for _, binding := range registry.Bindings {
		if binding.ProviderInstanceID != instance.ID || binding.Resource.Application != m.Name || binding.Resource.Kind != capability.Logs {
			t.Fatalf("unexpected Loki binding %#v", binding)
		}
	}
}

func TestProviderRegistryKeepsSameApplicationEnvironmentsIsolated(t *testing.T) {
	stateDir := t.TempDir()
	dev := New("demo", "dev", true, false, false)
	prod := New("demo", "prod", true, false, false)
	prod.ApplicationID = dev.ApplicationID

	if err := ReconcileReferenceProviderRegistryAt(stateDir, dev); err != nil {
		t.Fatal(err)
	}
	if err := ReconcileReferenceProviderRegistryAt(stateDir, prod); err != nil {
		t.Fatal(err)
	}

	store, err := referenceProviderRegistryStoreAt(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(registry.Bindings) != 2 {
		t.Fatalf("bindings=%#v", registry.Bindings)
	}
	seen := map[string]string{}
	for _, binding := range registry.Bindings {
		if binding.Resource.Application != "demo" || binding.Resource.Kind != capability.SQL {
			t.Fatalf("unexpected binding %#v", binding)
		}
		seen[binding.Environment] = binding.ProviderInstanceID
	}
	devID := sharedProviderInstanceID(capability.ProviderPostgreSQL, "environment:dev")
	prodID := sharedProviderInstanceID(capability.ProviderPostgreSQL, "environment:prod")
	if seen["dev"] != devID || seen["prod"] != prodID {
		t.Fatalf("environment bindings=%#v", seen)
	}
	if devID == prodID {
		t.Fatalf("shared PostgreSQL environments unexpectedly share provider instance %q", devID)
	}

	if err := ReconcileReferenceProviderRegistryAt(stateDir, dev); err != nil {
		t.Fatal(err)
	}
	registry, err = store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(registry.Bindings) != 2 {
		t.Fatalf("reconciling dev removed prod: %#v", registry.Bindings)
	}

	if err := ReleaseApplicationProviderRegistryAt(stateDir, dev); err != nil {
		t.Fatal(err)
	}
	registry, err = store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(registry.Bindings) != 1 || registry.Bindings[0].Environment != "prod" {
		t.Fatalf("destroying dev changed prod binding: %#v", registry.Bindings)
	}
	if len(registry.Instances) != 2 {
		t.Fatalf("destroying dev discarded retained shared provider ownership: %#v", registry.Instances)
	}
	for _, instance := range registry.Instances {
		if (instance.ID != devID && instance.ID != prodID) || instance.OwnerEnvironment != "" {
			t.Fatalf("destroying dev changed shared provider instance: %#v", instance)
		}
	}
}

func TestProviderRegistryMigratesLegacyEnvironmentlessBindingOnReconcile(t *testing.T) {
	stateDir := t.TempDir()
	m := New("demo", "dev", true, false, false)
	store, err := referenceProviderRegistryStoreAt(stateDir)
	if err != nil {
		t.Fatal(err)
	}

	registry := capability.NewRegistry()
	resource := capability.Resource{
		Application: m.Name,
		Kind:        capability.SQL,
		Name:        "default",
		Provider:    capability.ProviderPostgreSQL,
	}
	instance, err := referenceProviderInstance(m, resource)
	if err != nil {
		t.Fatal(err)
	}
	instance.OwnerEnvironment = ""
	if err := registry.Register(instance); err != nil {
		t.Fatal(err)
	}
	if err := registry.Bind(resource, m.ApplicationID, instance.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(registry); err != nil {
		t.Fatal(err)
	}

	if err := ReconcileReferenceProviderRegistryAt(stateDir, m); err != nil {
		t.Fatal(err)
	}
	registry, err = store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(registry.Bindings) != 1 || registry.Bindings[0].Environment != "dev" {
		t.Fatalf("legacy binding was not migrated: %#v", registry.Bindings)
	}
	expectedID := sharedProviderInstanceID(capability.ProviderPostgreSQL, "environment:dev")
	if len(registry.Instances) != 1 || registry.Instances[0].ID != expectedID || registry.Instances[0].OwnerEnvironment != "" {
		t.Fatalf("shared provider instance changed during binding migration: %#v", registry.Instances)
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
	// The live app must be retained by the instance-referenced rule: its binding
	// still names a live shared instance, so the empty Target cannot drop it.
	collectDanglingBindings(&live)
	if len(live.Bindings) != 1 {
		t.Fatalf("live binding unexpectedly dropped: %#v", live.Bindings)
	}
	if live.Bindings[0].ProviderInstanceID != shared.ID {
		t.Fatalf("live binding identity changed during garbage collection: %#v", live.Bindings[0])
	}

	// A binding whose provider instance was pruned in an interrupted destroy
	// references a ghost instance that no longer exists: it is phantom garbage
	// and must be dropped in the same pass, even with an empty Target.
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
