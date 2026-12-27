package hosttrust

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
	"github.com/mcpdev80/baseharbor/internal/hostplatform/hostplatformtest"
)

// withTrustVerifier swaps the system trust verification seam for one test.
func withTrustVerifier(t *testing.T, verify func(*x509.Certificate) (bool, error)) {
	t.Helper()
	saved := systemTrustVerifier
	systemTrustVerifier = verify
	t.Cleanup(func() { systemTrustVerifier = saved })
}

// requireUnprivileged skips permission-denial tests when running as root,
// where file permissions never deny access.
func requireUnprivileged(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("permission denial requires an unprivileged user")
	}
}

func TestSystemTrustStoreAcceptsTrustedCertificate(t *testing.T) {
	withTrustVerifier(t, func(*x509.Certificate) (bool, error) { return true, nil })
	if err := (SystemTrustStore{}).ValidateCertificate(testCA(t, "host trusted CA")); err != nil {
		t.Fatalf("trusted certificate rejected: %v", err)
	}
}

func TestSystemTrustStoreUntrustedCertificateIsAVerdict(t *testing.T) {
	withTrustVerifier(t, func(*x509.Certificate) (bool, error) { return false, nil })
	err := (SystemTrustStore{}).ValidateCertificate(testCA(t, "unknown CA"))
	if err == nil {
		t.Fatal("untrusted certificate accepted")
	}
	var unsupported *hostplatform.Unsupported
	if errors.As(err, &unsupported) {
		t.Fatal("an untrusted certificate is a verdict, not an unavailable capability")
	}
	if !strings.Contains(err.Error(), "not trusted") {
		t.Fatalf("missing trust verdict in %q", err.Error())
	}
}

func TestSystemTrustStoreUnreadableTrustPoolFailsClosed(t *testing.T) {
	withTrustVerifier(t, func(*x509.Certificate) (bool, error) {
		return false, errors.New("load system trust store: permission denied")
	})
	err := (SystemTrustStore{}).ValidateCertificate(testCA(t, "any CA"))
	if err == nil {
		t.Fatal("unreadable trust pool must fail closed")
	}
	hostplatformtest.CheckUnsupported(t, err)
	var unsupported *hostplatform.Unsupported
	if !errors.As(err, &unsupported) || unsupported.CapabilityName != TrustValidateCapability {
		t.Fatalf("unexpected capability diagnosis: %v", err)
	}
}

func TestSystemTrustStoreRejectsMalformedCertificate(t *testing.T) {
	reached := false
	withTrustVerifier(t, func(*x509.Certificate) (bool, error) {
		reached = true
		return true, nil
	})
	if err := (SystemTrustStore{}).ValidateCertificate([]byte("not a certificate")); err == nil {
		t.Fatal("malformed certificate accepted")
	} else if reached {
		t.Fatal("malformed certificate reached the trust pool")
	}
}

func TestSystemTrustStoreGetRootCAsObservesBundleReadOnly(t *testing.T) {
	dir := t.TempDir()
	bundle := filepath.Join(dir, "ca-bundle.crt")
	first, second := testCA(t, "root one"), testCA(t, "root two")
	data := append(append([]byte{}, first...), second...)
	data = append(data, []byte("trailing non-PEM noise")...)
	if err := os.WriteFile(bundle, data, 0o644); err != nil {
		t.Fatal(err)
	}
	saved := systemBundlePaths
	systemBundlePaths = func() []string {
		return []string{filepath.Join(dir, "absent.crt"), bundle}
	}
	t.Cleanup(func() { systemBundlePaths = saved })

	roots := (SystemTrustStore{}).GetRootCAs()
	if len(roots) != 2 {
		t.Fatalf("observed %d roots, want 2", len(roots))
	}
	for _, root := range roots {
		if _, _, err := ParseCA(root); err != nil {
			t.Fatalf("observed root is not a parseable CA: %v", err)
		}
	}
	after, err := os.ReadFile(bundle)
	if err != nil || !bytes.Equal(after, data) {
		t.Fatal("root observation modified the trust bundle")
	}
}

