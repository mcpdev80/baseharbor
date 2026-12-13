package metrics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/deployment"
)

// errorsIsNotExist is a local alias so the file reads os.IsNotExist-agnostic
// (errors.Is(err, os.ErrNotExist)); it is the only call site needing it and it
// keeps the fail-closed "absent is correct" semantics explicit and single-line.
func errorsIsNotExist(err error) bool {
	return errors.Is(err, os.ErrNotExist)
}

// perses_dashboard_provision.go realises the dashboard CONSUMER of card 0428-181
// (P4 of review 1650): the Perses dashboard catalog is built (perses_dashboards.go)
// and its selection catalog + identity-selection witness are defined and unit
// tested (perses_selection.go), but nothing wrote a single dashboard through the
// apply/runtime path — the catalog had ZERO production consumers. This file wires
// the catalog into the real export path so a selected, verified identity surface
// actually PROVISIONS its dashboard to Perses instead of only reporting an
// availability verdict.
//
// PROVISION TARGET (Owner design, 0428-181). The Perses loader walks the mounted
// provisioning folder RECURSIVELY and accepts resources by their "kind", so a
// dashboard JSON under provisioning/dashboards/ loads through the EXISTING
// /etc/perses/provisioning mount with NO config.yaml change. The config builder
// (NewPersesDatasourceConfig, internal/metrics/perses_prometheus_datasource_runtime.go)
// is owned by review 1650 and stays untouched; the dashboards folder needs no
// second provisioning-folders entry because the loader already recurses it.
//
// GATE (Owner design, 0428-181). Only a SELECTED surface that the REAL
// per-target probe PersesBackendAnswersStatusNow reports VERIFIED exports any
// dashboard: a deselected or silent/not-probed/unverified surface writes nothing
// and cleans any stale dashboards (a dropped-but-unverified dashboard must never
// reach Perses). Eligible dashboard keys are chosen through the public, test
// pinned capability.FilterEligibleDashboards gate, which internally loops
// EligibleFor; the identity witness is passed so keycloak-identity fails closed
// when the four evidence flags are not all attested.
//
// WRITE-SET (0428-181). This is a NEW disjoint metrics file (AGENTS 4.3), so it
// does not touch perses_dashboards*.go, the config builder, or
// cmd/baha/app_status_result.go (all owned by review 1650): it only references
// their exported/same-package symbols.
//
// STRUCTURE (mirrors the 0428-083 datasource seam). internal/application cannot
// import internal/metrics (metrics imports application — a cycle), so the real
// probe+provision logic lives here, and internal/application/perses_runtime.go
// exposes the registration seam that INVOKES this provision step on the apply
// path plus the no-op guard when the surface is unselected.

// persesDashboardProvisioningFolder is the in-container-relative name of the
// dashboard provisioning subfolder the loader already recurses under the mounted
// /etc/perses/provisioning folder (no config.yaml entry needed).
const persesDashboardProvisioningFolder = "dashboards"

// persesDashboardProvisionForLifecycle is the apply-boundary entry the lifecycle
// seam (application.RegisterPersesDashboardProvisioner) calls: (manifest,
// application runtime dir, namespace). The runtime dir is the RuntimeFiles.Dir
// the lifecycle computed through application.RuntimeFilesFor — the one layout
// formula of this Core — so the dashboard projection root is its
// providers/management-ui/perses sibling, the SAME root the datasource
// materializer writes beside (F1): the compose render (whose context dir is that
// same runtime dir) mounts the whole provisioning tree, and the loader loads the
// dashboards/ subfolder recursively.

