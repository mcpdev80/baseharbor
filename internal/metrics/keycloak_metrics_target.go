package metrics

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/devaccess"
	"github.com/mcpdev80/baseharbor/internal/identityprovider"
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
	if source.Security.TLSRequired {
		project, _, ok := observability.ParseRuntimeTarget(source.Target)
		if !ok || !keycloakRecordEndpoint(source.Target) ||
			source.Security.ServerName != devaccess.ProviderAlias(project, "identity-metrics") {
			return "", fmt.Errorf("metrics source %q has no verified Keycloak management endpoint", source.ID)
		}
		return source.Security.ServerName + ":9000", nil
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

// keycloakTargetMetricSource resolves the unique native Keycloak metrics source
// for one concrete Target. Shared placements are target-wide: their record is
// bound by the Target state root, registration ID, producer network, canonical
// runtime attribution and sharing boundary, not by whichever application last
// registered it. Application placements additionally require their owner.
func keycloakTargetMetricSource(m application.Manifest, placement capability.ProviderPlacement, targetStateRoot, targetName string) (observability.SignalSource, bool, error) {
	if strings.TrimSpace(targetStateRoot) == "" || strings.TrimSpace(targetName) == "" {
		return observability.SignalSource{}, false, nil
	}
	expectedRoot, err := deployment.TargetStateRoot(targetName)
	if err != nil {
		return observability.SignalSource{}, false, err
	}
	if filepath.Clean(targetStateRoot) != filepath.Clean(expectedRoot) {
		return observability.SignalSource{}, false, nil
	}
	expectedNetwork, cleanedRoot, err := keycloakTargetConsumerNetwork(m, placement, targetStateRoot, targetName)
	if err != nil {
		return observability.SignalSource{}, false, err
	}
	if expectedNetwork == "" || cleanedRoot == "" {
		return observability.SignalSource{}, false, errors.New("keycloak witness: unresolved Target network or state root")
	}
	expectedID := keycloakMetricsRegistrationIDAt(m, placement, targetStateRoot, targetName)
	expectedScoped, ok := strings.CutPrefix(expectedID, string(capability.ProviderKeycloak)+":")
	if !ok || strings.TrimSpace(expectedScoped) == "" {
		return observability.SignalSource{}, false, errors.New("keycloak witness: unresolved registration identity")
	}
	// The Target-injective ID grammar "keycloak:<project>@<target>" (review
	// 20cb0051 P1): the record's runtime:// project half is the BARE
	// installation project, and the "@<target>" suffix scopes the ID to the
	// witnessed Target — a mismatching suffix means the registry does not
	// carry this Target's identity and fails closed.
	expectedProject, expectedIDTarget, ok := strings.Cut(expectedScoped, "@")
	if !ok || strings.TrimSpace(expectedProject) == "" || expectedIDTarget != targetName {
		return observability.SignalSource{}, false, errors.New("keycloak witness: unresolved Target-scoped registration identity")
	}
	expectedSignal, err := keycloakNativeMetricsSignal()
	if err != nil {
		return observability.SignalSource{}, false, err
	}
	sources, err := keycloakMetricSignalSources(m, placement)
	if err != nil {
		return observability.SignalSource{}, false, err
	}

	var match *observability.SignalSource
	for i := range sources {
		candidate := sources[i]
		if !keycloakSourceMatchesTarget(candidate, m, placement, expectedID, expectedProject, expectedNetwork, cleanedRoot, targetName, expectedSignal) {
			continue
		}
		if match != nil {
			return observability.SignalSource{}, false, errors.New("keycloak witness: multiple native metrics sources match one Target")
		}
		match = &candidate
	}
	if match == nil {
		return observability.SignalSource{}, false, nil
	}
	return *match, true, nil
}

func keycloakMetricSignalSources(m application.Manifest, placement capability.ProviderPlacement) ([]observability.SignalSource, error) {
	policy, err := application.MetricsPolicy(m)
	if err != nil {
		return nil, err
	}
	return observability.List(
		observability.SignalMetrics,
		placement,
		[]string{m.Name},
		false,
		policy.Collect[application.MetricsSourceApplicationProvider],
		policy.Collect[application.MetricsSourcePlatformProvider],
		m.Environment,
	)
}

func keycloakSourceMatchesTarget(source observability.SignalSource, m application.Manifest, placement capability.ProviderPlacement, expectedID, expectedProject, expectedNetwork, expectedRoot, targetName string, expectedSignal *capability.ProviderObservabilitySignal) bool {
	if source.Kind != observability.SignalMetrics || source.Provider != capability.ProviderKeycloak || source.ID != expectedID {
		return false
	}
	if source.Scope != placement.Scope || strings.TrimSpace(source.SharingBoundary) != strings.TrimSpace(placement.SharingBoundary) {
		return false
	}
	if placement.Scope == capability.ScopeApplication && source.OwnerApplication != m.Name {
		return false
	}
	if source.Mode != expectedSignal.Mode || source.Protocol != expectedSignal.Protocol || source.Path != expectedSignal.Path || source.Verification != expectedSignal.Verification {
		return false
	}
	if source.Security.TLSRequired {
		expectedNetwork = identityprovider.KeycloakMetricsNetworkName(expectedNetwork)
		if source.Security.ServerName != devaccess.ProviderAlias(expectedProject, "identity-metrics") {
			return false
		}
	}
	if strings.TrimSpace(source.Network) != expectedNetwork {
		return false
	}
	if !keycloakRecordEndpoint(source.Target) {
		return false
	}
	project, _, ok := observability.ParseRuntimeTarget(source.Target)
	if !ok || project != expectedProject {
		return false
	}
	recordRoot := keycloakRecordTargetRoot(source, expectedRoot, targetName)
	return recordRoot != "" && filepath.Clean(recordRoot) == filepath.Clean(expectedRoot)
}

func keycloakNativeMetricsSignal() (*capability.ProviderObservabilitySignal, error) {
	reference, err := capability.ReferenceIntegration(capability.ProviderKeycloak)
	if err != nil {
		return nil, err
	}
	for i := range reference.Observability.Signals {
		signal := &reference.Observability.Signals[i]
		if signal.Name == "keycloak-metrics" && signal.Kind == capability.ObservabilityMetrics && signal.Collectable() && signal.Mode == capability.ObservabilityNative {
			return signal, nil
		}
	}
	return nil, errors.New("keycloak witness: native keycloak-metrics signal is not declared")
}
