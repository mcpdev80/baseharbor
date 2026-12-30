package logs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/objectstorage"
	"github.com/mcpdev80/baseharbor/internal/observability"
	"github.com/mcpdev80/baseharbor/internal/providertopology"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
)

type LokiInstance struct {
	Endpoint   string
	HTTPClient *http.Client
}

type LogSource struct {
	Application string
	Environment string
	Class       application.LogsSourceClass
	Provider    capability.ProviderKind
	Service     string
}

type lokiProjectDiagnostics interface {
	DiagnosticsProject(context.Context, string, string, string) string
}

// hostSubgidPath is the subordinate-GID file rootless Podman consults when it
// maps a host group into a container user namespace.
const hostSubgidPath = "/etc/subgid"

// journaldDelegationIdentity names the account whose subordinate GID
// delegation rootless Podman requires for the journald collector mapping.
type journaldDelegationIdentity struct {
	userName string
	uid      string
}

func currentJournaldDelegationIdentity() (journaldDelegationIdentity, error) {
	current, err := user.Current()
	if err != nil {
		return journaldDelegationIdentity{}, fmt.Errorf("resolve current user for journal GID delegation check: %w", err)
	}
	return journaldDelegationIdentity{userName: current.Username, uid: current.Uid}, nil
}

// verifyJournaldHostGIDDelegation fails before any provider work when
// journald collection cannot start on this host. The Alloy Quadlet maps the
// host systemd-journal GID into its container namespace
// (+g470@<hostGID>:1); rootless Podman rejects that mapping with
// "parent ID GID <gid> is not mapped/delegated" when the GID is not
// delegated as a subordinate GID. The Alloy unit then fails immediately
// while the Quadlet start wait would otherwise consume the whole
// provisioning budget and report an opaque deadline error. Root maps any GID
// and needs no subordinate delegation.
func (r *runtimeLokiRealization) verifyJournaldHostGIDDelegation() error {
	mapping, err := journalGroupMappingForMode(string(r.mode))
	if err != nil {
		return err
	}
	if mapping.HostGID == "" {
		return nil
	}
	identity, err := currentJournaldDelegationIdentity()
	if err != nil {
		return err
	}
	return journaldGIDDelegationProblem(mapping.HostGID, identity, hostSubgidPath)
}

// journaldGIDDelegationProblem reports why rootless Podman cannot map gid
// for identity from subgidPath, or nil when the GID is delegated to the
// account (or the account is root, which needs no subordinate GIDs).
func journaldGIDDelegationProblem(gid string, identity journaldDelegationIdentity, subgidPath string) error {
	if identity.uid == "0" {
		return nil
	}
	target, err := strconv.ParseUint(gid, 10, 32)
	if err != nil {
		return fmt.Errorf("host journal GID %q is not a valid numeric GID", gid)
	}
	data, err := os.ReadFile(subgidPath)
	if err != nil {
		return fmt.Errorf("read %s to verify journal GID %s delegation for user %q: %w", subgidPath, gid, identity.userName, err)
	}
	delegatedToOther := false
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, ":")
		if len(fields) < 2 {
			continue
		}
		base, err := strconv.ParseUint(strings.TrimSpace(fields[1]), 10, 32)
		if err != nil {
			continue
		}
		// A missing or empty range length delegates a single GID, matching
		// Podman's subordinate-ID parsing.
		length := uint64(1)
		if len(fields) > 2 && strings.TrimSpace(fields[2]) != "" {
			parsed, err := strconv.ParseUint(strings.TrimSpace(fields[2]), 10, 32)
			if err != nil {
				continue
			}
			length = parsed
		}
		if target < base || target >= base+length {
			continue
		}
		if strings.TrimSpace(fields[0]) == identity.userName {
			return nil
		}
		delegatedToOther = true
	}
	if delegatedToOther {
		return fmt.Errorf("host journal GID %s is delegated to another user in %s; rootless Podman cannot map the systemd-journal group for user %q; resolve the subordinate GID conflict before provisioning", gid, subgidPath, identity.userName)
	}
	return fmt.Errorf("host journal GID %s is not delegated as a subordinate GID for user %q in %s; rootless Podman cannot map the systemd-journal group into the Alloy collector container without it; grant the single GID (for example '%s:%s:1' in %s, as scripts/ci-core-rootless-runtime.sh provisions for rootless Podman CI) and provision again", gid, identity.userName, subgidPath, identity.userName, gid, subgidPath)
}

