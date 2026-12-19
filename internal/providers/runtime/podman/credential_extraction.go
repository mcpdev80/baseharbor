package podman

// credentialBuildEnvironmentValuesFromEnvironment extracts workload-only credential
// values from the given environment map using the same credential vocabulary the
// Podman scrubber applies (card 0429-032, runtime secret isolation). It covers
// credential keys with no detectable marker (APP_KEY, JWT_KEY, SIGNING_KEY, DB_DSN)
// and named-instance connection URLs (DATABASE_<INSTANCE>_URL, REDIS_<INSTANCE>_URL,
// VALKEY_<INSTANCE>_URL). These values are passed to the build-error scrub as defense
// in depth, redacting any value echoed from a failed build. Scrubbing strictly the
// declared credential values avoids mangling benign values such as port numbers in
// failure text.
func credentialBuildEnvironmentValuesFromEnvironment(environment map[string]string) []string {
	values := make([]string, 0, len(environment))
	for key, value := range environment {
		if value == "" {
			continue
		}
		if credentialsReferenceValue(key) {
			values = append(values, value)
		}
	}
	return values
}
