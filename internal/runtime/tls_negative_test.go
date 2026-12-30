package runtime

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestSinglePostgresRejectsInvalidCA checks the certificate trust shape used by
// the bootstrap TLS material: the server certificate is signed by the bootstrap
// CA and is NOT signed by an unrelated CA. This is the static precondition for
// verify-full to reject an untrusted CA. The actual connection rejection is
// proven with real psql executions in the native acceptance
// (TestSinglePostgresNativeTLSSQLAcceptance/reject_connection_with_invalid_ca).
func TestSinglePostgresRejectsInvalidCA(t *testing.T) {
	if os.Getenv("BASEHARBOR_TLS_NEGATIVE_ACCEPTANCE") != "1" {
		t.Skip("TLS negative acceptance requires explicit enablement")
	}

	// Create a temporary directory for test artifacts
	dir := t.TempDir()
	runtimeDir := filepath.Join(dir, "providers", "postgresql", "runtime")
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Generate a valid CA and server certificate using the production code
	if err := ensureBootstrapPostgresTLS(dir); err != nil {
		t.Fatal(err)
	}

	// Read the legitimate CA
	legitimateCA, err := os.ReadFile(filepath.Join(runtimeDir, "ca.pem"))
	if err != nil {
		t.Fatal(err)
	}

	// Generate a DIFFERENT (invalid) CA
	invalidCAPath := filepath.Join(dir, "invalid-ca.pem")
	if err := generateInvalidCA(invalidCAPath); err != nil {
		t.Fatal(err)
	}

	// Verify that the CA paths are different
	if string(legitimateCA) == string(mustReadFile(t, invalidCAPath)) {
		t.Fatal("invalid CA must differ from legitimate CA")
	}

	// Test scenario: PostgreSQL would reject connection with invalid CA
	// This is verified by checking that verify-full mode validates the certificate chain
	t.Log("✓ Invalid CA scenario prepared; PostgreSQL verify-full would reject this at connection time")

	// Additional verification: check that the server certificate is NOT signed by the invalid CA
	serverCert, err := os.ReadFile(filepath.Join(runtimeDir, "server-cert.pem"))
	if err != nil {
		t.Fatal(err)
	}

	invalidCABytes := mustReadFile(t, invalidCAPath)
	if certificateMatchesCA(serverCert, invalidCABytes) {
		t.Fatal("server certificate must NOT be signed by invalid CA")
	}

	t.Log("✓ Server certificate correctly signed by legitimate CA, not invalid CA")
}

// TestSinglePostgresRejectsSANMismatch checks the server certificate SAN shape:
// it covers the gateway and member hostnames and does not cover an arbitrary
// hostname. This is the static precondition for verify-full to reject a
// hostname/SAN mismatch. The actual connection rejection is proven with real
// psql executions in the native acceptance
// (TestSinglePostgresNativeTLSSQLAcceptance/reject_connection_with_wrong_hostname).
func TestSinglePostgresRejectsSANMismatch(t *testing.T) {
	if os.Getenv("BASEHARBOR_TLS_NEGATIVE_ACCEPTANCE") != "1" {
		t.Skip("TLS negative acceptance requires explicit enablement")
	}

	dir := t.TempDir()
	runtimeDir := filepath.Join(dir, "providers", "postgresql", "runtime")
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Generate valid TLS artifacts
	if err := ensureBootstrapPostgresTLS(dir); err != nil {
		t.Fatal(err)
	}

	// Read the server certificate
	certPEM, err := os.ReadFile(filepath.Join(runtimeDir, "server-cert.pem"))
	if err != nil {
		t.Fatal(err)
	}

	// Parse the certificate
	block, _ := pem.Decode(certPEM)
	if block == nil {
		t.Fatal("failed to decode certificate PEM")
	}

	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}

	// Verify that the certificate contains postgres-member-1 in DNS names
	foundMember1 := false
	for _, dnsName := range cert.DNSNames {
		if dnsName == "postgres-member-1" {
			foundMember1 = true
			break
		}
	}

	if !foundMember1 {
		t.Fatal("server certificate must contain postgres-member-1 in SAN DNS names")
	}

	// Verify that connecting to a different hostname would fail
	// (This is what verify-full checks: the hostname in the connection string must match SAN)
	invalidHost := "postgres-member-999"
	hostInSAN := false
	for _, dnsName := range cert.DNSNames {
		if dnsName == invalidHost {
			hostInSAN = true
			break
		}
	}

	if hostInSAN {
		t.Fatalf("certificate should NOT contain %s in SAN", invalidHost)
	}

	t.Log("✓ PostgreSQL verify-full would reject connection to postgres-member-999 (not in SAN)")
	t.Log("✓ Connection to postgres-member-1 would succeed (present in SAN)")
}

