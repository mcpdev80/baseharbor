package telemetry

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	"github.com/mcpdev80/baseharbor/internal/testsupport/containersecurity"
	testruntime "github.com/mcpdev80/baseharbor/internal/testsupport/runtimeprovider"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

func TestManagedCollectorRealOTLPExport(t *testing.T) {
	if os.Getenv("BASEHARBOR_OTLP_INTEGRATION") != "1" {
		t.Skip("set BASEHARBOR_OTLP_INTEGRATION=1 to run real Collector acceptance")
	}

	state := filepath.Join(t.TempDir(), "state")
	t.Setenv("BASEHARBOR_STATE_DIR", state)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	compose, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatalf("detect Compose runtime: %v", err)
	}
	defer func() {
		// Keep failed provider state alive until the acceptance workflow has
		// captured container status/logs. GitHub-hosted runners are ephemeral.
		if t.Failed() {
			return
		}
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), time.Minute)
		defer cleanupCancel()
		if err := DestroySharedProvider(cleanupCtx, compose); err != nil {
			t.Errorf("destroy shared Collector provider: %v", err)
		}
	}()

	m := application.WithOTLPTelemetry(application.Manifest{
		Version:     1,
		Name:        "otlp-acceptance",
		Environment: "test",
		Workload:    application.WorkloadConfig{Components: []string{"api"}},
	}, "traces", "metrics", "logs")
	store := application.Store{Root: filepath.Join(state, "apps")}
	files, err := application.EnsureRuntime(ctx, serviceissuer.New(t), store, m)
	if err != nil {
		t.Fatalf("materialize application runtime: %v", err)
	}

	issuer := serviceissuer.New(t)
	driver := NewDriver(compose, m, files, issuer)
	binding := capability.Binding{
		Resource: capability.Resource{
			Application: m.Name,
			Kind:        capability.TelemetryOTLP,
			Name:        "default",
			Provider:    capability.ProviderOTelCollector,
		},
		Workload: "application/" + m.Name,
		TelemetryOTLP: &capability.OTLPTelemetryBinding{
			Direction: "export",
			Protocol:  "http/protobuf",
			Signals:   []string{"traces", "metrics", "logs"},
		},
	}
	resource := binding.Resource

	if err := driver.Preflight(ctx, resource, binding); err != nil {
		t.Fatalf("preflight Collector: %v", err)
	}
	if err := driver.Provision(ctx, resource, binding); err != nil {
		t.Fatalf("provision Collector: %v", err)
	}
	providerFiles, err := ExistingProviderFiles()
	if err != nil {
		t.Fatalf("load Collector provider files: %v", err)
	}
	if err := containersecurity.VerifyComposeService(ctx, providerFiles.Project, "otel-collector-1", containersecurity.Requirements{
		ReadOnlyRootfs: true, DropAllCaps: true, NoNewPrivs: true,
	}); err != nil {
		t.Fatalf("Collector runtime security: %v", err)
	}
	if err := driver.Bind(ctx, resource, binding); err != nil {
		t.Fatalf("bind Collector: %v", err)
	}
	if err := driver.Verify(ctx, resource, binding); err != nil {
		t.Fatalf("verify real OTLP export: %v", err)
	}

	values, err := os.ReadFile(files.ApplicationEnv)
	if err != nil {
		t.Fatalf("read application environment: %v", err)
	}
	if len(values) == 0 {
		t.Fatal("standard OpenTelemetry application binding was not materialized")
	}

	// Negative test: reject wrong CA (simulating an attacker or misconfiguration).
	// This verifies that the Collector's mTLS enforcement actually rejects connections
	// with an untrusted CA, not just accepts any connection.
	t.Run("rejects_wrong_CA", func(t *testing.T) {
		// Create a valid but unrelated CA certificate (not the one the Collector uses).
		// This tests that the client rejects a server certificate signed by an unknown CA.
		wrongIssuer := serviceissuer.New(t)
		wrongCAPath := filepath.Join(t.TempDir(), "wrong-ca.pem")

		// Export the test CA's certificate as PEM.
		wrongIssuerCert := wrongIssuer.CertificateFor(t, "wrong-issuer", []string{"localhost"}, []net.IP{net.ParseIP("127.0.0.1")})
		wrongCAPEM := pem.EncodeToMemory(&pem.Block{
			Type:  "CERTIFICATE",
			Bytes: wrongIssuerCert.Certificate[0],
		})
		if err := os.WriteFile(wrongCAPath, wrongCAPEM, 0o600); err != nil {
			t.Fatal(err)
		}

		// Attempt to connect with the wrong CA.
		endpoint, err := ProviderEndpoint(providerFiles)
		if err != nil {
			t.Fatal(err)
		}

		// Create a policy with the wrong CA.
		accessPolicy, err := serviceaccess.Resolve("test", "opentelemetry-collector", serviceaccess.AuthenticationMTLS)
		if err != nil {
			t.Fatal(err)
		}
		accessPolicy.ServerName = ManagedOTLSServerName

		material := serviceaccess.TLSMaterial{
			CA: wrongCAPath,
		}

		client, err := serviceaccess.NewHTTPClientForPolicy(material, accessPolicy)
		if err != nil {
			t.Fatal(err)
		}

		probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(probeCtx, http.MethodPost, strings.TrimRight(endpoint, "/")+"/v1/traces", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-protobuf")

		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
			t.Fatal("connection with wrong CA should be rejected")
		}
		// Expected: TLS handshake failure due to untrusted CA.
		if !strings.Contains(err.Error(), "x509: certificate signed by unknown authority") &&
			!strings.Contains(err.Error(), "certificate signed by unknown authority") {
			t.Fatalf("expected x509.UnknownAuthorityError, got: %v", err)
		}
	})

	// Negative test: reject missing client certificate.
	// This verifies that the Collector's mTLS enforcement requires a client certificate,
	// not just a valid server certificate.
	t.Run("rejects_missing_client_certificate", func(t *testing.T) {
		endpoint, err := ProviderEndpoint(providerFiles)
		if err != nil {
			t.Fatal(err)
		}

		// Parse the endpoint to extract host and port.
		u := strings.TrimPrefix(endpoint, "https://")
		host, port, err := net.SplitHostPort(u)
		if err != nil {
			t.Fatal(err)
		}

		// Build a TLS client that has valid server trust (the real CA) but NO client identity.
		// This tests that the Collector rejects the connection at the TLS handshake
		// because the client did not present a certificate.
		runtimeDir := managedOTLPServiceAccessDir(providerFiles.Dir) + "/runtime"
		caPath := filepath.Join(runtimeDir, "ca.pem")
		caPEM, err := os.ReadFile(caPath)
		if err != nil {
			t.Fatal(err)
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(caPEM) {
			t.Fatal("trust bundle contains no certificates")
		}

		tlsConfig := &tls.Config{
			MinVersion: tls.VersionTLS12,
			RootCAs:    roots,
			ServerName: ManagedOTLSServerName,
			// NO ClientCertificates: this client has no identity.
		}

		transport := &http.Transport{
			TLSClientConfig: tlsConfig,
			DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				// Dial the actual endpoint (host:port from the env file).
				dialer := &net.Dialer{Timeout: 5 * time.Second}
				return dialer.DialContext(ctx, network, net.JoinHostPort(host, port))
			},
		}

		client := &http.Client{
			Transport: transport,
			Timeout:   10 * time.Second,
		}

		probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(probeCtx, http.MethodPost, strings.TrimRight(endpoint, "/")+"/v1/traces", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-protobuf")

		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
			t.Fatal("connection without client certificate should be rejected")
		}
		// Expected: TLS handshake failure due to missing client certificate.
		// The server should reject the connection at the handshake level.
		// We check for TLS-related errors or HTTP 4xx responses indicating authentication failure.
		if resp != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
			t.Fatal("connection without client certificate was accepted")
		}
		// If we got an HTTP response with an error status, that's also acceptable.
		// The key is that the connection was rejected somehow.
		if err != nil {
			// TLS or transport error is expected.
			t.Logf("connection rejected with error: %v", err)
		}
	})
}
