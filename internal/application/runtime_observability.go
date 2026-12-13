package application

import (
	"context"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/observability"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

func ManagedRuntimeProviderServiceNames(m Manifest) []string {
	services := make([]string, 0, len(SQLInstanceNames(m))+len(ValkeyInstanceNames(m)))
	if !UsesSharedPostgreSQL(m) {
		for _, instance := range SQLInstanceNames(m) {
			services = append(services, runtimeServiceName("postgres", instance))
		}
	}
	if !UsesSharedValkey(m) {
		for _, instance := range ValkeyInstanceNames(m) {
			services = append(services, runtimeServiceName("valkey", instance))
		}
	}
	return services
}

func reconcileManagedRuntimeObservability(m Manifest, project, repositoryRoot, ownershipAnchor, ownershipNamespace string) error {
	logsPolicy, err := LogsPolicy(m)
	if err != nil {
		return err
	}
	logsEnabled := logsPolicy.Enabled && logsPolicy.Collect[LogsSourceApplicationProvider]
	tracesPolicy, err := TracesPolicy(m)
	if err != nil {
		return err
	}
	tracesEnabled := tracesPolicy.Enabled && tracesPolicy.Collect[TracesSourceApplicationProvider]
	project = strings.TrimSpace(project)
	if project == "" {
		project = RuntimeProjectName(m)
	}

	postgresInstances := SQLInstanceNames(m)
	if UsesSharedPostgreSQL(m) {
		postgresInstances = nil
	}
	valkeyInstances := ValkeyInstanceNames(m)
	if UsesSharedValkey(m) {
		valkeyInstances = nil
	}
	valkeyEndpoints, err := ValkeyMetricsEndpoints(m, ValkeyMetricsEndpointBindingsForExport(m))
	if err != nil {
		return err
	}
	if err := reconcileRuntimeProviderObservability(m, project, "postgres", capability.ProviderPostgreSQL, capability.PostgreSQLIntegration, postgresInstances, logsEnabled, tracesEnabled, ownershipAnchor, ownershipNamespace); err != nil {
		return err
	}
	if err := reconcileRuntimeProviderObservability(m, project, "valkey", capability.ProviderValkey, capability.ValkeyIntegration, valkeyInstances, logsEnabled, tracesEnabled, ownershipAnchor, ownershipNamespace); err != nil {
		return err
	}
	// The explicitly configured Valkey-compatible exporter endpoints are their
	// own runtime component sources (card 0428-183). They are reconciled here,
	// under their own stable source IDs, so the descriptor's static
	// Unsupported/VerifyNone declaration stays untouched and a disabled or
	// absent binding reclaims the source instead of leaving it registered.
	if err := reconcileValkeyMetricsEndpoints(m, project, valkeyEndpoints); err != nil {
		return err
	}
	if err := reconcileApplicationMetricsSource(m, project); err != nil {
		return err
	}
	// The application-class log writer is its own boundary inside this
	// package: the workload's stream is registered directly against the
	// signal registry (internal/logs documents the identity contract it
	// shares with the driver's Bind path). It runs before any metrics or
	// traces policy decision, and a disabled logs policy reclaims the signal
	// instead of leaving a stale source behind.
	if err := reconcileApplicationLogSource(m, project, repositoryRoot); err != nil {
		return err
	}
	return reconcileApplicationTraceSource(m, project, tracesEnabled)
}

// ReconcileManagedRuntimeObservability is the exported form of the render-time
// reconciliation boundary (runtime_postgres.go calls the unexported one on
// every managed Compose render). The cross-package writer regression of card
// 0428-122 drives exactly this entry: the application-class log signal must
// survive repeated renders. repositoryRoot resolves an implicit Compose
// workload's actual service set (see selectedWorkloadServiceNames); an empty
// value keeps the manifest selection so the identity never depends on a
// checkout being present.
func ReconcileManagedRuntimeObservability(m Manifest, project, repositoryRoot, ownershipAnchor, ownershipNamespace string) error {
	return reconcileManagedRuntimeObservability(m, project, repositoryRoot, ownershipAnchor, ownershipNamespace)
}

// selectedWorkloadServiceNames is the ACTUALLY active workload service set of
// this deployment, resolved in the same order MaterializeWorkload reads it:
//
//  1. the services its manifest declares as explicit Workload.Components,
//  2. the non-managed Compose services of the deployment's workload when the
//     manifest declares none (an implicit Compose workload): selectWorkloadServices
//     selects ALL available non-managed services when requested is empty, so the
//     render-time identity must record that same set and not the synthetic
//     singleton "workload",
//  3. the single canonical workload service where no Compose source exists to
//     resolve a set from.
//
// Steps 2 and 3 keep the render-time identity from drifting from the collector
// label: when a workload compose source is resolvable from repositoryRoot it is
// the single source of truth for the implicit set, mirroring selectWorkloadServices;
// when none is present the manifest selection stands, so the identity never
// depends on a checkout being present.
func selectedWorkloadServiceNames(m Manifest, repositoryRoot string) ([]string, error) {
	declared := WorkloadComponentNames(m)
	if len(declared) > 0 {
		return declared, nil
	}
	if selected, ok, err := implicitComposeWorkloadServices(m, repositoryRoot); err != nil {
		return nil, err
	} else if ok {
		return selected, nil
	}
	return []string{"workload"}, nil
}

// implicitComposeWorkloadServices resolves the workload service set of an
// implicit Compose workload (a manifest with no explicit Workload.Components)
// from the conventional compose source in repositoryRoot. It returns the
// actually selected non-managed services, a false when no workload compose
// source exists so the caller keeps its manifest selection, and an error only
// when the compose source is present but unreadable or invalid - never when it
// simply is not there. This mirrors selectWorkloadServices so registry identity
// and MaterializeWorkload cannot drift for the same manifest.
func implicitComposeWorkloadServices(m Manifest, repositoryRoot string) ([]string, bool, error) {
	composePath, found, err := ResolveWorkloadCompose(repositoryRoot)
	if err != nil {
		return nil, false, err
	}
	if !found {
		return nil, false, nil
	}
	services, err := composeServiceNames(composePath)
	if err != nil {
		return nil, false, err
	}
	selected, err := selectWorkloadServices(m, services, nil)
	if err != nil {
		return nil, false, err
	}
	return selected, true, nil
}

// reconcileApplicationLogSource writes the class-application log signals of
// this deployment's workload services into the shared observability registry.
// The collector has always labelled the workload's stream
// baseharbor_source_class="application" (internal/logs/render.go, both the
// syslog listener and the journald source), and #1680's reclaim proved no
// provider class may own that stream - but no writer ever stamped the class
// on a log signal, so the documented normalized class existed only in the
// contract and every application-class listing stayed silently empty
// (card 0428-122). This is the render-time writer for BOTH transports.
//
// The service dimension is part of the identity: each workload service of the
// deployment gets its own source, and the desired set is the ACTUALLY active
// service set this render resolved. Services that are no longer in it lose
// exactly their own entry, so a repeated render neither accumulates stale keys
// nor swallows a service that appeared in the meantime.
func reconcileApplicationLogSource(m Manifest, project, repositoryRoot string) error {
	policy, err := LogsPolicy(m)
	if err != nil {
		return err
	}
	if !policy.Enabled || !policy.Collect[LogsSourceApplication] {
		return observability.ReconcileMatching(observability.ApplicationLogBoundary(m.Name, m.Environment), nil)
	}
	desired, err := selectedApplicationLogSources(m, project, repositoryRoot)
	if err != nil {
		return err
	}
	return observability.ReconcileMatching(observability.ApplicationLogBoundary(m.Name, m.Environment), desired)
}

// selectedApplicationLogSources builds the desired class-application log
// signals of this deployment from the workload services its manifest
// declares. The identity (ID, Target, provider, protocol) is the one the
// collector and the driver Bind path use, assembled here so the render-time
// writer keeps this package's service selection while the log writer owns the
// identity contract.
func selectedApplicationLogSources(m Manifest, project string, repositoryRoot string) ([]observability.SignalSource, error) {
	services, err := selectedWorkloadServiceNames(m, repositoryRoot)
	if err != nil {
		return nil, err
	}
	desired := make([]observability.SignalSource, 0, len(services))
	for _, service := range services {
		source := observability.SignalSource{
			ID:                 observability.ApplicationLogSourceID(m.Name, m.Environment, service),
			Kind:               observability.SignalLogs,
			Provider:           capability.ProviderLoki,
			Class:              observability.SourceApplication,
			Scope:              capability.ScopeApplication,
			OwnerApplication:   m.Name,
			Target:             observability.RuntimeTarget(project, service),
			Protocol:           "stdout-stderr",
			Mode:               capability.ObservabilityRuntime,
			SemanticConvention: "baseharbor.runtime.logs",
			Verification:       capability.ObservabilityVerifyBackend,
		}
		if err := source.Validate(); err != nil {
			return nil, fmt.Errorf("application log source %q: %w", service, err)
		}
		desired = append(desired, source)
	}
	return desired, nil
}

// reconcileApplicationMetricsSource records the workload's runtime identity in
// the shared provider snapshot even when the app has no declared metrics
// endpoint. Its runtime target is symbolic, so it must not become a Prometheus
// file_sd scrape target or require a provider network connection. Application
// workload logs are collected through their application source; Prometheus is
// not a runtime log producer, so it must not claim a provider log source for
// the workload identity.
//
// A trace signal never belongs to this Prometheus-owned identity: Prometheus
// ingests metrics, not spans. The workload's native trace signal is registered
// under the OTLP receiver its telemetry policy actually selects, in its own
// reconciliation below, so span verification reaches an adapter that can export
// to a real receiver instead of failing on a metrics backend.
func reconcileApplicationMetricsSource(m Manifest, project string) error {
	// The legacy Prometheus-attributed trace signal is reclaimed before any
	// metrics-policy decision, and the equally invalid Prometheus-attributed
	// workload log source is reclaimed before any policy decision. Logs emitted
	// by the workload are collected under the application source; the Prometheus
	// workload identity has no separate runtime service that can emit provider
	// logs. Metrics are preserved when their collection policy is disabled.
	if err := pruneWorkloadTraceSignals(project, []capability.ProviderKind{capability.ProviderPrometheus}); err != nil {
		return err
	}
	id := fmt.Sprintf("%s:%s", capability.ProviderPrometheus, strings.TrimSpace(project))
	if err := observability.PruneProviderSignals(id, capability.ProviderPrometheus, observability.SignalLogs); err != nil {
		return err
	}
	metricsPolicy, err := MetricsPolicy(m)
	if err != nil {
		return err
	}
	if !metricsPolicy.Enabled || !metricsPolicy.Collect[MetricsSourceApplicationProvider] {
		return nil
	}
	desired := []observability.SignalSource{
		{
			ID:               id,
			Kind:             observability.SignalMetrics,
			Provider:         capability.ProviderPrometheus,
			Class:            observability.SourceApplicationProvider,
			Scope:            capability.ScopeApplication,
			OwnerApplication: m.Name,
			Network:          MetricsProviderNetworkNameForNamespace(m, ""),
			Target:           observability.RuntimeTarget(project, "workload"),
			Protocol:         "openmetrics",
			Path:             "/metrics",
			Mode:             capability.ObservabilityRuntime,
			Verification:     capability.ObservabilityVerifyNone,
		},
	}

	if len(desired) == 0 {
		return nil
	}
	return observability.ReconcileSignals(id, desired)
}

// reconcileApplicationTraceSource registers the workload's native trace signal
// under the OTLP receiver that actually receives its spans. Prometheus is a
// metrics backend and Tempo stores traces without receiving them, so naming
// either of them here would leave span verification with a source no probe
// adapter can serve. The receiver identity comes from the same deployment
// policy the OTLP transport selection uses, so registry and exporter agree
// before, during and after a managed/external receiver transition.
func reconcileApplicationTraceSource(m Manifest, project string, tracesEnabled bool) error {
	project = strings.TrimSpace(project)
	if !HasOTLPTelemetry(m) {
		// The authored intent no longer requests OTLP delivery. Reclaim this
		// workload's receiver-owned trace signals before returning: the earlier
		// managed deployment registered them, and no other cleanup path sees
		// this identity. Metrics and log signals stay registered because their
		// providers still ingest them.
		return pruneWorkloadTraceSignals(project, workloadReceiverKinds)
	}
	if !tracesEnabled {
		if TelemetryProviderForDeployment().Kind == capability.ProviderExternalOTLP {
			// An external receiver delivers its spans without managed trace
			// storage (see requiresManagedTraceStorage), so this reconciliation
			// never registered a workload source under that receiver. Reclaiming
			// its identity here would delete a signal the managed collector
			// transport still provides. With the managed collector as the
			// receiver, the disabled policy does reclaim this workload's own
			// collector identity.
			return nil
		}
		// The deployment stopped collecting provider traces. Reclaim the trace
		// signal of this workload's own receiver identities so verification can
		// never reach a stale registration; the metrics and log signals of those
		// same identities stay registered.
		return pruneWorkloadTraceSignals(project, workloadReceiverKinds)
	}
	receiver, err := workloadTraceReceiver(m)
	if err != nil {
		return err
	}
	// The consumer identity follows the receiver: an external replacement must
	// not keep verifying through the managed collector, and returning to the
	// managed transport must not keep verifying a retired external source.
	// Only this workload's own receiver-owned identities are reclaimed, so a
	// shared collector or external source registration of another application
	// is never touched.
	if err := pruneWorkloadTraceSignals(project, otherReceiverKinds(receiver)); err != nil {
		return err
	}
	id := fmt.Sprintf("%s:%s", receiver, project)
	desired := []observability.SignalSource{{
		ID:                 id,
		Kind:               observability.SignalTraces,
		Provider:           receiver,
		Class:              observability.SourceApplicationProvider,
		Scope:              capability.ScopeApplication,
		OwnerApplication:   m.Name,
		Target:             observability.RuntimeTarget(project, "workload"),
		Protocol:           "otlp",
		Mode:               capability.ObservabilityNative,
		SemanticConvention: "http",
		Verification:       capability.ObservabilityVerifySpan,
	}}
	return observability.ReconcileSignals(id, desired)
}

// workloadTraceReceiver names the OTLP receiver the deployment policy selects
// for this application's spans. The selection is the one every other component
// reads, never a guess from leftover files, so the registry and the transport
// cannot disagree across an apply, a replacement or a return.
func workloadTraceReceiver(m Manifest) (capability.ProviderKind, error) {
	return TelemetryProviderForDeployment().Kind, nil
}

// workloadReceiverKinds are the OTLP receiver identities a workload's native
// trace signal can be registered under.
var workloadReceiverKinds = []capability.ProviderKind{capability.ProviderOTelCollector, capability.ProviderExternalOTLP}

// otherReceiverKinds returns the receiver identities a transition away from the
// given receiver must reclaim, excluding the receiver that stays registered.
func otherReceiverKinds(receiver capability.ProviderKind) []capability.ProviderKind {
	var others []capability.ProviderKind
	for _, kind := range workloadReceiverKinds {
		if kind != receiver {
			others = append(others, kind)
		}
	}
	return others
}

// pruneWorkloadTraceSignals reclaims the trace signals of this workload's own
// receiver identities. An identity is the receiver provider plus the exact
// runtime project, and the project alone is not a complete key: the Tempo
// provider registers <provider>:<project> signal sources of its own, so the
// prune removes trace signals only under the receiver's provider key as well.
// A same-ID registration owned by another provider or application keeps its
// signals. Only the project the reconciliation belongs to is affected: a
// shared receiver instance, another application's registrations and this
// application's other environments all keep their trace verification. The
// metrics and log signals of the reclaimed identities stay registered, which
// is what a receiver transition or a disabled trace policy must leave behind.
func pruneWorkloadTraceSignals(project string, receivers []capability.ProviderKind) error {
	for _, receiver := range receivers {
		if err := observability.PruneProviderSignals(fmt.Sprintf("%s:%s", receiver, project), receiver, observability.SignalTraces); err != nil {
			return err
		}
	}
	return nil
}

func reconcileRuntimeProviderObservability(
	m Manifest,
	project string,
	serviceKind string,
	provider capability.ProviderKind,
	descriptor capability.IntegrationDescriptor,
	instances []string,
	logsEnabled bool,
	tracesEnabled bool,
	ownershipAnchor string,
	ownershipNamespace string,
) error {
	keep := make(map[string]struct{}, len(instances))
	for _, instance := range instances {
		service := runtimeServiceName(serviceKind, instance)
		id := fmt.Sprintf("%s:%s:%s", provider, project, service)
		keep[id] = struct{}{}

		enabled := map[observability.SignalKind]bool{
			observability.SignalLogs:   logsEnabled,
			observability.SignalTraces: tracesEnabled,
		}
		signals := map[string]observability.ProviderSignalRuntime{}
		target := observability.RuntimeTarget(project, service)
		if logsEnabled {
			signals["logs"] = observability.ProviderSignalRuntime{Target: target}
		}
		if tracesEnabled {
			signals["traces"] = observability.ProviderSignalRuntime{Target: target}
		}
		if err := observability.RegisterProviderSignals(observability.ProviderSignalRegistration{
			ID:               id,
			Descriptor:       descriptor,
			Class:            observability.SourceApplicationProvider,
			Scope:            capability.ScopeApplication,
			OwnerApplication: m.Name,
			Enabled:          enabled,
			Signals:          signals,
			// 0428-190: the transient, non-persisted ownership context of the
			// resolved caller (application.RuntimeProjectNameForStore plus the
			// store namespace and the manifest environment of the same runtime
			// configuration); the registry validator reconstructs the canonical
			// project with the same builder and requires exact equality with the
			// anchor. The stored runtime:// target grammar is unchanged and is
			// not the ownership proof.
			OwnershipAnchor:      ownershipAnchor,
			OwnershipNamespace:   ownershipNamespace,
			OwnershipEnvironment: m.Environment,
		}); err != nil {
			return err
		}
	}
	return observability.PruneOwnedProviderInstances(provider, observability.SourceApplicationProvider, capability.ScopeApplication, m.Name, keep)
}

func VerifyManagedProviderInteractions(ctx context.Context, runtime bhruntime.RuntimeProvider, m Manifest, files RuntimeFiles, sources []observability.SignalSource) error {
	needsPostgreSQL := false
	needsValkey := false
	project := strings.TrimSpace(files.Project)
	if project == "" {
		project = RuntimeProjectName(m)
	}
	for _, source := range sources {
		if source.Kind != observability.SignalTraces || source.Mode != capability.ObservabilityInteraction {
			continue
		}
		sourceProject, _, ok := observability.ParseRuntimeTarget(source.Target)
		if !ok || sourceProject != project {
			return fmt.Errorf("provider interaction source %q has invalid runtime target %q", source.ID, source.Target)
		}
		switch source.Provider {
		case capability.ProviderPostgreSQL:
			needsPostgreSQL = true
		case capability.ProviderValkey:
			needsValkey = true
		default:
			return fmt.Errorf("provider interaction source %q has no runtime verification adapter", source.ID)
		}
	}
	if needsPostgreSQL {
		if err := VerifyPostgresRuntime(ctx, runtime, m, files); err != nil {
			return fmt.Errorf("verify PostgreSQL provider interaction: %w", err)
		}
	}
	if needsValkey {
		if err := VerifyValkeyRuntime(ctx, runtime, m, files); err != nil {
			return fmt.Errorf("verify Valkey provider interaction: %w", err)
		}
	}
	return nil
}

// Valkey runtime metrics source binding and backend verification (card
// 0428-183): the deployment/runtime-scoped binding of a Valkey-compatible
// OpenMetrics endpoint to one managed Valkey instance, and its fail-closed
// predicate. It never guesses an endpoint and never installs an exporter.

// ValkeyMetricsSourceIDPrefix is the stable registry identity prefix of a bound
// source. The full "<prefix>:<project>:<instance>" grammar keeps the registry
// environment filter resolvable, disjoint from the provider IDs.
const ValkeyMetricsSourceIDPrefix = "valkey-metrics:"

// ValkeyBackendHealthMetric is the declared backend health contract the bound
// exporter must answer; redis_exporter, the Valkey-compatible exporter,
// publishes redis_up. Both it and the scrape sample must be fresh and equal to
// 1; neither alone establishes backend verification.
const (
	ValkeyBackendHealthMetric = "redis_up"
	ValkeyBackendScrapeMetric = "up"
)

// ValkeyVerificationFreshness is the maximum age of both backend samples; an
// older sample is stale evidence. ValkeyDefaultMetricsPort and
// ValkeyDefaultMetricsPath are declared exporter defaults, never derived from
// the Valkey service name.
const (
	ValkeyVerificationFreshness = 2 * time.Minute
	ValkeyDefaultMetricsPort    = 9121
	ValkeyDefaultMetricsPath    = "/metrics"
)

// ValkeyMetricsEndpointEnv binds an operator-provisioned Valkey-compatible
// exporter endpoint to one concrete managed Valkey instance. It is
// deployment/operator state, never portable application intent: the manifest's
// metrics sources are validated against selected workload components and cannot
// name an external exporter. Grammar, comma-separated per instance:
//
//	INSTANCE=SERVICE:PORT[/PATH]
//
// An entry naming an unselected instance configures nothing.
const ValkeyMetricsEndpointEnv = "BASEHARBOR_VALKEY_METRICS_ENDPOINT"

// ValkeyVerificationState is the resolved verification state. The zero value is
// the fail-closed default: an unresolved verdict never promotes the dashboard.
type ValkeyVerificationState string

const (
	// ValkeyVerificationNotConfigured: no enabled source or no explicit binding.
	ValkeyVerificationNotConfigured ValkeyVerificationState = "not_configured"
	// ValkeyVerificationConfiguredUnverified: bound, but the collection path,
	// datasource or evidence is missing, stale, unsuccessful or mismatched.
	ValkeyVerificationConfiguredUnverified ValkeyVerificationState = "configured_unverified"
	// ValkeyVerificationVerified: the only state exposing the real dashboard.
	ValkeyVerificationVerified ValkeyVerificationState = "verified"
)

// ValkeyMetricsEndpoint is the explicitly configured exporter endpoint of one
// managed Valkey instance; a partial binding is no binding at all.
type ValkeyMetricsEndpoint struct {
	Instance string // the concrete managed Valkey instance served
	Service  string // the exporter's Compose service, never derived from Instance
	Port     int    // the exporter's metrics port
	Path     string // the exporter's absolute OpenMetrics path
	Network  string // producer network; empty resolves the metrics provider network
}

// ValkeyMetricsSourceID is the stable registry identity of one bound source.
func ValkeyMetricsSourceID(project, instance string) string {
	return ValkeyMetricsSourceIDPrefix + strings.TrimSpace(project) + ":" + strings.TrimSpace(instance)
}

// SourceID is the stable registry identity of this binding within one runtime
// project: "<prefix>:<project>:<instance>".
func (e ValkeyMetricsEndpoint) SourceID(project string) string {
	return ValkeyMetricsSourceIDPrefix + strings.TrimSpace(project) + ":" + strings.TrimSpace(e.Instance)
}

// Target is the dialable exporter endpoint of record.
func (e ValkeyMetricsEndpoint) Target() string {
	port := e.Port
	if port <= 0 {
		port = ValkeyDefaultMetricsPort
	}
	return fmt.Sprintf("%s:%d", strings.TrimSpace(e.Service), port)
}

// CollectionPath is the normalized collection path, or "" when unconfigured.
func (e ValkeyMetricsEndpoint) CollectionPath() string {
	path := strings.TrimSpace(e.Path)
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#\r\n\x00") {
		return ""
	}
	return path
}

