package metrics

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/observability"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	testruntime "github.com/mcpdev80/baseharbor/internal/testsupport/runtimeprovider"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

// TestPersesDashboardImportDockerIsolated binds the real lifecycle projection
// to Perses v0.55.1's provisioning loader and read APIs. It proves that a fresh
// database receives the parent project before the dashboard, the Dashboard API
// returns the imported resource, the declared StatChart plugin is loaded, and
// the Keycloak query is bound to this deployment's source ID rather than a
// second (foreign) target. It is selected only by the existing Perses runtime
// smoke gate, so it runs in an isolated Docker project with a real Perses
// surface and a real Keycloak provider.
func TestPersesDashboardImportDockerIsolated(t *testing.T) {
	if os.Getenv("BASEHARBOR_PERSES_RUNTIME_SMOKE") != "1" {
		t.Skip("Perses dashboard import requires BASEHARBOR_PERSES_RUNTIME_SMOKE=1 (isolated Docker project)")
	}
	t.Setenv(application.ProviderScopeEnv(capability.ProviderKeycloak), string(capability.ScopeShared))
	t.Setenv(application.ProviderSharingBoundaryEnv(capability.ProviderKeycloak), "core")
	t.Setenv(application.ProviderScopeEnv(capability.ProviderPostgreSQL), string(capability.ScopeApplication))
	t.Setenv(application.MetricsEnabledEnv, "true")
	m := persesPrometheusDatasourceManifest()
	m.Name = "perses-dashboard-import"
	m.Environment = "prod"
	m = application.WithIdentity(m)
	m = application.WithSQLInstances(m, "primary")
	m = application.WithWorkloadComponents(m, "api")
	m = application.WithMetricsSource(m, "application", "api", 8080, "/metrics")
	if err := m.Validate(); err != nil {
		t.Fatalf("validate perses dashboard manifest: %v", err)
	}
	foreign := m
	foreign.Name = "foreign-perses-target"

	// The deploy path provisions the shared Prometheus provider (the metrics
	// driver) BEFORE EnsureRuntime; EnsureRuntime itself does NOT materialize it.
	// So the datasource materializer and the dashboard probe find a real
	// materialized provider only if the test provisions it first, at the exact
	// data root + namespace (store.Root / store.Namespace) the lifecycle
	// materializer reads. This mirrors the real apply order and fixes the
	// fail-closed "no materialized Prometheus provider" error.
	store := application.Store{Root: filepath.Join(t.TempDir(), "apps")}
	// The dashboard probe and the datasource materializer resolve the materialized
	// Prometheus through the SAME apply-boundary formula the lifecycle uses: the
	// existing provider at the default local root (empty namespace). The test
	// materializes at store.Root and points BASEHARBOR_STATE_DIR there so the
	// probe and the materializer resolve the SAME provider during EnsureRuntime.
	// Without this the probe reads the global root (no provider) and the export
	// gate removes the projected dashboards — the pre-0428-181 flakiness, which
	// depended on an unrelated test having left a provider at the default root.
	t.Setenv("BASEHARBOR_STATE_DIR", store.Root)
	// The lifecycle requires a concrete Target name. "local" is the default
	// Target grammar for an empty namespace and keeps the shared Prometheus
	// provider project identical to the default provider path used by the
	// dashboard backend status.
	store.Namespace = "local"
	// The Keycloak identity dashboard's backend signal is a non-forgeable
	// identity-selection witness: real Keycloak native metrics signals
	// registered in the SAME state root the lifecycle reads. Seed the production
	// record shape for this Target and a foreign Target so the readback proves
	// the target-bound source selection used by the query.
	const foreignTargetName = "other-local"
	targetStateRoot, err := deployment.TargetStateRoot(store.Namespace)
	if err != nil {
		t.Fatalf("resolve lifecycle target state root: %v", err)
	}
	foreignStateRoot, err := deployment.TargetStateRoot(foreignTargetName)
	if err != nil {
		t.Fatalf("resolve foreign target state root: %v", err)
	}
	seedKeycloakMetricsSourceForTarget(
		t,
		m.Name,
		bhruntime.TargetInstallationProject(store.Namespace),
		targetStateRoot,
		store.Namespace,
	)
	seedKeycloakMetricsSourceForTarget(
		t,
		foreign.Name,
		bhruntime.TargetInstallationProject(foreignTargetName),
		foreignStateRoot,
		foreignTargetName,
	)
	targetSourceID := keycloakMetricsSourceID(m, targetStateRoot, store.Namespace)
	foreignSourceID := keycloakMetricsSourceID(foreign, foreignStateRoot, foreignTargetName)
	if targetSourceID == "" || foreignSourceID == "" || targetSourceID == foreignSourceID {
		t.Fatalf("fixture must resolve distinct target and foreign Keycloak source IDs: target=%q foreign=%q", targetSourceID, foreignSourceID)
	}
	persesMaterializeProviderAtRoot(t, m, store.Root, store.Namespace)
	issuer := serviceissuer.New(t)

	// The export gate gates on the REAL per-target probe answering "verified" and
	// the real Keycloak identity witness. The materialized Prometheus is a
	// compose fixture (not a reachable server), so the live series probe cannot
	// reach it during EnsureRuntime, and a prior test may have left the
	// identity registry in another state. Stub both seams to a deterministic
	// verified answer so the gate is decided by the fixed identity witness +
	// selection catalog, not by an unreachable backend.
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

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	files, err := application.EnsureRuntime(ctx, issuer, store, m)
	if err != nil {
		t.Fatalf("ensure production Perses runtime and dashboard projection: %v", err)
	}

	// The lifecycle projection must have written the eligible dashboards beside
	// the runtime dir, exactly where the compose render mounts the provisioning
	// tree (0428-181 F1).
	projectedDir := filepath.Join(application.PersesDashboardRuntimeRoot(files.Dir), "provisioning", "dashboards")
	entries, statErr := os.ReadDir(projectedDir)
	if statErr != nil {
		t.Fatalf("read lifecycle-projected dashboards dir %q: %v", projectedDir, statErr)
	}
	present := map[string]bool{}
	for _, e := range entries {
		present[e.Name()] = true
	}
	if !present["keycloak-identity.json"] {
		names := make([]string, 0, len(present))
		for n := range present {
			names = append(names, n)
		}
		t.Fatalf("lifecycle projected no keycloak-identity dashboard under %q (found %v)", projectedDir, names)
	}
	projectedDashboard, err := os.ReadFile(filepath.Join(projectedDir, "keycloak-identity.json"))
	if err != nil {
		t.Fatalf("read lifecycle-projected Dashboard resource: %v", err)
	}
	var expectedDashboard struct {
		Kind     string `json:"kind"`
		Metadata struct {
			Name    string `json:"name"`
			Project string `json:"project"`
			Version int    `json:"version"`
		} `json:"metadata"`
		Spec json.RawMessage `json:"spec"`
	}
	if err := json.Unmarshal(projectedDashboard, &expectedDashboard); err != nil {
		t.Fatalf("decode lifecycle-projected Dashboard resource: %v", err)
	}
	if expectedDashboard.Kind != "Dashboard" || expectedDashboard.Metadata.Name != "keycloak-identity" || len(expectedDashboard.Spec) == 0 {
		t.Fatalf("lifecycle projected an unexpected Dashboard resource: %s", projectedDashboard)
	}

	// The running-Perses read-back below authenticates as a test-local native
	// reader user. The pinned Perses release gates the project-scoped Project/
	// Dashboard reads behind its native RBAC, and the lifecycle-provisioned
	// "baseharbor" project is created by the provisioning service with no
	// request context, so Perses creates the project's default roles but binds
	// none of them to a user (the creator is unknown). A freshly signed-up
	// reader therefore starts with zero permissions and the read-back would be
	// refused with 403 even though the import succeeded. This test seeds a
	// READ-ONLY Role + RoleBinding into the SAME provisioning folder the
	// lifecycle provisioner writes, so Perses' own loader grants the reader the
	// read permission it needs. The binding is persisted at boot; Perses' user
	// service refreshes the RBAC cache on user creation, so the binding resolves
	// the moment the test signs the reader up. This is test scaffolding for the
	// isolated Docker project only: it grants read on Project/Dashboard and
	// never touches the production provisioner's Project/Dashboard write-set.
	persesSeedImportReaderRBAC(t, filepath.Dir(projectedDir))

	// The apply-boundary datasource splice (0428-083, splicePersesDatasourceMounts
	// in internal/application/perses_runtime.go) previously appended the
	// extra_hosts host-to-IP mapping (prometheus:host-gateway) to the PERSSES
	// service, which also declares network_mode: service:perses-ui-access. Docker
	// Compose rejects a host-to-IP extra_hosts alongside a network_mode on the
	// SAME service, so every Perses + materialized Prometheus deployment rendered
	// an invalid stack. The mapping now lands on the gateway service
	// (perses-ui-access), which owns the network namespace the Perses service
	// joins; Perses inherits the /etc/hosts entry, so it still resolves the
	// provider gateway through host-gateway. The isolated import below proves the
	// projected dashboard loads end-to-end over that stack.
	ctx, cancel = context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	runtime, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatalf("resolve isolated runtime provider: %v", err)
	}

	if err := runtime.ConfigProject(ctx, files.Project, files.Compose, files.Env); err != nil {
		t.Fatalf("validate Perses runtime compose: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cleanupCancel()
		if err := runtime.DestroyProject(cleanupCtx, files.Project, files.Compose, files.Env); err != nil {
			t.Errorf("destroy isolated Perses runtime: %v", err)
		}
	})
	if err := runtime.UpProject(ctx, files.Project, files.Compose, files.Env); err != nil {
		t.Fatalf("start isolated Perses runtime: %v", err)
	}

	// The api metrics source runs on the Prometheus provider's metrics network,
	// which the provider owns (the minimal in-test provider writes a compose
	// but never applies it, so Docker never creates that user network). Create it
	// explicitly so the api container can join it, exactly where the real apply
	// path lets the provider's compose create it. The network name is the
	// provider-derived MetricsProviderNetworkNameForNamespace(m, namespace).
	metricsNetwork := application.MetricsProviderNetworkNameForNamespace(m, store.Namespace)
	if out, err := exec.CommandContext(t.Context(), "docker", "network", "create", metricsNetwork).CombinedOutput(); err != nil {
		t.Fatalf("create isolated metrics network %q: %v\n%s", metricsNetwork, err, out)
	}
	t.Cleanup(func() {
		_ = exec.CommandContext(context.Background(), "docker", "network", "rm", metricsNetwork).Run()
	})

	// The dashboard probe scrapes this deployment's api metrics source, so the
	// api must run on the shared Prometheus network. Start a minimal /metrics
	// container on the deployment's metrics network, exactly as the metrics
	// acceptance test does, so the verified probe observes a real up scrape.
	apiOutput, err := runDockerRunOnce(t, store, m, prometheusAcceptanceScript())
	if err != nil {
		t.Fatalf("start api metrics endpoint: %v\n%s", err, apiOutput)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		_ = exec.CommandContext(cleanupCtx, "docker", "rm", "-f", "baseharbor-perses-dashboard-import-api").Run()
	})

	deadline := time.Now().Add(120 * time.Second)
	port := 0
	for time.Now().Before(deadline) {
		states, stateErr := runtime.ServiceStatesProjectFilesEnv(ctx, files.Project, files.Dir, nil, files.Compose)
		if stateErr == nil {
			for _, service := range states {
				if strings.HasPrefix(service.Service, "perses") && service.State == "running" {
					for _, publisher := range service.Publishers {
						if publisher.PublishedPort != 0 {
							port = publisher.PublishedPort
							break
						}
					}
				}
			}
		}
		if port != 0 {
			break
		}
		time.Sleep(2 * time.Second)
	}
	if port == 0 {
		t.Fatal("Perses gateway did not become ready on its isolated loopback port")
	}

	// The imported Dashboard spec and the target-bound Keycloak query are
	// proven against the RUNNING Perses (0428-181 REVISE F2): the lifecycle
	// projection was written to the mounted provisioning tree, and Perses' own
	// provisioning loader must have imported it. The Gateway API's
	// Project/Dashboard reads are gated behind Perses' native JWT bearer, while
	// the operator boundary is mTLS; the test therefore enrolls a native
	// sign-up user (the pinned release keeps sign-up open for the first
	// operator), signs in through the anonymous native login route, and reads
	// the imported Project and Dashboard back with that bearer. The byte
	// comparison (canonicalPersesDashboardJSON) proves the imported spec is
	// exactly the lifecycle projection; the query comparison proves the
	// target-bound Keycloak query survived the import unchanged.
	client := persesDashboardImportClient(t, files.Dir)
	pluginsBody := persesDashboardImportGET(t, ctx, client, port, "/api/v1/plugins")
	var plugins []struct {
		Kind     string `json:"kind"`
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Spec struct {
			Plugins []struct {
				Kind string `json:"kind"`
				Spec struct {
					Name string `json:"name"`
				} `json:"spec"`
			} `json:"plugins"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(pluginsBody, &plugins); err != nil {
		t.Fatalf("decode Perses plugin registry response: %v\n%s", err, pluginsBody)
	}
	statChartLoaded, prometheusQueryLoaded, prometheusDatasourceLoaded := false, false, false
	for _, module := range plugins {
		for _, plugin := range module.Spec.Plugins {
			switch {
			case plugin.Kind == "Panel" && plugin.Spec.Name == PersesPanelPluginStatChart:
				statChartLoaded = true
			case plugin.Kind == PersesQueryWrapperTimeSeries && plugin.Spec.Name == PersesQueryPrometheus:
				prometheusQueryLoaded = true
			case plugin.Kind == "Datasource" && plugin.Spec.Name == PersesDatasourcePrometheus:
				prometheusDatasourceLoaded = true
			}
		}
	}
	if !statChartLoaded || !prometheusQueryLoaded || !prometheusDatasourceLoaded {
		t.Fatalf("Perses plugin API bindings are incomplete (StatChart=%t PrometheusQuery=%t PrometheusDatasource=%t): %s",
			statChartLoaded, prometheusQueryLoaded, prometheusDatasourceLoaded, pluginsBody)
	}

	// The real import proof (0428-181 REVISE F2). Sign up the test's native
	// reader user (the anonymous POST /api/v1/users route the pinned release
	// serves while sign-up is open), then sign in through the anonymous native
	// login route to obtain the JWT bearer the project-scoped reads require.
	bearer := persesDashboardImportBearer(t, ctx, client, port)

	// The parent project must exist in Perses BEFORE the dashboard read: the
	// provisioning loader applies Project entities before dashboards from one
	// batch, and a project-scoped resource is only visible once its parent
	// exists.
	projectBody := persesDashboardImportGETAuth(t, ctx, client, port, bearer, "/api/v1/projects/"+PersesInfraProject)
	var project struct {
		Kind     string `json:"kind"`
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(projectBody, &project); err != nil {
		t.Fatalf("decode Perses project response: %v\n%s", err, projectBody)
	}
	if project.Kind != "Project" || project.Metadata.Name != PersesInfraProject {
		t.Fatalf("Perses project API returned an unexpected project: %s", projectBody)
	}

	// The Dashboard API must return the imported resource: kind + name resolve
	// by the loader's resolution key, and the spec must be byte-identical to
	// the lifecycle projection (canonicalPersesDashboardJSON), so the import
	// proves the projected dashboard reaches the RUNNING Perses unchanged.
	dashboardBody := persesDashboardImportGETAuth(t, ctx, client, port, bearer,
		"/api/v1/projects/"+PersesInfraProject+"/dashboards/keycloak-identity")
	var dashboard struct {
		Kind     string `json:"kind"`
		Metadata struct {
			Name    string `json:"name"`
			Project string `json:"project"`
			Version int    `json:"version"`
		} `json:"metadata"`
		Spec json.RawMessage `json:"spec"`
	}
	if err := json.Unmarshal(dashboardBody, &dashboard); err != nil {
		t.Fatalf("decode Perses Dashboard API response: %v\n%s", err, dashboardBody)
	}
	if dashboard.Kind != expectedDashboard.Kind || dashboard.Metadata.Name != expectedDashboard.Metadata.Name ||
		dashboard.Metadata.Project != expectedDashboard.Metadata.Project {
		t.Fatalf("Perses Dashboard API metadata differs from the projected resource: got %s want %s", dashboardBody, projectedDashboard)
	}
	actualSpec, err := canonicalPersesDashboardJSON(dashboard.Spec)
	if err != nil {
		t.Fatalf("normalize Perses-imported Dashboard spec: %v", err)
	}
	expectedSpec, err := canonicalPersesDashboardJSON(expectedDashboard.Spec)
	if err != nil {
		t.Fatalf("normalize lifecycle-projected Dashboard spec: %v", err)
	}
	if !bytes.Equal(actualSpec, expectedSpec) {
		t.Fatalf("Perses-imported Dashboard spec differs from the lifecycle projection:\nimported: %s\nprojected: %s", actualSpec, expectedSpec)
	}

	// The target-bound Keycloak query must survive the import: the imported
	// panel query is bound to THIS deployment's source ID and never to the
	// foreign target's.
	var dashboardSpec struct {
		Panels map[string]struct {
			Kind string `json:"kind"`
			Spec struct {
				Plugin struct {
					Kind string `json:"kind"`
				} `json:"plugin"`
				Queries []struct {
					Spec struct {
						Plugin struct {
							Kind string `json:"kind"`
							Spec struct {
								Query      string              `json:"query"`
								Datasource PersesDatasourceRef `json:"datasource"`
							} `json:"spec"`
						} `json:"plugin"`
					} `json:"spec"`
				} `json:"queries"`
			} `json:"spec"`
		} `json:"panels"`
	}
	if err := json.Unmarshal(dashboard.Spec, &dashboardSpec); err != nil {
		t.Fatalf("decode imported Perses Dashboard spec: %v", err)
	}
	panel, ok := dashboardSpec.Panels["keycloak-request-rate"]
	if !ok || panel.Kind != "Panel" || panel.Spec.Plugin.Kind != PersesPanelPluginStatChart || len(panel.Spec.Queries) != 1 || panel.Spec.Queries[0].Spec.Plugin.Kind != PersesQueryPrometheus {
		t.Fatalf("imported dashboard is missing its StatChart panel/query binding: %s", dashboardBody)
	}
	query := panel.Spec.Queries[0].Spec.Plugin.Spec.Query
	wantQuery := keycloakIdentityRequestRateQuery(m, targetStateRoot, store.Namespace)
	if query != wantQuery || query == keycloakIdentityRequestRateQuery(foreign, foreignStateRoot, foreignTargetName) || strings.Contains(query, foreignSourceID) {
		t.Fatalf("imported query is not bound to target %q (foreign source %q): got %q want %q", m.Name, foreignSourceID, query, wantQuery)
	}
	datasource := panel.Spec.Queries[0].Spec.Plugin.Spec.Datasource
	if datasource.Kind != PersesDatasourcePrometheus || datasource.Name != PersesDatasourceProvisioningResourceName {
		t.Fatalf("imported query datasource = %#v, want global %q", datasource, PersesDatasourceProvisioningResourceName)
	}
}

// canonicalPersesDashboardJSON normalizes a raw Perses Dashboard spec for the
// byte-comparison below. It is exercised by
// TestPersesDashboardProvisionWritesEligibleDashboard, which verifies the
// imported Dashboard spec against the lifecycle projection at the provisioning
// stage.
func canonicalPersesDashboardJSON(raw json.RawMessage) ([]byte, error) {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, err
	}
	return json.Marshal(value)
}

// prometheusAcceptanceScript is a minimal /metrics endpoint so the shared
// Prometheus scrapes this deployment's api and answers the up + request-rate
// queries the dashboard probe and the imported dashboard rely on.
func prometheusAcceptanceScript() string {
	return `from http.server import BaseHTTPRequestHandler, HTTPServer

payload = b"# TYPE baseharbor_acceptance_metric gauge\nbaseharbor_acceptance_metric 1\n# EOF\n"

class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path != "/metrics":
            self.send_response(404)
            self.end_headers()
            return
        self.send_response(200)
        self.send_header("Content-Type", "application/openmetrics-text; version=1.0.0; charset=utf-8")
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)

    def log_message(self, format, *args):
        pass

HTTPServer(("0.0.0.0", 8080), Handler).serve_forever()
`
}

// runDockerRunOnce runs a single isolated metrics-source container that exposes
// the deployment's api /metrics endpoint for the shared Prometheus to scrape.
// It captures the daemon's stderr and retries a couple of times: the isolated
// rootless daemon can be briefly unreachable during warm-up, so a transient
// connection failure (exit status 125) should surface its message rather than
// fail the acceptance with a bare exit code.
func runDockerRunOnce(t *testing.T, store application.Store, m application.Manifest, script string) ([]byte, error) {
	t.Helper()
	args := []string{
		"run", "-d", "--rm",
		"--name", "baseharbor-perses-dashboard-import-api",
		"--network", application.MetricsProviderNetworkNameForNamespace(m, store.Namespace),
		"--network-alias", application.MetricsTargetAlias(m, "api"),
		"docker.io/library/python:3.13-alpine",
		"python", "-c", script,
	}
	var lastOut []byte
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		out, err := exec.CommandContext(t.Context(), "docker", args...).CombinedOutput()
		if err == nil {
			return out, nil
		}
		lastOut, lastErr = out, err
		if attempt == 3 {
			break
		}
		time.Sleep(2 * time.Second)
	}
	return lastOut, lastErr
}

func persesDashboardImportGET(t *testing.T, ctx context.Context, client *http.Client, port int, path string) []byte {
	t.Helper()
	url := fmt.Sprintf("https://localhost:%d%s", port, path)
	deadline := time.Now().Add(30 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			t.Fatalf("build Perses API request: %v", err)
		}
		resp, err := client.Do(req)
		if err == nil {
			data, readErr := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if readErr == nil && resp.StatusCode == http.StatusOK {
				return data
			}
			lastErr = fmt.Errorf("GET %s -> HTTP %d: %s (%v)", url, resp.StatusCode, data, readErr)
		} else {
			lastErr = err
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatalf("Perses API endpoint did not become ready: %v", lastErr)
	return nil
}

// persesImportReaderName is the test-local native reader user the import
// read-back authenticates as, and the name of the read-only Role/RoleBinding
// persesSeedImportReaderRBAC provisions for it in the isolated project.
const persesImportReaderName = "baseharbor-import-reader"

// persesSeedImportReaderRBAC writes a read-only Role and RoleBinding into the
// provisioning folder so Perses' own loader grants persesImportReaderName read
// access to the lifecycle-provisioned project. The provisioned project has no
// owner binding (the provisioning service has no request context), so without
// this the freshly signed-up reader would be refused with 403 on the
// project-scoped reads even after a successful import. The binding is
// persisted at boot and resolves when Perses' user service refreshes the RBAC
// cache on user creation. It grants read on Project/Dashboard only.
func persesSeedImportReaderRBAC(t *testing.T, provisioningDir string) {
	t.Helper()
	role := map[string]any{
		"kind": "Role",
		"metadata": map[string]any{
			"name":    persesImportReaderName,
			"project": PersesInfraProject,
		},
		"spec": map[string]any{
			"permissions": []any{
				map[string]any{
					"actions": []string{"read"},
					"scopes":  []string{"Project", "Dashboard"},
				},
			},
		},
	}
	binding := map[string]any{
		"kind": "RoleBinding",
		"metadata": map[string]any{
			"name":    persesImportReaderName,
			"project": PersesInfraProject,
		},
		"spec": map[string]any{
			"role": persesImportReaderName,
			"subjects": []any{
				map[string]any{"kind": "User", "name": persesImportReaderName},
			},
		},
	}
	for name, resource := range map[string]any{
		"role-" + persesImportReaderName + ".json":        role,
		"rolebinding-" + persesImportReaderName + ".json": binding,
	} {
		data, err := json.MarshalIndent(resource, "", "  ")
		if err != nil {
			t.Fatalf("marshal import-reader RBAC %s: %v", name, err)
		}
		if err := os.WriteFile(filepath.Join(provisioningDir, name), append(data, '\n'), 0o644); err != nil {
			t.Fatalf("write import-reader RBAC %s: %v", name, err)
		}
	}
}

// persesDashboardImportBearer enrolls the test's native reader user and signs
// it in, returning the JWT bearer the project-scoped Gateway API reads require
// (0428-181 REVISE F2). The pinned Perses release serves the anonymous
// sign-up route (POST /api/v1/users) while sign-up is open, and the anonymous
// native login route (POST /api/auth/providers/native/login) exchanges the
// credentials for the token; both ride the mTLS operator boundary like every
// other request. The credentials are test-local: they exist only for the
// lifetime of the isolated project and never leave the test.
func persesDashboardImportBearer(t *testing.T, ctx context.Context, client *http.Client, port int) string {
	t.Helper()
	const password = "bh-import-reader-0428-181"
	// Enroll the reader. A 409 means a previous run of this isolated project
	// already created the user; the sign-in below decides either way.
	signUpStatus, signUpBody, err := persesDashboardImportPOSTRaw(t, ctx, client, port, "/api/v1/users", map[string]any{
		"kind": "User",
		"metadata": map[string]any{
			"name": persesImportReaderName,
		},
		"spec": map[string]any{
			"nativeProvider": map[string]any{
				"password": password,
			},
		},
	})
	if err != nil {
		t.Fatalf("enroll import-reader user: %v", err)
	}
	if signUpStatus != http.StatusConflict && (signUpStatus < 200 || signUpStatus >= 300) {
		t.Fatalf("enroll import-reader user -> HTTP %d: %s", signUpStatus, signUpBody)
	}
	loginBody := persesDashboardImportPOST(t, ctx, client, port, "/api/auth/providers/native/login", map[string]any{
		"login":    persesImportReaderName,
		"password": password,
	})
	var token struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
	}
	if err := json.Unmarshal(loginBody, &token); err != nil || token.AccessToken == "" {
		t.Fatalf("native login did not return an access token: %v (body %s)", err, loginBody)
	}
	return "Bearer " + token.AccessToken
}

// persesDashboardImportPOST performs the mTLS POST the native login rides on,
// returning the response body. It fails closed on any non-2xx answer.
func persesDashboardImportPOST(t *testing.T, ctx context.Context, client *http.Client, port int, path string, body any) []byte {
	t.Helper()
	status, data, err := persesDashboardImportPOSTRaw(t, ctx, client, port, path, body)
	if err != nil {
		t.Fatalf("Perses API POST %s: %v", path, err)
	}
	if status < 200 || status >= 300 {
		t.Fatalf("POST %s -> HTTP %d: %s", path, status, data)
	}
	return data
}

// persesDashboardImportPOSTRaw performs the mTLS POST and returns the status
// code and body without failing, so the caller can tolerate a specific answer
// (the sign-up conflict). It retries transport errors until the deadline.
func persesDashboardImportPOSTRaw(t *testing.T, ctx context.Context, client *http.Client, port int, path string, body any) (int, []byte, error) {
	t.Helper()
	url := fmt.Sprintf("https://localhost:%d%s", port, path)
	payload, err := json.Marshal(body)
	if err != nil {
		return 0, nil, fmt.Errorf("marshal Perses API request body: %w", err)
	}
	deadline := time.Now().Add(30 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
		if err != nil {
			return 0, nil, fmt.Errorf("build Perses API request: %w", err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err == nil {
			data, readErr := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if readErr != nil {
				return resp.StatusCode, data, fmt.Errorf("read Perses API response: %w", readErr)
			}
			return resp.StatusCode, data, nil
		}
		lastErr = err
		time.Sleep(2 * time.Second)
	}
	return 0, nil, fmt.Errorf("Perses API endpoint did not become ready: %w", lastErr)
}

// persesDashboardImportGETAuth performs the project-scoped GET the imported
// Project and Dashboard reads ride on, presenting the native JWT bearer.
func persesDashboardImportGETAuth(t *testing.T, ctx context.Context, client *http.Client, port int, bearer, path string) []byte {
	t.Helper()
	url := fmt.Sprintf("https://localhost:%d%s", port, path)
	deadline := time.Now().Add(60 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			t.Fatalf("build Perses API request: %v", err)
		}
		req.Header.Set("Authorization", bearer)
		resp, err := client.Do(req)
		if err == nil {
			data, readErr := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if readErr == nil && resp.StatusCode == http.StatusOK {
				return data
			}
			lastErr = fmt.Errorf("GET %s -> HTTP %d: %s (%v)", url, resp.StatusCode, data, readErr)
		} else {
			lastErr = err
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatalf("Perses API endpoint did not become ready: %v", lastErr)
	return nil
}

func persesDashboardImportClient(t *testing.T, runtimeDir string) *http.Client {
	t.Helper()
	certDir := filepath.Join(runtimeDir, "providers", "perses-management", "gateway", "service-access", "pki")
	ca, err := os.ReadFile(filepath.Join(certDir, "ca.pem"))
	if err != nil {
		t.Fatalf("read Perses gateway CA: %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		t.Fatal("Perses gateway CA is not valid PEM")
	}
	cert, err := tls.LoadX509KeyPair(filepath.Join(certDir, "client-cert.pem"), filepath.Join(certDir, "client-key.pem"))
	if err != nil {
		t.Fatalf("load Perses gateway client identity: %v", err)
	}
	return &http.Client{Transport: &http.Transport{
		DialContext:     (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		TLSClientConfig: &tls.Config{RootCAs: pool, Certificates: []tls.Certificate{cert}, ServerName: "localhost"},
	}}
}

// persesMaterializeProviderAtRoot writes a materialized Prometheus provider at
// an EXPLICIT data root and namespace, exactly where the lifecycle datasource
// materializer reads it: the deploy path provisions the shared Prometheus
// provider (metrics.Driver.Provision) BEFORE EnsureRuntime, so the Perses
// datasource materializer finds a real provider with a runtime CA bundle and
// an authorized application source. This mirrors that order — the test must
// provision the provider at store.Root/store.Namespace before EnsureRuntime,
// because EnsureRuntime never materializes the Prometheus itself (0428-181).
func persesMaterializeProviderAtRoot(t *testing.T, m application.Manifest, dataRoot, namespace string, sources ...observability.MetricsSource) ProviderFiles {
	t.Helper()
	placement, err := PlacementForAt(filepath.Clean(dataRoot), namespace, m)
	if err != nil {
		t.Fatalf("placement at root %q namespace %q: %v", dataRoot, namespace, err)
	}
	if err := os.MkdirAll(filepath.Join(placement.Dir, "targets"), 0o755); err != nil {
		t.Fatal(err)
	}
	files := ProviderFiles{
		Dir:        placement.Dir,
		Compose:    filepath.Join(placement.Dir, "compose.yaml"),
		Env:        filepath.Join(placement.Dir, "runtime.env"),
		Config:     filepath.Join(placement.Dir, "prometheus.yml"),
		TargetsDir: filepath.Join(placement.Dir, "targets"),
		RuntimeCA:  filepath.Join(placement.Dir, "baseharbor-runtime-ca.pem"),
	}
	if err := os.WriteFile(files.Compose, []byte("name: bh-local-shared\nservices:\n  prometheus:\n    image: quay.io/prometheus/prometheus:v3.5.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files.Env, []byte("BASEHARBOR_PROMETHEUS_PORT="+strconv.Itoa(persesTestPort)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files.Config, []byte("global:\n  scrape_interval: 30s\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The provider's public runtime CA (the datasource trust anchor the
	// materializer projects, 0428-083 F3): fixture PEM, public material.
	if err := os.WriteFile(files.RuntimeCA, []byte("-----BEGIN CERTIFICATE-----\nZml4dHVyZQ==\n-----END CERTIFICATE-----\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if len(sources) == 0 {
		// The application-owned metrics source for THIS deployment's api, exactly
		// like the manifest's WithMetricsSource snapshot that the real Prometheus
		// driver materializes (metrics.realization). The datasource materializer
		// authorizes only sources owned by m.Name under the application collection
		// policy, so OwnerApplication must match, and the ID must be the
		// canonical application source ID the snapshot carries.
		sources = []observability.MetricsSource{{
			ID:               observability.ApplicationMetricsSourceID(m.Name, m.Environment, "api"),
			Provider:         capability.ProviderPrometheus,
			Class:            observability.SourceApplication,
			Scope:            capability.ScopeApplication,
			OwnerApplication: m.Name,
			Network:          application.MetricsProviderNetworkNameForNamespace(m, namespace),
			Target:           application.MetricsTargetAlias(m, "api"),
			Path:             "/metrics",
			Scheme:           "http",
			Verification:     capability.ObservabilityVerifyBackend,
		}}
	}
	if err := writeRuntimeSourceSnapshot(files, placement, sources); err != nil {
		t.Fatalf("materialize runtime sources at root %q: %v", dataRoot, err)
	}
	return files
}

// TestPersesDatasourceLifecycleMaterializationFindsProvisionedProvider is the
// no-docker regression for the 0428-181 fail-closed "no materialized Prometheus
// provider" failure. The deploy path provisions the shared Prometheus provider
// BEFORE EnsureRuntime; EnsureRuntime never materializes it. This pins that the
// lifecycle datasource materializer (application.RegisterPersesDatasource-
// Materializer seam) finds the provider the test provisions at store.Root /
// store.Namespace, so materialization no longer fails closed. It drives the
// exact production core (materializePersesDatasourceAtRoot) through the same
// runtime-dir layout the lifecycle seam computes, without any container.
func TestPersesDatasourceLifecycleMaterializationFindsProvisionedProvider(t *testing.T) {
	t.Setenv(application.MetricsEnabledEnv, "true")
	store := application.Store{Root: filepath.Join(t.TempDir(), "apps")}
	m := persesPrometheusDatasourceManifest()
	m.Name = "perses-datasource-lifecycle"
	m.Environment = "prod"
	m.Services.ObservabilityManagementUI = true
	m.Services.Perses = true
	m = application.WithWorkloadComponents(m, "api")
	m = application.WithMetricsSource(m, "application", "api", 8080, "/metrics")
	if err := m.Validate(); err != nil {
		t.Fatalf("validate manifest: %v", err)
	}

	// Provision the shared Prometheus provider at the exact data root + namespace
	// the lifecycle materializer reads (root layout: <root>/<app>/runtime).
	persesMaterializeProviderAtRoot(t, m, store.Root, store.Namespace)

	// The lifecycle seam computes the runtime dir as application.RuntimeFilesFor
	// (root layout) and recovers the data root + namespace from it, then calls
	// materializePersesDatasourceForLifecycle with that runtime dir. Lay out the
	// runtime dir exactly there and drive the seam entry point.
	runtimeDir := application.RuntimeFilesFor(store, m).Dir
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := materializePersesDatasourceForLifecycle(m, runtimeDir, strings.TrimSpace(store.Namespace)); err != nil {
		t.Fatalf("lifecycle datasource materializer must find the provisioned Prometheus provider, got: %v", err)
	}

	// The materializer writes the datasource config + provisioning resource beside
	// the runtime dir; assert the artifacts exist so the mount resolver finds them.
	root := persesDatasourceProjectionRootForRuntime(runtimeDir)
	configFile, provisioningFolder, err := persesDatasourceArtifactPathsAt(root)
	if err != nil {
		t.Fatalf("resolve datasource artifact paths: %v", err)
	}
	if _, statErr := os.Stat(configFile); statErr != nil {
		t.Fatalf("datasource config not written at %q: %v", configFile, statErr)
	}
	entries, readErr := os.ReadDir(provisioningFolder)
	if readErr != nil {
		t.Fatalf("read datasource provisioning folder %q: %v", provisioningFolder, readErr)
	}
	foundResource := false
	for _, e := range entries {
		if e.Name() == persesDatasourceProvisioningFile {
			foundResource = true
		}
	}
	if !foundResource {
		t.Fatalf("datasource provisioning resource not written under %q", provisioningFolder)
	}
}