// persesDashboardProvisionForLifecycle is the apply-boundary entry the lifecycle
// seam calls: (manifest, application runtime dir, namespace). The runtime dir is
// the RuntimeFiles.Dir the lifecycle computed through application.RuntimeFilesFor
// — the one layout formula of this Core — so the dashboard projection root is its
// providers/management-ui/perses sibling, the SAME root the datasource
// materializer writes beside (F1): the compose render (whose context dir is that
// same runtime dir) mounts the whole provisioning tree, and the loader loads the
// dashboards/ subfolder recursively.
func persesDashboardProvisionForLifecycle(ctx context.Context, m application.Manifest, runtimeDir, namespace string) error {
	root := datasourceProjectionRoot(runtimeDir)
	// Fail-closed on the selection axis FIRST: a deselected surface must never
	// leave a stale dashboard behind a re-selected Perses would load, so the
	// whole dashboards subfolder is torn down.
	if !m.Services.ObservabilityManagementUI || !m.Services.Perses {
		return removePersesDashboardProjection(root)
	}
	// The REAL per-target probe. A selected, pinned surface that is silent,
	// not-probed, denied or erroring resolves to configured_unverified and MUST
	// not export a dashboard: "verified" is a probe result only, so pin
	// validation alone cannot promote it (the verified-only predicate in
	// perses_selection.go stays untouched). The dashboards subfolder is removed
	// so a previously-verified surface that now stands silent exports nothing.
	//
	// The probe resolves its authenticated provider HTTP client from THIS
	// manifest (review 20cb0051 P1): a probe that cannot be resolved — no
	// materialized Prometheus endpoint, no authorized client — is the SAME
	// controlled unverified verdict the status path maps an endpoint error to
	// (perses_backend_status.go): the projection is torn down and no dashboard
	// is exported. It is never a nil-client probe that panics on the first
	// panel query inside the production provision path.
	probe, err := persesBackendProbe(m)
	if err != nil {
		return removePersesDashboardProjection(root)
	}
	status := persesBackendAnswersStatusWithProbe(ctx, m, probe)
	if status == nil || *status != capability.PersesStatusVerified {
		return removePersesDashboardProjection(root)
	}
	// The surface is verified: Prometheus dashboards use the probe result. The
	// identity dashboard uses the same target-bound, non-forgeable witness as the
	// status face; it cannot inherit another target's metrics. Loki and Tempo
	// remain ineligible because this probe does not establish signals for them.
	//
	// The identity witness is fail-closed INDEPENDENT of the Prometheus
	// dashboards (review PR #1855 MEDIUM): a namespace that cannot resolve a
	// Target state root (empty on application.DefaultStore()) yields the zero
	// witness — keycloak-identity stays excluded — while the Prometheus
	// dashboards above remain unaffected instead of failing EnsureRuntime.
	targetStateRoot, rootErr := deployment.TargetStateRoot(namespace)
	witness := capability.NewIdentitySelectionWitness(false, false, false, false)
	if rootErr == nil {
		witness = identitySelectionWitness(ctx, m, targetStateRoot, namespace)
	}
	backendSignals := map[capability.DashboardBackend]bool{
		capability.DashboardBackendPrometheus: true,
		capability.DashboardBackendIdentity:   witness.NonForgeableAvailable(),
	}
	eligible, err := capability.FilterEligibleDashboards(capability.DefaultDashboardCatalog(), witness, backendSignals)
	if err != nil {
		// A gate error means the selection catalog itself is inconsistent;
		// fail closed rather than export an unvalidated dashboard.
		return err
	}
	return writePersesDashboardProjection(m, eligible, root, targetStateRoot, namespace)
}

// identitySelectionWitness is the lifecycle-visible seam to the target-bound
// identity witness used by both dashboard export and status availability. It
// defaults to the real resolver so the two paths cannot drift; tests override it
// only to make an otherwise live backend deterministic. ctx bounds the
// witness's live Prometheus query (review PR #1855 MAJOR 2).
var identitySelectionWitness = func(ctx context.Context, m application.Manifest, targetStateRoot, targetName string) capability.IdentitySelectionWitness {
	placement, err := application.ResolveProviderPlacement(m, capability.ProviderKeycloak)
	if err != nil {
		return capability.NewIdentitySelectionWitness(false, false, false, false)
	}
	return identityDashboardWitnessAt(ctx, m, placement, targetStateRoot, targetName)
}

