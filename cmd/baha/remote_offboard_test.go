package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/onboardingbundle"
	ws "github.com/mcpdev80/baseharbor/internal/workstationenrollment"
	wshttp "github.com/mcpdev80/baseharbor/internal/workstationenrollment/http"
)

// The remote offboard tests below build the complete local state through the
// REAL production import path (runOnboardImport: redeem → verify → persist
// identity → profile → Target) against a local fake Core whose enroll,
// installation and device self-revoke endpoints serve the same strict wire
// contracts as the production server. The fake Core signs device certificates
// that chain to the pinned invitation CA, so the offboard revoke call is a
// real device-authenticated mTLS round trip, not a fixture shortcut.

const offboardTestTenantA = "11111111-1111-4111-8111-111111111111"
const offboardTestTenantB = "22222222-2222-4222-8222-222222222222"
const offboardTestStationA = "offboard-workstation-a"
const offboardTestStationB = "offboard-workstation-b"

// offboardFakeBundle is one one-use invitation held by the fake Core.
type offboardFakeBundle struct {
	bundle onboardingbundle.Bundle
	serial *big.Int
	used   bool
}

// offboardFakeCore is a local stand-in for the management Core. It serves the
// one-use workstation enroll exchange, the authorized installation GET and the
// strict device self-revoke endpoint, and records which device serials were
// revoked so tests can assert the revocation is scoped to exactly one
// workstation identity.
type offboardFakeCore struct {
	ca                 *installServerCA
	coreInstallationID string

	mu       sync.Mutex
	bundles  map[string]*offboardFakeBundle
	revoked  map[string]time.Time
	rejected map[string]bool
}

func newOffboardTestCore(t *testing.T) (*offboardFakeCore, *httptest.Server) {
	t.Helper()
	ca := newInstallServerCA(t, time.Now().UTC())
	core := &offboardFakeCore{
		ca:                 ca,
		coreInstallationID: "33333333-3333-4333-8333-333333333333",
		bundles:            map[string]*offboardFakeBundle{},
		revoked:            map[string]time.Time{},
		rejected:           map[string]bool{},
	}
	server := core.server(t)
	t.Cleanup(server.Close)
	return core, server
}

func (c *offboardFakeCore) server(t *testing.T) *httptest.Server {
	t.Helper()
	now := time.Now().UTC()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/workstations/enroll":
			c.serveEnroll(w, r, now)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/management/installation":
			c.serveInstallation(w, r)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/workstations/revoke":
			c.serveRevoke(w, r, now)
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	})
	server := httptest.NewUnstartedServer(handler)
	server.TLS = &tls.Config{
		Certificates: []tls.Certificate{c.ca.serverLeaf(t, now)},
		ClientAuth:   tls.RequestClientCert,
	}
	server.StartTLS()
	return server
}

