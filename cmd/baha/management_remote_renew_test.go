// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) 2026 BaseHarbor Contributors

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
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

	ws "github.com/mcpdev80/baseharbor/internal/workstationenrollment"
)

// The renewal tests drive the real client paths against a local mTLS Core. The
// identities are fixed local test values; nothing here is a real secret or a
// production credential.
const (
	renewTenant           = "11111111-1111-4111-8111-111111111111"
	renewCoreInstallation = "33333333-3333-4333-8333-333333333333"
	renewStation          = "station-a"
	renewTargetName       = "workstation-a"
	renewRuntime          = "docker"
)

// renewTestCA is a local certificate authority for the renewal tests. It signs
// both the Core server leaf and the workstation client leaves, mirroring the
// production enrollment authority's trust boundary without any real secret.
type renewTestCA struct {
	cert   *x509.Certificate
	signer *ecdsa.PrivateKey
	caPEM  []byte

	mu     sync.Mutex
	serial int64
}

func newRenewTestCA(t *testing.T) *renewTestCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "BaseHarbor renewal test CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create CA certificate: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse CA certificate: %v", err)
	}
	return &renewTestCA{
		cert:   cert,
		signer: key,
		caPEM:  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		serial: 1,
	}
}

func (ca *renewTestCA) pemString() string { return string(ca.caPEM) }

func (ca *renewTestCA) pin() string {
	sum := sha256.Sum256(ca.caPEM)
	return hex.EncodeToString(sum[:])
}

func (ca *renewTestCA) trustPool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(ca.cert)
	return pool
}

func (ca *renewTestCA) nextSerial() *big.Int {
	ca.mu.Lock()
	defer ca.mu.Unlock()
	ca.serial++
	return big.NewInt(ca.serial)
}

// serverLeaf builds a Core server certificate chaining to the test CA so the
// workstation verifies the Core HTTPS endpoint against the pinned CA.
func (ca *renewTestCA) serverLeaf(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate server key: %v", err)
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: ca.nextSerial(),
		Subject:      pkix.Name{CommonName: "renewal test Core"},
		NotBefore:    now.Add(-time.Minute),
		NotAfter:     now.Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.signer)
	if err != nil {
		t.Fatalf("create server leaf: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	chain := append(append([]byte{}, certPEM...), ca.caPEM...)
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal server key: %v", err)
	}
	pair, err := tls.X509KeyPair(chain, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}))
	if err != nil {
		t.Fatalf("server key pair: %v", err)
	}
	return pair
}

// signClientLeaf signs a client-auth leaf carrying the given SPIFFE URI and
// public key. The test server uses it to honor renewals and to produce the
// deliberately faulty leaves the negative tests require. It never generates or
// returns a private key.
func (ca *renewTestCA) signClientLeaf(uri *url.URL, pub any, notAfter time.Time, serial *big.Int) []byte {
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "workstation"},
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		URIs:                  []*url.URL{uri},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, pub, ca.signer)
	if err != nil {
		panic(err)
	}
	return der
}

// parseRenewScope reads the installation scope from a SPIFFE workstation URI,
// mirroring the client-side scope parsing in renewRemoteWorkstationIdentity.
func parseRenewScope(identity string) (ws.Scope, error) {
	const prefix = "spiffe://baseharbor/workstations/"
	if !strings.HasPrefix(identity, prefix) {
		return ws.Scope{}, errForeignScope
	}
	parts := strings.Split(strings.TrimPrefix(identity, prefix), "/")
	if len(parts) != 2 {
		return ws.Scope{}, errForeignScope
	}
	scope := ws.Scope{TenantID: parts[0], Station: parts[1]}
	if scope.Validate() != nil || scope.Identity() != identity {
		return ws.Scope{}, errForeignScope
	}
	return scope, nil
}

var errForeignScope = errors.New("foreign workstation scope")

