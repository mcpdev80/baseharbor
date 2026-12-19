package metrics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/observability"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// IdentityDashboardWitnessAt is the exported, fail-closed, non-forgeable gate
// for the identity-keycloak dashboard surface. It delegates to
// identityDashboardWitnessAt (same four real-evidence flags, AND-derived
// availability so a caller cannot make availability true by a status boolean).
func IdentityDashboardWitnessAt(m application.Manifest, placement capability.ProviderPlacement, targetStateRoot, targetName string) capability.IdentitySelectionWitness {
	return identityDashboardWitnessAt(context.Background(), m, placement, targetStateRoot, targetName)
}

// IdentityDashboardSelectionWitness resolves the target-bound identity
// selection witness for one resolved Target EXACTLY ONCE per status run. The
// witness carries a live Prometheus query (keycloakCurrentSeriesProbe), so
// every caller that reports more than one face derived from it — the
// database_dashboards availability map AND the identity_dashboard_eligible
// gate — MUST share this single instance instead of resolving it again per
// face: two live queries can observe a state change between them and make the
// two public fields contradict each other (review PR #1855 MAJOR). It
// resolves the Keycloak provider placement internally through the same
// lifecycle seam the dashboard export uses and fails closed on a placement
// error.
//
// ctx is the status run's context: it bounds the witness's live Prometheus
// query (keycloakCurrentSeriesProbe) instead of a detached background context
// (review PR #1855 MAJOR 2), so a cancelled status run cancels the query with
// it.
func IdentityDashboardSelectionWitness(ctx context.Context, m application.Manifest, targetStateRoot, targetName string) capability.IdentitySelectionWitness {
	return identitySelectionWitness(ctx, m, targetStateRoot, targetName)
}

// IdentityDashboardWitnessAuthorizedForStatus reports whether the status face
// may resolve the identity witness's live Prometheus query for this manifest
// at all (review PR #1855 MAJOR 2, card 0428-266). It is true ONLY when the
// manifest declares the observability management UI and Perses, the resolved
// Perses three-state surface is verified, AND the context carries a verified
// operator principal — the SAME gate PersesStatusFaces applies before its own
// live probe. Callers that resolve the witness themselves must consult this
// predicate first and fall back to the zero witness otherwise, so an
// unselected surface, an unverified status or an unauthorized context never
// issues the witness's live HTTP query.
func IdentityDashboardWitnessAuthorizedForStatus(ctx context.Context, m application.Manifest, persesStatus *capability.PersesStatus) bool {
	if !m.Services.ObservabilityManagementUI || !m.Services.Perses {
		return false
	}
	if persesStatus == nil || *persesStatus != capability.PersesStatusVerified {
		return false
	}
	if _, ok := operatorauth.PrincipalFromContext(ctx); !ok {
		return false
	}
	return true
}

// identityDashboardSelectionWitnessForStatus resolves the identity witness for
// the status availability face under the 0428-266 operator-auth and
// Perses-selection gate (review PR #1855 MAJOR 2): the witness's live
// Prometheus query runs ONLY when IdentityDashboardWitnessAuthorizedForStatus
// passes. Every other shape resolves the zero witness without any live HTTP.
func identityDashboardSelectionWitnessForStatus(ctx context.Context, m application.Manifest, targetStateRoot, targetName string, persesStatus *capability.PersesStatus) capability.IdentitySelectionWitness {
	if !IdentityDashboardWitnessAuthorizedForStatus(ctx, m, persesStatus) {
		return capability.NewIdentitySelectionWitness(false, false, false, false)
	}
	return identitySelectionWitness(ctx, m, targetStateRoot, targetName)
}

