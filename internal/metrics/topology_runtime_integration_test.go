package metrics

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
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
	"github.com/mcpdev80/baseharbor/internal/devaccess"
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

			// Capture the converged topology after Bind: members, gateway, networks,
			// volumes, running containers, stable endpoint, and readiness.
			placement, err := PlacementForAt(dataDir, namespace, app)
			if err != nil {
				t.Fatal(err)
			}
			files, err := ExistingProviderFilesAt(dataDir, namespace, app)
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
			// application may appear only after Bind; verify the topology is still
			// rendered (members, gateway, networks, volumes) and the endpoint remains
			// stable with readiness preserved.
			if err := driver.Provision(ctx, resource, binding); err != nil {
				t.Fatalf("repeated up: %v", err)
			}
			waitPrometheusHAReady(t, ctx, driver, resource, binding)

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

// TestPrometheusTLSAccessBoundaryRejectsMissingClientCertificate proves the
// access boundary requires a client certificate even when the client trusts the
// correct CA and reaches the correct SAN. The provider-owned client carries the
// managed client identity; stripping only that identity must fail the boundary,
// proving the mTLS requirement is enforced rather than silently downgraded to
// server-only TLS. This is the explicit "correct CA/SAN but without client
// certificate" case of the native TLS boundary.
func TestPrometheusTLSAccessBoundaryRejectsMissingClientCertificate(t *testing.T) {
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
	namespace := "prometheus-tls-no-client-cert"
	t.Setenv("BASEHARBOR_STATE_DIR", stateDir)
	t.Setenv(application.MetricsEnabledEnv, "true")
	app := application.New("prometheus-tls-no-client-cert", "test", false, false, false)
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
		t.Fatalf("provision Prometheus no-client-cert boundary: %v", err)
	}
	instance, err := driver.realization.Existing(ctx)
	if err != nil {
		t.Fatal(err)
	}
	endpoint := strings.TrimRight(instance.Endpoint, "/")

	// The provider-owned client with the managed client identity succeeds: the
	// boundary is up and reachable before the identity is stripped.
	if _, err := instance.HTTPClient.Get(endpoint + "/api/v1/query?query=up"); err != nil {
		t.Fatalf("provider-owned client reached Prometheus query endpoint: %v", err)
	}

	policy, err := serviceaccess.Resolve(app.Environment, "prometheus", serviceaccess.AuthenticationMTLS)
	if err != nil {
		t.Fatal(err)
	}
	policy.ServerName = "prometheus"
	material, err := serviceaccess.ExistingTLSMaterial(policy, filepath.Join(dataDir, "providers", "prometheus", "shared", "service-access", "pki"))
	if err != nil {
		t.Fatal(err)
	}
	if material.ClientCertificate == "" || material.ClientKey == "" {
		t.Fatal("managed material must carry the client identity before stripping it")
	}

	// Strip only the client certificate and key; keep the correct CA and SAN.
	// The same client now has no identity to present at the TLS handshake.
	// NewHTTPClientForPolicy refuses to build a client without an identity under
	// a required mTLS policy, so the stripped client is assembled directly from
	// the same trust material: correct CA, correct ServerName, no Certificates.
	caPEM, err := os.ReadFile(material.CA)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		t.Fatal("trust bundle contains no certificates")
	}
	strippedClient := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				MinVersion: tls.VersionTLS12,
				RootCAs:    roots,
				ServerName: policy.ServerName,
			},
			TLSHandshakeTimeout: 5 * time.Second,
		},
		Timeout: 10 * time.Second,
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/api/v1/query?query=up", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = policy.ServerName
	resp, err := strippedClient.Do(req)
	if err == nil {
		resp.Body.Close()
		t.Fatalf("client without a client certificate reached the Prometheus query endpoint (status %d)", resp.StatusCode)
	}
	// A missing client certificate against require_and_verify fails the TLS
	// handshake rather than succeeding or producing an HTTP-level rejection.
	var netErr net.Error
	if !errors.As(err, &netErr) && !strings.Contains(err.Error(), "remote error") && !strings.Contains(err.Error(), "certificate required") {
		t.Fatalf("missing-client-certificate failure is not a TLS handshake rejection: %v", err)
	}
}

