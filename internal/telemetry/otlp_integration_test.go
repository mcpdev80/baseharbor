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

		// Attempt to connect with the wrong CA but WITH valid client identity.
		// The server should reject because the client presents a certificate signed
		// by an untrusted CA (the wrong CA, not the real one).
		endpoint, err := ProviderEndpoint(providerFiles)
		if err != nil {
			t.Fatal(err)
		}

		// Use the real trust bundle but pair it with a client cert from the wrong issuer.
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

		// Create a client certificate signed by the WRONG CA with proper clientAuth usage.
		// Use empty DNSNames and empty IPs to get ClientAuth (not ServerAuth).
		clientCertPath := filepath.Join(t.TempDir(), "client.pem")
		clientKeyPath := filepath.Join(t.TempDir(), "client-key.pem")

		clientCert := wrongIssuer.CertificateFor(t, "wrong-client", []string{}, nil)
		clientCertPEM := pem.EncodeToMemory(&pem.Block{
			Type:  "CERTIFICATE",
			Bytes: clientCert.Certificate[0],
		})
		clientKeyPEM := pem.EncodeToMemory(&pem.Block{
			Type:  "PRIVATE KEY",
			Bytes: mustMarshalPKCS8PrivateKey(t, clientCert.PrivateKey),
		})
		if err := os.WriteFile(clientCertPath, clientCertPEM, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(clientKeyPath, clientKeyPEM, 0o600); err != nil {
			t.Fatal(err)
		}

		tlsConfig := &tls.Config{
			MinVersion: tls.VersionTLS12,
			RootCAs:    roots,
			ServerName: ManagedOTLSServerName,
		}

		// Load the wrong client certificate.
		cert, err := tls.LoadX509KeyPair(clientCertPath, clientKeyPath)
		if err != nil {
			t.Fatal(err)
		}
		tlsConfig.Certificates = []tls.Certificate{cert}

		// Parse the endpoint to extract host and port.
		u := strings.TrimPrefix(endpoint, "https://")
		host, port, err := net.SplitHostPort(u)
		if err != nil {
			t.Fatal(err)
		}

		transport := &http.Transport{
			TLSClientConfig: tlsConfig,
			DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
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
			t.Fatal("connection with wrong client CA should be rejected")
		}
		// Expected: TLS handshake failure due to untrusted client certificate.
		t.Logf("connection rejected with error: %v", err)
	})

	// Negative test: reject wrong server CA (client trusts wrong CA, server presents real CA).
	// This verifies the client side rejects a server whose identity is not trusted.
	t.Run("rejects_wrong_server_CA", func(t *testing.T) {
		wrongIssuer := serviceissuer.New(t)

		endpoint, err := ProviderEndpoint(providerFiles)
		if err != nil {
			t.Fatal(err)
		}

		// Build a client that trusts the WRONG CA but has valid client identity from the real issuer.
		runtimeDir := managedOTLPServiceAccessDir(providerFiles.Dir) + "/runtime"

		// The client trusts the WRONG CA (not the real one the server uses).
		// Get the wrong issuer's CA certificate (not a certificate signed by it).
		wrongRoots := x509.NewCertPool()
		wrongCABytes, err := wrongIssuer.TrustBundle(ctx)
		if err != nil {
			t.Fatalf("get wrong issuer CA: %v", err)
		}
		if !wrongRoots.AppendCertsFromPEM(wrongCABytes.PEM) {
			t.Fatal("could not add wrong CA to trust pool")
		}

		// Use the REAL client certificate (from the real issuer) - this is valid for the server.
		clientCertPath := filepath.Join(runtimeDir, "client-cert.pem")
		clientKeyPath := filepath.Join(runtimeDir, "client-key.pem")

		tlsConfig := &tls.Config{
			MinVersion: tls.VersionTLS12,
			RootCAs:    wrongRoots, // Trusts WRONG CA, not the real one.
			ServerName: ManagedOTLSServerName,
		}

		cert, err := tls.LoadX509KeyPair(clientCertPath, clientKeyPath)
		if err != nil {
			t.Fatal(err)
		}
		tlsConfig.Certificates = []tls.Certificate{cert}

		u := strings.TrimPrefix(endpoint, "https://")
		host, port, err := net.SplitHostPort(u)
		if err != nil {
			t.Fatal(err)
		}

		transport := &http.Transport{
			TLSClientConfig: tlsConfig,
			DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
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
			t.Fatal("connection with wrong server CA should be rejected")
		}
		t.Logf("connection rejected with error: %v", err)
	})

	// Negative test: reject unauthorized producer with valid client identity from foreign issuer.
	// The client has proper ClientAuth identity but from a different issuer than the server trusts.
	// The server has correct trust (real CA), so server-side verification would pass,
	// but the client's certificate is not authorized by the server's CA.
	t.Run("rejects_unauthorized_producer", func(t *testing.T) {
		foreignIssuer := serviceissuer.New(t)

		endpoint, err := ProviderEndpoint(providerFiles)
		if err != nil {
			t.Fatal(err)
		}

		// The client trusts the REAL CA (so server verification passes).
		runtimeDir := managedOTLPServiceAccessDir(providerFiles.Dir) + "/runtime"
		realCAPath := filepath.Join(runtimeDir, "ca.pem")
		realCAPEM, err := os.ReadFile(realCAPath)
		if err != nil {
			t.Fatal(err)
		}
		realRoots := x509.NewCertPool()
		if !realRoots.AppendCertsFromPEM(realCAPEM) {
			t.Fatal("could not add real CA to trust pool")
		}

		// But the client presents a certificate from a FOREIGN issuer (not authorized by server's CA).
		// Use empty DNSNames/IPs to get ClientAuth usage.
		foreignClientCert := foreignIssuer.CertificateFor(t, "foreign-producer", []string{}, nil)
		clientCertPath := filepath.Join(t.TempDir(), "foreign-client.pem")
		clientKeyPath := filepath.Join(t.TempDir(), "foreign-client-key.pem")

		clientCertPEM := pem.EncodeToMemory(&pem.Block{
			Type:  "CERTIFICATE",
			Bytes: foreignClientCert.Certificate[0],
		})
		clientKeyPEM := pem.EncodeToMemory(&pem.Block{
			Type:  "PRIVATE KEY",
			Bytes: mustMarshalPKCS8PrivateKey(t, foreignClientCert.PrivateKey),
		})
		if err := os.WriteFile(clientCertPath, clientCertPEM, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(clientKeyPath, clientKeyPEM, 0o600); err != nil {
			t.Fatal(err)
		}

		tlsConfig := &tls.Config{
			MinVersion: tls.VersionTLS12,
			RootCAs:    realRoots, // Trusts real CA - server verification will pass.
			ServerName: ManagedOTLSServerName,
		}

		cert, err := tls.LoadX509KeyPair(clientCertPath, clientKeyPath)
		if err != nil {
			t.Fatal(err)
		}
		tlsConfig.Certificates = []tls.Certificate{cert}

		u := strings.TrimPrefix(endpoint, "https://")
		host, port, err := net.SplitHostPort(u)
		if err != nil {
			t.Fatal(err)
		}

		transport := &http.Transport{
			TLSClientConfig: tlsConfig,
			DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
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
			t.Fatal("unauthorized producer with foreign issuer should be rejected")
		}
		t.Logf("unauthorized producer rejected with error: %v", err)
	})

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

func mustMarshalPKCS8PrivateKey(t testing.TB, key any) []byte {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}