// renewalFault describes a deliberately faulty renewal reply the negative tests
// inject. Every field is optional; the zero value produces a valid renewal.
type renewalFault struct {
	replyStation      string // reply.station differs from the scope (foreign station)
	replyInstallation string // reply.installation_id differs from the scope (foreign installation)
	replyTrustPEM     string // reply.trust_pem is a different CA (wrong CA pin / untrusted trust)
	leafURI           string // the renewed leaf carries a foreign SPIFFE URI
	foreignKey        bool   // the renewed leaf is signed for an unrelated key (wrong key)
	reuseSerial       bool   // the renewed leaf reuses the peer serial (same serial)
}

// renewalCore is a local mTLS Core serving exactly the two endpoints the
// workstation renewal path calls. It pins the test CA, requires and verifies the
// workstation client certificate, and records the observed requests so the tests
// can prove fail-closed behavior before and after the server boundary.
type renewalCore struct {
	ca     *renewTestCA
	fault  renewalFault
	server *httptest.Server

	mu                sync.Mutex
	renewals          int
	installs          int
	installLeafSerial string
	installLeafURI    string
}

func newRenewalCore(t *testing.T, ca *renewTestCA) *renewalCore {
	t.Helper()
	core := &renewalCore{ca: ca}
	handler := http.HandlerFunc(core.serve)
	server := httptest.NewUnstartedServer(handler)
	server.TLS = &tls.Config{
		MinVersion: tls.VersionTLS13,
		// The workstation already holds a device certificate: the renewal and
		// installation exchanges are mutually authenticated. RequireAndVerify
		// makes the handshake itself reject a missing or untrusted client leaf.
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    ca.trustPool(),
		Certificates: []tls.Certificate{ca.serverLeaf(t)},
	}
	server.StartTLS()
	t.Cleanup(server.Close)
	core.server = server
	return core
}

func (c *renewalCore) url() string { return c.server.URL }

func (c *renewalCore) counts() (renewals, installs int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.renewals, c.installs
}

func (c *renewalCore) setFault(f renewalFault) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fault = f
}

func (c *renewalCore) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/workstations/renew":
		c.serveRenew(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/management/installation":
		c.serveInstallation(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (c *renewalCore) serveRenew(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.renewals++
	fault := c.fault
	c.mu.Unlock()
	// Close the renewal connection so the next request in the same invocation
	// (the installation GET) is forced through a fresh TLS handshake. That makes
	// the test observe exactly which leaf dialVerifiedRemoteCore activated after
	// reloading it, rather than a pooled pre-renewal connection.
	w.Header().Set("Connection", "close")

	if len(r.TLS.PeerCertificates) == 0 {
		http.Error(w, "missing client certificate", http.StatusUnauthorized)
		return
	}
	peer := r.TLS.PeerCertificates[0]
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var req struct {
		Station               string `json:"station"`
		CSRPEM                string `json:"csr_pem"`
		CertificateTTLSeconds int    `json:"certificate_ttl_seconds"`
	}
	if decoder.Decode(&req) != nil {
		http.Error(w, "bad renewal request", http.StatusBadRequest)
		return
	}
	// The scope is bound by the authenticated mTLS identity, never the request.
	if len(peer.URIs) != 1 || peer.URIs[0] == nil {
		http.Error(w, "client certificate lacks a SPIFFE identity", http.StatusForbidden)
		return
	}
	scope, err := parseRenewScope(peer.URIs[0].String())
	if err != nil || req.Station != scope.Station {
		http.Error(w, "foreign renewal identity", http.StatusForbidden)
		return
	}
	block, _ := pem.Decode([]byte(req.CSRPEM))
	if block == nil || block.Type != "CERTIFICATE REQUEST" {
		http.Error(w, "missing CSR", http.StatusBadRequest)
		return
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil || csr.CheckSignature() != nil {
		http.Error(w, "invalid CSR signature", http.StatusBadRequest)
		return
	}
	// Bind the renewal to the authenticated device key: a CSR for another key is
	// never signed, so a leaked request cannot mint a leaf for a foreign key.
	if !samePublicKey(csr.PublicKey, peer.PublicKey) {
		http.Error(w, "CSR key differs from the authenticated device", http.StatusForbidden)
		return
	}
	ttl := time.Duration(req.CertificateTTLSeconds) * time.Second
	if ttl <= 0 || ttl > ws.MaxCertificateTTL {
		ttl = ws.MaxCertificateTTL
	}
	now := time.Now().UTC()
	expiresAt := now.Add(ttl).Truncate(time.Second)

	leafURI := scope.Identity()
	if fault.leafURI != "" {
		leafURI = fault.leafURI
	}
	uri, err := url.Parse(leafURI)
	if err != nil {
		http.Error(w, "bad leaf identity", http.StatusInternalServerError)
		return
	}
	pub := csr.PublicKey
	if fault.foreignKey {
		other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			http.Error(w, "fault key", http.StatusInternalServerError)
			return
		}
		pub = &other.PublicKey
	}
	serial := c.ca.nextSerial()
	if fault.reuseSerial {
		serial = peer.SerialNumber
	}
	leafDER := c.ca.signClientLeaf(uri, pub, expiresAt, serial)
	leafPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}))

	reply := map[string]any{
		"installation_id": scope.TenantID,
		"station":         scope.Station,
		"serial":          serial.Text(16),
		"expires_at":      expiresAt,
		"leaf_pem":        leafPEM,
		"trust_pem":       c.ca.pemString(),
		"at":              now,
	}
	if fault.replyStation != "" {
		reply["station"] = fault.replyStation
	}
	if fault.replyInstallation != "" {
		reply["installation_id"] = fault.replyInstallation
	}
	if fault.replyTrustPEM != "" {
		reply["trust_pem"] = fault.replyTrustPEM
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(reply)
}

