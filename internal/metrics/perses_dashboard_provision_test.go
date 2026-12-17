package metrics

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/observability"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// TestPersesDashboardProvisionWritesEligibleDashboard proves the export
// CONSUMER of card 0428-181 (P4 of review 1650): a selected, VERIFIED Perses
// surface with a non-forgeable identity witness exports its eligible dashboard
// JSON under providers/management-ui/perses/provisioning/dashboards/ — the same
// sibling-of-runtime projection root the datasource materializer writes beside
// (0428-083 F1) — and the written resource is a kind-loaded Perses Dashboard.
//
// This is the "ZERO production consumers" fix: the catalog was built and unit
// tested, but never wrote a single dashboard. The gate is the REAL per-target
// probe (overridden to "verified" here) plus the identity witness, so the
// positive case exercises the real provision path end to end.
func TestPersesDashboardProvisionWritesEligibleDashboard(t *testing.T) {
	state := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", state)
	t.Setenv(application.ProviderScopeEnv(capability.ProviderKeycloak), string(capability.ScopeShared))
	t.Setenv(application.ProviderSharingBoundaryEnv(capability.ProviderKeycloak), "core")
	stubKeycloakCurrentEvidence(t, true, nil)
	const targetName = "docker-dev"
	targetStateRoot, err := deployment.TargetStateRoot(targetName)
	if err != nil {
		t.Fatalf("resolve target state root: %v", err)
	}
	m := application.New("perses-identity", "dev", true, false, false)
	m.Services.ObservabilityManagementUI = true
	m.Services.Perses = true
	m.Services.Identity = true
	foreign := m
	foreign.Name = "foreign-perses-target"

	runtimeDir := filepath.Join(filepath.Clean(state), m.Name, "runtime")
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// The gate: a "verified" backend probe AND the real target-bound identity
	// witness. Only the live backend probe is stubbed; the identity path proves
	// the production record shape used by export and status.
	originalProbe := persesBackendProbe
	t.Cleanup(func() { persesBackendProbe = originalProbe })
	persesBackendProbe = func(application.Manifest) (persesInfraProbe, error) { return verifiedPersesInfraProbe{}, nil }
	ownProject := bhruntime.TargetInstallationProject(targetName)
	foreignProject := bhruntime.TargetInstallationProject("other-dev")
	foreignStateRoot, err := deployment.TargetStateRoot("other-dev")
	if err != nil {
		t.Fatalf("resolve foreign target state root: %v", err)
	}
	seedKeycloakMetricsSourceForTarget(t, m.Name, ownProject, targetStateRoot, targetName)
	seedKeycloakMetricsSourceForTarget(t, foreign.Name, foreignProject, foreignStateRoot, "other-dev")
	// The per-target probe gates on a VERIFIED Prometheus datasource, so the
	// fail-closed dashboard build requires a materialized Prometheus provider
	// (BuildPersesPrometheusDatasource + persesPrometheusDatasourceEndpoint read
	// the materialized provider from BASEHARBOR_STATE_DIR). Seed one here with an
	// authorized source, exactly like TestPersesBackendAnswersStatusAnswering
	//TargetReportsVerified, so the verified probe path resolves instead of
	// failing closed to configured_unverified.
	persesMaterializeProvider(t, m, persesProviderSource("tempo:runtime", capability.ProviderTempo))
	ownSourceID := keycloakMetricsSourceID(m, targetStateRoot, targetName)
	foreignSourceID := keycloakMetricsSourceID(foreign, foreignStateRoot, "other-dev")
	if ownSourceID != "keycloak:"+ownProject+"@"+targetName || foreignSourceID != "keycloak:"+foreignProject+"@other-dev" || ownSourceID == foreignSourceID {
		t.Fatalf("resolved Keycloak source IDs = own %q foreign %q, want target-owned IDs", ownSourceID, foreignSourceID)
	}

	root := datasourceProjectionRoot(runtimeDir)
	if err := persesDashboardProvisionForLifecycle(t.Context(), m, runtimeDir, targetName); err != nil {
		t.Fatalf("persesDashboardProvisionForLifecycle: %v", err)
	}

	// The dashboard JSON must sit at the derivation the seam owns, and the
	// writer/reader must agree on the path (F1).
	dir := filepath.Join(root, persesDatasourceProvisioningDir, persesDashboardProvisioningFolder)
	path := filepath.Join(dir, "keycloak-identity.json")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("eligible dashboard not exported: %v", err)
	}

	// The written resource is a kind-loaded Perses Dashboard: kind + metadata
	// resolve by name, exactly the loader's resolution key.
	projectPath := filepath.Join(root, persesDatasourceProvisioningDir, "project-"+PersesInfraProject+".json")
	projectRaw, err := os.ReadFile(projectPath)
	if err != nil {
		t.Fatalf("qualified dashboard must provision its parent Perses project: %v", err)
	}
	var project struct {
		Kind     string `json:"kind"`
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(projectRaw, &project); err != nil {
		t.Fatalf("decode provisioned Perses project: %v", err)
	}
	if project.Kind != "Project" || project.Metadata.Name != PersesInfraProject {
		t.Fatalf("provisioned Perses project = kind %q name %q, want Project %q", project.Kind, project.Metadata.Name, PersesInfraProject)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var resource PersesDashboard
	if err := json.Unmarshal(raw, &resource); err != nil {
		t.Fatalf("exported dashboard is not valid Perses JSON: %v", err)
	}
	if resource.Kind != PersesDashboardKind {
		t.Fatalf("exported dashboard kind = %q, want %q", resource.Kind, PersesDashboardKind)
	}
	if resource.Metadata.Name != "keycloak-identity" {
		t.Fatalf("exported dashboard name = %q, want %q", resource.Metadata.Name, "keycloak-identity")
	}
	// The projected resource pins its parent project (0428-181 REVISE F2): the
	// provisioning loader refuses a project-scoped resource whose project does
	// not exist, and the Gateway API read path is project-scoped, so the
	// resource must carry the project explicitly.
	if resource.Metadata.Project != PersesInfraProject {
		t.Fatalf("exported dashboard project = %q, want %q", resource.Metadata.Project, PersesInfraProject)
	}
	if len(resource.Spec.Datasources) != 0 {
		t.Fatalf("exported dashboard must not define local datasources when Perses local datasources are disabled")
	}
	panel, ok := resource.Spec.Panels["keycloak-request-rate"]
	if !ok {
		t.Fatal("exported dashboard lacks the Keycloak request-rate panel")
	}
	if len(panel.Spec.Queries) != 1 {
		t.Fatalf("Keycloak request-rate query count = %d, want 1", len(panel.Spec.Queries))
	}
	querySpec := panel.Spec.Queries[0].Spec.Plugin.Spec
	var query struct {
		Query string `json:"query"`
	}
	if err := json.Unmarshal(querySpec, &query); err != nil {
		t.Fatalf("decode identity query: %v", err)
	}
	var pluginSpec struct {
		Datasource PersesDatasourceRef `json:"datasource"`
	}
	if err := json.Unmarshal(panel.Spec.Queries[0].Spec.Plugin.Spec, &pluginSpec); err != nil {
		t.Fatalf("decode identity plugin spec: %v", err)
	}
	if pluginSpec.Datasource.Kind != PersesDatasourcePrometheus ||
		pluginSpec.Datasource.Name != PersesDatasourceProvisioningResourceName {
		t.Fatalf("identity datasource = %#v, want global %q", pluginSpec.Datasource, PersesDatasourceProvisioningResourceName)
	}
	wantQuery := `sum(rate(http_server_requests_seconds_count{job="baseharbor-providers",baseharbor_provider="keycloak",baseharbor_source=` + strconv.Quote(ownSourceID) + `}[5m]))`
	if query.Query != wantQuery {
		t.Fatalf("identity query = %q, want target-bound query %q", query.Query, wantQuery)
	}
	foreignQuery := keycloakIdentityRequestRateQuery(foreign, foreignStateRoot, "other-dev")
	if query.Query == foreignQuery || strings.Contains(query.Query, foreignSourceID) {
		t.Fatalf("identity query for %q leaked onto foreign target %q: %q", m.Name, foreign.Name, query.Query)
	}
}

// TestPersesDashboardAvailabilityRequiresVerifiedPerses pins the resolved-status
// gate: the same real Target signal is sufficient only after Perses itself is
// verified; configured_unverified remains unavailable.
func TestPersesDashboardAvailabilityRequiresVerifiedPerses(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("BASEHARBOR_TARGET", "")
	stubKeycloakCurrentEvidence(t, true, nil)
	const targetName = "docker-dev"
	targetStateRoot, err := deployment.TargetStateRoot(targetName)
	if err != nil {
		t.Fatalf("resolve target state root: %v", err)
	}
	m := manifestForIdentityDashboardWitness("perses-status-gate", "perses-status-gate")
	placement, err := application.ResolveProviderPlacement(m, capability.ProviderKeycloak)
	if err != nil {
		t.Fatalf("resolve identity placement: %v", err)
	}
	project := bhruntime.TargetInstallationProject(targetName)
	seedKeycloakMetricsSourceForPlacement(t, m.Name, project, targetStateRoot, targetName, placement)
	if witness := IdentityDashboardWitnessAt(m, placement, targetStateRoot, targetName); !witness.NonForgeableAvailable() {
		t.Fatalf("test premise: target-bound Keycloak signal must be available, got %+v", witness)
	}

	unverified := capability.PersesStatusConfiguredUnverified
	unverifiedEntry := PersesDashboardAvailabilityAt(operatorauth.WithVerifiedTestOperator(t.Context()), m, targetStateRoot, targetName, &unverified)["keycloak-identity"]
	if unverifiedEntry.Available != PersesDashboardUnavailable {
		t.Fatalf("configured_unverified must report identity dashboard unavailable, got %+v", unverifiedEntry)
	}
	if !strings.Contains(unverifiedEntry.Reason, "not verified") {
		t.Fatalf("configured_unverified reason must name the Perses verification gap, got %q", unverifiedEntry.Reason)
	}

	verified := capability.PersesStatusVerified
	verifiedEntry := PersesDashboardAvailabilityAt(operatorauth.WithVerifiedTestOperator(t.Context()), m, targetStateRoot, targetName, &verified)["keycloak-identity"]
	if verifiedEntry.Available != PersesDashboardAvailable {
		t.Fatalf("verified Perses with target-bound signal must report identity dashboard available, got %+v", verifiedEntry)
	}
}

func seedPersesKeycloakSignal(t *testing.T, m application.Manifest, id string) {
	seedPersesKeycloakSignalAt(t, m, id, "keycloak:9000", "/metrics")
}

func seedPersesKeycloakSignalAt(t *testing.T, m application.Manifest, id, target, path string) {
	t.Helper()
	placement, err := application.ResolveProviderPlacement(m, capability.ProviderKeycloak)
	if err != nil {
		t.Fatalf("resolve canonical Keycloak provider placement: %v", err)
	}
	network, err := application.IdentityProviderNetworkNameForPlacement(m, "", placement)
	if err != nil {
		t.Fatalf("resolve canonical Keycloak provider network: %v", err)
	}
	if err := observability.Update(observability.MetricsSource{
		ID: id, Provider: capability.ProviderKeycloak, Class: observability.SourcePlatformProvider,
		Scope: capability.ScopeShared, OwnerApplication: m.Name, Network: network, Target: target, Path: path,
	}); err != nil {
		t.Fatalf("seed target-owned Keycloak signal: %v", err)
	}
}

func TestPersesDashboardSourceReducerFailsClosed(t *testing.T) {
	cases := []struct {
		name    string
		sources []struct{ id, target, path string }
	}{
		{name: "missing"},
		{name: "wrong target", sources: []struct{ id, target, path string }{{"keycloak:wrong-target", "foreign-keycloak:9000", "/metrics"}}},
		{name: "multiple owner sources", sources: []struct{ id, target, path string }{
			{"keycloak:own-target", "keycloak:9000", "/metrics"},
			{"keycloak:second-target", "foreign-keycloak:9000", "/metrics"},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			t.Setenv("BASEHARBOR_STATE_DIR", state)
			t.Setenv(application.ProviderScopeEnv(capability.ProviderKeycloak), string(capability.ScopeShared))
			const targetName = "docker-dev"
			targetStateRoot, err := deployment.TargetStateRoot(targetName)
			if err != nil {
				t.Fatalf("resolve target state root: %v", err)
			}
			m := application.New("perses-reducer-"+strings.ReplaceAll(tc.name, " ", "-"), "dev", true, false, false)
			for _, source := range tc.sources {
				seedPersesKeycloakSignalAt(t, m, source.id, source.target, source.path)
			}
			if got := keycloakMetricsSourceID(m, targetStateRoot, targetName); got != "" {
				t.Fatalf("source reducer = %q, want fail-closed empty result for %s", got, tc.name)
			}
		})
	}
}

// TestKeycloakProducerTargetResolvesForExportAndFileSD feeds the production
// runtime:// record shape through both consumers that must agree on the dialable
// endpoint: the identity-dashboard source reducer and Prometheus file_sd.
func TestKeycloakProducerTargetResolvesForExportAndFileSD(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv(application.ProviderScopeEnv(capability.ProviderKeycloak), string(capability.ScopeShared))
	t.Setenv(application.ProviderSharingBoundaryEnv(capability.ProviderKeycloak), "core")
	const targetName = "docker-dev"
	targetStateRoot, err := deployment.TargetStateRoot(targetName)
	if err != nil {
		t.Fatalf("resolve target state root: %v", err)
	}
	m := application.New("perses-scrape-target", "dev", true, false, false)
	project := bhruntime.TargetInstallationProject(targetName)
	source := seedKeycloakMetricsSourceForTarget(t, m.Name, project, targetStateRoot, targetName)
	source.Network += "-metrics"
	source.Security = observability.Security{
		TLSRequired: true,
		TrustFile:   filepath.Join(targetStateRoot, "identity-ca.pem"),
		ServerName:  "bh-dev-" + project + "-identity-metrics",
	}
	if err := observability.UpdateSignal(source); err != nil {
		t.Fatal(err)
	}

	wantID := "keycloak:" + project + "@" + targetName
	if got := keycloakMetricsSourceID(m, targetStateRoot, targetName); got != wantID {
		t.Fatalf("export source reducer = %q, want producer record %q", got, wantID)
	}
	placement, err := application.ResolveProviderPlacement(m, capability.ProviderKeycloak)
	if err != nil {
		t.Fatalf("resolve Keycloak placement: %v", err)
	}
	sources, err := observability.ListMetrics(placement, []string{m.Name}, true, true, m.Environment)
	if err != nil {
		t.Fatalf("list metrics sources: %v", err)
	}
	var found *observability.MetricsSource
	for _, source := range sources {
		if source.ID == wantID {
			candidate := source
			found = &candidate
			break
		}
	}
	if found == nil {
		t.Fatalf("producer record %q was not listed for export", wantID)
	}
	payload, err := targetGroupPayload(*found)
	if err != nil {
		t.Fatalf("project file_sd target: %v", err)
	}
	var groups []targetGroup
	if err := json.Unmarshal(payload, &groups); err != nil {
		t.Fatalf("decode file_sd payload: %v", err)
	}
	if len(groups) != 1 || len(groups[0].Targets) != 1 || groups[0].Targets[0] != source.Security.ServerName+":9000" {
		t.Fatalf("file_sd targets = %#v, want the dialable Keycloak endpoint", groups)
	}
	if groups[0].Labels["baseharbor_source"] != wantID || groups[0].Labels["job"] != "baseharbor-providers" {
		t.Fatalf("file_sd labels = %#v, want the producer source in the provider job", groups[0].Labels)
	}
}

// TestKeycloakMetricsSourceIDSelectsSameAppAcrossTargets is the shared-Target
// regression for the dashboard source reducer: the same application name and
// environment can be deployed on several Targets, and each Target's query must
// select its own registration rather than failing on an owner-only ambiguity.
func TestKeycloakMetricsSourceIDSelectsSameAppAcrossTargets(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv(application.ProviderScopeEnv(capability.ProviderKeycloak), string(capability.ScopeShared))
	t.Setenv(application.ProviderSharingBoundaryEnv(capability.ProviderKeycloak), "core")
	m := application.New("same-app-different-targets", "dev", true, false, false)

	firstRoot, err := deployment.TargetStateRoot("docker-dev")
	if err != nil {
		t.Fatalf("resolve first target state root: %v", err)
	}
	secondRoot, err := deployment.TargetStateRoot("other-dev")
	if err != nil {
		t.Fatalf("resolve second target state root: %v", err)
	}
	firstProject := bhruntime.TargetInstallationProject("docker-dev")
	secondProject := bhruntime.TargetInstallationProject("other-dev")
	seedKeycloakMetricsSourceForTarget(t, m.Name, firstProject, firstRoot, "docker-dev")
	seedKeycloakMetricsSourceForTarget(t, m.Name, secondProject, secondRoot, "other-dev")

	firstID := keycloakMetricsSourceID(m, firstRoot, "docker-dev")
	secondID := keycloakMetricsSourceID(m, secondRoot, "other-dev")
	if firstID != "keycloak:"+firstProject+"@docker-dev" || secondID != "keycloak:"+secondProject+"@other-dev" || firstID == secondID {
		t.Fatalf("source IDs = first %q second %q, want distinct Target-bound IDs", firstID, secondID)
	}
	firstQuery := keycloakIdentityRequestRateQuery(m, firstRoot, "docker-dev")
	secondQuery := keycloakIdentityRequestRateQuery(m, secondRoot, "other-dev")
	if !strings.Contains(firstQuery, firstID) || strings.Contains(firstQuery, secondID) ||
		!strings.Contains(secondQuery, secondID) || strings.Contains(secondQuery, firstID) {
		t.Fatalf("queries leaked across Targets: first=%q second=%q", firstQuery, secondQuery)
	}
}

// TestPersesDashboardProvisionForeignTargetWitnessWritesNothing proves export
// uses the target-bound witness: a valid signal for another Target cannot make
// this deployment's identity dashboard eligible.
func TestPersesDashboardProvisionForeignTargetWitnessWritesNothing(t *testing.T) {
	state := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", state)
	t.Setenv(application.ProviderScopeEnv(capability.ProviderKeycloak), string(capability.ScopeShared))
	t.Setenv(application.ProviderSharingBoundaryEnv(capability.ProviderKeycloak), "core")
	stubKeycloakCurrentEvidence(t, true, nil)
	const targetName = "docker-dev"
	if _, err := deployment.TargetStateRoot(targetName); err != nil {
		t.Fatalf("resolve target state root: %v", err)
	}
	foreignRoot, err := deployment.TargetStateRoot("other-dev")
	if err != nil {
		t.Fatalf("resolve foreign target state root: %v", err)
	}
	m := application.New("perses-foreign-target", "dev", true, false, false)
	m.Services.ObservabilityManagementUI = true
	m.Services.Perses = true
	m.Services.Identity = true
	runtimeDir := filepath.Join(state, m.Name, "runtime")
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		t.Fatal(err)
	}

	originalProbe := persesBackendProbe
	t.Cleanup(func() { persesBackendProbe = originalProbe })
	persesBackendProbe = func(application.Manifest) (persesInfraProbe, error) { return verifiedPersesInfraProbe{}, nil }
	seedKeycloakMetricsSourceForTarget(
		t,
		m.Name,
		bhruntime.TargetInstallationProject("other-dev"),
		foreignRoot,
		"other-dev",
	)
	persesMaterializeProvider(t, m, persesProviderSource("tempo:runtime", capability.ProviderTempo))

	if err := persesDashboardProvisionForLifecycle(t.Context(), m, runtimeDir, targetName); err != nil {
		t.Fatalf("provision foreign-target case: %v", err)
	}
	path := filepath.Join(datasourceProjectionRoot(runtimeDir), persesDatasourceProvisioningDir, persesDashboardProvisioningFolder, "keycloak-identity.json")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("foreign Target signal must not export this Target's identity dashboard, stat err = %v", err)
	}
}