type LokiRealization interface {
	Apply(context.Context) (LokiInstance, error)
	Existing(context.Context) (LokiInstance, error)
	RegisterSource(context.Context, LogSource) error
	VerifySource(context.Context, LogSource) error
	Destroy(context.Context) error
}

type runtimeLokiRealization struct {
	runtime   Runtime
	mode      bhruntime.LogCollectionMode
	app       application.Manifest
	issuer    serviceaccess.Issuer
	dataDir   string
	namespace string
}

func newRuntimeLokiRealization(runtime Runtime, app application.Manifest, issuer serviceaccess.Issuer, dataDir, namespace string) LokiRealization {
	return &runtimeLokiRealization{
		runtime:   runtime,
		mode:      logCollectionMode(runtime),
		app:       app,
		issuer:    issuer,
		dataDir:   strings.TrimSpace(dataDir),
		namespace: strings.TrimSpace(namespace),
	}
}

func (r *runtimeLokiRealization) placement() (Placement, error) {
	if r.dataDir != "" && r.dataDir != "." {
		return PlacementForAt(r.dataDir, r.namespace, r.app)
	}
	return PlacementFor(r.app)
}

func (r *runtimeLokiRealization) ensureProviderFiles(ctx context.Context) (ProviderFiles, error) {
	dataDir := r.dataDir
	if dataDir == "" || dataDir == "." {
		var err error
		dataDir, err = bhruntime.DataDir("")
		if err != nil {
			return ProviderFiles{}, err
		}
	}
	if !application.ComponentHA(r.app, "logs") {
		return EnsureProviderFilesForModeAt(ctx, r.issuer, dataDir, r.namespace, r.app, r.mode)
	}
	p, err := PlacementForAt(dataDir, r.namespace, r.app)
	if err != nil {
		return ProviderFiles{}, err
	}
	single := "loki"
	if p.Scope == capability.ScopeApplication {
		single = "baseharbor-internal-loki"
	}
	if err := providertopology.RequireVariant(providerFiles(p).Compose, single, "loki-1", true); err != nil {
		return ProviderFiles{}, err
	}
	storageRuntime, ok := r.runtime.(objectstorage.Runtime)
	if !ok {
		return ProviderFiles{}, errors.New("Loki HA requires runtime object-storage administration support")
	}
	bucket, err := objectstorage.EnsurePlatformBucketAt(ctx, storageRuntime, r.issuer, dataDir, r.namespace, "loki", application.AvailabilityIntent(r.app).Resolve("object_storage"))
	if err != nil {
		return ProviderFiles{}, fmt.Errorf("prepare Loki HA object storage: %w", err)
	}
	return ensureProviderFilesForModeAt(ctx, r.issuer, dataDir, r.namespace, r.app, r.mode, &bucket)
}

func (r *runtimeLokiRealization) existingProviderFiles() (ProviderFiles, error) {
	if r.dataDir != "" && r.dataDir != "." {
		return ExistingProviderFilesAt(r.dataDir, r.namespace, r.app)
	}
	return ExistingProviderFiles(r.app)
}

func (r *runtimeLokiRealization) applicationRegistration() (Registration, error) {
	if r.dataDir != "" && r.dataDir != "." {
		return ApplicationRegistrationAt(r.dataDir, r.namespace, r.app)
	}
	return ApplicationRegistration(r.app)
}