func (c *offboardFakeCore) serveEnroll(w http.ResponseWriter, r *http.Request, now time.Time) {
	var request struct {
		InstallationID string `json:"installation_id"`
		Station        string `json:"station"`
		Token          string `json:"token"`
		Nonce          string `json:"nonce"`
		CSRPEM         string `json:"csr_pem"`
	}
	if json.NewDecoder(r.Body).Decode(&request) != nil {
		http.Error(w, "bad", http.StatusBadRequest)
		return
	}
	c.mu.Lock()
	state, ok := c.bundles[request.InstallationID+"\x00"+request.Station]
	if !ok || state.used || request.Token != state.bundle.Token || request.Nonce != state.bundle.Nonce {
		c.mu.Unlock()
		http.Error(w, "spent or foreign", http.StatusForbidden)
		return
	}
	state.used = true
	serial, bundle := state.serial, state.bundle
	c.mu.Unlock()
	decoded, _ := pem.Decode([]byte(request.CSRPEM))
	if decoded == nil {
		http.Error(w, "no CSR", http.StatusBadRequest)
		return
	}
	csr, err := x509.ParseCertificateRequest(decoded.Bytes)
	if err != nil || csr.CheckSignature() != nil {
		http.Error(w, "bad CSR", http.StatusBadRequest)
		return
	}
	scope := ws.Scope{TenantID: bundle.InstallationID, Station: bundle.Station}
	uri, err := url.Parse(scope.Identity())
	if err != nil {
		http.Error(w, "bad scope", http.StatusBadRequest)
		return
	}
	exp := now.Add(time.Hour).Truncate(time.Second)
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: serial, NotBefore: now.Add(-time.Minute), NotAfter: exp,
		URIs:        []*url.URL{uri},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		KeyUsage:    x509.KeyUsageDigitalSignature,
	}, c.ca.cert, csr.PublicKey, c.ca.signer)
	if err != nil {
		http.Error(w, "could not sign", http.StatusInternalServerError)
		return
	}
	_ = json.NewEncoder(w).Encode(enrollGenuineReply{
		InstallationID: bundle.InstallationID, Station: bundle.Station,
		Serial:    serial.Text(16),
		LeafPEM:   string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		TrustPEM:  c.ca.pemString(),
		ExpiresAt: exp, At: now,
	})
}

func (c *offboardFakeCore) serveInstallation(w http.ResponseWriter, r *http.Request) {
	leaf, ok := c.verifiedClient(w, r)
	if !ok {
		return
	}
	tenant, _, scopeOK := offboardScopeFromCertificate(leaf)
	if !scopeOK {
		http.Error(w, "invalid workstation scope", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"version":         managementInstallationVersion,
		"installation_id": c.coreInstallationID,
		"tenant_id":       tenant,
		"identity_issuer": "operator-ca",
	})
}

