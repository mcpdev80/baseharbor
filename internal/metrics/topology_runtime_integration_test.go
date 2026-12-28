package metrics

import (
	"context"
	"crypto/x509"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/availability"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	testruntime "github.com/mcpdev80/baseharbor/internal/testsupport/runtimeprovider"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

func TestPrometheusDefaultTopologyRuntimeAcceptanceInCI(t *testing.T) {
	if os.Getenv("BASEHARBOR_PROVIDER_TOPOLOGY_ACCEPTANCE") != "1" {
		t.Skip("isolated native topology acceptance is not enabled")
	}
	no, yes := false, true
	for _, scenario := range []struct {
		name      string
		global    bool
		overrides map[string]availability.Override
		members   int
	}{
		{name: "omitted", members: 1},
		{name: "false", global: false, overrides: map[string]availability.Override{"metrics": {HA: &no}}, members: 1},
		{name: "override-single", global: true, overrides: map[string]availability.Override{"metrics": {HA: &no}}, members: 1},
		{name: "override-ha", overrides: map[string]availability.Override{"metrics": {HA: &yes}}, members: 2},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
			defer cancel()

			runtime, err := testruntime.Resolve(ctx)
			if err != nil {
				t.Fatal(err)
			}
			stateDir := t.TempDir()
			dataDir := filepath.Join(stateDir, "data")
			namespace := "prometheus-topology-" + scenario.name
			t.Setenv("BASEHARBOR_STATE_DIR", stateDir)
			t.Setenv(application.MetricsEnabledEnv, "true")

			app := application.New("prometheus-topology-ci", "test", false, false, false)
			app.HA = scenario.global
			app.Availability = scenario.overrides
			app.Services.SQL = false
			app = application.WithWorkloadComponents(app, "api")
			app = application.WithMetricsSource(app, "application", "api", 8080, "/metrics")
			issuer := serviceissuer.New(t)
			trust, err := issuer.TrustBundle(ctx)
			if err != nil {
				t.Fatal(err)
			}
			runtimeCAPath := filepath.Join(t.TempDir(), "baseharbor-runtime-ca.pem")
			if err := os.WriteFile(runtimeCAPath, trust.PEM, 0o600); err != nil {
				t.Fatal(err)
			}

			driver := NewDriverAt(runtime, app, issuer, dataDir, namespace, runtimeCAPath)
			resource := capability.Resource{
				Application: app.Name,
				Kind:        capability.Metrics,
				Name:        "application",
				Provider:    capability.ProviderPrometheus,
			}
			binding := capability.Binding{
				Resource: resource,
				Workload: "service/api",
				Metrics: &capability.MetricsBinding{
					Direction: "provide",
					Format:    "openmetrics",
					Service:   "api",
					Scheme:    "http",
					Port:      8080,
					Path:      "/metrics",
				},
			}
			if err := driver.Preflight(ctx, resource, binding); err != nil {
				t.Fatal(err)
			}

			cleanup := func() {
				cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 90*time.Second)
				defer cleanupCancel()
				if err := DestroyAllSharedProvidersAt(cleanupCtx, runtime, dataDir, namespace); err != nil {
					t.Errorf("safe destroy: %v", err)
				}
			}
			defer cleanup()

			if err := driver.Provision(ctx, resource, binding); err != nil {
				t.Fatalf("start Prometheus provider: %v", err)
			}

			containerName := "baseharbor-prometheus-ha-target"
			script := `from http.server import BaseHTTPRequestHandler, HTTPServer

payload = b"""# TYPE baseharbor_ha_acceptance gauge
baseharbor_ha_acceptance 1
# EOF
"""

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
			network := application.MetricsProviderNetworkNameForNamespace(app, namespace)
			// Use metricsFixtureCommand to ensure the scrape fixture uses the same
			// storage and session as the provider, especially for rootless Podman.
			// Raw exec.CommandContext would inherit the isolated XDG_CONFIG_HOME/XDG_DATA_HOME
			// from the fullstack step and fail with "network not found" because Podman
			// would look in the wrong rootless storage.
			cmd := metricsFixtureCommand(
				ctx,
				runtime.Kind(), "run", "-d", "--rm",
				"--name", containerName,
				"--network", network,
				"--network-alias", application.MetricsTargetAlias(app, "api"),
				"docker.io/library/python:3.13-alpine",
				"python", "-c", script,
			)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("start Prometheus HA target: %v\n%s", err, output)
			}
			defer func() {
				cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cleanupCancel()
				_ = metricsFixtureCommand(cleanupCtx, runtime.Kind(), "rm", "-f", containerName).Run()
			}()

			if err := driver.Bind(ctx, resource, binding); err != nil {
				t.Fatal(err)
			}
			waitPrometheusHAReady(t, ctx, driver, resource, binding)

			// The first Provision renders the provider before the application target
			// is registered. Bind registers that target; repeated Provision must now
			// converge on the same topology rather than adding or removing services.
			files, err := ExistingProviderFilesAt(dataDir, namespace, app)
			if err != nil {
				t.Fatal(err)
			}
			placement, err := PlacementForAt(dataDir, namespace, app)
			if err != nil {
				t.Fatal(err)
			}

			inventory, err := runtime.ListRuntimeContainers(ctx)
			if err != nil {
				t.Fatal(err)
			}
			actual := 0
			for _, container := range inventory {
				if container.Project != placement.Project || !container.Running {
					continue
				}
				n, err := strconv.Atoi(strings.TrimPrefix(container.Service, "prometheus-"))
				if strings.HasPrefix(container.Service, "prometheus-") && err == nil && n > 0 {
					actual++
				}
			}
			if actual != scenario.members {
				t.Fatalf("native running data/receiver members=%d want=%d", actual, scenario.members)
			}
			// A second Provision after Bind must converge on the same member and
			// gateway topology. The rendered provider network for the registered
			// application may appear only after Bind; compare stable ownership and
			// service ownership rather than treating that convergence as a change.
			if err := driver.Provision(ctx, resource, binding); err != nil {
				t.Fatalf("repeated up: %v", err)
			}
			after, err := ExistingProviderFilesAt(dataDir, namespace, app)
			if err != nil {
				t.Fatalf("read rendered topology after repeated up: %v", err)
			}
			if after.Dir != files.Dir || after.Compose != files.Compose {
				t.Fatalf("repeated up changed provider ownership or stable topology: before=%+v after=%+v", files, after)
			}
		})
	}
}

// TestPrometheusTLSAccessBoundary proves that the Prometheus access boundary
// is a native mTLS endpoint rather than an application-admin proxy. The test
// exercises the exact consumer URL exposed by the provider and checks that the
// same URL remains available after a managed PKI rotation.
func TestPrometheusTLSAccessBoundary(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	runtime, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatal(err)
	}
	issuer := serviceissuer.New(t)
	trust, err := issuer.TrustBundle(ctx)
	if err != nil {
		t.Fatal(err)
	}
	runtimeCAPath := filepath.Join(t.TempDir(), "baseharbor-runtime-ca.pem")
	if err := os.WriteFile(runtimeCAPath, trust.PEM, 0o600); err != nil {
		t.Fatal(err)
	}

	stateDir := t.TempDir()
	dataDir := filepath.Join(stateDir, "data")
	namespace := "prometheus-tls-boundary"
	t.Setenv("BASEHARBOR_STATE_DIR", stateDir)
	t.Setenv(application.MetricsEnabledEnv, "true")
	app := application.New("prometheus-tls-boundary", "test", false, false, false)
	app.Services.SQL = false
	driver := NewDriverAt(runtime, app, issuer, dataDir, namespace, runtimeCAPath)

	resource := capability.Resource{Application: app.Name, Kind: capability.Metrics, Name: "application", Provider: capability.ProviderPrometheus}
	binding := capability.Binding{
		Resource: resource,
		Workload: "service/api",
		Metrics: &capability.MetricsBinding{
			Direction: "provide", Format: "openmetrics", Service: "api", Scheme: "http", Port: 8080, Path: "/metrics",
		},
	}
	if err := driver.Preflight(ctx, resource, binding); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cleanupCancel()
		if err := DestroyAllSharedProvidersAt(cleanupCtx, runtime, dataDir, namespace); err != nil {
			t.Errorf("safe destroy: %v", err)
		}
	}()

	if err := driver.Provision(ctx, resource, binding); err != nil {
		t.Fatalf("provision Prometheus TLS boundary: %v", err)
	}
	instance, err := driver.realization.Existing(ctx)
	if err != nil {
		t.Fatal(err)
	}
	endpoint := strings.TrimRight(instance.Endpoint, "/")
	if !strings.HasPrefix(endpoint, "https://") {
		t.Fatalf("Prometheus access endpoint is not native HTTPS: %q", endpoint)
	}
	if strings.Contains(endpoint, "/ui") || strings.Contains(endpoint, "/admin") {
		t.Fatalf("Prometheus access endpoint exposes application administration: %q", endpoint)
	}

	// The provider-owned client trusts the managed CA and reaches the query API
	// through the same endpoint used by consumers.
	response, err := instance.HTTPClient.Get(endpoint + "/api/v1/query?query=up")
	if err != nil {
		t.Fatalf("query Prometheus through native TLS endpoint: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("native TLS query returned status %d", response.StatusCode)
	}

	// A client without the managed CA must fail TLS verification. This proves the
	// boundary is enforced by the native endpoint rather than an outer proxy.
	policy, err := serviceaccess.Resolve(app.Environment, "prometheus", serviceaccess.AuthenticationMTLS)
	if err != nil {
		t.Fatal(err)
	}
	policy.ServerName = "prometheus"
	material, err := serviceaccess.ExistingTLSMaterial(policy, filepath.Join(dataDir, "providers", "prometheus", "shared", "service-access", "pki"))
	if err != nil {
		t.Fatal(err)
	}
	// Keep the valid client certificate but replace only the trust anchor with
	// an independent CA. The serviceissuer CA is the same CA that signed the
	// Prometheus access certificate, so using it would not exercise rejection.
	untrustedIssuer := serviceissuer.New(t)
	untrustedTrust, err := untrustedIssuer.TrustBundle(ctx)
	if err != nil {
		t.Fatal(err)
	}
	untrustedMaterial := material
	untrustedMaterial.CA = filepath.Join(t.TempDir(), "untrusted-ca.pem")
	if err := os.WriteFile(untrustedMaterial.CA, untrustedTrust.PEM, 0o600); err != nil {
		t.Fatal(err)
	}
	untrusted, err := serviceaccess.NewHTTPClientForPolicy(untrustedMaterial, policy)
	if err != nil {
		t.Fatal(err)
	}
	untrusted.Timeout = 10 * time.Second
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/api/v1/query?query=up", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = policy.ServerName
	resp, err := untrusted.Do(req)
	if err == nil {
		resp.Body.Close()
		t.Fatal("untrusted client reached Prometheus query endpoint")
	}
	var unknownAuthority x509.UnknownAuthorityError
	if !errors.As(err, &unknownAuthority) && !strings.Contains(err.Error(), "certificate signed by unknown authority") {
		t.Fatalf("untrusted client failure is not an unknown-CA failure: %v", err)
	}

	// Rotate the managed PKI and prove the consumer endpoint stays stable while
	// the old CA is retired. The issuer itself is rotated first, exactly as the
	// native HA acceptance path does, so the managed-local issuer mints a new CA.
	issuer.Rotate(t)
	if err := driver.RotatePKI(ctx); err != nil {
		t.Fatalf("rotate Prometheus PKI: %v", err)
	}
	rotatedInstance, err := driver.realization.Existing(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rotatedEndpoint := strings.TrimRight(rotatedInstance.Endpoint, "/")
	if rotatedEndpoint != endpoint {
		t.Fatalf("PKI rotation changed consumer endpoint: original=%q rotated=%q", endpoint, rotatedEndpoint)
	}
	rotatedResponse, err := rotatedInstance.HTTPClient.Get(rotatedEndpoint + "/api/v1/query?query=up")
	if err != nil {
		t.Fatalf("query Prometheus after PKI rotation: %v", err)
	}
	defer rotatedResponse.Body.Close()
	if rotatedResponse.StatusCode != 200 {
		t.Fatalf("post-rotation native TLS query returned status %d", rotatedResponse.StatusCode)
	}
	// The rotated client still uses the unchanged URL; the previously trusted
	// client is now rejected because its CA was retired.
	if _, err := instance.HTTPClient.Get(rotatedEndpoint + "/api/v1/query?query=up"); err == nil {
		t.Fatal("client with retired CA reached Prometheus query endpoint after rotation")
	}
	if _, err := untrusted.Get(rotatedEndpoint + "/api/v1/query?query=up"); err == nil {
		t.Fatal("untrusted client reached Prometheus query endpoint after rotation")
	}
}