// ValkeyMetricsEndpointBindingsForExport resolves the deployment-scoped exporter
// bindings of the normal runtime configuration, the same resolution the
// render-time reconciliation uses.
func ValkeyMetricsEndpointBindingsForExport(m Manifest) []ValkeyMetricsEndpoint {
	raw := strings.TrimSpace(os.Getenv(ValkeyMetricsEndpointEnv))
	if raw == "" {
		return nil
	}
	out := make([]ValkeyMetricsEndpoint, 0, 1)
	for _, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		instance, address, ok := strings.Cut(item, "=")
		if !ok || strings.TrimSpace(instance) == "" || strings.TrimSpace(address) == "" {
			continue
		}
		endpoint, err := parseValkeyMetricsEndpoint(strings.TrimSpace(instance), strings.TrimSpace(address))
		if err != nil {
			continue
		}
		out = append(out, endpoint)
	}
	return out
}

func parseValkeyMetricsEndpoint(instance, address string) (ValkeyMetricsEndpoint, error) {
	rawPath := ValkeyDefaultMetricsPath
	if idx := strings.Index(address, "/"); idx >= 0 {
		rawPath, address = address[idx:], address[:idx]
	}
	service, rawPort, err := net.SplitHostPort(address)
	bad := func(reason string) (ValkeyMetricsEndpoint, error) {
		return ValkeyMetricsEndpoint{}, fmt.Errorf("valkey metrics endpoint %q: %s", address, reason)
	}
	if err != nil {
		return bad("invalid endpoint")
	}
	port, err := strconv.Atoi(rawPort)
	if err != nil || port < 1 || port > 65535 {
		return bad("invalid port")
	}
	service = strings.TrimSpace(service)
	if err := validateComposeServiceName(service); err != nil {
		return bad("invalid service")
	}
	path := strings.TrimSpace(rawPath)
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#\r\n\x00") {
		return bad("invalid path")
	}
	return ValkeyMetricsEndpoint{Instance: instance, Service: service, Port: port, Path: path}, nil
}