func (c *renewalCore) serveInstallation(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.installs++
	if len(r.TLS.PeerCertificates) > 0 {
		c.installLeafSerial = r.TLS.PeerCertificates[0].SerialNumber.Text(16)
		if len(r.TLS.PeerCertificates[0].URIs) == 1 && r.TLS.PeerCertificates[0].URIs[0] != nil {
			c.installLeafURI = r.TLS.PeerCertificates[0].URIs[0].String()
		}
	}
	c.mu.Unlock()

	if len(r.TLS.PeerCertificates) == 0 {
		http.Error(w, "missing client certificate", http.StatusUnauthorized)
		return
	}
	leaf := r.TLS.PeerCertificates[0]
	if _, err := leaf.Verify(x509.VerifyOptions{
		Roots: c.ca.trustPool(), CurrentTime: time.Now(),
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		http.Error(w, "invalid client certificate", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"version":         managementInstallationVersion,
		"installation_id": renewCoreInstallation,
		"identity_issuer": "https://identity.example",
		"tenant_id":       renewTenant,
	})
}

// renewTestIdentity writes a workstation certificate/key pair into a fresh
// owner-private identity directory and returns the directory. The certificate
// is signed by the test CA for the scope and remains valid for the given
// remaining lifetime, so a test can place the leaf on either side of the
// 15-minute renewal threshold.
func renewTestIdentity(t *testing.T, ca *renewTestCA, scope ws.Scope, remaining time.Duration) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "identity")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create identity dir: %v", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("chmod identity dir: %v", err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate workstation key: %v", err)
	}
	notAfter := time.Now().Add(remaining).Truncate(time.Second)
	certPEM, keyPEM := renewWriteLeaf(t, ca, scope, key, notAfter)
	if err := os.WriteFile(filepath.Join(dir, "certificate.pem"), certPEM, 0o600); err != nil {
		t.Fatalf("write certificate: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "private-key.pem"), keyPEM, 0o600); err != nil {
		t.Fatalf("write private key: %v", err)
	}
	return dir
}