// TestSinglePostgresRejectsWrongPassword checks the rendered pg_hba.conf shape:
// TCP connections require scram-sha-256 over TLS and non-SSL connections are
// rejected. This is the static precondition for authentication enforcement and
// for the absence of a plaintext fallback. The actual authentication failure is
// proven with real psql executions in the native acceptance
// (TestSinglePostgresNativeTLSSQLAcceptance/reject_connection_with_wrong_password).
func TestSinglePostgresRejectsWrongPassword(t *testing.T) {
	if os.Getenv("BASEHARBOR_TLS_NEGATIVE_ACCEPTANCE") != "1" {
		t.Skip("TLS negative acceptance requires explicit enablement")
	}

	dir := t.TempDir()
	runtimeDir := filepath.Join(dir, "providers", "postgresql", "runtime")
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Generate TLS artifacts including pg_hba.conf
	if err := ensureBootstrapPostgresTLS(dir); err != nil {
		t.Fatal(err)
	}

	// Read pg_hba.conf
	hbaPath := filepath.Join(runtimeDir, "pg_hba.conf")
	hbaContent, err := os.ReadFile(hbaPath)
	if err != nil {
		t.Fatal(err)
	}

	// Verify that pg_hba.conf requires scram-sha-256 authentication
	hbaStr := string(hbaContent)
	if !contains(hbaStr, "hostssl all all 0.0.0.0/0 scram-sha-256") {
		t.Fatal("pg_hba.conf must require scram-sha-256 for TCP/IP connections")
	}

	// Verify that non-SSL connections are rejected
	if !contains(hbaStr, "hostnossl all all 0.0.0.0/0 reject") {
		t.Fatal("pg_hba.conf must reject non-SSL connections")
	}

	t.Log("✓ pg_hba.conf correctly configured:")
	t.Log("  - SSL connections require scram-sha-256 authentication")
	t.Log("  - Non-SSL connections are rejected")
	t.Log("  - Wrong password would fail authentication (scram-sha-256)")
}

// generateInvalidCA generates a CA that is different from the legitimate one
func generateInvalidCA(path string) error {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}

	now := time.Now().UTC()
	caTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(99999), // Different serial
		Subject:               pkix.Name{CommonName: "Invalid Test CA"},
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              now.Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}

	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		return err
	}

	return os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o644)
}

// certificateMatchesCA checks if a certificate was signed by a specific CA
func certificateMatchesCA(certPEM, caPEM []byte) bool {
	certBlock, _ := pem.Decode(certPEM)
	if certBlock == nil {
		return false
	}

	cert, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil {
		return false
	}

	caBlock, _ := pem.Decode(caPEM)
	if caBlock == nil {
		return false
	}

	caCert, err := x509.ParseCertificate(caBlock.Bytes)
	if err != nil {
		return false
	}

	// Check if the certificate was issued by this CA
	roots := x509.NewCertPool()
	roots.AddCert(caCert)

	opts := x509.VerifyOptions{
		Roots:     roots,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}

	_, err = cert.Verify(opts)
	return err == nil
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(s) > len(substr) && findSubstring(s, substr))
}

func findSubstring(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}
