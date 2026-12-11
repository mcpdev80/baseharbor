package metrics

import (
	"fmt"

	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/observability"
)

// providerScrapeTarget resolves the address Prometheus must dial for a provider
// source. The Keycloak producer records its canonical runtime:// target
// attribution there, while the dialable endpoint remains the shared Keycloak
// service endpoint. Other source classes keep their already dialable target.
func providerScrapeTarget(source observability.MetricsSource) (string, error) {
	if source.Provider != capability.ProviderKeycloak {
		return source.Target, nil
	}
	target, ok := keycloakScrapeTarget(source.Target)
	if !ok {
		return "", fmt.Errorf("metrics source %q has no dialable Keycloak target", source.ID)
	}
	return target, nil
}

// keycloakScrapeTarget maps the accepted Keycloak registry target forms to the
// one dialable service endpoint. It is shared by file_sd projection and the
// identity-dashboard source reducer so both paths interpret the recorded
// attribution identically.
func keycloakScrapeTarget(target string) (string, bool) {
	if keycloakRecordEndpoint(target) {
		return "keycloak:9000", true
	}
	return "", false
}
