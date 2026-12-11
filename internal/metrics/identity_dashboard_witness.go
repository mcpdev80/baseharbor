package metrics

import (
	"errors"
	"path/filepath"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/observability"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// IdentityDashboardWitnessAt is the exported, fail-closed, non-forgeable gate
// for the identity-keycloak dashboard surface. It delegates to
// identityDashboardWitnessAt (same four real-evidence flags, AND-derived
// availability so a caller cannot make availability true by a status boolean).
func IdentityDashboardWitnessAt(m application.Manifest, placement capability.ProviderPlacement, targetStateRoot, targetName string) capability.IdentitySelectionWitness {
	return identityDashboardWitnessAt(m, placement, targetStateRoot, targetName)
}

// identityDashboardWitnessAt is the fail-closed, non-forgeable gate for the
// identity-keycloak dashboard surface. It mirrors the original card #1650
// witness (internal/metrics/realization.go) adapted to the current Perses
// resolver API: the four evidence flags the resolver must attest are derived
// from real, target-bound evidence, so a caller cannot make availability true
// by asserting a single status boolean.
//
//   - selectionConfirmed: the manifest selects a real identity provider, never
//     an exporter (application.HasIdentity).
//   - targetAuthorized: a valid, non-forgeable Keycloak provider placement for
//     this Target. An external OIDC placement fails closed — the identity
//     dashboard realizes the BaseHarbor-owned provider, never an external
//     reference.
//   - metricPresent / metricCurrent: a real Keycloak native metrics signal
//     registered for THIS concrete Target in the observability signal registry.
//     The signal is bound to this concrete Target (see
//     keycloakMetricsRegistrationIDAt) so a foreign Target's signal on the same
//     sharing boundary cannot forge it.
func identityDashboardWitnessAt(m application.Manifest, placement capability.ProviderPlacement, targetStateRoot, targetName string) capability.IdentitySelectionWitness {
	witness := capability.NewIdentitySelectionWitness(false, false, false, false)

	if !application.HasIdentity(m) {
		return witness
	}
	witness.SelectionConfirmed = true

	if placementErr := placement.Validate(); placementErr != nil {
		return capability.NewIdentitySelectionWitness(false, false, false, false)
	}
	if placement.Scope == capability.ScopeExternal {
		return capability.NewIdentitySelectionWitness(false, false, false, false)
	}
	witness.TargetAuthorized = true

	metricPresent, metricCurrent := keycloakMetricSignals(m, placement, targetStateRoot, targetName)
	witness.MetricPresent = metricPresent
	witness.MetricCurrent = metricCurrent

	return witness
}

// keycloakMetricSignals reports whether the one real native Keycloak metrics
// signal registered for this concrete Target satisfies the integration
// descriptor. An obsolete key, non-native exporter, foreign Target or ambiguous
// record fails closed.
func keycloakMetricSignals(m application.Manifest, placement capability.ProviderPlacement, targetStateRoot, targetName string) (metricPresent, metricCurrent bool) {
	source, found, err := keycloakTargetMetricSource(m, placement, targetStateRoot, targetName)
	if err != nil || !found {
		return false, false
	}
	return source.ID != "", source.ID != ""
}

// keycloakMetricsRegistrationIDAt returns the registry identity the witness
// expects the native keycloak-metrics signal under. Per the 0428-1707
// scoping the registration id is "<provider>:<project>" (disjoint from the
// legacy literal "keycloak-metrics"): the producer's id is "keycloak:" +
// files.Project — the Target's shared identity installation project
// (identityprovider keycloakStateIdentity → runtime
// TargetInstallationProject(namespace), i.e. SharedProjectName("<target>-
// core")) for the shared placement, and the application canonical project
// for the application placement. The witness derives the same grammar from
// the validated Target name; a name or root that does not resolve yields ""
// and keycloakMetricSignals fails closed (see the expectedID == "" guard
// above). The id itself is project-scoped and NOT the per-Target binding:
// Target attribution is asserted in keycloakMetricSignals on the record's
// Network (target-scoped lookup scope) AND the injective state-root
// attribution token in the record's canonical runtime Target (w267 HOLD
// 7192567805, CHANGES 7194027071 / 7196719214).
func keycloakMetricsRegistrationIDAt(m application.Manifest, placement capability.ProviderPlacement, targetStateRoot, targetName string) string {
	if err := deployment.ValidateTargetName(targetName); err != nil {
		return ""
	}
	switch placement.Scope {
	case capability.ScopeShared:
		// The producer registers under the Target's installation project
		// (identityprovider keycloakStateIdentity's shared branch).
		return string(capability.ProviderKeycloak) + ":" + bhruntime.TargetInstallationProject(targetName)
	case capability.ScopeApplication:
		// The app-scoped Keycloak installation registers under the OWNING
		// application's canonical project whose Target token is the
		// producer's resolved Target namespace (identityprovider
		// keycloakStateIdentity's application branch: runtime
		// ApplicationProjectName(namespace, <app>-identity, env)). The
		// witness derives the identical grammar from the Target IT is asked
		// about — targetName IS the producer's namespace on the production
		// status face (cmd/baha/app_status_result.go passes
		// resolved.Target.Name), which is where this placement's producer
		// runs.
		return string(capability.ProviderKeycloak) + ":" + bhruntime.ApplicationProjectName(targetName, m.Name+"-identity", m.Environment)
	default:
		return ""
	}
}

// keycloakTargetConsumerNetwork derives the identity consumer network the
// production Keycloak realization registers for this concrete Target. It uses
// the same application network function as the producer and passes the resolved
// Target name as the namespace, so shared and application placements cannot
// drift into different network grammars.
func keycloakTargetConsumerNetwork(m application.Manifest, placement capability.ProviderPlacement, targetStateRoot, targetName string) (network, targetRoot string, err error) {
	if err := deployment.ValidateTargetName(targetName); err != nil {
		return "", "", err
	}
	cleanedRoot := filepath.Clean(strings.TrimSpace(targetStateRoot))
	if got := filepath.Base(cleanedRoot); got != strings.TrimSpace(targetName) {
		return "", "", errors.New("keycloak witness: target state root does not belong to the witnessed target name")
	}
	if placement.Scope != capability.ScopeShared && placement.Scope != capability.ScopeApplication {
		return "", "", errors.New("keycloak witness: managed identity provider requires shared or application placement")
	}
	producer := m
	if placement.Scope == capability.ScopeShared {
		// match ensureKeycloakFilesForPlacement's installation-owned identity
		// manifest before calling the producer's network function.
		producer.Name = "core"
		producer.Environment = "prod"
	}
	network, err = application.IdentityProviderNetworkNameForPlacement(producer, targetName, placement)
	if err != nil {
		return "", "", err
	}
	return network, cleanedRoot, nil
}

// keycloakRecordTargetRoot resolves the concrete Target state root a
// registry record is attributable to. A record is attributable only in the
// observability registry's canonical compose-project grammar,
// runtime://<project>/<service> (ParseRuntimeTarget — the grammar the
// environment resolver keys on, internal/observability/environment.go),
// with the service half carrying the production attribution token this
// runtime's Keycloak producer writes (internal/identityprovider
// keycloakSignalAttributedService): "keycloak@<state-root name>:9000",
// where the token is the Target's state-root DIRECTORY NAME — the exact
// validated Target name deployment.TargetStateRoot keyed the directory on.
// That name is the INJECTIVE component: the ID project and the consumer
// network run their names through projectToken normalization (dots mapped
// to hyphens), so the valid names "a.b" and "a-b" collide on those fields
// yet attribute to distinct roots here (w267 CHANGES 7194027071,
// 7196719214). The token must equal the witnessed root's directory name,
// and the project half must name an installation consistent with that
// root. Pre-correction plain-endpoint records ("keycloak:9000", no
// attribution token), foreign-attributed records, and cross-grammar
// fabrications (root and project that no production installation can
// write together) resolve NO root and fail closed.
func keycloakRecordTargetRoot(source observability.SignalSource, witnessedRoot, witnessName string) string {
	project, service, ok := observability.ParseRuntimeTarget(source.Target)
	if !ok {
		return ""
	}
	project = strings.TrimSpace(project)
	service = strings.TrimSpace(service)
	witnessed := filepath.Clean(witnessedRoot)
	if witnessName = strings.TrimSpace(witnessName); witnessName == "" || witnessName != filepath.Base(witnessed) {
		return ""
	}
	// The attribution grammar of the CURRENT production producer
	// (keycloakSignalAttributedService): keycloak@<state-root name>:9000,
	// where the name is the validated Target name. The witness's network
	// lookup scope embeds the same raw Target name as its last segment
	// (identity_network.go appends the namespace verbatim), so real
	// production records agree on both axes by construction; a fabricated
	// mismatch fails closed in the network guard below (w267 HOLD
	// 7192567805).
	const marker = "keycloak@"
	if !strings.HasPrefix(service, marker) || !strings.HasSuffix(service, ":9000") {
		return ""
	}
	token := strings.TrimSuffix(strings.TrimPrefix(service, marker), ":9000")
	if err := deployment.ValidateTargetName(token); err != nil {
		return ""
	}
	if token != witnessName || token != filepath.Base(witnessed) {
		return ""
	}
	// Structural project check: the producer writes its OWN registration
	// project (identityprovider sharedKeycloakProject / keycloakStateIdentity
	// grammar). The record's project must be the installation project of the
	// SAME Target; a root/token mix no production installation can write
	// fails closed. The injective binding itself is the equality above.
	if !keycloakProjectNamesTarget(project, token) {
		return ""
	}
	return witnessed
}

// keycloakProjectNamesTarget reports whether a registry project is the
// production identity installation project of the Target whose state-root
// directory name is targetName. It accepts exactly the two project
// grammars identityprovider keycloakStateIdentity writes: the shared
// installation project runtime.TargetInstallationProject(name)
// ("bh-<projectToken(name-core)>-shared") and the application-scope project
// runtime.ApplicationProjectName(name, <app>-identity, <env>) — for the
// witness's Target-scoped check only the leading Target token of the
// application grammar is identity-relevant, so the app/env segments are
// structurally free. projectToken normalizes dots to hyphens, so this
// grammar is by construction NOT the collision separator
// (SharedProjectName("a.b-core") == SharedProjectName("a-b-core") — review
// 7196719214 item 2): the injective binding lives in the attribution token
// (keycloakRecordTargetRoot). An exact grammar match is required —
// anything else fails closed.
func keycloakProjectNamesTarget(project, targetName string) bool {
	project = strings.TrimSpace(project)
	if err := deployment.ValidateTargetName(targetName); err != nil {
		return false
	}
	if project == "" {
		return false
	}
	if project == bhruntime.TargetInstallationProject(targetName) {
		return true
	}
	// Application-scope installation project
	// "bh-<token(target)>-<app>-<env>". The complete normalized Target token
	// must match; cutting at the first hyphen would wrongly split hyphenated
	// Target names such as docker-dev.
	targetToken := projectTokenFor(targetName)
	if targetToken == "" {
		return false
	}
	prefix := "bh-" + targetToken + "-"
	return strings.HasPrefix(project, prefix) && len(project) > len(prefix)
}

// projectTokenFor mirrors internal/runtime.projectToken (unexported):
// lowercase, dots to hyphens, trimmed — so a Target whose raw name differs
// from its token form is still matched structurally, never by accident.
func projectTokenFor(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	value = strings.ReplaceAll(value, ".", "-")
	value = strings.Trim(value, "-")
	if value == "" {
		return "local"
	}
	return value
}

// keycloakRecordEndpoint accepts the production forms of the Keycloak
// signal's runtime endpoint in the record's Target field: the plain service
// endpoint "keycloak:9000" (the pre-attribution form older deployed records
// carry), the canonical attribution grammar the CURRENT producer writes
// (runtime://<project>/keycloak@<root>:9000), and the stamped legacy
// runtime://<project>/keycloak form the registry migration produces
// (internal/observability migration.go stampLegacyTarget strips the port).
// All three express the same endpoint identity; the per-Target attribution
// check (keycloakRecordTargetRoot) decides eligibility — the plain form
// resolves NO root and fails closed.
func keycloakRecordEndpoint(target string) bool {
	value := strings.TrimSpace(target)
	if value == "keycloak:9000" {
		return true
	}
	_, service, ok := observability.ParseRuntimeTarget(value)
	if !ok {
		return false
	}
	service = strings.TrimSpace(service)
	if service == "keycloak" || service == "keycloak:9000" {
		return true
	}
	return strings.HasPrefix(service, "keycloak@") && strings.HasSuffix(service, ":9000")
}
