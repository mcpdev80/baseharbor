package podman

import (
	"os"
	"path/filepath"
	"strings"
)

// filterPodmanStorageEnv removes the BaseHarbor application-scoped
// XDG_CONFIG_HOME/XDG_DATA_HOME overrides from env when command resolves to
// podman. BaseHarbor isolates those directories for its own state, but every
// Podman command must resolve the default host storage locations that the
// user systemd Quadlet generator and its units use. Leaking an isolated
// XDG_DATA_HOME into a Podman probe (for example podman volume exists) would
// query an empty application storage instead of the host storage and report
// resources that systemd --user actually created as missing (runtime gate:
// Executed podman · lifecycle).
func filterPodmanStorageEnv(command string, env []string) []string {
	if filepath.Base(strings.TrimSpace(command)) != "podman" {
		return env
	}
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		if strings.HasPrefix(entry, "XDG_CONFIG_HOME=") || strings.HasPrefix(entry, "XDG_DATA_HOME=") {
			continue
		}
		filtered = append(filtered, entry)
	}
	return filtered
}

func runtimeCommandEnv(command string) []string {
	return filterPodmanStorageEnv(command, os.Environ())
}
