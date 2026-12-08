package application

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/shared"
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
	if err == nil || !strings.Contains(err.Error(), "provider registry version 99 was written by a newer BaseHarbor") {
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

func TestStateWriterReleaseRoundTrip(t *testing.T) {
	previous := shared.WriterRelease()
	t.Cleanup(func() { shared.SetWriterRelease(previous) })
	shared.SetWriterRelease("0.4.28")

	store := Store{Root: t.TempDir()}
	now := time.Now().UTC()

	backup := BackupMetadata{
		Version: LastBackupMetadataVersion, ApplicationID: "11111111-1111-4111-8111-111111111111",
		DeploymentID: "22222222-2222-4222-8222-422222222222", Application: "demo", Environment: "dev",
		CreatedAt: now, ArchivePath: filepath.Join(store.Root, "demo", "backup.tar"),
	}
	if err := store.RecordLastBackup(backup); err != nil {
		t.Fatal(err)
	}
	assertWrittenByRecorded(t, filepath.Join(store.Root, "demo", lastBackupMetadataName), "v0.4.28")
	savedBackup, err := store.LastBackup("demo")
	if err != nil {
		t.Fatal(err)
	}
	if savedBackup.WrittenBy != "v0.4.28" || savedBackup.Version != LastBackupMetadataVersion {
		t.Fatalf("unexpected backup metadata: schema %d, writer %q", savedBackup.Version, savedBackup.WrittenBy)
	}

	update := UpdateMetadata{
		Version: LastUpdateMetadataVersion, Application: "demo", Environment: "dev", UpdatedAt: now,
		Branch: "main", Upstream: "origin/main", FromRevision: "1111111", ToRevision: "2222222", Result: "ready",
	}
	if err := store.RecordLastUpdate(update); err != nil {
		t.Fatal(err)
	}
	assertWrittenByRecorded(t, filepath.Join(store.Root, "demo", lastUpdateMetadataName), "v0.4.28")
	savedUpdate, err := store.LastUpdate("demo")
	if err != nil {
		t.Fatal(err)
	}
	if savedUpdate.WrittenBy != "v0.4.28" || savedUpdate.Version != LastUpdateMetadataVersion {
		t.Fatalf("unexpected update metadata: schema %d, writer %q", savedUpdate.Version, savedUpdate.WrittenBy)
	}

	recovery := RecoveryMetadata{
		Version: LastRecoveryMetadataVersion, ApplicationID: "11111111-1111-4111-8111-111111111111",
		DeploymentID: "22222222-2222-4222-8222-422222222222", Application: "demo", Environment: "dev",
		RestoredAt: now, BackupCreatedAt: now, ArchivePath: backup.ArchivePath,
	}
	if err := store.RecordLastRecovery(recovery); err != nil {
		t.Fatal(err)
	}
	assertWrittenByRecorded(t, filepath.Join(store.Root, "demo", lastRecoveryMetadataName), "v0.4.28")
	savedRecovery, err := store.LastRecovery("demo")
	if err != nil {
		t.Fatal(err)
	}
	if savedRecovery.WrittenBy != "v0.4.28" || savedRecovery.Version != LastRecoveryMetadataVersion {
		t.Fatalf("unexpected recovery metadata: schema %d, writer %q", savedRecovery.Version, savedRecovery.WrittenBy)
	}
}

func TestStateVersionMismatchReportsWriterRelease(t *testing.T) {
	for _, test := range []struct {
		name       string
		validate   func() error
		wantWriter string
	}{
		{
			"backup metadata",
			func() error {
				return BackupMetadata{Version: 0, WrittenBy: "v0.4.22"}.Validate()
			},
			"v0.4.22",
		},
		{
			"update metadata",
			func() error {
				return UpdateMetadata{Version: 5}.Validate()
			},
			"unrecorded",
		},
		{
			"recovery metadata",
			func() error {
				return RecoveryMetadata{Version: 0, WrittenBy: "dev"}.Validate()
			},
			"unrecorded",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := test.validate()
			if !shared.IsVersionMismatch(err) {
				t.Fatalf("expected typed version mismatch, got %v", err)
			}
			if !strings.Contains(err.Error(), "writer release: "+test.wantWriter) {
				t.Fatalf("missing release in %q", err.Error())
			}
		})
	}
}

func assertWrittenByRecorded(t *testing.T, path, writer string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var recorded map[string]any
	if err := json.Unmarshal(raw, &recorded); err != nil {
		t.Fatal(err)
	}
	if recorded["written_by"] != writer {
		t.Fatalf("saved metadata missing the writer release: %s", raw)
	}
	if !strings.Contains(string(raw), `"written_by": "`+writer+`"`) {
		t.Fatalf("saved metadata writer stamp malformed: %s", raw)
	}
}