func TestPersesDashboardProvisionWithoutIdentityWitnessWritesNothing(t *testing.T) {
	state := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", state)
	m := application.New("perses-no-identity-witness", "dev", true, false, false)
	m.Services.ObservabilityManagementUI = true
	m.Services.Perses = true
	m.Services.Identity = true
	runtimeDir := filepath.Join(state, m.Name, "runtime")
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		t.Fatal(err)
	}

	originalProbe := persesBackendProbe
	originalWitness := identitySelectionWitness
	t.Cleanup(func() {
		persesBackendProbe = originalProbe
		identitySelectionWitness = originalWitness
	})
	persesBackendProbe = func(application.Manifest) (persesInfraProbe, error) { return verifiedPersesInfraProbe{}, nil }
	identitySelectionWitness = func(_ context.Context, _ application.Manifest, _, _ string) capability.IdentitySelectionWitness {
		return capability.NewIdentitySelectionWitness(true, true, true, false)
	}

	if err := persesDashboardProvisionForLifecycle(t.Context(), m, runtimeDir, "docker-dev"); err != nil {
		t.Fatalf("persesDashboardProvisionForLifecycle: %v", err)
	}
	path := filepath.Join(datasourceProjectionRoot(runtimeDir), persesDatasourceProvisioningDir, persesDashboardProvisioningFolder, "keycloak-identity.json")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("identity dashboard without target authorization must not be exported, stat err = %v", err)
	}
}

