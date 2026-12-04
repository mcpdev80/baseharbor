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
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/observability"
	runtimecontract "github.com/mcpdev80/baseharbor/internal/runtime/contract"
	"github.com/mcpdev80/baseharbor/internal/testsupport/runtimeprovider"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

// TestPersesDashboardImportDockerIsolated binds the real lifecycle projection
// to Perses v0.55.1's provisioning loader and read APIs. It proves that a fresh
// database receives the parent project before the dashboard, the Dashboard API
// returns the imported resource, the declared StatChart plugin is loaded, and
// the Keycloak query is bound to this deployment's source ID rather than a
// second (foreign) target. It is selected only by the existing Perses runtime
// smoke gate.
func TestPersesDashboardImportDockerIsolated(t *testing.T) {
	if os.Getenv("BASEHARBOR_PERSES_RUNTIME_SMOKE") != "1" {
		t.Skip("Perses dashboard import requires BASEHARBOR_PERSES_RUNTIME_SMOKE=1 (isolated Docker project)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	state := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", state)
	t.Setenv(application.ProviderScopeEnv(capability.ProviderKeycloak), string(capability.ScopeShared))
	t.Setenv(application.MetricsEnabledEnv, "true")
	t.Setenv(application.ProviderScopeEnv(capability.ProviderPostgreSQL), "application")
	m := persesPrometheusDatasourceManifest()
	m.Name = "perses-dashboard-import"
	m.Environment = "prod"
	m = application.WithIdentity(m)
	m = application.WithSQLInstances(m, "primary")
	m = application.WithWorkloadComponents(m, "api")
	m = application.WithMetricsSource(m, "application", "api", 8080, "/metrics")
	foreign := m
	foreign.Name = "foreign-perses-target"
	const namespace = "perses-dashboard-import"
	placement, err := application.ResolveProviderPlacement(m, capability.ProviderKeycloak)
	if err != nil {
		t.Fatalf("resolve canonical Keycloak provider placement: %v", err)
	}
	keycloakNetwork, err := application.IdentityProviderNetworkNameForPlacement(m, namespace, placement)
	if err != nil {
		t.Fatalf("resolve canonical Keycloak provider network: %v", err)
	}
	foreignPlacement, err := application.ResolveProviderPlacement(foreign, capability.ProviderKeycloak)
	if err != nil {
		t.Fatalf("resolve foreign Keycloak provider placement: %v", err)
	}
	// Give the independent foreign owner its own deterministic logical namespace
	// so shared placement resolves to a distinct physical test network.
	foreignNamespace := namespace + "-foreign"
	foreignNetwork, err := application.IdentityProviderNetworkNameForPlacement(foreign, foreignNamespace, foreignPlacement)
	if err != nil {
		t.Fatalf("resolve foreign Keycloak provider network: %v", err)
	}
	keycloakSource := observability.MetricsSource{
		ID: "keycloak:bh-own-target-core", Provider: capability.ProviderKeycloak,
		Class: observability.SourcePlatformProvider, Scope: capability.ScopeShared, OwnerApplication: m.Name,
		Network: keycloakNetwork, Target: "keycloak:9000", Path: "/metrics", Scheme: "http",
	}
	foreignKeycloakSource := keycloakSource
	foreignKeycloakSource.ID = "keycloak:bh-foreign-target-core"
	foreignKeycloakSource.OwnerApplication = foreign.Name
	foreignKeycloakSource.Network = foreignNetwork
	if err := observability.Update(keycloakSource); err != nil {
		t.Fatalf("seed own Keycloak source: %v", err)
	}
	if err := observability.Update(foreignKeycloakSource); err != nil {
		t.Fatalf("seed foreign Keycloak source: %v", err)
	}
	for _, source := range []observability.MetricsSource{
		persesProviderSource("loki:runtime", capability.ProviderLoki),
		persesProviderSource("tempo:runtime", capability.ProviderTempo),
	} {
		if err := observability.Update(source); err != nil {
			t.Fatalf("seed existing provider source %s: %v", source.ID, err)
		}
	}
	store := application.Store{Root: state, Namespace: namespace}
	runtime, err := runtimeprovider.Resolve(ctx)
	if err != nil {
		t.Fatalf("resolve isolated runtime provider: %v", err)
	}
	createdNetworks := make([]string, 0, 2)
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		for i := len(createdNetworks) - 1; i >= 0; i-- {
			if err := runtime.RemoveManagedNetwork(cleanupCtx, createdNetworks[i]); err != nil {
				t.Errorf("remove fixture-owned Keycloak provider network %q: %v", createdNetworks[i], err)
			}
		}
	})
	seenNetworks := make(map[string]struct{}, 2)
	for _, network := range []string{keycloakNetwork, foreignNetwork} {
		if _, seen := seenNetworks[network]; seen {
			continue
		}
		seenNetworks[network] = struct{}{}
		networkState, inspectErr := runtime.InspectNetwork(ctx, network)
		if inspectErr != nil || networkState == runtimecontract.RuntimeNetworkStateInspectError {
			t.Fatalf("inspect Keycloak provider network %q: state=%s error=%v", network, networkState, inspectErr)
		}
		switch networkState {
		case runtimecontract.RuntimeNetworkStatePresent:
			continue
		case runtimecontract.RuntimeNetworkStateAbsent:
			if err := runtime.EnsureManagedNetwork(ctx, network); err != nil {
				t.Fatalf("ensure isolated Keycloak provider network %q: %v", network, err)
			}
			createdNetworks = append(createdNetworks, network)
		case runtimecontract.RuntimeNetworkStateNotManaged:
			t.Fatalf("Keycloak provider network %q exists without BaseHarbor connectivity ownership", network)
		default:
			t.Fatalf("unexpected Keycloak provider network state %q for %q", networkState, network)
		}
	}
	issuer := serviceissuer.New(t)
	trust, err := issuer.TrustBundle(ctx)
	if err != nil {
		t.Fatalf("resolve canonical Prometheus runtime trust bundle: %v", err)
	}
	trustPath := filepath.Join(t.TempDir(), "prometheus-runtime-ca.pem")
	if err := os.WriteFile(trustPath, trust.PEM, 0o644); err != nil {
		t.Fatalf("write public Prometheus runtime trust bundle: %v", err)
	}
	// Build the retained source snapshot through the normal owner path. Its
	// namespace must match EnsureRuntime below; the hand-built default-placement
	// fixture cannot stand in for a Target-bound Prometheus runtime owner.
	if _, err := EnsureProviderFilesWithRuntimeCAAt(ctx, issuer, store.Root, store.Namespace, m, trustPath); err != nil {
		t.Fatalf("ensure canonical Prometheus runtime owner and retained sources: %v", err)
	}

	oldProbe, oldWitness := persesBackendProbe, identitySelectionWitness
	persesBackendProbe = func() persesInfraProbe { return &scriptedSeriesProbe{answersAll: true} }
	identitySelectionWitness = func(application.Manifest) capability.IdentitySelectionWitness {
		return capability.NewIdentitySelectionWitness(true, true, true, true)
	}
	t.Cleanup(func() {
		persesBackendProbe, identitySelectionWitness = oldProbe, oldWitness
	})

	files, err := application.EnsureRuntime(ctx, issuer, store, m)
	if err != nil {
		t.Fatalf("ensure production Perses runtime and dashboard projection: %v", err)
	}
	projectedDashboardPath := filepath.Join(application.PersesDashboardRuntimeRoot(files.Dir), "provisioning", "dashboards", "keycloak-identity.json")
	projectedDashboard, err := os.ReadFile(projectedDashboardPath)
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
	if expectedDashboard.Kind != "Dashboard" || expectedDashboard.Metadata.Name != "keycloak-identity" || expectedDashboard.Metadata.Project != PersesInfraProject || len(expectedDashboard.Spec) == 0 {
		t.Fatalf("lifecycle projected an unexpected Dashboard resource: %s", projectedDashboard)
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

	deadline := time.Now().Add(90 * time.Second)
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

	client := persesDashboardImportClient(t, files.Dir)
	projectBody := persesDashboardImportGET(t, ctx, client, port, "/api/v1/projects/"+PersesInfraProject)
	var project struct {
		Kind     string `json:"kind"`
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(projectBody, &project); err != nil || project.Kind != "Project" || project.Metadata.Name != PersesInfraProject {
		t.Fatalf("Perses project API returned invalid parent project: %s (decode error %v)", projectBody, err)
	}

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
			case plugin.Kind == "Query" && plugin.Spec.Name == PersesQueryPrometheus:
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

	dashboardBody := persesDashboardImportGET(t, ctx, client, port,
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
	if dashboard.Kind != expectedDashboard.Kind || dashboard.Metadata.Name != expectedDashboard.Metadata.Name || dashboard.Metadata.Project != expectedDashboard.Metadata.Project || dashboard.Metadata.Version != expectedDashboard.Metadata.Version {
		t.Fatalf("Perses Dashboard API metadata differs from projected resource: got %s want %s", dashboardBody, projectedDashboard)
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
		t.Fatalf("Perses-imported Dashboard spec differs from lifecycle projection:\nimported: %s\nprojected: %s", actualSpec, expectedSpec)
	}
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
								Query string `json:"query"`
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
	wantQuery := keycloakIdentityRequestRateQuery(m)
	foreignSourceID := keycloakMetricsSourceID(foreign)
	if query != wantQuery || query == keycloakIdentityRequestRateQuery(foreign) || strings.Contains(query, foreignSourceID) {
		t.Fatalf("imported query is not bound to target %q (foreign source %q): got %q want %q", m.Name, foreignSourceID, query, wantQuery)
	}
}

func canonicalPersesDashboardJSON(raw json.RawMessage) ([]byte, error) {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, err
	}
	return json.Marshal(value)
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