// keycloakMetricsSourceID resolves the Keycloak metrics source registered for
// this exact Target through the same Target-bound resolver used by the identity
// witness. The recorded target carries the canonical attribution;
// keycloakScrapeTarget resolves it through the same dialable endpoint used by
// file_sd projection.
func keycloakMetricsSourceID(m application.Manifest, targetStateRoot, targetName string) string {
	placement, err := application.ResolveProviderPlacement(m, capability.ProviderKeycloak)
	if err != nil {
		return ""
	}
	source, found, err := keycloakTargetMetricSource(m, placement, targetStateRoot, targetName)
	if err != nil || !found {
		return ""
	}
	target, ok := keycloakScrapeTarget(source.Target)
	if !ok || target != "keycloak:9000" {
		return ""
	}
	return source.ID
}

// removePersesDashboardProjection tears down the dashboards subfolder of a
// deselected or unverified surface (never a stale dashboard for the next start).
// Fail-closed only on write errors: an absent folder is the correct no-op.
func removePersesDashboardProjection(root string) error {
	dir := filepath.Join(root, persesDatasourceProvisioningDir, persesDashboardProvisioningFolder)
	if err := os.RemoveAll(dir); err != nil && !errorsIsNotExist(err) {
		return err
	}
	return nil
}

// writePersesDashboardProjection writes each eligible dashboard as its native
// Perses dashboard resource under provisioning/dashboards/, keyed by catalog
// key so the loader resolves it by kind + name. It clears stale regular files of
// the previous export first (the loader loads EVERY file, so two generations
// must never coexist) and fails closed when the folder cannot be written.
func writePersesDashboardProjection(m application.Manifest, eligible []string, root, targetStateRoot, targetName string) error {
	dir := filepath.Join(root, persesDatasourceProvisioningDir, persesDashboardProvisioningFolder)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create perses dashboard provisioning folder: %w", err)
	}
	// Dashboards are project-scoped Perses resources. Provision the project in
	// the same recursively loaded tree; Perses applies Project entities before
	// dashboards from a provisioning batch, so a fresh database has the parent
	// project before it imports any dashboard.
	project := struct {
		Kind     string `json:"kind"`
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
	}{Kind: "Project"}
	project.Metadata.Name = PersesInfraProject
	projectData, err := json.MarshalIndent(project, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal perses project %q: %w", PersesInfraProject, err)
	}
	projectPath := filepath.Join(root, persesDatasourceProvisioningDir, "project-"+PersesInfraProject+".json")
	if err := writePersesDashboardFile(projectPath, projectData); err != nil {
		return fmt.Errorf("write perses project %q: %w", PersesInfraProject, err)
	}
	// The provisioning loader loads every regular file in the folder, so a
	// stale dashboard of a previous export (or a previously eligible key that is
	// no longer eligible) must never coexist with the current one.
	if err := clearPersesDashboardProvisioningFolder(dir); err != nil {
		return err
	}
	for _, key := range eligible {
		// The observability dashboards live in perses_dashboards.go. The
		// Keycloak identity dashboard is built only in THIS file (0428-181);
		// the capability catalog supplies its selection key, not a second
		// dashboard definition.
		entry := persesDashboardCatalog()[key]
		if key == "keycloak-identity" {
			// Fail-closed on the source identity BEFORE the export (review PR
			// #1855 MEDIUM): an eligible key with no resolvable Target-bound
			// Keycloak source would provision a query with an empty
			// baseharbor_source selector, matching every deployment's series
			// instead of this Target's. Abort the whole projection instead.
			sourceID := keycloakMetricsSourceID(m, targetStateRoot, targetName)
			if sourceID == "" {
				return fmt.Errorf("perses keycloak-identity dashboard requires a target-bound Keycloak metrics source, but none resolved for target %q", targetName)
			}
			entry = PersesPanelCatalogEntry{
				Key:       key,
				Backend:   string(capability.ProviderKeycloak),
				Dashboard: persesKeycloakIdentityDashboard(m, targetStateRoot, targetName),
			}
		}
		raw, err := persesPanelJSON(entry)
		if err != nil {
			return fmt.Errorf("marshal perses dashboard %q: %w", key, err)
		}
		path := filepath.Join(dir, key+".json")
		if err := writePersesDashboardFile(path, raw); err != nil {
			return fmt.Errorf("write perses dashboard %q: %w", key, err)
		}
	}
	return nil
}