// ValkeyMetricsEndpoints resolves the explicitly configured endpoints of a
// deployment fail-closed: collection enabled, instances selected, and exactly
// one complete explicit binding per selected instance. A shared-Valkey
// deployment selects no application instance endpoint: the same
// UsesSharedValkey clearing valkeyMetricsSourceIDs applies here, so a bound
// endpoint can never be registered under an ID this deployment could not
// reclaim again.
func ValkeyMetricsEndpoints(m Manifest, bindings []ValkeyMetricsEndpoint) ([]ValkeyMetricsEndpoint, error) {
	policy, err := MetricsPolicy(m)
	if err != nil {
		return nil, err
	}
	if !policy.Enabled || !policy.Collect[MetricsSourceApplicationProvider] {
		return nil, nil
	}
	instances := ValkeyInstanceNames(m)
	if UsesSharedValkey(m) {
		instances = nil
	}
	if len(instances) == 0 {
		return nil, nil
	}
	counts := map[string]int{}
	for _, binding := range bindings {
		if instance := strings.TrimSpace(binding.Instance); instance != "" {
			counts[instance]++
		}
	}
	out := make([]ValkeyMetricsEndpoint, 0, len(bindings))
	for _, instance := range instances {
		if counts[instance] != 1 {
			// Absent (not_configured) or ambiguous: neither is a binding.
			continue
		}
		var binding ValkeyMetricsEndpoint
		for _, candidate := range bindings {
			if strings.TrimSpace(candidate.Instance) == instance {
				binding = candidate
				break
			}
		}
		// A partial binding has no collection path, so nothing is configured.
		if binding.CollectionPath() == "" {
			continue
		}
		out = append(out, binding)
	}
	return out, nil
}

