package hostplatform

import (
	"os"
	"path/filepath"
	"strings"
)

// stateRootOverride is the isolated installation root. When set it selects a
// dedicated state directory for every BaseHarbor namespace instead of the
// ambient user configuration.
const stateRootOverride = "BASEHARBOR_STATE_DIR"

// StatePath resolves a BaseHarbor state directory using the shared XDG
// precedence that the host platform boundary owns. It preserves the historical
// Linux defaults and user overrides exactly:
//
//  1. BASEHARBOR_STATE_DIR when set (isolated installation root).
//  2. the configured XDG variable when set (user override).
//  3. the platform fallback: the user cache or home directory.
//
// The zero-resolution result (empty when no fallback resolves) is returned so
// callers keep their original fail-to-empty behaviour.
type StatePath struct {
	// xdgEnv is the XDG_* environment variable that provides the user
	// override for this namespace. It must be a single variable name such as
	// "XDG_DATA_HOME".
	xdgEnv string
	// xdgSubdir is the directory joined under the XDG variable when it is set.
	// It is empty when the XDG value itself is the namespace root.
	xdgSubdir string
	// fallbackKind selects the platform fallback directory. cache uses
	// os.UserCacheDir() (XDG_CACHE_HOME or ~/.cache); home uses
	// os.UserHomeDir(). The zero value is treated as home.
	fallbackKind fallbackKind
	// homeSubdir is joined under the user home directory for a home fallback.
	// It is empty when the bare home directory is the namespace root.
	homeSubdir string
	// isolatedSubdir is joined under the BASEHARBOR_STATE_DIR root when the
	// isolated installation root is selected. It is empty when the isolated
	// root itself is the namespace root.
	isolatedSubdir string
	// cacheSubdir is joined under the cache directory for a cache fallback.
	// It is empty when the cache directory itself is the namespace root.
	cacheSubdir string
}

// fallbackKind selects which platform directory a StatePath resolves when no
// override is set.
type fallbackKind byte

// CacheFallback resolves through os.UserCacheDir().
const CacheFallback fallbackKind = iota

// HomeFallback resolves through os.UserHomeDir().
const HomeFallback fallbackKind = iota + 1

// NewStatePath builds a StatePath resolver for one namespace. xdgEnv is the XDG
// variable that provides the user override; xdgSubdir is joined under it; the
// fallback selects the platform directory when no override is set (home by
// default, cache via os.UserCacheDir for a cache namespace). homeSubdir is
// joined under the user home directory for a home fallback.
func NewStatePath(xdgEnv, xdgSubdir, homeSubdir string, fallback fallbackKind) *StatePath {
	return &StatePath{xdgEnv: xdgEnv, xdgSubdir: xdgSubdir, homeSubdir: homeSubdir, fallbackKind: fallback}
}

// NewStatePathWithSubdirs builds a StatePath resolver with explicit isolated
// and cache subdirectory support. isolatedSubdir is joined under
// BASEHARBOR_STATE_DIR when the isolated installation root is selected.
// cacheSubdir is joined under the cache directory for a cache fallback.
// Both subdirs are optional (empty means no subdirectory).
func NewStatePathWithSubdirs(xdgEnv, xdgSubdir, homeSubdir, isolatedSubdir, cacheSubdir string, fallback fallbackKind) *StatePath {
	return &StatePath{
		xdgEnv:         xdgEnv,
		xdgSubdir:      xdgSubdir,
		fallbackKind:   fallback,
		homeSubdir:     homeSubdir,
		isolatedSubdir: isolatedSubdir,
		cacheSubdir:    cacheSubdir,
	}
}

// Root returns the resolved state directory. It returns an empty string only
// when neither an override nor a resolvable fallback is available.
func (s *StatePath) Root() string {
	if root := strings.TrimSpace(os.Getenv(stateRootOverride)); root != "" {
		base := filepath.Clean(root)
		if subdir := strings.TrimSpace(s.isolatedSubdir); subdir != "" {
			base = filepath.Join(base, filepath.FromSlash(subdir))
		}
		return base
	}
	if dir := strings.TrimSpace(os.Getenv(s.xdgEnv)); dir != "" {
		subdir := strings.TrimSpace(s.xdgSubdir)
		if subdir == "" {
			return dir
		}
		return filepath.Join(dir, filepath.FromSlash(subdir))
	}
	var base string
	switch s.fallbackKind {
	case CacheFallback:
		var err error
		base, err = os.UserCacheDir()
		if err != nil || strings.TrimSpace(base) == "" {
			base = ""
		} else if subdir := strings.TrimSpace(s.cacheSubdir); subdir != "" {
			base = filepath.Join(base, filepath.FromSlash(subdir))
		}
	default:
		var home string
		var err error
		home, err = os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			base = ""
		} else if s.homeSubdir == "" {
			base = home
		} else {
			base = filepath.Join(home, filepath.FromSlash(strings.TrimSpace(s.homeSubdir)))
		}
	}
	return base
}

// Isolated reports whether an isolated installation root was selected. Callers
// that must treat a selected state root differently (for example organisation
// ownership) can rely on this instead of re-reading the environment.
func Isolated() bool {
	return strings.TrimSpace(os.Getenv(stateRootOverride)) != ""
}