// clearPersesDashboardProvisioningFolder removes the regular files of the
// dashboard provisioning folder (never the folder itself), so the export is the
// only content the loader sees.
func clearPersesDashboardProvisioningFolder(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errorsIsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read perses dashboard provisioning folder: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil && !errorsIsNotExist(err) {
			return fmt.Errorf("remove stale perses dashboard %q: %w", entry.Name(), err)
		}
	}
	return nil
}

// writePersesDashboardFile writes the dashboard with 0600 then relaxes it to the
// readable projection mode the managed-UI pattern uses (the distroless Perses
// process cannot read owner-only bind mounts): owner write first, then chmod
// 0644, like the datasource file writer beside it.
func writePersesDashboardFile(path string, data []byte) error {
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return err
	}
	return os.Chmod(path, 0o644)
}

// persesBackendProbe is the lifecycle-visible seam to the per-target Perses
// backend probe of the metrics package. It takes the resolved manifest because
// the real probe must resolve the manifest's own materialized endpoint and
// authenticated provider HTTP client (review 20cb0051 P1). It defaults to the
// real HTTP series probe; tests override it with a stub that answers
// "verified" (or not) without a live backend, so the export gate is
// deterministic and probe-observable. A non-nil error is a controlled
// probe-resolution failure: the lifecycle treats it exactly like an
// unverified surface (tear the projection down, export nothing).
var persesBackendProbe func(m application.Manifest) (persesInfraProbe, error) = realPersesBackendProbe

// RegisterPersesDashboardProvisioner registers the metrics-side dashboard
// provisioner with the application lifecycle seam (0428-181). It is called once
// from the metrics package init. internal/metrics imports internal/application,
// never the other way round, so the metrics package cannot store into the
// application-side seam variable directly (that edge would be an import cycle).
// It therefore delegates to application.RegisterPersesDashboardProvisioner, which
// writes into application.persesDashboardProvisioner — the exact variable the
// lifecycle (ensurePersesDashboardRuntime) loads. Storing into a package-private
// metrics copy instead would leave the seam permanently nil: the lifecycle would
// fall back to an empty dashboards folder and the verified export would never
// reach the running Perses (fail closed, 0428-181). This delegation is the fix
// for the latent seam split: two identically named persesDashboardProvisioner
// atomic.Pointers used to live in the two packages, and the metrics init wrote
// into the wrong one.
func RegisterPersesDashboardProvisioner(fn func(ctx context.Context, m application.Manifest, runtimeDir, namespace string) error) {
	application.RegisterPersesDashboardProvisioner(fn)
}

func init() {
	RegisterPersesDashboardProvisioner(persesDashboardProvisionForLifecycle)
}

// datasourceProjectionRoot resolves the providers/management-ui/perses sibling
// of an application runtime dir — the SAME root the datasource materializer
// writes beside (0428-083 F1), so the dashboards land beside the datasource the
// compose render mounts from. It is the one layout formula of this route and
// is derived only here, not duplicated.
func datasourceProjectionRoot(runtimeDir string) string {
	return filepath.Join(filepath.Dir(filepath.Clean(runtimeDir)), filepath.FromSlash(application.PersesDatasourceRelativeRoot))
}

// realPersesBackendProbe is the production per-target Perses backend probe:
// the HTTP series probe over the manifest's OWN authenticated management TLS
// client, resolved exactly like the status path (PersesBackendAnswersStatusNow
// → persesPrometheusDatasourceEndpoint + providerHTTPClient; review 20cb0051
// P1). The former zero-value httpClientSeriesProbe{} carried a NIL client: the
// first panel query reached queryUp's client.Do and crashed the production
// provision path (application.EnsureRuntime) with a nil-pointer dereference,
// while the native test's stub probe hid that shape. Resolution failures
// (unmaterialized endpoint, missing service-access identity) return a
// controlled error the lifecycle maps to the unverified verdict — never a
// panic, never an export.
func realPersesBackendProbe(m application.Manifest) (persesInfraProbe, error) {
	files, _, err := persesPrometheusDatasourceEndpoint(m)
	if err != nil {
		return nil, err
	}
	client, err := providerHTTPClient(m, files)
	if err != nil {
		return nil, err
	}
	return httpClientSeriesProbe{client: client}, nil
}