// renewWriteLeaf signs and PEM-encodes a workstation leaf plus its private key.
func renewWriteLeaf(t *testing.T, ca *renewTestCA, scope ws.Scope, key *ecdsa.PrivateKey, notAfter time.Time) (certPEM, keyPEM []byte) {
	t.Helper()
	uri, err := url.Parse(scope.Identity())
	if err != nil {
		t.Fatalf("parse scope identity: %v", err)
	}
	der := ca.signClientLeaf(uri, &key.PublicKey, notAfter, ca.nextSerial())
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal workstation key: %v", err)
	}
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return certPEM, keyPEM
}

// renewTestProfile builds the remote connection profile used by the renewal
// tests: it pins the test Core's URL, installation, CA pin and the given
// identity directory. renewTestProfileFor returns the same profile in memory;
// renewTestProfile additionally writes it and points BASEHARBOR_CONNECTION_PROFILE
// at it for the command-level dial path.
func renewTestProfileFor(ca *renewTestCA, coreURL, identityDir string) remoteConnectionProfile {
	profile := remoteConnectionProfile{Version: remoteConnectionProfileVersion, Name: "renew-test"}
	profile.Core.InstallationID = renewCoreInstallation
	profile.Core.URL = coreURL
	profile.Trust.CAPEM = ca.pemString()
	profile.Trust.SHA256 = ca.pin()
	profile.Targets = append(profile.Targets, struct {
		Name            string `json:"name"`
		CoreTarget      string `json:"core_target,omitempty"`
		TenantID        string `json:"tenant_id"`
		RuntimeProvider string `json:"runtime_provider"`
		Scope           string `json:"scope,omitempty"`
	}{Name: renewTargetName, TenantID: renewTenant, RuntimeProvider: renewRuntime})
	profile.Device = &struct {
		IdentityDir string `json:"identity_dir"`
	}{IdentityDir: identityDir}
	return profile
}

func renewTestProfile(t *testing.T, ca *renewTestCA, coreURL, identityDir string) {
	t.Helper()
	data, err := json.Marshal(renewTestProfileFor(ca, coreURL, identityDir))
	if err != nil {
		t.Fatalf("marshal profile: %v", err)
	}
	path := filepath.Join(t.TempDir(), "connection.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write profile: %v", err)
	}
	t.Setenv("BASEHARBOR_CONNECTION_PROFILE", path)
}

// renewTestClient builds the mutually authenticated client the workstation uses
// to reach the Core, mirroring dialVerifiedRemoteCore's transport.
func renewTestClient(t *testing.T, ca *renewTestCA, identityDir string) *http.Client {
	t.Helper()
	pair, err := tls.LoadX509KeyPair(
		filepath.Join(identityDir, "certificate.pem"),
		filepath.Join(identityDir, "private-key.pem"))
	if err != nil {
		t.Fatalf("load workstation key pair: %v", err)
	}
	return &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{
			MinVersion:   tls.VersionTLS13,
			RootCAs:      ca.trustPool(),
			Certificates: []tls.Certificate{pair},
		}},
	}
}

// readIdentityCertificate parses the certificate currently stored in an
// identity directory so a test can compare serials before and after renewal.
func readIdentityCertificate(t *testing.T, identityDir string) *x509.Certificate {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(identityDir, "certificate.pem"))
	if err != nil {
		t.Fatalf("read certificate: %v", err)
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		t.Fatal("certificate file has no PEM block")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parse certificate: %v", err)
	}
	return cert
}

func renewScopeFor(station string) ws.Scope {
	return ws.Scope{TenantID: renewTenant, Station: station}
}

// installationWitness returns the serial and SPIFFE identity of the client leaf
// the Core observed on the last installation GET.
func (c *renewalCore) installationWitness() (serial, uri string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.installLeafSerial, c.installLeafURI
}

