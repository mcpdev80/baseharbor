package runtime

import (
	"os"
	"strings"
)

// supportedRuntimeComposeEnv lists the ambient process-environment variables the
// Docker Compose runtime is documented to honour as explicit inputs (card
// 0428-316, hunt H-V43 FUND-B). These are BaseHarbor-declared, operator-supplied
// overrides, not inherited host process values. Any other ambient variable is
// an unapproved inherited value and is dropped from the Compose child process
// environment so it can neither be expanded into a rendered Compose value nor
// reach a running container. The documented support list is intentionally
// minimal: BaseHarbor does not inherit arbitrary host environment. The Podman
// path keeps its own allowlist in internal/providers/runtime/podman/command_env.go
// and the two paths are bound independently.
var supportedRuntimeComposeEnv = map[string]struct{}{
	"BASEHARBOR_RUNTIME_IMAGE": {},
}

func supportedRuntimeEnvAllowed(key string) bool {
	_, ok := supportedRuntimeComposeEnv[key]
	return ok
}

// composeRuntimeCommandEnv builds the environment for a Docker Compose child
// process from the ambient process environment. Only BaseHarbor's own XDG
// isolation knobs and the documented, explicitly supported runtime inputs are
// inherited; every other ambient variable is an unapproved inherited secret or
// config value that is dropped instead of expanded by the compose child or
// passed to a container (card 0428-316, hunt H-V43 FUND-B, fail closed).
func composeRuntimeCommandEnv(command string) []string {
	env := os.Environ()
	result := make([]string, 0, len(env))
	for _, entry := range env {
		if strings.HasPrefix(entry, "XDG_CONFIG_HOME=") || strings.HasPrefix(entry, "XDG_DATA_HOME=") {
			continue
		}
		key, _, ok := strings.Cut(entry, "=")
		if ok && supportedRuntimeEnvAllowed(key) {
			result = append(result, entry)
			continue
		}
		// Unapproved inherited ambient value: drop it so the compose child
		// cannot expand it into a rendered value or a container.
	}
	return result
}

// runtimeCommandEnv is the public runtime child environment for non-compose
// runtime probes (e.g. the Podman doctor). It keeps BaseHarbor's XDG isolation
// and all other ambient variables; only the compose child is bound (card
// 0428-316, FUND-B targets the compose sink, not these probes).
func runtimeCommandEnv(command string) []string {
	env := os.Environ()
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		if strings.HasPrefix(entry, "XDG_CONFIG_HOME=") || strings.HasPrefix(entry, "XDG_DATA_HOME=") {
			continue
		}
		filtered = append(filtered, entry)
	}
	return filtered
}
