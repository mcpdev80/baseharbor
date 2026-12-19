package main

import (
	"github.com/mcpdev80/baseharbor/internal/application"
)

// buildIsolatedWorkloadEnvironment separates workload-only credentials from
// non-credential workload configuration for the image-build path (card
// 0429-032, runtime secret isolation). It returns:
//   - a build environment with arbitrary secrets.required/secrets.optional
//     names removed (the primary control that keeps them out of the build
//     child environment), and
//   - the workload-only credential values collected from the declared secret
//     names (for defense-in-depth scrubbing of build failure output).
//
// The documented credential keys (connection URLs, telemetry headers, any key
// carrying a credential marker) are already filtered by the runtime layer's
// credentialEnvironmentKey vocabulary; this helper adds the arbitrary
// secrets.required/secrets.optional names that carry no detectable marker.
func buildIsolatedWorkloadEnvironment(resolved resolvedApplication, environment map[string]string) (map[string]string, []string) {
	// Collect all secret names the manifest declares (required and optional).
	var secretNames []string
	secretNames = append(secretNames, application.RequiredSecretNames(resolved.Manifest)...)
	secretNames = append(secretNames, application.OptionalSecretNames(resolved.Manifest)...)

	if len(secretNames) == 0 {
		// No secrets declared; the build environment is the full workload
		// environment unchanged.
		return environment, nil
	}

	// Build a set of secret names for O(1) lookup.
	secretNameSet := make(map[string]struct{}, len(secretNames))
	for _, name := range secretNames {
		secretNameSet[name] = struct{}{}
	}

	// Create the isolated build environment by excluding all declared secret
	// names. The runtime layer's credentialEnvironmentKey filter already drops
	// keys with credential markers; this removes the arbitrary names that
	// carry no marker (APP_KEY, JWT_KEY, SIGNING_KEY, DB_DSN, etc.).
	buildEnv := make(map[string]string, len(environment))
	credentialValues := make([]string, 0, len(secretNames))
	for key, value := range environment {
		if _, isSecret := secretNameSet[key]; isSecret {
			// This is a declared secret; collect its value for scrubbing and
			// exclude it from the build environment.
			if value != "" {
				credentialValues = append(credentialValues, value)
			}
			continue
		}
		// Non-secret workload configuration; keep it in the build environment.
		buildEnv[key] = value
	}

	return buildEnv, credentialValues
}
