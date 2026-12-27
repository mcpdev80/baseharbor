package operatorauth

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSessionPathResolvesStateRoot verifies that SessionPath uses the shared
// host platform boundary to resolve the operator session state root, preserving
// the historical XDG_RUNTIME_DIR precedence and os.UserCacheDir() fallback.
func TestSessionPathResolvesStateRoot(t *testing.T) {
	t.Run("isolated state root with cache/sessions subdir", func(t *testing.T) {
		t.Setenv("BASEHARBOR_STATE_DIR", "/opt/isolated")
		// Clear XDG_RUNTIME_DIR to ensure isolated root wins
		os.Unsetenv("XDG_RUNTIME_DIR")

		path, err := SessionPath("local", "test")
		if err != nil {
			t.Fatalf("SessionPath error: %v", err)
		}
		expected := filepath.Join("/opt/isolated", "cache", "sessions", "operator-local-test.json")
		if path != expected {
			t.Fatalf("SessionPath = %q, want %q", path, expected)
		}
	})

	t.Run("XDG_RUNTIME_DIR precedence over cache", func(t *testing.T) {
		os.Unsetenv("BASEHARBOR_STATE_DIR")
		runtimeDir := t.TempDir()
		t.Setenv("XDG_RUNTIME_DIR", runtimeDir)

		path, err := SessionPath("dev", "staging")
		if err != nil {
			t.Fatalf("SessionPath error: %v", err)
		}
		expected := filepath.Join(runtimeDir, "baseharbor", "operator-dev-staging.json")
		if path != expected {
			t.Fatalf("SessionPath = %q, want %q", path, expected)
		}
	})

	t.Run("cache fallback with baseharbor/sessions subdir", func(t *testing.T) {
		os.Unsetenv("BASEHARBOR_STATE_DIR")
		os.Unsetenv("XDG_RUNTIME_DIR")
		cacheDir := t.TempDir()
		t.Setenv("XDG_CACHE_HOME", cacheDir)

		path, err := SessionPath("prod", "live")
		if err != nil {
			t.Fatalf("SessionPath error: %v", err)
		}
		expected := filepath.Join(cacheDir, "baseharbor", "sessions", "operator-prod-live.json")
		if path != expected {
			t.Fatalf("SessionPath = %q, want %q", path, expected)
		}
	})

	t.Run("error when no state directory available", func(t *testing.T) {
		os.Unsetenv("BASEHARBOR_STATE_DIR")
		os.Unsetenv("XDG_RUNTIME_DIR")
		os.Unsetenv("XDG_CACHE_HOME")
		// Unset HOME to ensure os.UserCacheDir() fails
		originalHome := os.Getenv("HOME")
		os.Unsetenv("HOME")
		defer func() {
			if originalHome != "" {
				os.Setenv("HOME", originalHome)
			}
		}()

		_, err := SessionPath("local", "test")
		if err == nil {
			t.Fatal("expected error when no state directory available, got nil")
		}
		if !strings.Contains(err.Error(), "cannot resolve operator session state root") {
			t.Fatalf("unexpected error message: %v", err)
		}
	})
}