// persesKeycloakIdentityDashboard is the Perses-native dashboard that realises
// the Keycloak identity provider for the resolved deployment. It is built in
// THIS write-set (card 0428-181), not in perses_dashboards.go (#1650/#1818):
// the observability catalog is identity-excluded BY DESIGN and its
// TestPersesDashboardKeysMatchSelectionCatalogKeys skips DashboardBackendIdentity
// on purpose. It is keyed off DefaultDashboardCatalog's keycloak-identity
// template (Backend=DashboardBackendIdentity, Datasource="keycloak") so the
// provisioned resource matches the selection-catalog key exactly, never a
// fabricated key.
//
// The dashboard uses Keycloak's native HTTP request counter and filters it by
// the manifest's registered Keycloak source ID. The per-target witness controls
// whether the dashboard is exported. It writes no secret, credential or token.
func persesKeycloakIdentityDashboard(m application.Manifest, targetStateRoot, targetName string) PersesDashboard {
	return PersesDashboard{
		Kind: PersesDashboardKind,
		Metadata: PersesDashboardMetadata{
			Name:    "keycloak-identity",
			Project: PersesInfraProject,
			Version: 0,
		},
		Spec: PersesDashboardSpec{
			Display: PersesDisplay{
				Name:        "BaseHarbor Keycloak identity",
				Description: "Request rate for the Keycloak provider resolved for this deployment.",
			},
			Panels: map[string]PersesPanel{
				"keycloak-request-rate": {
					Kind: PersesPanelKind,
					Spec: PersesPanelSpec{
						Display: PersesDisplay{Name: "Keycloak request rate"},
						Plugin:  PersesPanelPlugin{Kind: PersesPanelPluginStatChart, Spec: mustJSON(map[string]any{})},
						Queries: []PersesQueryWrapper{{
							Kind: PersesQueryWrapperTimeSeries,
							Spec: PersesQuerySpec{
								Plugin: PersesQueryPlugin{
									Kind: PersesQueryPrometheus,
									Spec: persesQueryPluginSpec(
										keycloakIdentityRequestRateQuery(m, targetStateRoot, targetName),
										PersesDatasourceRef{Kind: PersesDatasourcePrometheus, Name: PersesDatasourceProvisioningResourceName},
									),
								},
							},
						}},
					},
				},
			},
			Layouts: []PersesLayout{
				{
					Kind: PersesGridLayoutKind,
					Spec: PersesLayoutSpec{
						Items: []PersesGridItem{{
							X: 0, Y: 0, Width: 12, Height: 6,
							Content: PersesGridContent{Ref: "#/spec/panels/keycloak-request-rate"},
						}},
					},
				},
			},
			Duration: "5m",
		},
	}
}

func keycloakIdentityRequestRateQuery(m application.Manifest, targetStateRoot, targetName string) string {
	// Prometheus file_sd publishes this exact Target-bound source ID as
	// baseharbor_source, so the dashboard query cannot select another deployment
	// of the same application on a different Target.
	return keycloakIdentityRequestRateQueryForSourceID(keycloakMetricsSourceID(m, targetStateRoot, targetName))
}

// keycloakIdentityRequestRateQueryForSourceID is the identity dashboard's exact
// request-rate series query. The witness uses the same source-scoped query, so
// MetricCurrent cannot be satisfied by an up scrape while the panel's counter
// series is missing or empty.
func keycloakIdentityRequestRateQueryForSourceID(sourceID string) string {
	return "sum(rate(http_server_requests_seconds_count{job=\"baseharbor-providers\",baseharbor_provider=\"keycloak\",baseharbor_source=" + strconv.Quote(sourceID) + "}[5m]))"
}