func (r *runtimeLokiRealization) Apply(ctx context.Context) (LokiInstance, error) {
	if err := r.verifyJournaldHostGIDDelegation(); err != nil {
		return LokiInstance{}, err
	}
	files, err := r.ensureProviderFiles(ctx)
	if err != nil {
		return LokiInstance{}, err
	}
	placement, err := r.placement()
	if err != nil {
		return LokiInstance{}, err
	}
	if err := r.runtime.ConfigProject(ctx, placement.Project, files.Compose, files.Env); err != nil {
		return LokiInstance{}, fmt.Errorf("validate Loki provider configuration: %w", err)
	}
	previousCollector, err := lokiCollectorIdentity(ctx, r.runtime, placement, true)
	if err != nil {
		return LokiInstance{}, err
	}
	if err := r.startProvider(ctx, placement, files); err != nil {
		return LokiInstance{}, err
	}
	if err := reconcileLokiCollector(ctx, r.runtime, placement, files, previousCollector); err != nil {
		return LokiInstance{}, err
	}
	instance, err := r.instance(files)
	if err != nil {
		return LokiInstance{}, err
	}
	if err := waitLokiReady(ctx, instance.HTTPClient, instance.Endpoint); err != nil {
		if diagnostics, ok := r.runtime.(lokiProjectDiagnostics); ok {
			diagnosticCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			detail := strings.TrimSpace(diagnostics.DiagnosticsProject(diagnosticCtx, placement.Project, files.Compose, files.Env))
			cancel()
			if detail != "" {
				return LokiInstance{}, fmt.Errorf("Loki readiness: %w\n%s", err, detail)
			}
		}
		return LokiInstance{}, fmt.Errorf("Loki readiness: %w", err)
	}
	if err := r.registerProviderSignals(placement, files); err != nil {
		return LokiInstance{}, err
	}
	return instance, nil
}

// startProvider starts the realized provider and preserves the underlying
// startup cause. Journald collection additionally attaches the Quadlet unit
// state when the runtime provides diagnostics: a genuinely failed unit (for
// example an unmapped journal GID) must not surface only as the start wait's
// deadline error.
func (r *runtimeLokiRealization) startProvider(ctx context.Context, placement Placement, files ProviderFiles) error {
	if err := r.runtime.UpProject(ctx, placement.Project, files.Compose, files.Env); err != nil {
		if r.mode == bhruntime.LogCollectionJournald {
			if diagnostics, ok := r.runtime.(lokiProjectDiagnostics); ok {
				diagnosticCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				detail := strings.TrimSpace(diagnostics.DiagnosticsProject(diagnosticCtx, placement.Project, files.Compose, files.Env))
				cancel()
				if detail != "" {
					return fmt.Errorf("start Loki provider: %w\n%s", err, detail)
				}
			}
		}
		return fmt.Errorf("start Loki provider: %w", err)
	}
	return nil
}

func (r *runtimeLokiRealization) Existing(context.Context) (LokiInstance, error) {
	files, err := r.existingProviderFiles()
	if err != nil {
		return LokiInstance{}, err
	}
	return r.instance(files)
}

func (r *runtimeLokiRealization) RegisterSource(_ context.Context, source LogSource) error {
	if err := validateApplicationLogSource(r.app, source); err != nil {
		return err
	}
	registration, err := r.applicationRegistration()
	if err != nil {
		return err
	}
	// The registry identity carries the same project the collector labels this
	// workload's stream with: the renderers derive it from the persisted
	// registration (render.go WorkloadProjectNameForNamespace over
	// application/environment/namespace), never from the driver's namespace
	// argument.
	project := application.WorkloadProjectNameForNamespace(
		application.New(registration.Application, registration.Environment, false, false, false),
		registration.Namespace,
	)
	return ReconcileWorkloadLogSource(r.app, project, source.Service)
}

func (r *runtimeLokiRealization) VerifySource(ctx context.Context, source LogSource) error {
	if source.Application != r.app.Name || source.Environment != r.app.Environment || strings.TrimSpace(source.Service) == "" {
		return errors.New("log source identity does not match realization application")
	}
	instance, err := r.Existing(ctx)
	if err != nil {
		return err
	}
	return waitForStream(ctx, instance.HTTPClient, instance.Endpoint, r.app, source.Service)
}

