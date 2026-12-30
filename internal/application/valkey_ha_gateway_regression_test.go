package application

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

// TestValkeyHAGatewayRegression verifies that HA Valkey (count > 1) continues
// using the HAProxy TCP gateway and does not incorrectly apply native TLS.
// Native TLS is only for app-local single Valkey (count == 1).
func TestValkeyHAGatewayRegression(t *testing.T) {
	useApplicationScopedDataProviders(t)
	store := Store{Root: filepath.Join(t.TempDir(), "apps")}
	// Create a manifest with HA Valkey (count > 1).
	m := New("cache", "dev", false, true, false)
	ha := true
	// Valkey with Cache=true uses "cache" as the availability component.
	m = WithAvailabilityOverride(m, "cache", &ha, 3)
	files, err := EnsureRuntime(context.Background(), serviceissuer.New(t), store, m)
	if err != nil {
		t.Fatal(err)
	}
	// Verify the Compose file contains gateway configuration, not native TLS.
	compose, err := os.ReadFile(files.Compose)
	if err != nil {
		t.Fatal(err)
	}
	composeStr := string(compose)

	// 1. Verify HAProxy gateway is present for HA.
	if !strings.Contains(composeStr, "haproxy") {
		t.Fatal("HA Valkey service missing HAProxy gateway configuration")
	}
	if !strings.Contains(composeStr, "valkey-access") {
		t.Fatal("HA Valkey service missing valkey-access gateway service")
	}

	// 2. Verify native TLS configuration is NOT present in Valkey service.
	if strings.Contains(composeStr, "tls-port 6379") {
		t.Fatal("HA Valkey service unexpectedly contains native TLS tls-port 6379")
	}
	if strings.Contains(composeStr, "port 0") {
		t.Fatal("HA Valkey service unexpectedly contains native TLS port 0 (plaintext disabled)")
	}
	if strings.Contains(composeStr, "tls-ca-cert-file /run/baseharbor/tls/ca.pem") {
		t.Fatal("HA Valkey service unexpectedly contains native TLS tls-ca-cert-file")
	}

	// 3. Verify healthcheck uses plaintext (gateway handles TLS).
	if !strings.Contains(composeStr, "valkey-cli ping") {
		t.Fatal("HA Valkey healthcheck does not use plaintext ping")
	}
	if strings.Contains(composeStr, "valkey-cli --tls") {
		t.Fatal("HA Valkey healthcheck unexpectedly uses TLS (gateway should handle TLS)")
	}

	// 4. Verify backend TLS material is NOT projected for HA.
	valkeyInstance := ValkeyInstanceNames(m)[0]
	if valkeyMemberCount(m, valkeyInstance) <= 1 {
		t.Skip("Test requires HA instance (count > 1)")
	}
	tlsRoot := filepath.Join(files.Dir, "providers", "valkey", valkeyInstance, "runtime")
	serverCert := filepath.Join(tlsRoot, "server-cert.pem")
	serverKey := filepath.Join(tlsRoot, "server-key.pem")
	// These should not exist for HA (only created for single).
	if _, err := os.Stat(serverCert); err == nil {
		t.Fatal("HA Valkey server certificate unexpectedly projected")
	}
	if _, err := os.Stat(serverKey); err == nil {
		t.Fatal("HA Valkey server key unexpectedly projected")
	}

	// 5. Verify consumer behavior unchanged: rediss:// URL scheme.
	// The gateway provides TLS termination, so consumer URLs remain rediss://.
	appEnvContent, err := os.ReadFile(files.ApplicationEnv)
	if err != nil {
		t.Fatal(err)
	}
	appEnvStr := string(appEnvContent)
	if !strings.Contains(appEnvStr, "VALKEY_URL=rediss://") {
		t.Fatal("Application env missing rediss:// VALKEY_URL (consumer behavior changed)")
	}

	// 6. Verify ACL semantics preserved: requirepass authentication.
	if !strings.Contains(composeStr, "requirepass") {
		t.Fatal("HA Valkey service missing requirepass (ACL semantics changed)")
	}

	t.Logf("HA Valkey gateway regression verified successfully")
}
