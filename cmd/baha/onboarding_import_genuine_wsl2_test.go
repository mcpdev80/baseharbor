package main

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
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/hostplatform"
	"github.com/mcpdev80/baseharbor/internal/onboardingbundle"
	ws "github.com/mcpdev80/baseharbor/internal/workstationenrollment"
)

// genuineWSL2Guest reports whether this process runs inside a genuine WSL2
// guest. v0.4.29 runs the WSL2 Dev Remote journey only as a Linux `baha`
// (GOOS=linux) inside a real WSL2 guest. On GOOS=windows the detector always
// short-circuits to IsWindows=true / IsWSL2=false, so a genuine guest is only
// ever reachable when the Go-level OS is linux and /proc/version carries the
// microsoft/wsl2 kernel signature. Detection stays in the hostplatform
// boundary; this helper never opens /proc/version or runtime.GOOS itself.
func genuineWSL2Guest() (bool, string) {
	detector := hostplatform.NewWSL2Detector()
	env, err := detector.Detect()
	if err != nil || detector.IsNativeWindows() || !env.IsWSL2 {
		return false, "not a genuine WSL2 guest"
	}
	return true, env.DistroName
}

// genuineImportContext returns a non-interactive context so the import journey
// never blocks on host-trust prompts during the genuine WSL2 proof.
func genuineImportContext(ctx context.Context) context.Context {
	return cli.WithOutputOptions(ctx, cli.OutputOptions{NonInteractive: true})
}

// installServerCA holds the pinned invitation CA plus its signer key for a
// genuine install server. Both the server (TLS) and the enrolled workstation
// client (mTLS) present leaves that chain to this CA.
type installServerCA struct {
	cert   *x509.Certificate
	caPEM  []byte
	signer *ecdsa.PrivateKey
}

func newInstallServerCA(t *testing.T, now time.Time) *installServerCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	self, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "genuine guest CA"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}, &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "genuine guest CA"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(self)
	if err != nil {
		t.Fatal(err)
	}
	return &installServerCA{cert: cert, caPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: self}), signer: key}
}

func (ca *installServerCA) pemString() string { return string(ca.caPEM) }

func (ca *installServerCA) trustPool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(ca.cert)
	return pool
}

// serverLeaf builds a server certificate that chains to the install CA so the
// enrolled workstation verifies the Core TLS endpoint.
func (ca *installServerCA) serverLeaf(t *testing.T, now time.Time) tls.Certificate {
	t.Helper()
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(2), NotBefore: now.Add(-time.Minute),
		NotAfter: now.Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		KeyUsage:    x509.KeyUsageDigitalSignature,
		DNSNames:    []string{"localhost"},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, &serverKey.PublicKey, ca.signer)
	if err != nil {
		t.Fatal(err)
	}
	// tls.X509KeyPair in the Go 1.26 toolchain requires PEM-encoded certificates.
	// Emit the leaf as PEM and append the PEM CA so the chain is PEM throughout.
	leafPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	chain := make([]byte, 0, len(leafPEM)+len(ca.caPEM))
	chain = append(chain, leafPEM...)
	chain = append(chain, ca.caPEM...)
	pair, err := tls.X509KeyPair(
		chain,
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: mustECPrivateKey(serverKey)}))
	if err != nil {
		t.Fatal(err)
	}
	return pair
}

func mustECPrivateKey(key *ecdsa.PrivateKey) []byte {
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		panic(err)
	}
	return der
}

// enrollGenuineReply is the strict one-use enroll response the redeemed
// workstation expects, mirroring onboardingbundle's enroll reply contract.
type enrollGenuineReply struct {
	InstallationID string    `json:"installation_id"`
	Station        string    `json:"station"`
	Serial         string    `json:"serial"`
	LeafPEM        string    `json:"leaf_pem"`
	TrustPEM       string    `json:"trust_pem"`
	ExpiresAt      time.Time `json:"expires_at"`
	At             time.Time `json:"at"`
}

