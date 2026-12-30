package application

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

// TestAppLocalValkeyNativeTLSBoundary verifies that the app-local single Valkey
// realization uses native TLS instead of an HAProxy TCP gateway. This test
// proves the backend lifecycle projection, the Compose TLS configuration, and
// the server material projection. Consumer behavior (rediss:// URLs, requirepass
// authentication, ACL semantics) remains unchanged.
func TestAppLocalValkeyNativeTLSBoundary(t *testing.T) {
	useApplicationScopedDataProviders(t)
	store := Store{Root: filepath.Join(t.TempDir(), "apps")}
	m := New("cache", "dev", false, true, false)
	files, err := EnsureRuntime(context.Background(), serviceissuer.New(t), store, m)
	if err != nil {
		t.Fatal(err)
	}
	// Verify the Compose file contains native TLS configuration, not a gateway.
	compose, err := os.ReadFile(files.Compose)
	if err != nil {
		t.Fatal(err)
	}
	composeStr := string(compose)

	// 1. Verify TLS configuration is present in Valkey service
	if !strings.Contains(composeStr, "tls-port 6379") {
		t.Fatal("Valkey service missing tls-port 6379")
	}
	if !strings.Contains(composeStr, "port 0") {
		t.Fatal("Valkey service missing port 0 (plaintext disabled)")
	}
	if !strings.Contains(composeStr, "tls-ca-cert-file /run/baseharbor/tls/ca.pem") {
		t.Fatal("Valkey service missing tls-ca-cert-file")
	}
	if !strings.Contains(composeStr, "tls-cert-file /run/baseharbor/tls-source/server-cert.pem") {
		t.Fatal("Valkey service missing tls-cert-file")
	}
	if !strings.Contains(composeStr, "tls-key-file /run/baseharbor/tls-source/server-key.pem") {
		t.Fatal("Valkey service missing tls-key-file")
	}
	if !strings.Contains(composeStr, "tls-auth-clients no") {
		t.Fatal("Valkey service missing tls-auth-clients no")
	}

	// 2. Verify TLS volumes are mounted
	if !strings.Contains(composeStr, "/run/baseharbor/tls/ca.pem:ro") {
		t.Fatal("Valkey service missing CA volume mount")
	}
	if !strings.Contains(composeStr, "/run/baseharbor/tls-source/server-cert.pem:ro") {
		t.Fatal("Valkey service missing server certificate volume mount")
	}
	if !strings.Contains(composeStr, "/run/baseharbor/tls-source/server-key.pem:ro") {
		t.Fatal("Valkey service missing server key volume mount")
	}

	// 3. Verify NO HAProxy gateway is configured
	if strings.Contains(composeStr, "haproxy") || strings.Contains(composeStr, "valkey-access") {
		t.Fatal("Valkey service unexpectedly contains HAProxy gateway configuration")
	}

	// 4. Verify healthcheck uses TLS
	if !strings.Contains(composeStr, "valkey-cli --tls --cacert /run/baseharbor/tls/ca.pem ping") {
		t.Fatal("Valkey healthcheck does not use TLS")
	}

	// 5. Verify backend TLS material is projected
	valkeyInstance := ValkeyInstanceNames(m)[0]
	tlsRoot := filepath.Join(files.Dir, "providers", "valkey", valkeyInstance, "runtime")
	serverCert := filepath.Join(tlsRoot, "server-cert.pem")
	serverKey := filepath.Join(tlsRoot, "server-key.pem")
	if _, err := os.Stat(serverCert); err != nil {
		t.Fatalf("Valkey server certificate not projected: %v", err)
	}
	if _, err := os.Stat(serverKey); err != nil {
		t.Fatalf("Valkey server key not projected: %v", err)
	}

	// 6. Verify backend CA is projected
	caFile := filepath.Join(files.Bindings, "valkey", valkeyInstance, "ca.pem")
	if _, err := os.Stat(caFile); err != nil {
		t.Fatalf("Valkey CA not projected: %v", err)
	}

	// 7. Verify runtime env contains TLS CA key
	envContent, err := os.ReadFile(files.Env)
	if err != nil {
		t.Fatal(err)
	}
	envStr := string(envContent)
	caKey := valkeyTLSCAKey(valkeyInstance)
	if !strings.Contains(envStr, caKey) {
		t.Fatalf("Runtime env missing %s", caKey)
	}

	// 8. Verify consumer behavior unchanged: rediss:// URL scheme
	// The ApplicationEnv file contains the consumer-facing URLs
	appEnvContent, err := os.ReadFile(files.ApplicationEnv)
	if err != nil {
		t.Fatal(err)
	}
	appEnvStr := string(appEnvContent)
	if !strings.Contains(appEnvStr, "VALKEY_URL=rediss://") {
		t.Fatal("Application env missing rediss:// VALKEY_URL (consumer behavior changed)")
	}
	if !strings.Contains(appEnvStr, "REDIS_URL=rediss://") {
		t.Fatal("Application env missing rediss:// REDIS_URL (consumer behavior changed)")
	}

	// 9. Verify ACL semantics preserved: requirepass authentication
	if !strings.Contains(composeStr, "requirepass") {
		t.Fatal("Valkey service missing requirepass (ACL semantics changed)")
	}

	t.Logf("App-local Valkey native TLS boundary verified successfully")
}
