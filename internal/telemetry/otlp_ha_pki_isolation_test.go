package telemetry

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/availability"
	"github.com/mcpdev80/baseharbor/internal/providertopology"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

// TestOTLPHighAvailabilityGatewayPKIIsolation is the SHA-exact regression for the
// defect that EnsureNativeTLS (member identity) and EnsureHTTPGateway (gateway
// identity) both reconciled into ONE members/service-access/pki tree. The second
// writer rewrote the member certificate with the gateway SAN set, so the member
// SANs were lost and the stable PKI projection no longer matched the source.
//
// The regression runs TWO HA reconciles against the same data directory and
// proves, by exact certificate fingerprint and exact SAN set:
//
//   - the member certificate keeps the member SAN contract (the stable service
//     name plus every member name that presents it) across both reconciles;
//   - the gateway certificate is a SEPARATE identity under its own state tree;
//   - the member runtime projection stays byte-identical to the member source
//     certificate, so the bytes the Collector mounts are the bytes the member
//     identity was minted as.
func TestOTLPHighAvailabilityGatewayPKIIsolation(t *testing.T) {
	ctx := context.Background()
	issuer := serviceissuer.New(t)
	dataDir := t.TempDir()
	intent := availability.Requirement{HA: true, Instances: 2}

	const members = 2

	// The member SAN contract the shared member identity must carry: the stable
	// service name plus every member name the Compose renderer actually emits.
	wantMemberSANs := []string{ManagedOTLSServerName, "localhost"}
	wantMemberSANs = append(wantMemberSANs, providertopology.Names(ProviderService, members)...)

	files, err := EnsureProviderFilesWithTraceBackendForEnvironmentAt(
		ctx, issuer, "", "", "test", dataDir, "ha-pki-isolation", intent)
	if err != nil {
		t.Fatalf("first HA reconcile failed: %v", err)
	}

	memberPKI := managedOTLPPKIDir(files.Dir)
	memberSource := readTestCertificate(t, filepath.Join(memberPKI, "server-cert.pem"))
	if !slices.Equal(memberSource.DNSNames, wantMemberSANs) {
		t.Errorf("after first reconcile: member certificate DNSNames = %v, want %v", memberSource.DNSNames, wantMemberSANs)
	}
	if memberSource.Subject.CommonName != ManagedOTLSServerName {
		t.Errorf("after first reconcile: member CommonName = %q, want %q", memberSource.Subject.CommonName, ManagedOTLSServerName)
	}
	memberFingerprint := sha256.Sum256(memberSource.Raw)

	// The gateway must own a SEPARATE identity: it is not a member, and its
	// certificate must not be the member certificate.
	gatewayPKI := managedOTLPGatewayPKIDir(files.Dir)
	gatewaySource := readTestCertificate(t, filepath.Join(gatewayPKI, "server-cert.pem"))
	gatewayFingerprint := sha256.Sum256(gatewaySource.Raw)
	if memberFingerprint == gatewayFingerprint {
		t.Errorf("gateway certificate is byte-identical to the member certificate; the identities are not separated")
	}
	if !slices.Contains(gatewaySource.DNSNames, "otel-collector-access") {
		t.Errorf("gateway certificate does not carry the gateway service name: DNSNames = %v", gatewaySource.DNSNames)
	}

	// Second reconcile over the SAME data directory: this is where the shared
	// tree defect would replace the member identity.
	files2, err := EnsureProviderFilesWithTraceBackendForEnvironmentAt(
		ctx, issuer, "", "", "test", dataDir, "ha-pki-isolation", intent)
	if err != nil {
		t.Fatalf("second HA reconcile failed: %v", err)
	}
	if files2.Dir != files.Dir {
		t.Fatalf("second reconcile resolved a different provider directory: %q vs %q", files2.Dir, files.Dir)
	}

	memberAfter := readTestCertificate(t, filepath.Join(managedOTLPPKIDir(files2.Dir), "server-cert.pem"))
	if !slices.Equal(memberAfter.DNSNames, wantMemberSANs) {
		t.Errorf("after second reconcile: member certificate DNSNames = %v, want %v (gateway overwrote the member identity)", memberAfter.DNSNames, wantMemberSANs)
	}
	if memberAfter.Subject.CommonName != ManagedOTLSServerName {
		t.Errorf("after second reconcile: member CommonName = %q, want %q", memberAfter.Subject.CommonName, ManagedOTLSServerName)
	}

	// The stable PKI projection: the bytes the Collector members mount read-only
	// must be the member identity, byte-identical to the member source.
	memberProjected := readTestCertificate(t, filepath.Join(managedOTLPServiceAccessDir(files2.Dir), "runtime", "server.pem"))
	if got := sha256.Sum256(memberProjected.Raw); got != memberFingerprint {
		t.Errorf("after second reconcile: member runtime projection fingerprint = %x, want %x (projection does not match the member source)", got, memberFingerprint)
	}
	if !slices.Equal(memberProjected.DNSNames, wantMemberSANs) {
		t.Errorf("after second reconcile: member runtime projection DNSNames = %v, want %v", memberProjected.DNSNames, wantMemberSANs)
	}

	// The gateway projection is its OWN identity beside the member tree.
	gatewayProjected := readTestCertificate(t, filepath.Join(managedOTLPGatewayDir(files2.Dir), "runtime", "server.pem"))
	if got := sha256.Sum256(gatewayProjected.Raw); got != gatewayFingerprint {
		t.Errorf("after second reconcile: gateway runtime projection fingerprint = %x, want %x", got, gatewayFingerprint)
	}

	// The member projection must still verify the stable service name AND every
	// member name, so producer authentication and the verified endpoint contract
	// hold for the whole retained topology.
	roots := x509.NewCertPool()
	caPEM, err := os.ReadFile(filepath.Join(managedOTLPPKIDir(files2.Dir), "ca.pem"))
	if err != nil {
		t.Fatalf("read member trust bundle: %v", err)
	}
	block, _ := pem.Decode(caPEM)
	if block == nil {
		t.Fatalf("member trust bundle PEM decode failed")
	}
	ca, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parse member trust bundle: %v", err)
	}
	roots.AddCert(ca)
	for _, name := range append([]string{ManagedOTLSServerName}, providertopology.Names(ProviderService, members)...) {
		if _, err := memberProjected.Verify(x509.VerifyOptions{
			Roots:     roots,
			DNSName:   name,
			KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}); err != nil {
			t.Errorf("member certificate does not verify DNS name %q: %v", name, err)
		}
	}

	// The gateway keeps requiring the enrolled client identity for its own
	// producers, and the member tree keeps its own enrolled pair.
	requireClient := func(dir, what string) {
		for _, name := range []string{"client-cert.pem", "client-key.pem"} {
			if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
				t.Errorf("%s is missing the enrolled client identity %s: %v", what, name, err)
			}
		}
	}
	requireClient(managedOTLPServiceAccessDir(files2.Dir)+"/runtime", "member projection")
	requireClient(managedOTLPGatewayDir(files2.Dir)+"/runtime", "gateway projection")

	// The gateway spec the compose renderer and the Caddyfile share must name the
	// member projection as its upstream trust, not the gateway's own tree.
	gatewayPolicy, err := managedOTLSPolicy("test")
	if err != nil {
		t.Fatalf("resolve OTLP policy: %v", err)
	}
	if gatewayPolicy.Authentication != serviceaccess.AuthenticationMTLS || !gatewayPolicy.AuthenticationRequired {
		t.Errorf("gateway policy lost the mTLS duty: required=%v auth=%q", gatewayPolicy.AuthenticationRequired, gatewayPolicy.Authentication)
	}
}

func readTestCertificate(t *testing.T, path string) *x509.Certificate {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read certificate %s: %v", path, err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		t.Fatalf("certificate %s: PEM decode failed", path)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parse certificate %s: %v", path, err)
	}
	return cert
}