// genuineInstallServer prepares a live TLS Core target that serves exactly the
// two endpoints the runOnboardImport journey calls: the one-use workstation
// enroll exchange and the first authorized mTLS GET of the installation
// identity. The Core presents a leaf that chains to the pinned invitation CA on
// both the server (TLS) and client (mTLS) side, so the first authorized
// request is a real device-authenticated round trip against a prepared target
// rather than a fixture. The returned teardown closes the HTTPS server. The
// bundle pointer is updated with the listener origin before the invite is
// written, so the invitation always names the reachable Core.
func genuineInstallServer(t *testing.T, ca *installServerCA, bundle *onboardingbundle.Bundle) *httptest.Server {
	t.Helper()
	now := time.Now().UTC()
	var lock sync.Mutex
	used := false
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Logf("handler: %s %s", r.Method, r.URL.Path)
		b := *bundle
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/workstations/enroll":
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
			if decoded == nil {
				http.Error(w, "no CSR", 400)
				return
			}
			csr, err := x509.ParseCertificateRequest(decoded.Bytes)
			if err != nil || csr.CheckSignature() != nil {
				http.Error(w, "bad CSR", 400)
				return
			}
			scope := ws.Scope{TenantID: b.InstallationID, Station: b.Station}
			uri, err := url.Parse(scope.Identity())
			if err != nil {
				http.Error(w, "bad scope", 400)
				return
			}
			exp := now.Add(time.Hour).Truncate(time.Second)
			clientTemplate := &x509.Certificate{
				SerialNumber: big.NewInt(33), NotBefore: now.Add(-time.Minute), NotAfter: exp,
				URIs:        []*url.URL{uri},
				ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
				KeyUsage:    x509.KeyUsageDigitalSignature,
			}
			der, err := x509.CreateCertificate(rand.Reader, clientTemplate, ca.cert, csr.PublicKey, ca.signer)
			if err != nil {
				http.Error(w, "could not sign", 500)
				return
			}
			_ = json.NewEncoder(w).Encode(enrollGenuineReply{
				InstallationID: b.InstallationID, Station: b.Station,
				Serial: "21", LeafPEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
				TrustPEM:  ca.pemString(),
				ExpiresAt: exp, At: now,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/management/installation":
			// The authorized installation GET must prove a device certificate
			// that chains to the pinned invitation CA: a genuine workstation
			// authenticates with its enrolled leaf, an unauthenticated caller is
			// rejected before any installation identity is revealed.
			if len(r.TLS.PeerCertificates) == 0 {
				http.Error(w, "missing client certificate", http.StatusUnauthorized)
				return
			}
			leaf := r.TLS.PeerCertificates[0]
			if _, err := leaf.Verify(x509.VerifyOptions{Roots: ca.trustPool(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
				http.Error(w, "invalid client certificate", http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version":         managementInstallationVersion,
				"installation_id": b.CoreInstallationID,
				"tenant_id":       b.InstallationID,
				"identity_issuer": "operator-ca",
			})
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	})
	server := httptest.NewUnstartedServer(handler)
	server.TLS = &tls.Config{
		Certificates: []tls.Certificate{ca.serverLeaf(t, now)},
		// The one-use enroll exchange has no client certificate yet: the
		// workstation enrolls to receive its first device certificate. Only the
		// The one-use enroll exchange has no client certificate yet: the
		// workstation enrolls to receive its first device certificate. The
		// subsequent authorized installation GET carries the mTLS client cert;
		// RequestClientCert makes the server ask for it, and this handler
		// verifies it explicitly against the pinned CA.
		ClientAuth: tls.RequestClientCert,
	}
	server.StartTLS()
	return server
}

// newGenuineImportBundle builds a valid one-use workstation invitation pinned
// to the given Core origin. It never touches a real Core: Token and Nonce are
// fixed one-use grants and the pinned CA is the local genuine install CA.
func newGenuineImportBundle(t *testing.T, ca *installServerCA, coreURL string, now time.Time) onboardingbundle.Bundle {
	t.Helper()
	bundle := onboardingbundle.Bundle{
		ContractVersion:    onboardingbundle.Contract,
		CoreURL:            coreURL,
		CAPEM:              ca.pemString(),
		InstallationID:     "11111111-1111-4111-8111-111111111111",
		CoreInstallationID: "33333333-3333-4333-8333-333333333333",
		CoreTarget:         "owned-core",
		RuntimeProvider:    "docker",
		Station:            "genuine-workstation",
		Token:              strings.Repeat("T", 48),
		Nonce:              strings.Repeat("N", 48),
		ExpiresAt:          now.Add(5 * time.Minute),
	}
	if err := bundle.Validate(now); err != nil {
		t.Fatalf("prepared invitation is not valid: %v", err)
	}
	return bundle
}

// TestGenuineWSL2OnboardingImportJourney proves the real runOnboardImport
// production path on a genuine WSL2 guest: Read a one-use invitation, Redeem
// the first authorized mTLS enrollment, verifyWorkstationCore its GET of
// /api/v1/management/installation, PersistIdentity the verified workstation
// identity and write profile.json plus the authenticated Core Target. The
// evidence is runtime-bound: the enroll and installation exchanges run over a
// live HTTPS loopback server whose chain the workstation verifies against the
// pinned invitation CA. It skips on a non-genuine WSL2 runner (native Windows
// never reaches this GOOS=linux path, and a Linux CI runner has no microsoft
// kernel), so a missing guest is never reported as PASS.
func TestGenuineWSL2OnboardingImportJourney(t *testing.T) {
	if genuine, note := genuineWSL2Guest(); !genuine {
		t.Skipf("not a genuine WSL2 guest under GOOS=linux (%s): genuine journey assertions skipped, never PASS", note)
	}
	ctx := genuineImportContext(context.Background())

	stateDir := t.TempDir()
	if err := os.Chmod(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASEHARBOR_STATE_DIR", stateDir)
	// The genuine guest runs as a Linux baha; an empty target selection keeps
	// the import from reading a foreign active target.
	t.Setenv("BASEHARBOR_TARGET", "")

	now := time.Now().UTC()
	ca := newInstallServerCA(t, now)
	// The invitation names the loopback Core, so the listener must exist before
	// the invite is written. The handler reads the bundle by pointer and picks up
	// the listener origin once it is set.
	invDir := filepath.Join(stateDir, "private")
	if err := os.Mkdir(invDir, 0o700); err != nil {
		t.Fatal(err)
	}
	invitation := filepath.Join(invDir, "invite.json")
	bundle := newGenuineImportBundle(t, ca, "https://127.0.0.1:0", now)
	server := genuineInstallServer(t, ca, &bundle)
	defer server.Close()
	bundle.CoreURL = server.URL
	if err := onboardingbundle.Write(invitation, bundle, now); err != nil {
		t.Fatalf("cannot prepare a private invitation for the genuine guest: %v", err)
	}

	var output strings.Builder
	importCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := runOnboardImport(importCtx, []string{invitation}, &output); err != nil {
		t.Fatalf("fresh workstation cannot complete the genuine WSL2 import journey: %v\noutput:\n%s", err, output.String())
	}

	// The verified workstation identity must be persisted under the identity
	// root with the installation-station name the invitation carried.
	identityPath := filepath.Join(stateDir, "remote-workstations", bundle.InstallationID+"-"+bundle.Station)
	if _, err := os.Lstat(identityPath); err != nil {
		t.Fatalf("verified workstation identity not persisted: %v", err)
	}

	// The authenticated Core Target must be registered in the local config and
	// carry the invitation tenant. The import names the default Target
	// "dev-<runtime>-1", so discover it under the state root rather than a
	// hardcoded alias.
	cfg, err := deployment.LoadConfig()
	if err != nil {
		t.Fatalf("import damaged the local configuration: %v", err)
	}
	var registered bool
	for name, target := range cfg.Targets {
		access, ok := cfg.Access[target.Access.Reference]
		if !ok || access.Provider != "baseharbor-core" {
			t.Fatalf("registered target %q does not use the remote Core access provider: %+v", name, access)
		}
		if target.TenantID != bundle.InstallationID {
			t.Fatalf("registered target %q tenant differs from the invitation: %q", name, target.TenantID)
		}
		registered = true
	}
	if !registered {
		t.Fatal("import did not register the verified remote Core Target")
	}

	// The profile.json under remote-connections must describe the verified
	// Core and its trust anchor. Discover the written profile dynamically.
	connDir := filepath.Join(stateDir, "remote-connections")
	connEntries, err := os.ReadDir(connDir)
	if err != nil {
		t.Fatalf("remote-connections missing: %v", err)
	}
	var profilePath string
	for _, e := range connEntries {
		if e.IsDir() {
			profilePath = filepath.Join(connDir, e.Name(), "profile.json")
		}
	}
	if profilePath == "" {
		t.Fatal("import wrote no remote connection profile under the state root")
	}
	raw, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatalf("remote connection profile not written: %v", err)
	}
	var profile struct {
		Name string `json:"name"`
		Core struct {
			InstallationID string `json:"installation_id"`
			URL            string `json:"url"`
		} `json:"core"`
		Trust struct {
			CAPem string `json:"ca_pem"`
		} `json:"trust"`
	}
	if err := json.Unmarshal(raw, &profile); err != nil {
		t.Fatalf("profile.json is not valid: %v", err)
	}
	if profile.Core.InstallationID != bundle.CoreInstallationID {
		t.Fatalf("profile.json does not describe the verified Core: %+v", profile)
	}
	if !strings.Contains(profile.Trust.CAPem, "CERTIFICATE") {
		t.Fatal("profile.json is missing the pinned Core trust anchor")
	}
}

// TestGenuineWSL2OnboardingImportMissingBundleNegative proves the fail-closed
// negative for a genuine guest: a missing invitation path must be rejected
// before any config, profile, or identity is written. The genuine WSL2 guest
// never mutates foreign state on a rejected import, so no remote-connections,
// remote-workstations or target entries may appear. It skips on a
// non-genuine WSL2 runner, so a missing guest is never reported as PASS.
func TestGenuineWSL2OnboardingImportMissingBundleNegative(t *testing.T) {
	if genuine, note := genuineWSL2Guest(); !genuine {
		t.Skipf("not a genuine WSL2 guest under GOOS=linux (%s): genuine journey assertions skipped, never PASS", note)
	}
	ctx := genuineImportContext(context.Background())
	stateDir := t.TempDir()
	if err := os.Chmod(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASEHARBOR_STATE_DIR", stateDir)
	t.Setenv("BASEHARBOR_TARGET", "")

	var output strings.Builder
	importCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	missing := filepath.Join(stateDir, "does-not-exist.json")
	if err := runOnboardImport(importCtx, []string{missing}, &output); err == nil {
		t.Fatal("genuine guest accepted a missing onboarding invitation")
	}

	// No foreign state may have been created by the rejected import.
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == "private" {
			continue
		}
		t.Fatalf("rejected import created foreign state %q in the isolated state dir", name)
	}
}

func tokenOf(r *http.Request) string {
	var req struct {
		Token string `json:"token"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	return req.Token
}