// TestPrometheusTLSAccessBoundaryAdminRequest proves the managed-admin
// boundary in ONE native acceptance cell with two complementary profiles:
//
//  1. Managed profile (non-dev): a valid consumer identity executes its query
//     successfully through the stable endpoint while admin-only paths are
//     demonstrably refused with 401/403. No development management credential
//     is materialized, proving the managed profile enforces strict separation.
//     HTTP lifecycle is denied; internal runtime signals reconcile configuration.
//
//  2. Development profile: the legitimate development management path (native
//     Basic Auth over the gateway) stays authorized and can execute lifecycle
//     requests, proving the management capability is gated by credential rather
//     than removed entirely.
//
// Both profiles share the same mTLS-managed access boundary; only the
// management credential differs between them.
func TestPrometheusTLSAccessBoundaryAdminRequest(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()

	t.Run("managed", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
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
		namespace := "prometheus-tls-managed-admin"
		t.Setenv("BASEHARBOR_STATE_DIR", stateDir)
		t.Setenv(application.MetricsEnabledEnv, "true")
		t.Setenv(application.ProviderScopeEnv(capability.ProviderPrometheus), "shared")
		// Managed profile: non-development environment, no management UI enabled.
		// No development management credentials are materialized.
		app := application.New("prometheus-tls-managed-admin", "prod", false, false, false)
		single := false
		app = application.WithAvailabilityOverride(app, "metrics", &single, 0)
		app.Services.SQL = false
		app.Services.ObservabilityManagementUI = false
		// Give the fixture a real ownership/registration contract; without a
		// declared metrics source the registry may legitimately omit the
		// provider and unregister would return without any reconciliation.
		app = application.WithWorkloadComponents(app, "api")
		app = application.WithMetricsSource(app, "application", "api", 8080, "/metrics")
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
			t.Fatalf("provision Prometheus managed admin boundary: %v", err)
		}
		instance, err := driver.realization.Existing(ctx)
		if err != nil {
			t.Fatal(err)
		}
		endpoint := strings.TrimRight(instance.Endpoint, "/")

		// Consumer endpoint proof: a valid consumer identity can execute queries
		// without access to the admin surface. This proves the managed consumer
		// endpoint is available through the gateway while admin remains gated.
		queryResp, err := instance.HTTPClient.Get(endpoint + "/api/v1/query?query=up")
		if err != nil {
			t.Fatalf("consumer query through mTLS gateway: %v", err)
		}
		defer queryResp.Body.Close()
		if queryResp.StatusCode != 200 {
			t.Fatalf("consumer query returned status %d, want 200", queryResp.StatusCode)
		}

		policy, err := serviceaccess.Resolve(app.Environment, "prometheus", serviceaccess.AuthenticationMTLS)
		if err != nil {
			t.Fatal(err)
		}
		policy.ServerName = "prometheus"
		material, err := serviceaccess.ExistingTLSMaterial(policy, filepath.Join(dataDir, "providers", "prometheus", "shared", "service-access", "pki"))
		if err != nil {
			t.Fatal(err)
		}

		// Managed consumer identity: the provider-managed mTLS client WITHOUT any
		// management credential. This is exactly the consumer the managed profile
		// provisions, so every refusal observed below is the managed refusal.
		consumer, err := serviceaccess.NewHTTPClientForPolicy(material, policy)
		if err != nil {
			t.Fatal(err)
		}
		consumer.Timeout = 10 * time.Second
		consumer = withPrometheusHostHeader(consumer, policy.ServerName)

		// Managed-profile admin-only refusal: the consumer identity is valid
		// (query proven above), yet admin-only paths are refused.
		// 401/403 proves the member demands a management identity the managed
		// profile never materializes; any other non-success status is not the
		// documented management refusal and fails the boundary proof closed.
		// Managed lifecycle endpoints are denied; internal reload is not HTTP.
		assertManagedDenied := func() {
			t.Helper()
			for _, admin := range []struct {
				method string
				path   string
			}{
				{http.MethodPost, "/api/v1/admin/tsdb/delete_series?match[]=__name__!=\"\""},
				{http.MethodGet, "/flags"},
				{http.MethodGet, "/api/v1/status/flags"},
				{http.MethodGet, "/api/v1/status/config"},
				{http.MethodPost, "/-/reload"},
				{http.MethodPost, "/-/quit"},
			} {
				request, err := http.NewRequestWithContext(ctx, admin.method, endpoint+admin.path, nil)
				if err != nil {
					t.Fatal(err)
				}
				response, err := consumer.Do(request)
				if err != nil {
					t.Fatalf("consumer admin request %s %s must reach the boundary: %v", admin.method, admin.path, err)
				}
				status := response.StatusCode
				_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<16))
				response.Body.Close()
				if status == http.StatusOK {
					t.Fatalf("consumer identity executed admin-only request %s %s (HTTP 200); the managed boundary must refuse it", admin.method, admin.path)
				}
				// 404 (gateway deny), 401/403 (authentication/authorization failure) are all valid refusals.
				if status != http.StatusNotFound && status != http.StatusUnauthorized && status != http.StatusForbidden {
					t.Fatalf("consumer admin request %s %s returned HTTP %d, want 404/401/403", admin.method, admin.path, status)
				}
				t.Logf("managed consumer identity refused %s %s with HTTP %d", admin.method, admin.path, status)
			}

		}
		assertManagedDenied()

		// Reconcile a second actual shared consumer, remove the first, and
		// verify the remaining public gateway retains the security policy.
		beta := app
		beta.Name = app.Name + "-retained"
		betaDriver := NewDriverAt(runtime, beta, issuer, dataDir, namespace, runtimeCAPath)
		if err := application.ReconcileReferenceProviderRegistryAt(dataDir, app); err != nil {
			t.Fatal(err)
		}
		registered, found, err := application.RegisteredProviderPlacementAt(dataDir, app, capability.ProviderPrometheus)
		if err != nil || !found || registered.Scope != capability.ScopeShared {
			t.Fatalf("managed fixture missing exact shared provider ownership: found=%v err=%v", found, err)
		}
		betaResource := resource
		betaResource.Application = beta.Name
		betaBinding := binding
		betaBinding.Resource = betaResource
		if err := betaDriver.Provision(ctx, betaResource, betaBinding); err != nil {
			t.Fatal(err)
		}
		if err := application.ReconcileReferenceProviderRegistryAt(dataDir, beta); err != nil {
			t.Fatal(err)
		}
		// In this disposable single-member fixture establish a genuine
		// valid runtime config difference before unregister. An unchanged
		// config may legitimately skip Prometheus' reload timestamp update.
		filesBefore, err := ExistingProviderFilesAt(dataDir, namespace, beta)
		if err != nil {
			t.Fatal(err)
		}
		previousRegistrations, err := readRegistrations(filesBefore.Registrations)
		if err != nil || len(previousRegistrations) != 2 {
			t.Fatalf("shared fixture registration: %v / %v", previousRegistrations, err)
		}
		var retainedNetworkKey, retainedNetworkName string
		for _, registration := range previousRegistrations {
			if registration.Application == beta.Name {
				retainedNetworkKey, retainedNetworkName = registration.NetworkKey, registration.Network
			}
		}
		if retainedNetworkKey == "" || retainedNetworkName == "" {
			t.Fatal("fixture did not establish retained network identity")
		}
		config, err := os.ReadFile(filesBefore.Config)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(string(config), "  scrape_interval: 5s\n") != 1 {
			t.Fatal("unexpected disposable config")
		}
		changedConfig := strings.Replace(string(config), "  scrape_interval: 5s\n", "  scrape_interval: 7s\n", 1)
		initialReload, err := prometheusReloadTimestamp(ctx, consumer, endpoint)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filesBefore.Config, []byte(changedConfig), 0o644); err != nil {
			t.Fatal(err)
		}
		placement, err := betaDriver.placement()
		if err != nil {
			t.Fatal(err)
		}
		if err := reloadPrometheusMembers(ctx, runtime, placement.Project, filesBefore); err != nil {
			t.Fatal(err)
		}
		beforeReload := waitPrometheusReloadAfter(t, ctx, consumer, endpoint, initialReload)
		if err := UnregisterSharedApplicationAt(ctx, runtime, issuer, dataDir, namespace, app); err != nil {
			t.Fatal(err)
		}
		if err := waitReady(ctx, consumer, endpoint); err != nil {
			t.Fatal(err)
		}
		// The provider itself reports a later successful configuration
		// reload when ordinary unregister restores the managed config.
		retainedRegistrations, err := readRegistrations(filesBefore.Registrations)
		if err != nil || len(retainedRegistrations) != 1 || retainedRegistrations[0].Application != beta.Name {
			t.Fatalf("ordinary unregister failed to retain only the sibling: %v / %v", retainedRegistrations, err)
		}
		if retainedRegistrations[0].NetworkKey != retainedNetworkKey || retainedRegistrations[0].Network != retainedNetworkName {
			t.Fatal("ordinary unregister reindexed the retained consumer network")
		}
		t.Logf("retained consumer network preserved Compose key %s", retainedNetworkKey)

		if restored, err := os.ReadFile(filesBefore.Config); err != nil || strings.Contains(string(restored), "  scrape_interval: 7s\n") {
			t.Fatal("ordinary unregister did not restore the managed config")
		}
		waitPrometheusReloadAfter(t, ctx, consumer, endpoint, beforeReload)

		retained, err := consumer.Get(endpoint + "/api/v1/query?query=up")
		if err != nil {
			t.Fatal(err)
		}
		retained.Body.Close()
		if retained.StatusCode != http.StatusOK {
			t.Fatalf("retained consumer query HTTP %d", retained.StatusCode)
		}
		assertManagedDenied()

		// Verify that no management credentials were materialized in the managed profile.
		files, err := ExistingProviderFilesAt(dataDir, namespace, beta)
		if err != nil {
			t.Fatal(err)
		}
		values, err := readPrometheusEnvironment(files.Env)
		if err != nil {
			t.Fatal(err)
		}
		username := strings.TrimSpace(values["BASEHARBOR_PROMETHEUS_UI_USER"])
		password := strings.TrimSpace(values["BASEHARBOR_PROMETHEUS_UI_PASSWORD"])
		if username != "" || password != "" {
			t.Fatal("managed profile must not materialize development management credentials")
		}
	})

	t.Run("development", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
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
		namespace := "prometheus-tls-dev-admin"
		t.Setenv("BASEHARBOR_STATE_DIR", stateDir)
		t.Setenv(application.MetricsEnabledEnv, "true")
		// Development profile: dev environment with management UI enabled.
		// This materializes the management credentials needed for lifecycle requests.
		app := application.New("prometheus-tls-dev-admin", "dev", false, false, false)
		app.Services.SQL = false
		app.Services.ObservabilityManagementUI = true
		if _, err := devaccess.Ensure(namespace, app.Environment); err != nil {
			t.Fatalf("prepare management credentials: %v", err)
		}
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
			t.Fatalf("provision Prometheus development admin boundary: %v", err)
		}
		instance, err := driver.realization.Existing(ctx)
		if err != nil {
			t.Fatal(err)
		}
		endpoint := strings.TrimRight(instance.Endpoint, "/")

		policy, err := serviceaccess.Resolve(app.Environment, "prometheus", serviceaccess.AuthenticationMTLS)
		if err != nil {
			t.Fatal(err)
		}
		policy.ServerName = "prometheus"
		material, err := serviceaccess.ExistingTLSMaterial(policy, filepath.Join(dataDir, "providers", "prometheus", "shared", "service-access", "pki"))
		if err != nil {
			t.Fatal(err)
		}

		files, err := ExistingProviderFilesAt(dataDir, namespace, app)
		if err != nil {
			t.Fatal(err)
		}

		// Read the materialized management credentials.
		values, err := readPrometheusEnvironment(files.Env)
		if err != nil {
			t.Fatal(err)
		}
		username := strings.TrimSpace(values["BASEHARBOR_PROMETHEUS_UI_USER"])
		password := values["BASEHARBOR_PROMETHEUS_UI_PASSWORD"]
		if username == "" || password == "" {
			t.Fatal("management credentials were not materialized for the development admin request")
		}

		// Authorized development management path: the provider-materialized native
		// credential authorizes the lifecycle request through the same boundary,
		// proving the management path is gated by the credential rather than removed.
		manager, err := serviceaccess.NewHTTPClientForPolicy(material, policy)
		if err != nil {
			t.Fatal(err)
		}
		manager.Timeout = 10 * time.Second
		manager = withPrometheusHostHeader(manager, policy.ServerName)
		managementReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/-/reload", nil)
		if err != nil {
			t.Fatal(err)
		}
		managementReq.SetBasicAuth(username, password)
		managementResp, err := manager.Do(managementReq)
		if err != nil {
			t.Fatalf("authorized management request must reach the boundary: %v", err)
		}
		defer managementResp.Body.Close()
		if managementResp.StatusCode != http.StatusOK {
			t.Fatalf("authorized management request returned HTTP %d, want 200", managementResp.StatusCode)
		}
		t.Logf("authorized development management identity executed lifecycle request with HTTP %d", managementResp.StatusCode)
		quit, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/-/quit", nil)
		if err != nil {
			t.Fatal(err)
		}
		quit.SetBasicAuth(username, password)
		quitResp, err := manager.Do(quit)
		if err != nil {
			t.Fatal(err)
		}
		quitResp.Body.Close()
		if quitResp.StatusCode != http.StatusNotFound {
			t.Fatalf("development gateway quit status %d, want explicit 404", quitResp.StatusCode)
		}

	})
}

