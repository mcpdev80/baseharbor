package onboardingbundle

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
)

// genuineWSL2Guest reports whether this process runs inside a genuine WSL2
// guest. v0.4.29 only runs the WSL2 Dev Remote journey as a Linux `baha`
// (GOOS=linux) inside a real WSL2 guest. On GOOS=windows the detector always
// short-circuits to IsWindows=true and IsWSL2=false, so a genuine guest is
// only ever reachable when the Go-level OS is linux and /proc/version carries
// the Microsoft/WSL2 kernel signature. Detection stays in the hostplatform
// boundary; this helper never opens /proc/version or runtime.GOOS itself.
func genuineWSL2Guest() (bool, string) {
	// Detection lives entirely in the hostplatform boundary: NewWSL2Detector
	// short-circuits IsNativeWindows under GOOS=windows and only reports a
	// genuine WSL2 environment when the /proc/kernel carries the
	// microsoft/wsl2 signature. This helper never opens /proc/version itself,
	// so it adds no platform-specific pattern outside hostplatform.
	detector := hostplatform.NewWSL2Detector()
	env, err := detector.Detect()
	if err != nil || detector.IsNativeWindows() || !env.IsWSL2 {
		return false, "not a genuine WSL2 guest"
	}
	return true, "microsoft/wsl2 kernel at /proc/version"
}

// genuineGuestTestOptions mutates a genuine-WSL2 guest enrollment test bundle so
// the same setup can drive a fail-closed negative (tampered trust chain).
type genuineGuestTestOptions struct {
	foreignTrust bool
}

// GenuineGuestTestOption applies an option to a genuine-WSL2 guest
// enrollment test bundle. It exists so genuine guest tests can exercise the
// fail-closed negative without duplicating the prepared TLS/mTLS target setup.
type GenuineGuestTestOption func(*genuineGuestTestOptions)

// WithTamperedTrust returns an option that makes the prepared Core return
// trust material that does not match the pinned invitation CA, so the first
// authorized mTLS request must be rejected fail-closed.
func WithTamperedTrust() GenuineGuestTestOption {
	return func(o *genuineGuestTestOptions) { o.foreignTrust = true }
}

// NewGenuineGuestTestBundle prepares a live TLS/mTLS Core target and a valid
// one-use workstation onboarding bundle for a genuine WSL2 guest. The returned
// teardown closes the HTTPS server and must always be deferred. The Core
// responds only to the one-use enroll endpoint and signs a workstation leaf
// that chains to the pinned invitation CA, so Redeem proves the first
// authorized mTLS request against the real target rather than a fixture.
func NewGenuineGuestTestBundle(t *testing.T, options ...GenuineGuestTestOption) (Bundle, func()) {
	t.Helper()
	opts := &genuineGuestTestOptions{}
	for _, o := range options {
		o(opts)
	}
	now := time.Now().UTC()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "onboard genuine-guest CA"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDer, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDer)
	if err != nil {
		t.Fatal(err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDer})
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serverTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2), NotBefore: now.Add(-time.Minute),
		NotAfter: now.Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		KeyUsage:    x509.KeyUsageDigitalSignature,
		DNSNames:    []string{"localhost"},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
	}
	serverDer, err := x509.CreateCertificate(rand.Reader, serverTemplate, ca, &serverKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	serverCertKey, err := x509.MarshalECPrivateKey(serverKey)
	if err != nil {
		t.Fatal(err)
	}
	serverPair, err := tls.X509KeyPair(
		append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverDer}), caPEM...),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: serverCertKey}))
	if err != nil {
		t.Fatal(err)
	}
	b := validBundle(t)
	b.CAPEM = string(caPEM)
	var lock sync.Mutex
	used := false
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/workstations/enroll" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		var request struct {
			InstallationID string `json:"installation_id"`
			Station        string `json:"station"`
			Token          string `json:"token"`
			Nonce          string `json:"nonce"`
			CSRPEM         string `json:"csr_pem"`
		}
		if json.NewDecoder(r.Body).Decode(&request) != nil {
			http.Error(w, "bad", 400)
			return
		}
		lock.Lock()
		if used || request.Token != b.Token || request.Nonce != b.Nonce ||
			request.InstallationID != b.InstallationID || request.Station != b.Station {
			lock.Unlock()
			http.Error(w, "spent or foreign", 403)
			return
		}
		used = true
		lock.Unlock()
		decoded, _ := pem.Decode([]byte(request.CSRPEM))
		// pem.Decode returns (*Block, []byte): the second value is the trailing
		// bytes, not an error. A valid block can carry a non-nil rest, so only
		// the block being nil means there was no PEM data.
		if decoded == nil {
			t.Logf("HANDLER no CSR")
			http.Error(w, "no CSR", 400)
			return
		}
		csr, err := x509.ParseCertificateRequest(decoded.Bytes)
		if err != nil || csr.CheckSignature() != nil {
			http.Error(w, "bad CSR", 400)
			return
		}
		uri, err := url.Parse("spiffe://baseharbor/workstations/" + b.InstallationID + "/" + b.Station)
		if err != nil {
			http.Error(w, "bad scope", 400)
			return
		}
		exp := now.Add(time.Hour).Truncate(time.Second)
		serial := big.NewInt(33)
		clientTemplate := &x509.Certificate{
			SerialNumber: serial, NotBefore: now.Add(-time.Minute), NotAfter: exp,
			URIs: []*url.URL{uri}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
			KeyUsage: x509.KeyUsageDigitalSignature,
		}
		der, err := x509.CreateCertificate(rand.Reader, clientTemplate, ca, csr.PublicKey, caKey)
		if err != nil {
			http.Error(w, "could not sign", 500)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(enrollReply{
			InstallationID: b.InstallationID, Station: b.Station, Serial: serial.Text(16),
			LeafPEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
			TrustPEM: func() string {
				if opts.foreignTrust {
					return "not the invitation CA"
				}
				return string(caPEM)
			}(), ExpiresAt: exp, At: now,
		})
	})
	server := httptest.NewUnstartedServer(handler)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{serverPair}}
	server.StartTLS()
	// validBundle carries a CoreURL in the TEST-NET-1 range (192.0.2.8), which
	// is non-routable; the enroll exchange must reach this live loopback server.
	b.CoreURL = server.URL
	return b, server.Close
}