// TestRenewRemoteWorkstationIdentityExpiredCertificate proves the first fail-closed
// boundary: an already-expired workstation certificate is rejected before any
// server call. The local mTLS Core must observe zero renewal requests and the
// stored certificate.pem must remain byte-for-byte unchanged.
func TestRenewRemoteWorkstationIdentityExpiredCertificate(t *testing.T) {
	ca := newRenewTestCA(t)
	core := newRenewalCore(t, ca)
	identityDir := renewTestIdentity(t, ca, renewScopeFor(renewStation), -time.Hour)
	before, err := os.ReadFile(filepath.Join(identityDir, "certificate.pem"))
	if err != nil {
		t.Fatal(err)
	}
	profile := renewTestProfileFor(ca, core.url(), identityDir)
	client := renewTestClient(t, ca, identityDir)

	err = renewRemoteWorkstationIdentity(context.Background(), client, profile)
	if err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expired identity must fail closed with an expired error, got: %v", err)
	}
	if renewals, installs := core.counts(); renewals != 0 || installs != 0 {
		t.Fatalf("expired identity reached the Core: renewals=%d installs=%d", renewals, installs)
	}
	after, err := os.ReadFile(filepath.Join(identityDir, "certificate.pem"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("expired renewal rewrote certificate.pem")
	}
}

// TestRenewRemoteWorkstationIdentityThresholdBehavior proves the 15-minute
// renewal threshold on both sides against the live Core. A leaf with at least
// 15 minutes remaining skips renewal entirely (no request, unchanged file); a
// leaf below the threshold renews over mTLS and activates a fresh leaf.
func TestRenewRemoteWorkstationIdentityThresholdBehavior(t *testing.T) {
	ca := newRenewTestCA(t)
	core := newRenewalCore(t, ca)

	t.Run("above-threshold-skips-renewal", func(t *testing.T) {
		identityDir := renewTestIdentity(t, ca, renewScopeFor(renewStation), 20*time.Minute)
		before := readIdentityCertificate(t, identityDir)
		profile := renewTestProfileFor(ca, core.url(), identityDir)
		client := renewTestClient(t, ca, identityDir)
		if err := renewRemoteWorkstationIdentity(context.Background(), client, profile); err != nil {
			t.Fatalf("leaf beyond the threshold must be accepted without renewal: %v", err)
		}
		if renewals, installs := core.counts(); renewals != 0 || installs != 0 {
			t.Fatalf("above-threshold leaf contacted the Core: renewals=%d installs=%d", renewals, installs)
		}
		after := readIdentityCertificate(t, identityDir)
		if after.SerialNumber.Cmp(before.SerialNumber) != 0 {
			t.Fatal("above-threshold leaf was replaced")
		}
	})

	t.Run("below-threshold-renews", func(t *testing.T) {
		identityDir := renewTestIdentity(t, ca, renewScopeFor(renewStation), 10*time.Minute)
		before := readIdentityCertificate(t, identityDir)
		profile := renewTestProfileFor(ca, core.url(), identityDir)
		client := renewTestClient(t, ca, identityDir)
		if err := renewRemoteWorkstationIdentity(context.Background(), client, profile); err != nil {
			t.Fatalf("below-threshold renewal failed: %v", err)
		}
		if renewals, _ := core.counts(); renewals != 1 {
			t.Fatalf("below-threshold leaf must trigger exactly one renewal, got %d", renewals)
		}
		after := readIdentityCertificate(t, identityDir)
		if after.SerialNumber.Cmp(before.SerialNumber) == 0 {
			t.Fatal("renewal reused the previous serial")
		}
		if time.Until(after.NotAfter) < 15*time.Minute {
			t.Fatalf("renewed leaf is still within the threshold: %s remaining", time.Until(after.NotAfter))
		}
		if len(after.URIs) != 1 || after.URIs[0].String() != renewScopeFor(renewStation).Identity() {
			t.Fatalf("renewed leaf lost its SPIFFE identity: %v", after.URIs)
		}
	})
}