func TestSystemTrustStoreGetRootCAsWithoutReadableBundle(t *testing.T) {
	saved := systemBundlePaths
	systemBundlePaths = func() []string {
		return []string{filepath.Join(t.TempDir(), "absent.crt")}
	}
	t.Cleanup(func() { systemBundlePaths = saved })
	if roots := (SystemTrustStore{}).GetRootCAs(); len(roots) != 0 {
		t.Fatalf("unavailable bundle must observe no roots, got %d", len(roots))
	}
}

func TestSystemTrustCapabilityMatchesDetectedBackend(t *testing.T) {
	saved := systemTrustBackendProbe
	t.Cleanup(func() { systemTrustBackendProbe = saved })

	systemTrustBackendProbe = func() (Backend, error) { return nil, nil }
	if capability := SystemTrustCapability(); !capability.Supported || capability.Name != TrustInstallCapability {
		t.Fatalf("detected backend must report a supported install capability: %+v", capability)
	}

	systemTrustBackendProbe = func() (Backend, error) {
		return nil, errors.New("no supported Linux system trust updater found")
	}
	capability := SystemTrustCapability()
	if capability.Supported {
		t.Fatal("missing trust updater must not report a supported install capability")
	}
	for _, field := range []struct{ name, value string }{
		{"cause", capability.Cause},
		{"remediation", capability.Remediation},
		{"next action", capability.NextAction},
	} {
		if strings.TrimSpace(field.value) == "" {
			t.Fatalf("unsupported capability lacks %s: %+v", field.name, capability)
		}
	}
	if strings.EqualFold(strings.TrimSpace(capability.Remediation), strings.TrimSpace(capability.Cause)) {
		t.Fatal("capability remediation repeats the cause")
	}
}

func TestBrowserTrustCapabilityReportsTypedDiagnosis(t *testing.T) {
	saved := browserTrustProbe
	t.Cleanup(func() { browserTrustProbe = saved })

	browserTrustProbe = func() ([]string, bool, error) { return nil, false, errors.New("home unreadable") }
	capability := BrowserTrustCapability()
	if capability.Supported || capability.Name != TrustBrowserCapability {
		t.Fatalf("unobservable browser trust must not be supported: %+v", capability)
	}
	if !strings.Contains(capability.Cause, "home unreadable") {
		t.Fatalf("missing observed cause: %+v", capability)
	}

	browserTrustProbe = func() ([]string, bool, error) { return nil, true, nil }
	if capability := BrowserTrustCapability(); capability.Supported ||
		!strings.Contains(capability.Cause, "no existing supported browser certificate database") {
		t.Fatalf("missing databases must report the typed diagnosis: %+v", capability)
	}

	browserTrustProbe = func() ([]string, bool, error) { return []string{"/db"}, false, nil }
	if capability := BrowserTrustCapability(); capability.Supported ||
		!strings.Contains(capability.Cause, "certutil") {
		t.Fatalf("missing certutil must report the typed diagnosis: %+v", capability)
	}

	browserTrustProbe = func() ([]string, bool, error) { return []string{"/db"}, true, nil }
	if capability := BrowserTrustCapability(); !capability.Supported {
		t.Fatalf("supported browser trust must report supported: %+v", capability)
	}
}

func TestInstallFailsClosedWhenStateDirectoryDeniesWrite(t *testing.T) {
	requireUnprivileged(t)
	stateDir := t.TempDir()
	anchors := t.TempDir()
	backend := &fakeBackend{root: anchors, name: "fake"}
	withTrustVerifier(t, func(*x509.Certificate) (bool, error) { return false, nil })

	if err := os.Chmod(stateDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(stateDir, 0o700) })

	status, err := Install(context.Background(), stateDir, testCA(t, "denied permission CA"), "test://issuer", backend)
	if err == nil {
		t.Fatalf("installation succeeded despite denied write permission: %+v", status)
	}
	if _, statErr := os.Lstat(filepath.Join(stateDir, "host-trust.json")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("ownership state was written despite denied permissions")
	}
	entries, readErr := os.ReadDir(anchors)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("anchor installed despite denied ownership state: %v", entries)
	}
}