func (c *offboardFakeCore) serveRevoke(w http.ResponseWriter, r *http.Request, now time.Time) {
	leaf, ok := c.verifiedClient(w, r)
	if !ok {
		return
	}
	tenant, station, scopeOK := offboardScopeFromCertificate(leaf)
	if !scopeOK {
		http.Error(w, "invalid workstation scope", http.StatusForbidden)
		return
	}
	var request struct {
		Station string `json:"station"`
	}
	decoder := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if request.Station != station {
		http.Error(w, "foreign station", http.StatusForbidden)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.rejected[station] {
		http.Error(w, "workstation identity not current in Core registry", http.StatusUnauthorized)
		return
	}
	c.revoked[leaf.SerialNumber.Text(16)] = now
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(wshttp.DeviceRevokeResponse{
		InstallationID: tenant,
		Station:        station,
		Revoked:        true,
		At:             now,
	})
}

func (c *offboardFakeCore) verifiedClient(w http.ResponseWriter, r *http.Request) (*x509.Certificate, bool) {
	if len(r.TLS.PeerCertificates) == 0 {
		http.Error(w, "missing client certificate", http.StatusUnauthorized)
		return nil, false
	}
	leaf := r.TLS.PeerCertificates[0]
	if _, err := leaf.Verify(x509.VerifyOptions{
		Roots:     c.ca.trustPool(),
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		http.Error(w, "invalid client certificate", http.StatusUnauthorized)
		return nil, false
	}
	return leaf, true
}

// offboardScopeFromCertificate reads the workstation scope exclusively from
// the device certificate's SPIFFE identity, exactly like the production device
// boundary does.
func offboardScopeFromCertificate(leaf *x509.Certificate) (tenant, station string, ok bool) {
	const prefix = "spiffe://baseharbor/workstations/"
	for _, raw := range leaf.URIs {
		value := raw.String()
		if !strings.HasPrefix(value, prefix) {
			continue
		}
		parts := strings.Split(strings.TrimPrefix(value, prefix), "/")
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return "", "", false
		}
		return parts[0], parts[1], true
	}
	return "", "", false
}

// writeOffboardInvitation prepares one private one-use invitation and registers
// it with the fake Core.
func writeOffboardInvitation(t *testing.T, stateDir string, core *offboardFakeCore, coreURL, installationID, station string, now time.Time) string {
	t.Helper()
	invDir := filepath.Join(stateDir, "private")
	if err := os.MkdirAll(invDir, 0o700); err != nil {
		t.Fatal(err)
	}
	bundle := onboardingbundle.Bundle{
		ContractVersion:    onboardingbundle.Contract,
		CoreURL:            coreURL,
		CAPEM:              core.ca.pemString(),
		InstallationID:     installationID,
		CoreInstallationID: core.coreInstallationID,
		CoreTarget:         "owned-core",
		RuntimeProvider:    "docker",
		Station:            station,
		Token:              strings.Repeat("T", 47) + station[:1],
		Nonce:              strings.Repeat("N", 47) + station[:1],
		ExpiresAt:          now.Add(5 * time.Minute),
	}
	if err := bundle.Validate(now); err != nil {
		t.Fatalf("prepared invitation is not valid: %v", err)
	}
	core.mu.Lock()
	core.bundles[installationID+"\x00"+station] = &offboardFakeBundle{
		bundle: bundle,
		serial: big.NewInt(int64(33 + len(core.bundles))),
	}
	core.mu.Unlock()
	path := filepath.Join(invDir, "invite-"+station+".json")
	if err := onboardingbundle.Write(path, bundle, now); err != nil {
		t.Fatal(err)
	}
	return path
}

// setupOffboardJourney imports two remote Core profiles through the real
// production import path and returns their state locations.
func setupOffboardJourney(t *testing.T) (core *offboardFakeCore, stateDir, targetA, targetB, identityA, identityB, profileA, profileB string) {
	t.Helper()
	// The first import bootstraps its Target through the redeemed-invitation
	// path; every later Target registration passes the managed-environment
	// operator boundary, so the journey runs as an authenticated test operator
	// exactly like the functional CLI tests.
	ctx := testOperatorContext(genuineImportContext(context.Background()))
	stateDir = t.TempDir()
	if err := os.Chmod(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASEHARBOR_STATE_DIR", stateDir)
	t.Setenv("BASEHARBOR_TARGET", "")

	core, server := newOffboardTestCore(t)
	now := time.Now().UTC()
	invitationA := writeOffboardInvitation(t, stateDir, core, server.URL, offboardTestTenantA, offboardTestStationA, now)
	invitationB := writeOffboardInvitation(t, stateDir, core, server.URL, offboardTestTenantB, offboardTestStationB, now)

	var output strings.Builder
	importCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := runOnboardImport(importCtx, []string{invitationA}, &output); err != nil {
		t.Fatalf("first import failed: %v\noutput:\n%s", err, output.String())
	}
	output.Reset()
	if err := runOnboardImport(importCtx, []string{invitationB}, &output); err != nil {
		t.Fatalf("second import failed: %v\noutput:\n%s", err, output.String())
	}

	targetA = offboardTargetForTenant(t, offboardTestTenantA)
	targetB = offboardTargetForTenant(t, offboardTestTenantB)
	if targetA == targetB {
		t.Fatalf("both imports registered the same Target %q", targetA)
	}
	identityA = filepath.Join(stateDir, "remote-workstations", offboardTestTenantA+"-"+offboardTestStationA)
	identityB = filepath.Join(stateDir, "remote-workstations", offboardTestTenantB+"-"+offboardTestStationB)
	profileA = filepath.Join(stateDir, "remote-connections", targetA, "profile.json")
	profileB = filepath.Join(stateDir, "remote-connections", targetB, "profile.json")
	for _, path := range []string{identityA, identityB, profileA, profileB} {
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("import did not create owned state at %s: %v", path, err)
		}
	}
	return core, stateDir, targetA, targetB, identityA, identityB, profileA, profileB
}

func offboardTargetForTenant(t *testing.T, tenant string) string {
	t.Helper()
	cfg, err := deployment.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	for name, target := range cfg.Targets {
		if target.TenantID == tenant {
			return name
		}
	}
	t.Fatalf("no registered Target carries tenant %q", tenant)
	return ""
}

func runOffboardCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out, errOut strings.Builder
	ctx := machineNoninteractiveContext(context.Background())
	err := runWithIOAsTestOperator(ctx, append([]string{"platform", "remote", "offboard"}, args...), &out, &errOut)
	return out.String(), err
}