// TestRenewRemoteWorkstationIdentityRotationWithoutCrossProfileReuse proves the
// full rotation over the real connection path: a workstation leaf below the
// 15-minute threshold is renewed through the mutually authenticated Core, and
// dialVerifiedRemoteCore then reloads the fresh leaf and completes the
// installation GET with it. The renewed credential is freshly issued (new
// serial, retained SPIFFE identity), never a reuse of the presented leaf.
func TestRenewRemoteWorkstationIdentityRotationWithoutCrossProfileReuse(t *testing.T) {
	ca := newRenewTestCA(t)
	core := newRenewalCore(t, ca)
	identityDir := renewTestIdentity(t, ca, renewScopeFor(renewStation), 10*time.Minute)
	renewTestProfile(t, ca, core.url(), identityDir)
	before := readIdentityCertificate(t, identityDir)

	verified, err := dialVerifiedRemoteCore(context.Background(), renewTargetName, renewRuntime, renewTenant)
	if err != nil {
		t.Fatalf("verified remote Core rotation failed: %v", err)
	}
	if verified == nil {
		t.Fatal("dialVerifiedRemoteCore returned no verified Core")
	}
	renewals, installs := core.counts()
	if renewals != 1 || installs != 1 {
		t.Fatalf("rotation must renew once and verify the installation once: renewals=%d installs=%d", renewals, installs)
	}

	after := readIdentityCertificate(t, identityDir)
	if after.SerialNumber.Cmp(before.SerialNumber) == 0 {
		t.Fatal("rotation reused the previous serial instead of issuing fresh credentials")
	}
	if time.Until(after.NotAfter) < 15*time.Minute {
		t.Fatalf("rotated leaf is still within the renewal threshold: %s", time.Until(after.NotAfter))
	}
	if len(after.URIs) != 1 || after.URIs[0].String() != renewScopeFor(renewStation).Identity() {
		t.Fatalf("rotated leaf lost its SPIFFE identity: %v", after.URIs)
	}
	// The installation GET must present the freshly activated leaf, proving the
	// renewed serial is the registry-current identity rather than the old one.
	witnessSerial, witnessURI := core.installationWitness()
	if witnessSerial != after.SerialNumber.Text(16) {
		t.Fatalf("installation GET did not present the renewed leaf: presented=%q renewed=%q",
			witnessSerial, after.SerialNumber.Text(16))
	}
	if witnessURI != renewScopeFor(renewStation).Identity() {
		t.Fatalf("installation GET leaf carries a foreign identity: %q", witnessURI)
	}
	if before.SerialNumber.Text(16) == witnessSerial {
		t.Fatal("installation GET reused the pre-rotation serial")
	}
}