func TestInspectFailsClosedWhenOwnershipStateIsUnreadable(t *testing.T) {
	requireUnprivileged(t)
	dir := t.TempDir()
	statePath := filepath.Join(dir, "host-trust.json")
	if err := os.WriteFile(statePath, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(statePath, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(statePath, 0o600) })

	_, err := Inspect(dir, testCA(t, "state denial CA"))
	if err == nil {
		t.Fatal("unreadable ownership state must fail closed")
	}
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("missing permission diagnosis: %v", err)
	}
}

func TestInspectRecordedReportsUnreadableAnchor(t *testing.T) {
	requireUnprivileged(t)
	dir := t.TempDir()
	anchor := filepath.Join(dir, "baseharbor-0123456789abcdef.crt")
	ca := testCA(t, "unreadable anchor")
	if err := os.WriteFile(anchor, ca, 0o600); err != nil {
		t.Fatal(err)
	}
	_, fingerprint, err := ParseCA(ca)
	if err != nil {
		t.Fatal(err)
	}
	state, err := json.Marshal(State{Version: stateVersion, Anchors: []AnchorRecord{
		{Fingerprint: fingerprint, Backend: "linux-update-ca-certificates", Path: anchor},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "host-trust.json"), state, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(anchor, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(anchor, 0o600) })

	statuses, err := InspectRecorded(dir)
	if err == nil {
		t.Fatalf("unreadable anchor reported success: %+v", statuses)
	}
	if !strings.Contains(err.Error(), "unreadable") {
		t.Fatalf("missing actionable permission diagnosis: %v", err)
	}
}

func TestTrustStatusDiagnosticsNeverMutateHostTrust(t *testing.T) {
	dir := t.TempDir()
	anchorDir := t.TempDir()
	backend := &fakeBackend{root: anchorDir, name: "fake"}
	withTrustVerifier(t, func(*x509.Certificate) (bool, error) { return false, nil })

	ca := testCA(t, "read-only diagnosis CA")
	if _, err := Install(context.Background(), dir, ca, "test://issuer", backend); err != nil {
		t.Fatal(err)
	}
	before, err := snapshotTrustTree(dir)
	if err != nil {
		t.Fatal(err)
	}
	anchorsBefore, err := snapshotTrustTree(anchorDir)
	if err != nil {
		t.Fatal(err)
	}

	statuses, err := InspectRecorded(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || statuses[0].State != "verified" || statuses[0].Trusted {
		t.Fatalf("unexpected recorded diagnosis: %+v", statuses)
	}
	status, err := Inspect(dir, ca)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Owned || status.Trusted {
		t.Fatalf("unexpected inspected status: %+v", status)
	}

	after, err := snapshotTrustTree(dir)
	if err != nil {
		t.Fatal(err)
	}
	anchorsAfter, err := snapshotTrustTree(anchorDir)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatal("read-only trust diagnosis modified the ownership state")
	}
	if !reflect.DeepEqual(anchorsBefore, anchorsAfter) {
		t.Fatal("read-only trust diagnosis modified the installed anchors")
	}
}

// snapshotTrustTree records every relative path, content and mode under root
// so a read-only operation can be proven not to mutate anything.
func snapshotTrustTree(root string) (map[string]snapshotEntry, error) {
	snapshot := map[string]snapshotEntry{}
	err := filepath.Walk(root, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		entry := snapshotEntry{Mode: info.Mode(), IsDir: info.IsDir()}
		if !info.IsDir() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			entry.Content = data
		}
		snapshot[relative] = entry
		return nil
	})
	if err != nil {
		return nil, err
	}
	return snapshot, nil
}

type snapshotEntry struct {
	Mode    os.FileMode
	IsDir   bool
	Content []byte
}