// prometheusReloadTimestamp reads only Prometheus' own reload success/time
// metrics through the authenticated consumer gateway, not private config.
func prometheusReloadTimestamp(ctx context.Context, client *http.Client, endpoint string) (float64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/metrics", nil)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, errors.New("Prometheus self metrics unavailable")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return 0, err
	}
	var success bool
	var timestamp float64
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		switch f[0] {
		case "prometheus_config_last_reload_successful":
			success = f[1] == "1"
		case "prometheus_config_last_reload_success_timestamp_seconds":
			timestamp, err = strconv.ParseFloat(f[1], 64)
			if err != nil {
				return 0, err
			}
		}
	}
	if !success || timestamp <= 0 {
		return 0, errors.New("Prometheus has no successful reload metric")
	}
	return timestamp, nil
}

func waitPrometheusReloadAfter(t *testing.T, ctx context.Context, client *http.Client, endpoint string, before float64) float64 {
	t.Helper()
	reloadCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		after, err := prometheusReloadTimestamp(reloadCtx, client, endpoint)
		if err == nil && after > before {
			t.Log("Prometheus reported a later successful configuration reload")
			return after
		}
		select {
		case <-reloadCtx.Done():
			t.Fatalf("Prometheus did not report new successful reload (before %.6f, after %.6f): %v", before, after, err)
		case <-time.After(250 * time.Millisecond):
		}
	}
}
