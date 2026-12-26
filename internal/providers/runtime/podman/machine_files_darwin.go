package podman

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const localMachinePlatform = true

func verifyMachineFiles(home string, uid int, name, config, identity, socket string) ([3]os.FileInfo, error) {
	var witness [3]os.FileInfo
	temporary := filepath.Clean(os.TempDir())
	configHome := os.Getenv("XDG_CONFIG_HOME")
	if configHome == "" {
		configHome = filepath.Join(home, ".config")
	}
	dataHome := os.Getenv("XDG_DATA_HOME")
	if dataHome == "" {
		dataHome = filepath.Join(home, ".local", "share")
	}
	if !filepath.IsAbs(home) || filepath.Clean(home) != home ||
		!machinePathBelow(home, configHome) || !machinePathBelow(home, dataHome) ||
		config != filepath.Join(configHome, "containers", "podman", "machine", "applehv") ||
		identity != filepath.Join(dataHome, "containers", "podman", "machine", "machine") ||
		socket != filepath.Join(temporary, "podman", name+"-api.sock") {
		return witness, machineAuthorityError("the Machine config, identity or API socket is outside the user-owned Podman paths")
	}
	// macOS exposes /var as a system-owned symlink to /private/var.
	// Resolve that prefix alone. Reject other aliases and symlinks before
	// opening any of these paths.
	if strings.HasPrefix(temporary, "/var/") {
		temporary = "/private" + temporary
		socket = "/private" + socket
	}
	if !strings.HasPrefix(temporary, "/private/var/folders/") {
		return witness, machineAuthorityError("the Machine API socket is outside the macOS per-user temporary directory")
	}
	for _, base := range []string{home, temporary} {
		for current := base; current != "/"; current = filepath.Dir(current) {
			stat, err := os.Lstat(current)
			if err != nil || !stat.IsDir() {
				return witness, machineAuthorityError("the Machine's private user directories could not be verified")
			}
			owner, ok := stat.Sys().(*syscall.Stat_t)
			if !ok || (owner.Uid != 0 && owner.Uid != uint32(uid)) || stat.Mode().Perm()&0o022 != 0 ||
				current == base && owner.Uid != uint32(uid) {
				return witness, machineAuthorityError("the Machine's private user directories are shared or owned by another user")
			}
		}
	}
	paths := []struct {
		base, path string
		kind       os.FileMode
	}{
		{home, filepath.Join(config, name+".json"), 0},
		{home, identity, 0},
		{temporary, socket, os.ModeSocket},
	}
	for index, entry := range paths {
		stat, err := os.Lstat(entry.path)
		if err != nil || stat.Mode().Type() != entry.kind || index == 1 && stat.Mode().Perm()&0o077 != 0 {
			return witness, machineAuthorityError("the Machine config, identity or API socket cannot be attributed to the current user")
		}
		owner, ok := stat.Sys().(*syscall.Stat_t)
		if !ok || owner.Uid != uint32(uid) || index < 2 && stat.Mode().Perm()&0o022 != 0 {
			return witness, machineAuthorityError("the Machine config, identity or API socket is shared or foreign")
		}
		privateSocketPath := false
		for current := filepath.Dir(entry.path); current != entry.base; current = filepath.Dir(current) {
			dir, err := os.Lstat(current)
			if err != nil || !dir.IsDir() || dir.Mode().Perm()&0o022 != 0 {
				return witness, machineAuthorityError("the Machine config, identity or API socket traverses an unsafe directory")
			}
			dirOwner, ok := dir.Sys().(*syscall.Stat_t)
			if !ok || dirOwner.Uid != uint32(uid) {
				return witness, machineAuthorityError("the Machine config, identity or API socket has a foreign directory")
			}
			privateSocketPath = privateSocketPath || dir.Mode().Perm()&0o077 == 0
		}
		if index == 2 && !privateSocketPath {
			dir, err := os.Lstat(entry.base)
			if err != nil || dir.Mode().Perm()&0o077 != 0 {
				return witness, machineAuthorityError("the Machine API socket is not in a private user directory")
			}
		}
		witness[index] = stat
	}
	return witness, nil
}

func machinePathBelow(parent, name string) bool {
	path, err := filepath.Rel(parent, name)
	return err == nil && path != "." && path != ".." && !strings.HasPrefix(path, "../") && filepath.Clean(name) == name
}