// TestPersesDashboardProvisionDeselectedWritesNothing proves the fail-closed
// selection axis: a deselected Perses surface exports no dashboard and clears
// any stale dashboard (a dropped-but-unverified dashboard must never reach
// Perses).
func TestPersesDashboardProvisionDeselectedWritesNothing(t *testing.T) {
	state := t.TempDir()
	m := application.New("perses-deselect", "dev", false, false, false)
	m.Services.ObservabilityManagementUI = true
	m.Services.Perses = false

	runtimeDir := filepath.Join(filepath.Clean(state), m.Name, "runtime")
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Seed a stale dashboard to prove the deselected surface clears it.
	root := datasourceProjectionRoot(runtimeDir)
	staleDir := filepath.Join(root, persesDatasourceProvisioningDir, persesDashboardProvisioningFolder)
	if err := os.MkdirAll(staleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staleDir, "keycloak-identity.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	originalProbe := persesBackendProbe
	originalWitness := identitySelectionWitness
	t.Cleanup(func() {
		persesBackendProbe = originalProbe
		identitySelectionWitness = originalWitness
	})
	persesBackendProbe = func(application.Manifest) (persesInfraProbe, error) { return verifiedPersesInfraProbe{}, nil }
	identitySelectionWitness = func(_ context.Context, _ application.Manifest, _, _ string) capability.IdentitySelectionWitness {
		return capability.NewIdentitySelectionWitness(true, true, true, true)
	}

	if err := persesDashboardProvisionForLifecycle(t.Context(), m, runtimeDir, ""); err != nil {
		t.Fatalf("provision: %v", err)
	}
	if _, err := os.Stat(filepath.Join(staleDir, "keycloak-identity.json")); !os.IsNotExist(err) {
		t.Fatalf("deselected surface must clear stale dashboard, file still present: %v", err)
	}
}

// TestPersesDashboardProvisionUnverifiedWritesNothing proves the fail-closed
// probe axis: a selected but UNVERIFIED Perses surface (the real per-target
// probe answers no rows) exports no dashboard and clears any stale dashboard —
// "verified" is a probe result only, never an assumed exporter.
func TestPersesDashboardProvisionUnverifiedWritesNothing(t *testing.T) {
	state := t.TempDir()
	m := application.New("perses-unverified", "dev", true, false, false)
	m.Services.ObservabilityManagementUI = true
	m.Services.Perses = true
	m.Services.Identity = true

	runtimeDir := filepath.Join(filepath.Clean(state), m.Name, "runtime")
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		t.Fatal(err)
	}

	root := datasourceProjectionRoot(runtimeDir)
	staleDir := filepath.Join(root, persesDatasourceProvisioningDir, persesDashboardProvisioningFolder)
	if err := os.MkdirAll(staleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staleDir, "prometheus-targets.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	originalProbe := persesBackendProbe
	originalWitness := identitySelectionWitness
	t.Cleanup(func() {
		persesBackendProbe = originalProbe
		identitySelectionWitness = originalWitness
	})
	// "unverified" probe: every panel series answers no rows, so the surface
	// never reports verified and exports nothing.
	persesBackendProbe = func(application.Manifest) (persesInfraProbe, error) { return unavailablePersesInfraProbe{}, nil }
	identitySelectionWitness = func(_ context.Context, _ application.Manifest, _, _ string) capability.IdentitySelectionWitness {
		return capability.NewIdentitySelectionWitness(true, true, true, true)
	}

	if err := persesDashboardProvisionForLifecycle(t.Context(), m, runtimeDir, ""); err != nil {
		t.Fatalf("provision: %v", err)
	}
	if _, err := os.Stat(filepath.Join(staleDir, "prometheus-targets.json")); !os.IsNotExist(err) {
		t.Fatalf("unverified surface must clear stale dashboard, file still present: %v", err)
	}
}

// TestPersesDashboardProvisionRealProbeWithoutStubFailsClosed is the
// review-20cb0051 P1 regression: the lifecycle's REAL probe seam, NOT stubbed,
// must never crash the production provision path. The former
// realPersesBackendProbe returned a zero-value httpClientSeriesProbe with a
// NIL client: once the fail-closed build gates passed (materialized provider +
// authorized sources), the first panel query reached queryUp's client.Do and
// dereferenced nil inside application.EnsureRuntime; the native test's stub
// probe hid that shape. The real probe now resolves the manifest's OWN
// authenticated management client like the status path; a deployment whose
// service-access identity does not resolve in this process fails closed to the
// unverified verdict (stale projection removed, nothing exported) — never a
// panic, never a silent export.
func TestPersesDashboardProvisionRealProbeWithoutStubFailsClosed(t *testing.T) {
	state := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", state)
	t.Setenv(application.MetricsEnabledEnv, "true")
	m := application.New("perses-real-probe", "dev", true, false, false)
	m.Services.ObservabilityManagementUI = true
	m.Services.Perses = true
	m.Services.Identity = true
	runtimeDir := filepath.Join(state, m.Name, "runtime")
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// The REAL probe seam — no stub. The old nil-client probe panicked on the
	// first panel query for exactly this shape (materialized provider, no
	// resolvable service-access identity in this process).
	originalProbe := persesBackendProbe
	t.Cleanup(func() { persesBackendProbe = originalProbe })
	persesBackendProbe = realPersesBackendProbe

	// A materialized Prometheus provider: the fail-closed build gates pass and
	// the OLD probe would have reached queryUp with a nil client here.
	persesMaterializeProvider(t, m, persesProviderSource("tempo:runtime", capability.ProviderTempo))

	// A stale dashboard from a previous export must be torn down, never left
	// behind an unverified surface.
	root := datasourceProjectionRoot(runtimeDir)
	staleDir := filepath.Join(root, persesDatasourceProvisioningDir, persesDashboardProvisioningFolder)
	if err := os.MkdirAll(staleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stalePath := filepath.Join(staleDir, "keycloak-identity.json")
	if err := os.WriteFile(stalePath, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := persesDashboardProvisionForLifecycle(t.Context(), m, runtimeDir, "docker-dev"); err != nil {
		t.Fatalf("the real probe must fail closed without crashing the provision path: %v", err)
	}
	if _, err := os.Stat(stalePath); !os.IsNotExist(err) {
		t.Fatalf("the unresolvable real probe must clear the stale projection, stat err = %v", err)
	}
}

// TestPersesDashboardProvisionRealProbeWithoutProviderFailsClosed pins the
// same real seam for the unmaterialized shape: with no Prometheus provider at
// all, the probe resolution fails closed to the unverified verdict (the
// status path's endpoint-error mapping) — a controlled teardown, never a
// panic and never an export.
func TestPersesDashboardProvisionRealProbeWithoutProviderFailsClosed(t *testing.T) {
	state := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", state)
	t.Setenv(application.MetricsEnabledEnv, "true")
	m := application.New("perses-real-probe-nodata", "dev", true, false, false)
	m.Services.ObservabilityManagementUI = true
	m.Services.Perses = true
	m.Services.Identity = true
	runtimeDir := filepath.Join(state, m.Name, "runtime")
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		t.Fatal(err)
	}

	originalProbe := persesBackendProbe
	t.Cleanup(func() { persesBackendProbe = originalProbe })
	persesBackendProbe = realPersesBackendProbe

	if err := persesDashboardProvisionForLifecycle(t.Context(), m, runtimeDir, "docker-dev"); err != nil {
		t.Fatalf("the real probe without a materialized provider must fail closed: %v", err)
	}
	dir := filepath.Join(datasourceProjectionRoot(runtimeDir), persesDatasourceProvisioningDir, persesDashboardProvisioningFolder)
	if _, err := os.ReadDir(dir); !os.IsNotExist(err) {
		t.Fatalf("the unverified real-probe surface must not provision any dashboard, read err = %v", err)
	}
}

// TestPersesDashboardAvailabilityStaleEvidenceUnavailable is the review-20cb0051
// P1 status-face regression: even with a VERIFIED Perses surface and the
// Target's registry record standing, a Keycloak series that is not CURRENTLY
// answered (stale or unreachable) must report the identity dashboard
// unavailable — status may never claim an available identity dashboard whose
// own signal is not currently answered.
func TestPersesDashboardAvailabilityStaleEvidenceUnavailable(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("BASEHARBOR_TARGET", "")
	stubKeycloakCurrentEvidence(t, false, nil)
	const targetName = "docker-dev"
	targetStateRoot, err := deployment.TargetStateRoot(targetName)
	if err != nil {
		t.Fatalf("resolve target state root: %v", err)
	}
	m := manifestForIdentityDashboardWitness("perses-stale-evidence", "perses-stale-evidence")
	placement, err := application.ResolveProviderPlacement(m, capability.ProviderKeycloak)
	if err != nil {
		t.Fatalf("resolve identity placement: %v", err)
	}
	project := bhruntime.TargetInstallationProject(targetName)
	seedKeycloakMetricsSourceForPlacement(t, m.Name, project, targetStateRoot, targetName, placement)
	// The premise: the registry record stands (present) but is not current.
	witness := IdentityDashboardWitnessAt(m, placement, targetStateRoot, targetName)
	if !witness.MetricPresent || witness.MetricCurrent {
		t.Fatalf("test premise: the record must be present but not current, got %+v", witness)
	}
	verified := capability.PersesStatusVerified
	entry := PersesDashboardAvailabilityAt(operatorauth.WithVerifiedTestOperator(t.Context()), m, targetStateRoot, targetName, &verified)["keycloak-identity"]
	if entry.Available != PersesDashboardUnavailable {
		t.Fatalf("a verified Perses surface with a stale Keycloak series must report the identity dashboard unavailable, got %+v", entry)
	}
}

// TestPersesDashboardAvailabilityForeignTargetUnavailable is the review-20cb0051
// P1 foreign-series status regression: a verified Perses surface with ONLY a
// foreign Target's Keycloak record must report the identity dashboard
// unavailable — a foreign series never answers this Target's gate, on the
// status face as much as on the export face.
func TestPersesDashboardAvailabilityForeignTargetUnavailable(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("BASEHARBOR_TARGET", "")
	stubKeycloakCurrentEvidence(t, true, nil)
	const targetName = "docker-dev"
	targetStateRoot, err := deployment.TargetStateRoot(targetName)
	if err != nil {
		t.Fatalf("resolve target state root: %v", err)
	}
	foreignRoot, err := deployment.TargetStateRoot("other-dev")
	if err != nil {
		t.Fatalf("resolve foreign target state root: %v", err)
	}
	m := manifestForIdentityDashboardWitness("perses-foreign-evidence", "perses-foreign-evidence")
	placement, err := application.ResolveProviderPlacement(m, capability.ProviderKeycloak)
	if err != nil {
		t.Fatalf("resolve identity placement: %v", err)
	}
	// ONLY the foreign Target's record exists in the registry.
	seedKeycloakMetricsSourceForPlacement(t, m.Name, bhruntime.TargetInstallationProject("other-dev"), foreignRoot, "other-dev", placement)
	verified := capability.PersesStatusVerified
	entry := PersesDashboardAvailabilityAt(operatorauth.WithVerifiedTestOperator(t.Context()), m, targetStateRoot, targetName, &verified)["keycloak-identity"]
	if entry.Available != PersesDashboardUnavailable {
		t.Fatalf("a foreign Target's Keycloak record must not make the identity dashboard available, got %+v", entry)
	}
}

// TestPersesDashboardProvisionStaleEvidenceExportsNothing is the review-20cb0051
// P1 export-face regression: the verified probe and the standing registry
// record are not enough — when the concrete source's Keycloak series is not
// CURRENTLY answered, the lifecycle must not export the identity dashboard
// and must clear a stale one.
func TestPersesDashboardProvisionStaleEvidenceExportsNothing(t *testing.T) {
	state := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", state)
	t.Setenv(application.ProviderScopeEnv(capability.ProviderKeycloak), string(capability.ScopeShared))
	t.Setenv(application.ProviderSharingBoundaryEnv(capability.ProviderKeycloak), "core")
	stubKeycloakCurrentEvidence(t, false, nil)
	const targetName = "docker-dev"
	targetStateRoot, err := deployment.TargetStateRoot(targetName)
	if err != nil {
		t.Fatalf("resolve target state root: %v", err)
	}
	m := application.New("perses-stale-export", "dev", true, false, false)
	m.Services.ObservabilityManagementUI = true
	m.Services.Perses = true
	m.Services.Identity = true
	runtimeDir := filepath.Join(state, m.Name, "runtime")
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A stale dashboard from a previous export must be cleared, never left
	// behind an unverified signal.
	root := datasourceProjectionRoot(runtimeDir)
	staleDir := filepath.Join(root, persesDatasourceProvisioningDir, persesDashboardProvisioningFolder)
	if err := os.MkdirAll(staleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stalePath := filepath.Join(staleDir, "keycloak-identity.json")
	if err := os.WriteFile(stalePath, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	originalProbe := persesBackendProbe
	t.Cleanup(func() { persesBackendProbe = originalProbe })
	persesBackendProbe = func(application.Manifest) (persesInfraProbe, error) { return verifiedPersesInfraProbe{}, nil }
	seedKeycloakMetricsSourceForTarget(t, m.Name, bhruntime.TargetInstallationProject(targetName), targetStateRoot, targetName)
	persesMaterializeProvider(t, m, persesProviderSource("tempo:runtime", capability.ProviderTempo))

	if err := persesDashboardProvisionForLifecycle(t.Context(), m, runtimeDir, targetName); err != nil {
		t.Fatalf("persesDashboardProvisionForLifecycle: %v", err)
	}
	if _, err := os.Stat(stalePath); !os.IsNotExist(err) {
		t.Fatalf("a stale identity dashboard must not survive a stale-evidence run, stat err = %v", err)
	}
}

// TestPersesDashboardProvisionerRegistersOnApplicationSeam is the 0428-181
// regression for the latent seam split: the metrics package and the application
// lifecycle used to each hold an identically named persesDashboardProvisioner
// atomic.Pointer, and the metrics init wrote into the wrong (metrics-private)
// one, so ensurePersesDashboardRuntime always saw a nil seam and fell back to an
// empty dashboards folder, exporting the verified identity dashboard to no one.
// The registration must land in application.persesDashboardProvisioner — the
// variable ensurePersesDashboardRuntime actually loads — so a selected, verified
// surface projects its dashboards through the real lifecycle path, not the
// no-seam fallback.
func TestPersesDashboardProvisionerRegistersOnApplicationSeam(t *testing.T) {
	if application.PersesDashboardProvisionerLoaded() {
		// A prior test in this binary may have already registered; the init runs
		// once per package, so the seam is expected loaded here too.
		return
	}
	// The metrics init (RegisterPersesDashboardProvisioner)
	// must have wired the application-side seam during package init.
	if !application.PersesDashboardProvisionerLoaded() {
		t.Fatalf("the metrics provisioner did not register on the application seam (0428-181 seam split): ensurePersesDashboardRuntime would fall back to an empty dashboards folder")
	}
}

// persesInfraProbe stub answering "verified" for every panel series.
type verifiedPersesInfraProbe struct{}

func (verifiedPersesInfraProbe) querySeries(context.Context, string, string) (bool, error) {
	return true, nil
}