func (r *runtimeLokiRealization) Destroy(ctx context.Context) error {
	if r.dataDir != "" && r.dataDir != "." {
		return DestroyProviderAt(ctx, r.runtime, filepath.Clean(r.dataDir), r.namespace, r.app)
	}
	return DestroyProvider(ctx, r.runtime, r.app)
}

func (r *runtimeLokiRealization) instance(files ProviderFiles) (LokiInstance, error) {
	endpoint, err := ProviderEndpoint(files)
	if err != nil {
		return LokiInstance{}, err
	}
	client, err := lokiHTTPClient(r.app, files)
	if err != nil {
		return LokiInstance{}, err
	}
	return LokiInstance{Endpoint: endpoint, HTTPClient: client}, nil
}

func (r *runtimeLokiRealization) registerProviderSignals(placement Placement, files ProviderFiles) error {
	class := observability.SourcePlatformProvider
	if placement.Scope == capability.ScopeApplication {
		class = observability.SourceApplicationProvider
	}
	metricsPolicy, err := application.MetricsPolicy(r.app)
	if err != nil {
		return err
	}
	metricsEnabled := (application.HasMetricsSources(r.app) || application.HasRuntimeMetricsPermissions(r.app)) && metricsPolicy.Enabled
	if class == observability.SourceApplicationProvider {
		metricsEnabled = metricsEnabled && metricsPolicy.Collect[application.MetricsSourceApplicationProvider]
	} else {
		metricsEnabled = metricsEnabled && metricsPolicy.Collect[application.MetricsSourcePlatformProvider]
	}
	signals := map[string]observability.ProviderSignalRuntime{}
	if metricsEnabled {
		policy, err := serviceaccess.Resolve(r.app.Environment, "loki", serviceaccess.AuthenticationMTLS)
		if err != nil {
			return err
		}
		// Metrics remain on the authorized gateway, never on a member admin
		// listener and never with the private member gateway credential.
		material, err := serviceaccess.ExistingTLSMaterial(policy, filepath.Join(files.Dir, "service-access", "pki"))
		if err != nil {
			return err
		}
		signals["loki-metrics"] = observability.ProviderSignalRuntime{
			Network:  placement.Network,
			Target:   "loki-gateway:8443",
			Security: observability.Security{TLSRequired: true, Authentication: "mtls", TrustFile: material.CA, ClientCertificate: material.ClientCertificate, ClientKey: material.ClientKey, ServerName: lokiGatewayHost},
		}
	}
	return observability.RegisterProviderSignals(observability.ProviderSignalRegistration{
		ID:               "loki:" + placement.Project,
		Descriptor:       capability.LokiIntegration,
		Class:            class,
		Scope:            placement.Scope,
		SharingBoundary:  placement.SharingBoundary,
		OwnerApplication: placement.OwnerApplication,
		Enabled:          map[observability.SignalKind]bool{observability.SignalMetrics: metricsEnabled},
		Signals:          signals,
	})
}

func lokiHTTPClient(m application.Manifest, files ProviderFiles) (*http.Client, error) {
	policy, err := serviceaccess.Resolve(m.Environment, "loki", serviceaccess.AuthenticationMTLS)
	if err != nil {
		return nil, err
	}
	material, err := serviceaccess.ExistingTLSMaterial(policy, filepath.Join(files.Dir, "service-access", "pki"))
	if err != nil {
		return nil, fmt.Errorf("load Loki service access identity: %w", err)
	}
	client, err := serviceaccess.NewHTTPClientForPolicy(material, policy)
	if err != nil {
		return nil, err
	}
	client = withLokiHostHeader(client, policy.ServerName)
	if application.ComponentHA(m, "logs") {
		client.Timeout = 30 * time.Second
	}
	return client, nil
}

type lokiHostHeaderTransport struct {
	base http.RoundTripper
	host string
}

func (t lokiHostHeaderTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Host = t.host
	return t.base.RoundTrip(clone)
}

func withLokiHostHeader(client *http.Client, host string) *http.Client {
	if client == nil || strings.TrimSpace(host) == "" {
		return client
	}
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	copyClient := *client
	copyClient.Transport = lokiHostHeaderTransport{base: base, host: host}
	return &copyClient
}
