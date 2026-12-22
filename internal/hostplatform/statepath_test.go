package hostplatform_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
)

// setSyntheticCacheHome configures an environment cache base that
// os.UserCacheDir resolves to a known absolute path on every supported lane,
// so the cache-fallback assertions below can compare against a synthetic base
// instead of a platform default. Linux honors XDG_CACHE_HOME; Darwin ignores
// XDG and falls back to $HOME/Library/Caches; Windows ignores XDG and returns
// %LocalAppData%. The XDG override keeps its documented precedence on Unix and
// the resolved base is returned so the caller asserts against it.
func setSyntheticCacheHome(t *testing.T) string {
	t.Helper()
	os.Unsetenv("BASEHARBOR_STATE_DIR")
	os.Unsetenv("XDG_RUNTIME_DIR")
	os.Unsetenv("XDG_CACHE_HOME")
	switch runtime.GOOS {
	case "darwin":
		// os.UserCacheDir returns $HOME/Library/Caches, so point HOME at the
		// synthetic base's parent; the Library/Caches suffix is then ignored by
		// the assertion, which compares the resolved base to that path.
		home := filepath.Join("/tmp", "xdg-home")
		t.Setenv("HOME", home)
		return filepath.Join(home, "Library", "Caches")
	case "windows":
		local := os.Getenv("LOCALAPPDATA")
		if local == "" {
			local = "C:/xdg/AppData/Local"
			t.Setenv("LOCALAPPDATA", local)
		}
		return local
	default:
		cache := os.Getenv("XDG_CACHE_HOME")
		if cache == "" {
			cache = "/tmp/xdg/cache"
			t.Setenv("XDG_CACHE_HOME", cache)
		}
		return cache
	}
}

// TestStatePathPrecedence verifies the shared XDG/home precedence that the host
// platform boundary owns for native Linux state paths. The outcomes match the
// historical defaults and user overrides the CLI relied on before the boundary.
func TestStatePathPrecedence(t *testing.T) {
	t.Run("isolated state root wins over everything", func(t *testing.T) {
		t.Setenv("BASEHARBOR_STATE_DIR", "/opt/isolated/state")
		t.Setenv("XDG_DATA_HOME", "/tmp/xdg/data")

		got := hostplatform.NewStatePath("XDG_DATA_HOME", "baseharbor", ".local/share/baseharbor", hostplatform.HomeFallback).Root()
		want := filepath.Clean("/opt/isolated/state")
		if got != want {
			t.Fatalf("isolated root = %q, want %q", got, want)
		}
	})

	t.Run("XDG override without isolated root", func(t *testing.T) {
		os.Unsetenv("BASEHARBOR_STATE_DIR")
		t.Setenv("XDG_DATA_HOME", "/tmp/xdg/data")

		got := hostplatform.NewStatePath("XDG_DATA_HOME", "baseharbor", ".local/share/baseharbor", hostplatform.HomeFallback).Root()
		want := filepath.Join("/tmp/xdg/data", "baseharbor")
		if got != want {
			t.Fatalf("xdg override root = %q, want %q", got, want)
		}
	})

	t.Run("home fallback uses the real home directory", func(t *testing.T) {
		os.Unsetenv("BASEHARBOR_STATE_DIR")
		os.Unsetenv("XDG_DATA_HOME")

		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			t.Skip("no usable home directory in this environment")
		}
		got := hostplatform.NewStatePath("XDG_DATA_HOME", "baseharbor", ".local/share/baseharbor", hostplatform.HomeFallback).Root()
		want := filepath.Join(home, ".local/share/baseharbor")
		if got != want {
			t.Fatalf("home fallback root = %q, want %q", got, want)
		}
	})

	t.Run("cache fallback uses os.UserCacheDir", func(t *testing.T) {
		cacheBase := setSyntheticCacheHome(t)

		got := hostplatform.NewStatePath("XDG_RUNTIME_DIR", "baseharbor", "sessions", hostplatform.CacheFallback).Root()
		if got != cacheBase {
			t.Fatalf("cache fallback = %q, want %q", got, cacheBase)
		}
	})
}