// IdentityDashboardEligible is the verified-only, non-forgeable gate for the
// identity-keycloak dashboard surface (the identity_dashboard_eligible status
// field). It is eligible ONLY when the manifest declares the observability
// management UI and Perses, the resolved Perses three-state surface is
// verified, and the SAME witness instance the database_dashboards availability
// face evaluated reports a non-forgeably available signal. Taking the witness
// as a parameter is what makes the two status faces read ONE live answer: a
// caller-supplied status, a signal for another Target, or a second live query
// observing a different state cannot produce a contradictory verdict
// (fail-closed, review PR #1855 MAJOR).
func IdentityDashboardEligible(persesStatus *capability.PersesStatus, m application.Manifest, witness capability.IdentitySelectionWitness) bool {
	if !m.Services.ObservabilityManagementUI || !m.Services.Perses || persesStatus == nil || *persesStatus != capability.PersesStatusVerified {
		return false
	}
	return witness.NonForgeableAvailable()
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
//   - metricPresent: a real Keycloak native metrics signal registered for
//     THIS concrete Target in the observability signal registry. The signal
//     is bound to this concrete Target (see keycloakMetricsRegistrationIDAt)
//     so a foreign Target's signal on the same sharing boundary cannot forge
//     it.
//   - metricCurrent: real CURRENT evidence for that concrete Target's
//     concrete source — the materialized Prometheus backend must answer the
//     source's Keycloak series NOW (keycloakCurrentSeriesProbe, review
//     20cb0051 P1). A stale, missing or unreachable series fails closed even
//     when the registry record stands.
func identityDashboardWitnessAt(ctx context.Context, m application.Manifest, placement capability.ProviderPlacement, targetStateRoot, targetName string) capability.IdentitySelectionWitness {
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

	metricPresent, metricCurrent := keycloakMetricSignals(ctx, m, placement, targetStateRoot, targetName)
	witness.MetricPresent = metricPresent
	witness.MetricCurrent = metricCurrent

	return witness
}

// keycloakMetricSignals reports whether the one real native Keycloak metrics
// signal registered for this concrete Target satisfies the integration
// descriptor. An obsolete key, non-native exporter, foreign Target or ambiguous
// record fails closed.
//
// The two flags carry DIFFERENT evidence (review 20cb0051 P1): MetricPresent
// is the registry record for this exact Target; MetricCurrent ADDITIONALLY
// requires real CURRENT evidence — the concrete Target's concrete Keycloak
// source series must be answered NOW by the materialized Prometheus backend
// (keycloakCurrentSeriesProbe). Deriving both from `source.ID != ""` (the
// former shape) let an old or no-longer-successful Keycloak scrape stay
// eligible: the Perses status probe verifies the INFRASTRUCTURE panels, never
// the Keycloak query, so status and export could report the identity
// dashboard available although its own signal is not currently answered.
// Missing (no record), stale (no current answer or a probe error) and foreign
// (another Target's record never resolves here) series all fail closed.
//
// targetStateRoot and targetName are the witnessed Target's own coordinates:
// they route the live-evidence probe to THIS Target's materialized Prometheus
// provider root (review PR #1855 MAJOR 1 — the former shape queried the
// unscoped default root, so a real Target deployment failed closed on
// os.ErrNotExist and a global default-root Prometheus could answer for every
// Target). ctx bounds the live query (review PR #1855 MAJOR 2).
func keycloakMetricSignals(ctx context.Context, m application.Manifest, placement capability.ProviderPlacement, targetStateRoot, targetName string) (metricPresent, metricCurrent bool) {
	source, found, err := keycloakTargetMetricSource(m, placement, targetStateRoot, targetName)
	if err != nil || !found {
		return false, false
	}
	if source.ID == "" {
		return false, false
	}
	current, err := keycloakCurrentSeriesProbe(ctx, m, source, targetStateRoot, targetName)
	if err != nil || !current {
		return true, false
	}
	return true, true
}

// keycloakCurrentSeriesProbe is the live-evidence seam for MetricCurrent: it
// answers whether the concrete Target's concrete Keycloak source series is
// CURRENTLY answered by the materialized Prometheus backend. The default runs
// the real per-target query (realKeycloakCurrentSeriesProbe); tests script the
// answer so a stale/missing backend stays deterministic and fail-closed.
// targetStateRoot/targetName are the witnessed Target's own coordinates: the
// probe must resolve the materialized Prometheus provider under THAT Target's
// state root, never under the unscoped default root (review PR #1855 MAJOR 1).
var keycloakCurrentSeriesProbe = realKeycloakCurrentSeriesProbe

// realKeycloakCurrentSeriesProbe resolves the manifest's materialized
// Prometheus endpoint and authenticated management client EXACTLY like the
// status probe path (persesStatusProbeOnce) and asks the backend whether this
// source's identity-dashboard request series is answered RIGHT NOW. Every
// failure (no materialized endpoint, no authorized client, transport error,
// HTTP error, no current series) resolves to (false, error) or (false, nil) —
// never to a cached or assumed "current": an up scrape target without the
// panel's request-counter series must fail closed.
//
// The provider resolves under the witnessed Target's OWN state root
// (persesPrometheusDatasourceEndpointAt(targetStateRoot, targetName)), where
// the production deploy path materializes the Target's Prometheus provider
// (review PR #1855 MAJOR 1): the former unscoped persesPrometheusDatasourceEndpoint
// searched the global default root, so a real Target deployment failed with
// os.ErrNotExist and a default-root provider could answer for every Target.
func realKeycloakCurrentSeriesProbe(ctx context.Context, m application.Manifest, source observability.SignalSource, targetStateRoot, targetName string) (bool, error) {
	files, endpoint, err := persesPrometheusDatasourceEndpointAt(m, targetStateRoot, targetName)
	if err != nil {
		return false, err
	}
	client, err := providerHTTPClient(m, files)
	if err != nil {
		return false, err
	}
	return queryKeycloakCurrentSeries(
		ctx,
		client,
		endpoint,
		keycloakIdentityRequestRateQueryForSourceID(source.ID),
	)
}

// queryKeycloakCurrentSeries answers whether a dashboard series query returns
// at least one current vector sample. Unlike queryUp, it does not require the
// sample value to be 1: the identity panel renders a rate, whose value is
// meaningful only when the underlying counter series exists.
func queryKeycloakCurrentSeries(ctx context.Context, client *http.Client, endpoint, query string) (bool, error) {
	values := url.Values{"query": []string{query}}
	target := strings.TrimRight(endpoint, "/") + "/api/v1/query?" + values.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return false, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return false, fmt.Errorf("Prometheus query returned HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Status string `json:"status"`
		Data   struct {
			Result []struct {
				Value []any `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return false, err
	}
	if payload.Status != "success" {
		return false, errors.New("Prometheus query did not succeed")
	}
	for _, result := range payload.Data.Result {
		if len(result.Value) == 2 {
			return true, nil
		}
	}
	return false, nil
}

// keycloakMetricsRegistrationIDAt returns the registry identity the witness
// expects the native keycloak-metrics signal under. Per the 0428-1707
// scoping the registration id is "<provider>:<project>" (disjoint from the
// legacy literal "keycloak-metrics"), and per review 20cb0051 P1 it carries
// the RAW validated Target name as a Target-injective "@<target>" suffix:
// the producer's id is "keycloak:" + files.Project + "@" + <target>
// (identityprovider keycloakRegistrationID) — the Target's shared identity
// installation project (identityprovider keycloakStateIdentity → runtime
// TargetInstallationProject(namespace), i.e. SharedProjectName("<target>-
// core")) for the shared placement, and the application canonical project
// for the application placement. The project half alone is NOT collision-
// free (projectToken maps dots to hyphens: "a.b" and "a-b" collapse to one
// project), so the witness derives the identical Target-scoped grammar from
// the validated Target name; a name or root that does not resolve yields ""
// and keycloakMetricSignals fails closed (see the expectedID == "" guard
// above). The id itself is Target-scoped by the suffix; the record's
// attribution is additionally asserted in keycloakMetricSignals on the
// record's Network (target-scoped lookup scope) AND the injective state-root
// attribution token in the record's canonical runtime Target (w267 HOLD
// 7192567805, CHANGES 7194027071 / 7196719214, review 20cb0051 P1).
func keycloakMetricsRegistrationIDAt(m application.Manifest, placement capability.ProviderPlacement, targetStateRoot, targetName string) string {
	if err := deployment.ValidateTargetName(targetName); err != nil {
		return ""
	}
	var project string
	switch placement.Scope {
	case capability.ScopeShared:
		// The producer registers under the Target's installation project
		// (identityprovider keycloakStateIdentity's shared branch).
		project = bhruntime.TargetInstallationProject(targetName)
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
		project = bhruntime.ApplicationProjectName(targetName, m.Name+"-identity", m.Environment)
	default:
		return ""
	}
	if strings.TrimSpace(project) == "" {
		return ""
	}
	return string(capability.ProviderKeycloak) + ":" + project + "@" + targetName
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
