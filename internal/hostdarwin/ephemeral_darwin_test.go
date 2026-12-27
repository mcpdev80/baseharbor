//go:build darwin

package darwin

import (
	"os"
	"path/filepath"
	"testing"
)

// TestDarwinHostAdapterSecureMaterial verifies ephemeral materials are written
// to the adapter's isolated directory with 0600 permissions and are really
// deleted on revoke, so nothing lingers after use.
func TestDarwinHostAdapterSecureMaterial(t *testing.T) {
	adapter := NewHostAdapter()
	dir := t.TempDir()
	adapter.SetEphemeralDirForTest(dir)

	material := NewSecureMaterialForAdapter(adapter)
	handle, err := material.Create([]byte("darwin ephemeral secret"))
	if err != nil {
		t.Fatalf("SecureMaterial.Create: %v", err)
	}
	if handle.ID() == "" {
		t.Error("ephemeral handle has no identifier")
	}

	concrete, ok := handle.(*ephemeralHandle)
	if !ok || concrete == nil {
		t.Fatal("material returned a handle without a concrete path")
	}
	// The material must be written into the isolated directory, never the
	// process temp dir.
	if base := filepath.Base(concrete.path); base != filepath.Base(concrete.path) || !filepath.IsAbs(concrete.path) {
		t.Fatalf("ephemeral path is not absolute: %q", concrete.path)
	}
	if filepath.Dir(concrete.path) != dir {
		t.Fatalf("ephemeral path %q is outside the isolated dir %q", concrete.path, dir)
	}

	info, err := os.Stat(concrete.path)
	if err != nil {
		t.Fatalf("stat ephemeral material: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("ephemeral material mode = %o, want 0600", perm)
	}

	if err := material.Revoke(handle); err != nil {
		t.Fatalf("SecureMaterial.Revoke: %v", err)
	}

	// The file must be really gone after revoke, not merely detached from the
	// handle, so no secret lingers on disk.
	if _, err := os.Stat(concrete.path); !os.IsNotExist(err) {
		t.Errorf("ephemeral material still exists after revoke: err=%v", err)
	}

	// Re-revoking a cleared handle is idempotent.
	if err := material.Revoke(handle); err != nil {
		t.Fatalf("SecureMaterial.Revoke idempotent: %v", err)
	}
}