// TestStatePathIsolated confirms the isolated-root predicate matches the
// production BASEHARBOR_STATE_DIR override.
func TestStatePathIsolated(t *testing.T) {
	os.Unsetenv("BASEHARBOR_STATE_DIR")
	if hostplatform.Isolated() {
		t.Fatal("expected non-isolated without BASEHARBOR_STATE_DIR")
	}
	t.Setenv("BASEHARBOR_STATE_DIR", "/opt/isolated/state")
	if !hostplatform.Isolated() {
		t.Fatal("expected isolated when BASEHARBOR_STATE_DIR is set")
	}
}

// TestDefaultBrowserOpenSelection verifies that the host platform boundary
// centralises the per-platform launcher command without duplicating the GOOS
// switch at each call site.
func TestDefaultBrowserOpenSelection(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		t.Skip("unsupported launch platform for this test")
	}

	launched := make(chan string, 1)
	open := hostplatform.NewDefaultBrowserOpen(func(_ context.Context, command string, args []string) error {
		launched <- command
		return nil
	})

	if err := open.OpenURL("https://operator.example/authorize"); err != nil {
		t.Fatalf("OpenURL error: %v", err)
	}

	select {
	case command := <-launched:
		if command == "" {
			t.Fatal("launcher received an empty command")
		}
	case <-time.After(time.Second):
		t.Fatal("browser launcher was not invoked")
	}
}

// TestBrowserOpenRejectsMissingLauncher ensures a failing launcher surfaces an
// error instead of being swallowed by the boundary.
func TestBrowserOpenRejectsMissingLauncher(t *testing.T) {
	open := hostplatform.NewDefaultBrowserOpen(func(_ context.Context, _ string, _ []string) error {
		return context.Canceled
	})
	if err := open.OpenURL("https://operator.example/authorize"); err == nil {
		t.Fatal("expected error from failing launcher")
	}
}

// TestStatePathWithSubdirs verifies the extended StatePath resolver that
// supports optional isolated and cache subdirectories for namespaces that need
// nested state roots (e.g. operator sessions under cache/sessions).
func TestStatePathWithSubdirs(t *testing.T) {
	t.Run("isolated root with isolated subdir", func(t *testing.T) {
		t.Setenv("BASEHARBOR_STATE_DIR", "/opt/isolated")
		os.Unsetenv("XDG_RUNTIME_DIR")

		got := hostplatform.NewStatePathWithSubdirs(
			"XDG_RUNTIME_DIR", "baseharbor", "",
			"cache/sessions", "baseharbor/sessions",
			hostplatform.CacheFallback,
		).Root()
		want := filepath.Join("/opt/isolated", "cache", "sessions")
		if got != want {
			t.Fatalf("isolated with subdir = %q, want %q", got, want)
		}
	})

	t.Run("XDG override with xdg subdir", func(t *testing.T) {
		os.Unsetenv("BASEHARBOR_STATE_DIR")
		t.Setenv("XDG_RUNTIME_DIR", "/tmp/xdg/runtime")

		got := hostplatform.NewStatePathWithSubdirs(
			"XDG_RUNTIME_DIR", "baseharbor", "",
			"cache/sessions", "baseharbor/sessions",
			hostplatform.CacheFallback,
		).Root()
		want := filepath.Join("/tmp/xdg/runtime", "baseharbor")
		if got != want {
			t.Fatalf("xdg override with subdir = %q, want %q", got, want)
		}
	})

	t.Run("cache fallback with cache subdir", func(t *testing.T) {
		cacheBase := setSyntheticCacheHome(t)

		got := hostplatform.NewStatePathWithSubdirs(
			"XDG_RUNTIME_DIR", "baseharbor", "",
			"cache/sessions", "baseharbor/sessions",
			hostplatform.CacheFallback,
		).Root()
		want := filepath.Join(cacheBase, "baseharbor", "sessions")
		if got != want {
			t.Fatalf("cache fallback with subdir = %q, want %q", got, want)
		}
	})
}
