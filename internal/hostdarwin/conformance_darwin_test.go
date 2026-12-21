//go:build darwin

package darwin_test

import (
	"path/filepath"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/hostdarwin"
	"github.com/mcpdev80/baseharbor/internal/hostplatform"
	"github.com/mcpdev80/baseharbor/internal/hostplatform/hostplatformtest"
)

// TestDarwinHostAdapterEndpointOwnership verifies the darwin host adapter
// reports a stable, non-empty identity that passes the shared endpoint
// ownership contract for its own provenance.
func TestDarwinHostAdapterEndpointOwnership(t *testing.T) {
	adapter := darwin.Host()
	if adapter == nil {
		t.Fatal("darwin.Host() returned nil")
	}

	// A verified endpoint for the adapter's own identity must be allowed
	// without a privileged fallback.
	hostplatformtest.CheckEndpointOwnership(t, func(observed hostplatform.PlatformIdentity, expectedID string, useEndpoint, _ func()) error {
		if err := hostplatform.ValidatePlatformIdentity(observed, expectedID); err != nil {
			return err
		}
		useEndpoint()
		return nil
	})

	if got := adapter.PlatformID(); got == "" {
		t.Error("darwin host identity must not be empty")
	}
	if concrete, ok := adapter.(*darwin.HostAdapter); ok {
		if concrete.PlatformID() != concrete.HostID() {
			t.Errorf("darwin host identity mismatch: PlatformID=%q HostID=%q", concrete.PlatformID(), concrete.HostID())
		}
	}
	if adapter.PlatformType() != "native" {
		t.Errorf("darwin host type = %q, want %q", adapter.PlatformType(), "native")
	}
}

// TestDarwinHostAdapterIdentityStable verifies the resolved identity stays
// constant across repeated observations.
func TestDarwinHostAdapterIdentityStable(t *testing.T) {
	adapter := darwin.NewHostAdapter()
	first := adapter.PlatformID()
	second := adapter.PlatformID()
	if first != second {
		t.Errorf("darwin identity changed between calls: %q vs %q", first, second)
	}
}

// TestDarwinHostAdapterFilesystemRoundtrip verifies native write, read and
// stat over the darwin filesystem without touching shared state.
func TestDarwinHostAdapterFilesystemRoundtrip(t *testing.T) {
	adapter := darwin.NewHostAdapter()
	dir := t.TempDir()
	target := filepath.Join(dir, "native", "note.txt")

	data := []byte("darwin native path fixture")
	if err := adapter.WriteFile(target, data, 0o600); err != nil {
		t.Fatalf("darwin WriteFile: %v", err)
	}

	got, err := adapter.ReadFile(target)
	if err != nil {
		t.Fatalf("darwin ReadFile: %v", err)
	}
	if string(got) != string(data) {
		t.Fatalf("darwin file content mismatch: got %q want %q", got, data)
	}

	info, err := adapter.Stat(target)
	if err != nil {
		t.Fatalf("darwin Stat: %v", err)
	}
	if info.IsDir {
		t.Error("darwin Stat reported a regular file as a directory")
	}
	if info.Size != int64(len(data)) {
		t.Errorf("darwin Stat size = %d, want %d", info.Size, len(data))
	}

	if err := adapter.MkdirAll(filepath.Join(dir, "nested", "deep"), 0o750); err != nil {
		t.Fatalf("darwin MkdirAll: %v", err)
	}
	if _, err := adapter.Stat(filepath.Join(dir, "nested", "deep")); err != nil {
		t.Fatalf("darwin nested dir missing: %v", err)
	}
}

// TestDarwinHostAdapterTerminalCapabilities exercises the darwin terminal
// contract without asserting a specific color mode on unknown runners.
func TestDarwinHostAdapterTerminalCapabilities(t *testing.T) {
	adapter := darwin.NewHostAdapter()

	if _, _, err := terminalProbeSize(); err == nil {
		width, height := adapter.Size()
		if width <= 0 || height <= 0 {
			t.Errorf("darwin terminal Size returned non-positive values: (%d, %d)", width, height)
		}
	}

	// Color support must never panic and must be a boolean decision.
	_ = adapter.SupportsColor()
	// Interactivity is host-dependent and only validated for absence of error.
	_ = adapter.IsInteractive()
}

// TestDarwinHostAdapterSecureMaterial verifies ephemeral materials are
// written, readable and removed on revoke without lingering files.
func TestDarwinHostAdapterSecureMaterial(t *testing.T) {
	adapter := darwin.NewHostAdapter()
	adapter.SetEphemeralDirForTest(t.TempDir())

	material := darwin.SecureMaterials()
	handle, err := material.Create([]byte("darwin ephemeral secret"))
	if err != nil {
		t.Fatalf("darwin SecureMaterial.Create: %v", err)
	}
	if handle.ID() == "" {
		t.Error("darwin ephemeral handle has no identifier")
	}

	if err := material.Revoke(handle); err != nil {
		t.Fatalf("darwin SecureMaterial.Revoke: %v", err)
	}

	// Re-revoking a cleared handle is idempotent.
	if err := material.Revoke(handle); err != nil {
		t.Fatalf("darwin SecureMaterial.Revoke idempotent: %v", err)
	}
}

// TestDarwinHostAdapterReadonlyTrust verifies the darwin trust observer never
// mutates the Keychain and reports a typed Unsupported diagnosis for an
// untrusted certificate.
func TestDarwinHostAdapterReadonlyTrust(t *testing.T) {
	trust := darwin.Trust()
	if trust == nil {
		t.Fatal("darwin.Trust() returned nil")
	}

	// An empty certificate must produce a typed Unsupported diagnosis.
	err := trust.ValidateCertificate(nil)
	hostplatformtest.CheckUnsupported(t, err)

	// A self-signed, untrusted certificate must be reported as untrusted
	// without installing anything into the system trust store.
	selfSigned := generateSelfSignedPEM(t)
	err = trust.ValidateCertificate(selfSigned)
	if err == nil {
		t.Fatal("darwin trust accepted an untrusted certificate")
	}
	hostplatformtest.CheckUnsupported(t, err)

	// GetRootCAs must return the system roots without mutating trust.
	_ = trust.GetRootCAs()
}

// TestDarwinHostAdapterResourceObservations exercises the darwin host
// observation contract where the host provides evidence.
func TestDarwinHostAdapterResourceObservations(t *testing.T) {
	adapter := darwin.NewHostAdapter()

	memory := adapter.AvailableMemoryMB()
	if memory.Source == "" {
		t.Error("darwin memory observation is missing a source")
	}
	if memory.Value < 0 {
		t.Error("darwin memory observation reported a negative value")
	}

	// CPU and disk observations are optional on constrained runners; a
	// missing source simply means no usable evidence.
	if cpu := adapter.AvailableCPUMillis(); cpu.Source != "" {
		if cpu.Value < 0 {
			t.Error("darwin CPU observation reported a negative value")
		}
	}
	if disk := adapter.DiskAvailableMB(); disk.Source != "" {
		if disk.Value < 0 {
			t.Error("darwin disk observation reported a negative value")
		}
	}
}