func offboardDeviceSerial(t *testing.T, certPath string) string {
	t.Helper()
	raw, err := os.ReadFile(certPath)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		t.Fatalf("no certificate PEM in %s", certPath)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return cert.SerialNumber.Text(16)
}

func coreRevoked(t *testing.T, core *offboardFakeCore, serial string) bool {
	t.Helper()
	core.mu.Lock()
	defer core.mu.Unlock()
	_, ok := core.revoked[serial]
	return ok
}

// TestRemoteOffboardRevokesOwnProfileAndLeavesPeerIntact is the acceptance
// cell: offboarding one imported Dev Remote profile revokes exactly that
// profile's device access on the Core and removes only its owned local state,
// while the other profile keeps its identity, Target, profile and trust, and
// its device stays unrevoked and renewable. The offboard is repeat-safe: a
// second run reports "nothing to offboard" without touching anything.
func TestRemoteOffboardRevokesOwnProfileAndLeavesPeerIntact(t *testing.T) {
	core, stateDir, targetA, targetB, identityA, identityB, profileA, profileB := setupOffboardJourney(t)

	serialA := offboardDeviceSerial(t, filepath.Join(identityA, "certificate.pem"))
	serialB := offboardDeviceSerial(t, filepath.Join(identityB, "certificate.pem"))

	out, err := runOffboardCLI(t, "--target", targetA, "--yes")
	if err != nil {
		t.Fatalf("offboard of profile A failed: %v\noutput:\n%s", err, out)
	}
	if !strings.Contains(out, "Revoked this workstation's device access") {
		t.Fatalf("offboard did not confirm the scoped device revoke:\n%s", out)
	}

	// Profile A's owned state is gone...
	if _, err := os.Lstat(profileA); !os.IsNotExist(err) {
		t.Fatalf("offboard kept profile A: %v", err)
	}
	if _, err := os.Lstat(identityA); !os.IsNotExist(err) {
		t.Fatalf("offboard kept identity A: %v", err)
	}
	cfg, err := deployment.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.Targets[targetA]; ok {
		t.Fatal("offboard kept Target definition A")
	}
	markerA, err := os.ReadFile(filepath.Join(stateDir, "workstation-trust", targetA+".json"))
	if err != nil {
		t.Fatalf("offboard did not deactivate A's trust marker: %v", err)
	}
	var marker struct {
		Active bool `json:"active"`
	}
	if err := json.Unmarshal(markerA, &marker); err != nil || marker.Active {
		t.Fatalf("A's trust marker is not inactive: %s (%v)", markerA, err)
	}

	// ...while profile B keeps every owned piece...
	if _, err := os.Lstat(profileB); err != nil {
		t.Fatalf("offboard removed profile B: %v", err)
	}
	if _, err := os.Lstat(identityB); err != nil {
		t.Fatalf("offboard removed identity B: %v", err)
	}
	if _, ok := cfg.Targets[targetB]; !ok {
		t.Fatal("offboard removed Target definition B")
	}
	if _, err := os.Lstat(filepath.Join(stateDir, "workstation-trust", targetB+".json")); !os.IsNotExist(err) {
		t.Fatalf("offboard touched B's trust marker: %v", err)
	}

	// ...and only A's device identity was revoked on the Core.
	if !coreRevoked(t, core, serialA) {
		t.Fatal("offboard did not revoke profile A's device identity")
	}
	if coreRevoked(t, core, serialB) {
		t.Fatal("offboard revoked peer profile B's device identity")
	}

	// Repeat-safe: offboarding A again converges without changes.
	out, err = runOffboardCLI(t, "--target", targetA, "--yes")
	if err != nil {
		t.Fatalf("repeat offboard of profile A failed: %v\noutput:\n%s", err, out)
	}
	if !strings.Contains(out, "nothing to offboard") {
		t.Fatalf("repeat offboard did not report the converged state:\n%s", out)
	}
	if _, err := os.Lstat(profileB); err != nil {
		t.Fatalf("repeat offboard removed profile B: %v", err)
	}

	// Offboarding B now also converges, revoking only B's identity.
	if _, err := runOffboardCLI(t, "--target", targetB, "--yes"); err != nil {
		t.Fatalf("offboard of profile B failed: %v", err)
	}
	if !coreRevoked(t, core, serialB) {
		t.Fatal("offboard of B did not revoke B's device identity")
	}
	out, err = runOffboardCLI(t, "--target", targetB, "--yes")
	if err != nil || !strings.Contains(out, "nothing to offboard") {
		t.Fatalf("repeat offboard of B did not converge: %v\n%s", err, out)
	}
}