// TestRenewRemoteWorkstationIdentityFileIsolation proves two isolation
// guarantees of the renewal boundary. First, rotating one profile's workstation
// identity never touches another profile's certificate, key or directory.
// Second, a faulty Core reply (foreign station, foreign installation, foreign
// SPIFFE identity, wrong key, wrong CA pin or a repeated serial) fails closed
// and leaves the stored certificate.pem byte-for-byte unchanged.
func TestRenewRemoteWorkstationIdentityFileIsolation(t *testing.T) {
	ca := newRenewTestCA(t)

	t.Run("rotation-isolated-per-profile", func(t *testing.T) {
		core := newRenewalCore(t, ca)
		dirA := renewTestIdentity(t, ca, renewScopeFor("station-a"), 10*time.Minute)
		dirB := renewTestIdentity(t, ca, renewScopeFor("station-b"), 10*time.Minute)

		certA, err := os.ReadFile(filepath.Join(dirA, "certificate.pem"))
		if err != nil {
			t.Fatal(err)
		}
		certB, err := os.ReadFile(filepath.Join(dirB, "certificate.pem"))
		if err != nil {
			t.Fatal(err)
		}
		keyB, err := os.ReadFile(filepath.Join(dirB, "private-key.pem"))
		if err != nil {
			t.Fatal(err)
		}
		entriesB, err := os.ReadDir(dirB)
		if err != nil {
			t.Fatal(err)
		}
		serialA := readIdentityCertificate(t, dirA).SerialNumber
		serialB := readIdentityCertificate(t, dirB).SerialNumber

		profileA := renewTestProfileFor(ca, core.url(), dirA)
		clientA := renewTestClient(t, ca, dirA)
		if err := renewRemoteWorkstationIdentity(context.Background(), clientA, profileA); err != nil {
			t.Fatalf("profile A rotation failed: %v", err)
		}

		renewedA := readIdentityCertificate(t, dirA)
		if renewedA.SerialNumber.Cmp(serialA) == 0 {
			t.Fatal("profile A rotation reused the previous serial")
		}
		if time.Until(renewedA.NotAfter) < 15*time.Minute {
			t.Fatalf("profile A rotated leaf is still within the threshold: %s", time.Until(renewedA.NotAfter))
		}
		if bytes.Equal(certA, mustReadFile(t, filepath.Join(dirA, "certificate.pem"))) {
			t.Fatal("profile A certificate was not rotated")
		}
		// Profile B must be completely untouched by profile A's rotation.
		if !bytes.Equal(certB, mustReadFile(t, filepath.Join(dirB, "certificate.pem"))) {
			t.Fatal("profile A rotation modified profile B certificate")
		}
		if !bytes.Equal(keyB, mustReadFile(t, filepath.Join(dirB, "private-key.pem"))) {
			t.Fatal("profile A rotation modified profile B private key")
		}
		if readIdentityCertificate(t, dirB).SerialNumber.Cmp(serialB) != 0 {
			t.Fatal("profile A rotation changed profile B serial")
		}
		afterB, err := os.ReadDir(dirB)
		if err != nil {
			t.Fatal(err)
		}
		if len(afterB) != len(entriesB) {
			t.Fatalf("profile A rotation changed profile B directory contents: %d -> %d", len(entriesB), len(afterB))
		}
	})

	faults := []struct {
		name  string
		fault renewalFault
	}{
		{"foreign-station", renewalFault{replyStation: "station-z"}},
		{"foreign-installation", renewalFault{replyInstallation: "44444444-4444-4444-8444-444444444444"}},
		{"foreign-spiffe-uri", renewalFault{leafURI: "spiffe://baseharbor/workstations/" + renewTenant + "/station-z"}},
		{"wrong-key", renewalFault{foreignKey: true}},
		{"wrong-ca-pin", renewalFault{replyTrustPEM: newRenewTestCA(t).pemString()}},
		{"same-serial", renewalFault{reuseSerial: true}},
	}
	for _, tc := range faults {
		t.Run("faulty-reply-"+tc.name, func(t *testing.T) {
			core := newRenewalCore(t, ca)
			core.setFault(tc.fault)
			identityDir := renewTestIdentity(t, ca, renewScopeFor(renewStation), 10*time.Minute)
			before, err := os.ReadFile(filepath.Join(identityDir, "certificate.pem"))
			if err != nil {
				t.Fatal(err)
			}
			profile := renewTestProfileFor(ca, core.url(), identityDir)
			client := renewTestClient(t, ca, identityDir)
			if err := renewRemoteWorkstationIdentity(context.Background(), client, profile); err == nil {
				t.Fatal("faulty renewal reply was accepted")
			}
			after, err := os.ReadFile(filepath.Join(identityDir, "certificate.pem"))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatal("faulty renewal reply modified certificate.pem")
			}
		})
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// samePublicKey compares two parsed public keys by their PKIX encoding, the
// same bound the renewal client uses to tie a leaf to the workstation key.
func samePublicKey(a, b any) bool {
	if a == nil || b == nil {
		return false
	}
	derA, err := x509.MarshalPKIXPublicKey(a)
	if err != nil {
		return false
	}
	derB, err := x509.MarshalPKIXPublicKey(b)
	if err != nil {
		return false
	}
	return bytes.Equal(derA, derB)
}