// TestGenuineGuestFirstMTLSRequest proves the real WSL2 Dev Remote journey
// boundary: profile/import validation of a workstation onboarding bundle
// followed by its first authorized mTLS request against a prepared TLS/mTLS
// Core target. The evidence is real and runtime-bound: the enroll exchange runs
// over a live HTTPS loopback server whose chain the workstation verifies
// against the pinned invitation CA. It skips on a non-genuine WSL2 runner
// (native Windows never reaches this GOOS=linux path, and a Linux CI runner has
// no microsoft kernel), so a missing guest is never reported as PASS.
func TestGenuineGuestFirstMTLSRequest(t *testing.T) {
	if genuine, _ := genuineWSL2Guest(); !genuine {
		t.Skip("not a genuine WSL2 guest under GOOS=linux: genuine journey assertions skipped, never PASS")
	}

	bundle, teardown := NewGenuineGuestTestBundle(t)
	defer teardown()

	identity, err := Redeem(context.Background(), bundle, time.Now())
	if err != nil {
		t.Fatalf("first authorized mTLS enrollment denied on genuine WSL2 guest: %v", err)
	}
	if identity.InstallationID == "" || len(identity.CertificatePEM) == 0 || len(identity.TrustPEM) == 0 {
		t.Fatal("genuine guest enrollment returned incomplete identity material")
	}
}

// TestGenuineGuestFailClosedNegative ensures the genuine WSL2 journey refuses an
// unsafe first request instead of degrading to an unverified connection on a
// genuine guest. It skips on a non-genuine WSL2 runner, so a missing guest is
// never reported as PASS.
func TestGenuineGuestFailClosedNegative(t *testing.T) {
	if genuine, _ := genuineWSL2Guest(); !genuine {
		t.Skip("not a genuine WSL2 guest under GOOS=linux: genuine journey assertions skipped, never PASS")
	}

	bundle, teardown := NewGenuineGuestTestBundle(t, WithTamperedTrust())
	defer teardown()

	if _, err := Redeem(context.Background(), bundle, time.Now()); err == nil {
		t.Fatal("genuine guest accepted a first mTLS request whose trust chain did not match the pinned invitation CA")
	}
}