// TestRemoteOffboardRefusesWithoutConfirmation proves the destructive gate:
// without --yes and without a terminal, offboarding is refused and every owned
// piece of state survives.
func TestRemoteOffboardRefusesWithoutConfirmation(t *testing.T) {
	core, _, targetA, _, identityA, identityB, profileA, profileB := setupOffboardJourney(t)
	serialA := offboardDeviceSerial(t, filepath.Join(identityA, "certificate.pem"))

	out, err := runOffboardCLI(t, "--target", targetA)
	if err == nil {
		t.Fatalf("offboard without --yes was accepted:\n%s", out)
	}
	for _, path := range []string{profileA, identityA, profileB, identityB} {
		if _, statErr := os.Lstat(path); statErr != nil {
			t.Fatalf("refused offboard changed owned state at %s: %v", path, statErr)
		}
	}
	if coreRevoked(t, core, serialA) {
		t.Fatal("refused offboard revoked a device identity")
	}
}

// TestRemoteOffboardRefusesLocalTarget proves a local (non-remote) Target is
// never offboarded as a remote profile: the command refuses with a usage error
// and an owned-state hint instead of removing anything.
func TestRemoteOffboardRefusesLocalTarget(t *testing.T) {
	stateDir := t.TempDir()
	if err := os.Chmod(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASEHARBOR_STATE_DIR", stateDir)
	t.Setenv("BASEHARBOR_TARGET", "")
	cfg, err := deployment.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Targets["local-shop"] = deployment.TargetDefinition{
		Runtime: deployment.RuntimeDefinition{Provider: "docker"},
		Access:  deployment.TargetAccess{Reference: "local"},
	}
	cfg.Access = map[string]deployment.AccessDefinition{"local": {Provider: "local", Reference: "local"}}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}

	out, err := runOffboardCLI(t, "--target", "local-shop", "--yes")
	if err == nil {
		t.Fatalf("local Target was offboarded as a remote profile:\n%s", out)
	}
	after, err := deployment.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := after.Targets["local-shop"]; !ok {
		t.Fatal("refused offboard removed the local Target definition")
	}
}

// TestRemoteOffboardAbortsWhenCoreRefusesRevoke proves the fail-closed remote
// boundary: when the Core refuses the device self-revoke, offboarding aborts
// before any local change and reports the preserved state plus the explicit
// --confirm-device-revoked direction.
func TestRemoteOffboardAbortsWhenCoreRefusesRevoke(t *testing.T) {
	core, _, targetA, _, identityA, identityB, profileA, profileB := setupOffboardJourney(t)
	core.mu.Lock()
	core.rejected[offboardTestStationA] = true
	core.mu.Unlock()
	serialA := offboardDeviceSerial(t, filepath.Join(identityA, "certificate.pem"))

	out, err := runOffboardCLI(t, "--target", targetA, "--yes")
	if err == nil {
		t.Fatalf("offboard proceeded despite the Core refusing the revoke:\n%s", out)
	}
	if !strings.Contains(out+err.Error(), "--confirm-device-revoked") {
		t.Fatalf("refusal did not point at the explicit escape direction:\n%s\n%v", out, err)
	}
	for _, path := range []string{profileA, identityA, profileB, identityB} {
		if _, statErr := os.Lstat(path); statErr != nil {
			t.Fatalf("aborted offboard changed owned state at %s: %v", path, statErr)
		}
	}
	if coreRevoked(t, core, serialA) {
		t.Fatal("aborted offboard revoked a device identity")
	}
}

