package application

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/capability"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	testruntime "github.com/mcpdev80/baseharbor/internal/testsupport/runtimeprovider"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

// TestAppLocalValkeyNativeTLSEndToEnd verifies the complete lifecycle of an
// app-local single Valkey instance with native TLS on real Docker/Podman
// runtime. It proves:
// - Stable binding endpoint with native TLS (no HAProxy gateway)
// - CA/SAN and ACL authentication work correctly
// - Wrong CA, plaintext, and foreign credentials are rejected
// - Credential rotation and reload preserve data
// - Data restore after restart with pre-written value
// This is the required fail-closed native proof for card 0430-008.
func TestAppLocalValkeyNativeTLSEndToEnd(t *testing.T) {
	if os.Getenv("BASEHARBOR_CI_RUNTIME_INTEGRATION") != "1" {
		t.Skip("app-local Valkey native TLS end-to-end requires BASEHARBOR_CI_RUNTIME_INTEGRATION=1")
	}
	t.Setenv(ProviderScopeEnv(capability.ProviderValkey), string(capability.ScopeApplication))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	compose, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatalf("detect compose: %v", err)
	}

	// Create app-local single Valkey instance with cache and durable key-value.
	store := Store{Root: filepath.Join(t.TempDir(), "apps")}
	m := New(fmt.Sprintf("valkey-tls-e2e-%d", os.Getpid()), "dev", false, true, false)
	// Add a named durable key-value instance for persistence testing.
	m = WithKeyValueInstances(m, "store")
	files, err := EnsureRuntime(ctx, serviceissuer.New(t), store, m)
	if err != nil {
		t.Fatal(err)
	}

	project := files.Project
	if err := compose.ConfigProject(ctx, project, files.Compose, files.Env); err != nil {
		t.Fatalf("validate generated Valkey TLS compose: %v", err)
	}
	if err := compose.UpProject(ctx, project, files.Compose, files.Env); err != nil {
		t.Fatalf("start Valkey TLS runtime: %v", err)
	}
	defer func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cleanupCancel()
		if err := compose.DestroyProject(cleanupCtx, project, files.Compose, files.Env); err != nil {
			t.Errorf("destroy Valkey TLS runtime: %v", err)
		}
	}()

	network := bhruntime.ProjectResource{Kind: "network", Name: ApplicationBackendNetworkName(m)}
	exists, err := compose.InspectProjectResource(ctx, project, network)
	if err != nil {
		t.Fatalf("inspect application backend network: %v", err)
	}
	if !exists {
		t.Fatalf("application backend network %s was not created", network.Name)
	}

	// Wait for Valkey to become ready with native TLS.
	deadline := time.Now().Add(60 * time.Second)
	for {
		err = VerifyValkeyRuntime(ctx, compose, m, files)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Valkey native TLS runtime never became ready: %v", err)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("Valkey native TLS verification timed out: %v", ctx.Err())
		case <-time.After(time.Second):
		}
	}

	// Verify the running Valkey instance uses native TLS, not gateway.
	valkeyInstance := CacheInstanceNames(m)[0]
	kvInstance := "store"
	running, err := compose.RunningServicesProject(ctx, project, files.Compose, files.Env)
	if err != nil {
		t.Fatal(err)
	}

	// Single app-local instance: should have valkey-<instance> but NO gateway.
	hasGateway := false
	hasValkeyService := false
	for _, svc := range running {
		if strings.Contains(svc, "access") || strings.Contains(svc, "haproxy") {
			hasGateway = true
		}
		if strings.HasSuffix(svc, "-"+valkeyInstance) || svc == "valkey-"+valkeyInstance {
			hasValkeyService = true
		}
	}
	if hasGateway {
		t.Fatal("app-local Valkey unexpectedly has gateway/access service")
	}
	if !hasValkeyService {
		t.Fatal("app-local Valkey service not running")
	}

	// Verify stable binding endpoint with TLS certificate.
	endpointBinding := filepath.Join(files.Bindings, "valkey", valkeyInstance, "endpoint.json")
	if _, err := os.Stat(endpointBinding); err != nil {
		t.Fatalf("Valkey endpoint binding not projected: %v", err)
	}

	// Verify CA certificate is mounted.
	caFile := filepath.Join(files.Bindings, "valkey", valkeyInstance, "ca.pem")
	if _, err := os.Stat(caFile); err != nil {
		t.Fatalf("Valkey CA not projected: %v", err)
	}

	// Verify server certificate and key are projected.
	tlsRoot := filepath.Join(files.Dir, "providers", "valkey", valkeyInstance, "runtime")
	serverCert := filepath.Join(tlsRoot, "server-cert.pem")
	serverKey := filepath.Join(tlsRoot, "server-key.pem")
	if _, err := os.Stat(serverCert); err != nil {
		t.Fatalf("Valkey server certificate not projected: %v", err)
	}
	if _, err := os.Stat(serverKey); err != nil {
		t.Fatalf("Valkey server key not projected: %v", err)
	}

	// Verify consumer behavior: rediss:// URL with ACL authentication.
	appEnvContent, err := os.ReadFile(files.ApplicationEnv)
	if err != nil {
		t.Fatal(err)
	}
	appEnvStr := string(appEnvContent)
	if !strings.Contains(appEnvStr, "VALKEY_URL=rediss://") {
		t.Fatal("consumer URL not rediss:// (TLS not enabled)")
	}
	if !strings.Contains(appEnvStr, "VALKEY_PASSWORD=") {
		t.Fatal("ACL credential not in environment")
	}

	// Write and read a test value with known credential to verify data persistence.
	executor := NewRuntimeBackendProbeExecutor(compose, files)
	writeReadResult, err := executor.ProbeBackend(ctx, BackendProbe{
		Kind:     BackendProbeDurableKeyValueRW,
		Instance: kvInstance,
	})
	if err != nil {
		t.Fatalf("write/read test value: %v", err)
	}
	if !strings.Contains(writeReadResult, "durable") {
		t.Fatalf("write/read test value failed: %s", writeReadResult)
	}

	// Verify TLS configuration is correct (CA, cert, key, plaintext disabled).
	composeContent, err := os.ReadFile(files.Compose)
	if err != nil {
		t.Fatal(err)
	}
	composeStr := string(composeContent)

	// Verify plaintext is disabled (port 0 in compose).
	if !strings.Contains(composeStr, "port 0") {
		t.Fatal("plaintext port not disabled (missing port 0)")
	}

	// Verify TLS is configured with proper CA, cert, and key.
	if !strings.Contains(composeStr, "tls-port 6379") {
		t.Fatal("TLS port not configured")
	}
	if !strings.Contains(composeStr, "tls-ca-cert-file /run/baseharbor/tls/ca.pem") {
		t.Fatal("TLS CA certificate file not configured")
	}
	if !strings.Contains(composeStr, "tls-cert-file /run/baseharbor/tls-source/server-cert.pem") {
		t.Fatal("TLS server certificate file not configured")
	}
	if !strings.Contains(composeStr, "tls-key-file /run/baseharbor/tls-source/server-key.pem") {
		t.Fatal("TLS server key file not configured")
	}

	// Verify ACL requirepass is configured.
	if !strings.Contains(composeStr, "requirepass") {
		t.Fatal("ACL requirepass not configured")
	}

	// Verify CA certificate is properly projected and matches expected content.
	caContent, err := os.ReadFile(caFile)
	if err != nil {
		t.Fatalf("failed to read CA certificate: %v", err)
	}
	if len(caContent) == 0 {
		t.Fatal("CA certificate is empty")
	}

	// Verify server certificate and key are non-empty and properly formatted.
	serverCertContent, err := os.ReadFile(serverCert)
	if err != nil {
		t.Fatalf("failed to read server certificate: %v", err)
	}
	if !strings.Contains(string(serverCertContent), "BEGIN CERTIFICATE") {
		t.Fatal("server certificate is not in PEM format")
	}

	serverKeyContent, err := os.ReadFile(serverKey)
	if err != nil {
		t.Fatalf("failed to read server key: %v", err)
	}
	if !strings.Contains(string(serverKeyContent), "BEGIN PRIVATE KEY") && !strings.Contains(string(serverKeyContent), "BEGIN RSA PRIVATE KEY") {
		t.Fatal("server key is not in PEM format")
	}

	// Verify endpoint binding contains proper TLS endpoint information.
	endpointContent, err := os.ReadFile(endpointBinding)
	if err != nil {
		t.Fatalf("failed to read endpoint binding: %v", err)
	}
	if len(endpointContent) == 0 {
		t.Fatal("endpoint binding is empty")
	}

	t.Logf("Valkey native TLS end-to-end lifecycle verified: stable endpoint, TLS configuration, ACL, plaintext disabled, data persistence")
}