// ValkeyMetricsRegistration projects one bound endpoint onto the shared runtime
// component form, registered by the SAME reconciler and policy gate as the rest.
func ValkeyMetricsRegistration(m Manifest, project string, binding ValkeyMetricsEndpoint) (RuntimeComponentObservability, error) {
	if binding.CollectionPath() == "" {
		return RuntimeComponentObservability{}, fmt.Errorf("valkey metrics endpoint for instance %q has no valid collection path", binding.Instance)
	}
	network := strings.TrimSpace(binding.Network)
	if network == "" {
		network = MetricsProviderNetworkName(m)
	}
	return RuntimeComponentObservability{
		ID:               binding.SourceID(project),
		Provider:         capability.ProviderValkey,
		Class:            observability.SourceApplicationProvider,
		Scope:            capability.ScopeApplication,
		OwnerApplication: m.Name,
		MetricsNetwork:   network,
		MetricsTarget:    binding.Target(),
		MetricsPath:      binding.CollectionPath(),
	}, nil
}

// reconcileValkeyMetricsEndpoints records each bound endpoint and reclaims the
// ones no longer configured: ReconcileProviderSignals replaces exactly the
// sources this ID and provider own, so deactivating drops the source.
func reconcileValkeyMetricsEndpoints(m Manifest, project string, endpoints []ValkeyMetricsEndpoint) error {
	bound := make(map[string]struct{}, len(endpoints))
	for _, endpoint := range endpoints {
		id := endpoint.SourceID(project)
		bound[id] = struct{}{}
		registration, err := ValkeyMetricsRegistration(m, project, endpoint)
		if err != nil {
			return err
		}
		if err := ReconcileRuntimeComponentObservability(m, registration); err != nil {
			return fmt.Errorf("reconcile valkey metrics endpoint %q: %w", endpoint.Instance, err)
		}
	}
	for _, id := range valkeyMetricsSourceIDs(m, project) {
		if _, keep := bound[id]; keep {
			continue
		}
		if err := observability.PruneProviderSignals(id, capability.ProviderValkey, observability.SignalMetrics); err != nil {
			return fmt.Errorf("reclaim valkey metrics source %q: %w", id, err)
		}
	}
	return nil
}

// valkeyMetricsSourceIDs lists the source IDs this deployment could have bound,
// so a deactivated binding is reclaimable without scanning for foreign IDs.
func valkeyMetricsSourceIDs(m Manifest, project string) []string {
	instances := ValkeyInstanceNames(m)
	if UsesSharedValkey(m) {
		instances = nil
	}
	out := make([]string, 0, len(instances))
	for _, instance := range instances {
		out = append(out, ValkeyMetricsSourceID(project, instance))
	}
	return out
}