// TestRemoteOffboardConfirmDeviceRevokedSkipsLiveRevoke proves the explicit
// attestation path: with --confirm-device-revoked the command skips the live
// revoke (the Core already refuses the identity) and still removes exactly the
// owned local state, leaving the peer profile untouched.
func TestRemoteOffboardConfirmDeviceRevokedSkipsLiveRevoke(t *testing.T) {
	core, stateDir, targetA, targetB, identityA, _, profileA, profileB := setupOffboardJourney(t)
	serialA := offboardDeviceSerial(t, filepath.Join(identityA, "certificate.pem"))

	out, err := runOffboardCLI(t, "--target", targetA, "--yes", "--confirm-device-revoked")
	if err != nil {
		t.Fatalf("confirmed offboard failed: %v\noutput:\n%s", err, out)
	}
	if !strings.Contains(out, "Skipped the live device revoke") {
		t.Fatalf("confirmed offboard did not report the skipped revoke:\n%s", out)
	}
	if coreRevoked(t, core, serialA) {
		t.Fatal("confirmed offboard called the Core anyway")
	}
	if _, err := os.Lstat(profileA); !os.IsNotExist(err) {
		t.Fatalf("confirmed offboard kept profile A: %v", err)
	}
	if _, err := os.Lstat(identityA); !os.IsNotExist(err) {
		t.Fatalf("confirmed offboard kept identity A: %v", err)
	}
	if _, err := os.Lstat(profileB); err != nil {
		t.Fatalf("confirmed offboard removed profile B: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(stateDir, "remote-workstations", offboardTestTenantB+"-"+offboardTestStationB)); err != nil {
		t.Fatalf("confirmed offboard removed identity B: %v", err)
	}
	if _, ok := mustLoadOffboardConfig(t).Targets[targetB]; !ok {
		t.Fatal("confirmed offboard removed Target B")
	}
}

// TestRemoteOffboardRejectsForeignProfileVersion proves the local boundary
// stays fail-closed: a profile whose version is not owned by this client is
// never used to justify a removal.
func TestRemoteOffboardRejectsForeignProfileVersion(t *testing.T) {
	_, _, targetA, _, identityA, _, profileA, profileB := setupOffboardJourney(t)
	raw, err := os.ReadFile(profileA)
	if err != nil {
		t.Fatal(err)
	}
	tampered := strings.Replace(string(raw), remoteConnectionProfileVersion, "somebody.else/profile/v9", 1)
	if tampered == string(raw) {
		t.Fatal("profile version not found in profile.json")
	}
	if err := os.WriteFile(profileA, []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := runOffboardCLI(t, "--target", targetA, "--yes")
	if err == nil {
		t.Fatalf("foreign profile version was accepted:\n%s", out)
	}
	if _, statErr := os.Lstat(profileA); statErr != nil {
		t.Fatalf("rejected offboard removed the foreign profile: %v", statErr)
	}
	if _, statErr := os.Lstat(identityA); statErr != nil {
		t.Fatalf("rejected offboard removed the identity: %v", statErr)
	}
	if _, statErr := os.Lstat(profileB); statErr != nil {
		t.Fatalf("rejected offboard removed profile B: %v", statErr)
	}
}

func mustLoadOffboardConfig(t *testing.T) deployment.Config {
	t.Helper()
	cfg, err := deployment.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}
