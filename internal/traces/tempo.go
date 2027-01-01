package traces

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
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
	"github.com/mcpdev80/baseharbor/internal/telemetry"
)

const (
	ProviderImage   = "docker.io/grafana/tempo:3.1.2@sha256:9864b014568ad47fb5e8aab0a7b177c93fd4c0de73d80b2d7375a17cf0b0a731"
	ProviderService = "tempo"
)

type Runtime interface {
	ConfigProject(context.Context, string, string, string) error
	UpProject(context.Context, string, string, string) error
	StopProject(context.Context, string, string, string) error
	DestroyProject(context.Context, string, string, string) error
}

type Placement struct {
	Scope            capability.ProviderScope
	Project          string
	Network          string
	Volume           string
	Dir              string
	SharingBoundary  string
	OwnerApplication string
}

type ProviderFiles struct {
	Dir     string
	Compose string
	Env     string
	Config  string
}

type Driver struct {
	runtime     Runtime
	realization TempoRealization
	app         application.Manifest
	issuer      serviceaccess.Issuer
	dataDir     string
	namespace   string
}

func NewDriver(runtime Runtime, app application.Manifest, issuer serviceaccess.Issuer) *Driver {
	return &Driver{
		runtime:     runtime,
		realization: newRuntimeTempoRealization(runtime, app, issuer, "", ""),
		app:         app,
		issuer:      issuer,
	}
}

func NewDriverAt(runtime Runtime, app application.Manifest, issuer serviceaccess.Issuer, dataDir, namespace string) *Driver {
	dataDir = filepath.Clean(dataDir)
	namespace = strings.TrimSpace(namespace)
	return &Driver{
		runtime:     runtime,
		realization: newRuntimeTempoRealization(runtime, app, issuer, dataDir, namespace),
		app:         app,
		issuer:      issuer,
		dataDir:     dataDir,
		namespace:   namespace,
	}
}

func NewDriverWithRealization(realization TempoRealization, app application.Manifest) *Driver {
	return &Driver{realization: realization, app: app}
}

func (d *Driver) Descriptor() capability.Provider { return capability.Tempo }

func (d *Driver) Preflight(_ context.Context, resource capability.Resource, _ capability.Binding) error {
	if resource.Kind != capability.Traces {
		return fmt.Errorf("Tempo provider cannot satisfy %s", resource.Kind)
	}
	enabled, err := application.TracesCollectionEnabled(d.app)
	if err != nil {
		return err
	}
	if !enabled {
		return errors.New("trace storage is disabled by deployment policy")
	}
	if !application.HasTraceSignal(d.app) {
		return errors.New("trace storage requires an application OTLP traces signal")
	}
	placement, err := application.ResolveProviderPlacement(d.app, capability.ProviderTempo)
	if err != nil {
		return err
	}
	if placement.Scope == capability.ScopeExternal {
		return errors.New("external Tempo placement requires an external trace storage adapter")
	}
	if application.TelemetryProviderForDeployment().Kind != capability.ProviderOTelCollector {
		return errors.New("managed Tempo requires the managed OpenTelemetry Collector transport")
	}
	return nil
}

func (d *Driver) Provision(ctx context.Context, _ capability.Resource, _ capability.Binding) error {
	if d.realization == nil {
		return errors.New("managed Tempo realization is required")
	}
	_, err := d.realization.Apply(ctx)
	return err
}

func (d *Driver) Bind(context.Context, capability.Resource, capability.Binding) error { return nil }

func (d *Driver) Verify(ctx context.Context, _ capability.Resource, _ capability.Binding) error {
	if d.realization == nil {
		return errors.New("managed Tempo realization is required")
	}
	return d.realization.VerifyTrace(ctx, telemetry.ProbeTraceIDHex)
}

func PlacementFor(m application.Manifest) (Placement, error) {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return Placement{}, err
	}
	return PlacementForAt(dataDir, "", m)
}

func PlacementForAt(dataDir, namespace string, m application.Manifest) (Placement, error) {
	p, err := application.ResolveProviderPlacement(m, capability.ProviderTempo)
	if err != nil {
		return Placement{}, err
	}
	return retainedPlacementIdentityAt(dataDir, namespace, m, p)
}

// Native owner lookup can use the existing registered placement without
// letting a new invocation preference redirect retirement to another owner.
func retainedPlacementIdentityAt(dataDir, namespace string, m application.Manifest, p capability.ProviderPlacement) (Placement, error) {
	namespace = strings.TrimSpace(strings.ReplaceAll(namespace, ".", "-"))
	prefix := ""
	if namespace != "" {
		prefix = namespace + "-"
	}
	switch p.Scope {
	case capability.ScopeShared:
		if err := bhruntime.CheckSharedProviderIdentity(dataDir, "tempo"); err != nil {
			return Placement{}, err
		}
		project := bhruntime.SharedProjectName(namespace)
		network := "baseharbor-" + prefix + "traces"
		volume := "baseharbor-" + prefix + "tempo-data"
		dir := filepath.Join(filepath.Clean(dataDir), "providers", "tempo", "shared")
		return Placement{Scope: p.Scope, Project: project, Network: network, Volume: volume, Dir: dir, SharingBoundary: p.SharingBoundary}, nil
	case capability.ScopeApplication:
		suffix := prefix + m.Name + "-" + m.Environment
		return Placement{Scope: p.Scope, Project: bhruntime.ApplicationProjectName(namespace, m.Name, m.Environment), Network: "baseharbor-traces-" + suffix, Volume: "baseharbor-tempo-data-" + suffix, Dir: filepath.Join(filepath.Clean(dataDir), "providers", "tempo", "applications", m.Name, m.Environment), OwnerApplication: m.Name}, nil
	case capability.ScopeExternal:
		return Placement{Scope: p.Scope}, nil
	default:
		return Placement{}, fmt.Errorf("unsupported Tempo provider scope %q", p.Scope)
	}
}

func EnsureProviderFiles(ctx context.Context, issuer serviceaccess.Issuer, m application.Manifest) (ProviderFiles, Placement, error) {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return ProviderFiles{}, Placement{}, err
	}
	return EnsureProviderFilesAt(ctx, issuer, dataDir, "", m)
}

func EnsureProviderFilesAt(ctx context.Context, issuer serviceaccess.Issuer, dataDir, namespace string, m application.Manifest) (ProviderFiles, Placement, error) {
	return ensureProviderFilesAt(ctx, issuer, dataDir, namespace, m, nil)
}

func ensureProviderFilesAt(ctx context.Context, issuer serviceaccess.Issuer, dataDir, namespace string, m application.Manifest, storage *objectstorage.PlatformBucket) (ProviderFiles, Placement, error) {
	if application.ComponentHA(m, "traces") && storage == nil {
		return ProviderFiles{}, Placement{}, errors.New("Tempo HA requires an explicitly prepared object-storage binding")
	}
	p, err := PlacementForAt(dataDir, namespace, m)
	if err != nil {
		return ProviderFiles{}, Placement{}, err
	}
	if p.Scope == capability.ScopeExternal {
		return ProviderFiles{}, p, errors.New("external Tempo adapter is not implemented")
	}
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		return ProviderFiles{}, p, err
	}
	files := ProviderFiles{Dir: p.Dir, Compose: filepath.Join(p.Dir, "compose.yaml"), Env: filepath.Join(p.Dir, "runtime.env"), Config: filepath.Join(p.Dir, "tempo.yaml")}
	if err := providertopology.RequireVariant(files.Compose, "tempo", "tempo-distributor-1", application.ComponentHA(m, "traces")); err != nil {
		return ProviderFiles{}, Placement{}, err
	}
	req := application.AvailabilityIntent(m).Resolve("traces")
	if req.Instances > 0 && ((req.HA && req.Instances != 2) || (!req.HA && req.Instances != 1)) {
		return ProviderFiles{}, Placement{}, errors.New("Tempo native topology cannot satisfy the requested instance override")
	}
	port := ""
	if data, err := os.ReadFile(files.Env); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok && k == "BASEHARBOR_TEMPO_PORT" {
				port = strings.TrimSpace(v)
			}
		}
	}
	if port == "" {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return ProviderFiles{}, p, err
		}
		port = strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
		_ = ln.Close()
	}
	var env strings.Builder
	fmt.Fprintf(&env, "BASEHARBOR_TEMPO_PORT=%s\n", port)
	config := configYAML()
	if storage != nil {
		fmt.Fprintf(&env, "BASEHARBOR_TEMPO_S3_ENDPOINT=%s\n", strings.TrimPrefix(storage.Endpoint, "https://"))
		fmt.Fprintf(&env, "BASEHARBOR_TEMPO_S3_BUCKET=%s\n", storage.Name)
		fmt.Fprintf(&env, "BASEHARBOR_TEMPO_S3_ACCESS_KEY_ID=%s\n", storage.AccessKeyID)
		fmt.Fprintf(&env, "BASEHARBOR_TEMPO_S3_SECRET_ACCESS_KEY=%s\n", storage.SecretAccessKey)
		trust, err := os.ReadFile(storage.TrustBundle)
		if err != nil {
			return ProviderFiles{}, p, fmt.Errorf("read Tempo object-storage trust bundle: %w", err)
		}
		if err := writeContainerReadableProjection(filepath.Join(files.Dir, "object-storage-ca.pem"), trust); err != nil {
			return ProviderFiles{}, p, fmt.Errorf("project Tempo object-storage trust bundle: %w", err)
		}
		config = tempoHAConfig()
	}
	if err := os.WriteFile(files.Env, []byte(env.String()), 0o600); err != nil {
		return ProviderFiles{}, p, err
	}
	if err := writeContainerReadableProjection(files.Config, []byte(config)); err != nil {
		return ProviderFiles{}, p, err
	}
	accessPolicy, err := serviceaccess.Resolve(m.Environment, "tempo", serviceaccess.AuthenticationMTLS)
	if err != nil {
		return ProviderFiles{}, p, err
	}
	accessSpec := tempoAccessSpec()
	if storage != nil {
		accessSpec = tempoHAQueryAccessSpec()
	}
	accessFiles, err := serviceaccess.EnsureHTTPGateway(ctx, issuer, accessPolicy, files.Dir, accessSpec)
	if err != nil {
		return ProviderFiles{}, p, err
	}
	compose := composeYAMLWithAccess(p, accessFiles)
	if storage != nil {
		compose = tempoHACompose(p, accessFiles, *storage)
	}
	if err := os.WriteFile(files.Compose, []byte(compose), 0o600); err != nil {
		return ProviderFiles{}, p, err
	}
	return files, p, nil
}

// writeContainerReadableProjection creates a non-secret configuration or
// public trust-bundle projection for Tempo's fixed non-root container user.
// The authoritative inputs remain protected; these consumer-only bind mounts
// are read-only in Compose. Explicit chmod makes behavior independent of umask.
func writeContainerReadableProjection(path string, data []byte) error {
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return err
	}
	return os.Chmod(path, 0o644)
}

func ExistingProviderFiles(m application.Manifest) (ProviderFiles, Placement, error) {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return ProviderFiles{}, Placement{}, err
	}
	return ExistingProviderFilesAt(dataDir, "", m)
}

func ExistingProviderFilesAt(dataDir, namespace string, m application.Manifest) (ProviderFiles, Placement, error) {
	p, err := PlacementForAt(dataDir, namespace, m)
	if err != nil {
		return ProviderFiles{}, Placement{}, err
	}
	if p.Scope == capability.ScopeExternal {
		return ProviderFiles{}, p, os.ErrNotExist
	}
	files := ProviderFiles{Dir: p.Dir, Compose: filepath.Join(p.Dir, "compose.yaml"), Env: filepath.Join(p.Dir, "runtime.env"), Config: filepath.Join(p.Dir, "tempo.yaml")}
	for _, path := range []string{files.Compose, files.Env, files.Config} {
		if _, err := os.Stat(path); err != nil {
			return ProviderFiles{}, p, err
		}
	}
	return files, p, nil
}

func Provision(ctx context.Context, runtime Runtime, issuer serviceaccess.Issuer, m application.Manifest) (Placement, error) {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return Placement{}, err
	}
	return ProvisionAt(ctx, runtime, issuer, m, dataDir, "")
}

type tempoBucketPreparation func(context.Context, objectstorage.Runtime, serviceaccess.Issuer, string, string, application.Manifest) (objectstorage.PlatformBucket, error)

func ProvisionAt(ctx context.Context, runtime Runtime, issuer serviceaccess.Issuer, m application.Manifest, dataDir, namespace string) (Placement, error) {
	return provisionTempoAt(ctx, runtime, issuer, m, dataDir, namespace, func(ctx context.Context, r objectstorage.Runtime, i serviceaccess.Issuer, root, ns string, app application.Manifest) (objectstorage.PlatformBucket, error) {
		return objectstorage.EnsurePlatformBucketAt(ctx, r, i, root, ns, "tempo", application.AvailabilityIntent(app).Resolve("object_storage"))
	})
}

func provisionTempoAt(ctx context.Context, runtime Runtime, issuer serviceaccess.Issuer, m application.Manifest, dataDir, namespace string, prepareBucket tempoBucketPreparation) (Placement, error) {
	var (
		files ProviderFiles
		p     Placement
		err   error
	)
	if application.ComponentHA(m, "traces") {
		placement, placementErr := PlacementForAt(dataDir, namespace, m)
		if placementErr != nil {
			return Placement{}, placementErr
		}
		if err := providertopology.RequireVariant(filepath.Join(placement.Dir, "compose.yaml"), "tempo", "tempo-distributor-1", true); err != nil {
			return Placement{}, err
		}
		storageRuntime, ok := runtime.(objectstorage.Runtime)
		if !ok {
			return Placement{}, errors.New("Tempo HA requires runtime object-storage administration support")
		}
		bucket, bucketErr := prepareBucket(ctx, storageRuntime, issuer, dataDir, namespace, m)
		if bucketErr != nil {
			return Placement{}, fmt.Errorf("prepare Tempo HA object storage: %w", bucketErr)
		}
		files, p, err = ensureProviderFilesAt(ctx, issuer, dataDir, namespace, m, &bucket)
	} else {
		files, p, err = EnsureProviderFilesAt(ctx, issuer, dataDir, namespace, m)
	}
	if err != nil {
		return Placement{}, err
	}
	if err := runtime.ConfigProject(ctx, p.Project, files.Compose, files.Env); err != nil {
		return Placement{}, err
	}
	if err := runtime.UpProject(ctx, p.Project, files.Compose, files.Env); err != nil {
		diagnosticCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if diagnostics, ok := runtime.(interface {
			DiagnosticsProject(context.Context, string, string, string) string
		}); ok {
			if details := strings.TrimSpace(diagnostics.DiagnosticsProject(diagnosticCtx, p.Project, files.Compose, files.Env)); details != "" {
				return Placement{}, fmt.Errorf("%w\n%s", err, details)
			}
		}
		return Placement{}, err
	}
	endpoint, err := ProviderEndpoint(files)
	if err != nil {
		return Placement{}, err
	}
	client, err := tempoHTTPClient(m, files)
	if err != nil {
		return Placement{}, err
	}
	if err := waitReady(ctx, client, endpoint); err != nil {
		return Placement{}, err
	}
	class := observability.SourcePlatformProvider
	if p.Scope == capability.ScopeApplication {
		class = observability.SourceApplicationProvider
	}
	metricsPolicy, err := application.MetricsPolicy(m)
	if err != nil {
		return Placement{}, err
	}
	metricsEnabled := (application.HasMetricsSources(m) || application.HasRuntimeMetricsPermissions(m)) && metricsPolicy.Enabled
	if class == observability.SourceApplicationProvider {
		metricsEnabled = metricsEnabled && metricsPolicy.Collect[application.MetricsSourceApplicationProvider]
	} else {
		metricsEnabled = metricsEnabled && metricsPolicy.Collect[application.MetricsSourcePlatformProvider]
	}
	signals := map[string]observability.ProviderSignalRuntime{}
	if metricsEnabled {
		signals["tempo-metrics"] = observability.ProviderSignalRuntime{
			Network: p.Network,
			Target:  "tempo:3200",
		}
	}
	if err := observability.RegisterProviderSignals(observability.ProviderSignalRegistration{
		ID:               "tempo:" + p.Project,
		Descriptor:       capability.TempoIntegration,
		Class:            class,
		Scope:            p.Scope,
		SharingBoundary:  p.SharingBoundary,
		OwnerApplication: p.OwnerApplication,
		Enabled:          map[observability.SignalKind]bool{observability.SignalMetrics: metricsEnabled},
		Signals:          signals,
	}); err != nil {
		return Placement{}, err
	}
	return p, nil
}

func StopProvider(ctx context.Context, runtime Runtime, m application.Manifest) error {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return err
	}
	return StopProviderAt(ctx, runtime, m, dataDir, "")
}

func StopProviderAt(ctx context.Context, runtime Runtime, m application.Manifest, dataDir, namespace string) error {
	p, err := PlacementForAt(dataDir, namespace, m)
	if err != nil || p.Scope != capability.ScopeApplication {
		return err
	}
	files := ProviderFiles{Dir: p.Dir, Compose: filepath.Join(p.Dir, "compose.yaml"), Env: filepath.Join(p.Dir, "runtime.env"), Config: filepath.Join(p.Dir, "tempo.yaml")}
	if _, err := os.Stat(files.Compose); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return runtime.StopProject(ctx, p.Project, files.Compose, files.Env)
}

func DestroyProvider(ctx context.Context, runtime Runtime, m application.Manifest) error {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return err
	}
	return DestroyProviderAt(ctx, runtime, m, dataDir, "")
}

func DestroyProviderAt(ctx context.Context, runtime Runtime, m application.Manifest, dataDir, namespace string) error {
	p, err := PlacementForAt(dataDir, namespace, m)
	if err != nil || p.Scope == capability.ScopeExternal {
		return err
	}
	files := ProviderFiles{Dir: p.Dir, Compose: filepath.Join(p.Dir, "compose.yaml"), Env: filepath.Join(p.Dir, "runtime.env"), Config: filepath.Join(p.Dir, "tempo.yaml")}
	if _, err := os.Stat(files.Compose); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err := runtime.DestroyProject(ctx, p.Project, files.Compose, files.Env); err != nil {
		return err
	}
	_ = observability.Remove("tempo:" + p.Project)
	return os.RemoveAll(p.Dir)
}

func DestroyAllSharedProviders(ctx context.Context, runtime Runtime) error {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return err
	}
	return DestroyAllSharedProvidersAt(ctx, runtime, dataDir, "")
}

func DestroyAllSharedProvidersAt(ctx context.Context, runtime Runtime, dataDir, namespace string) error {
	root := filepath.Join(filepath.Clean(dataDir), "providers", "tempo", "shared")
	namespace = strings.TrimSpace(strings.ReplaceAll(namespace, ".", "-"))
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	destroyAt := func(dir, project string) error {
		files := ProviderFiles{Dir: dir, Compose: filepath.Join(dir, "compose.yaml"), Env: filepath.Join(dir, "runtime.env"), Config: filepath.Join(dir, "tempo.yaml")}
		if _, err := os.Stat(files.Compose); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		if err := runtime.DestroyProject(ctx, project, files.Compose, files.Env); err != nil {
			return err
		}
		_ = observability.Remove("tempo:" + project)
		return nil
	}
	sharedProject := bhruntime.SharedProjectName(namespace)
	if err := destroyAt(root, sharedProject); err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		project := sharedProject + "-" + entry.Name()
		if err := destroyAt(filepath.Join(root, entry.Name()), project); err != nil {
			return err
		}
	}
	return os.RemoveAll(root)
}

func NetworkEndpoint(p Placement) string { return "http://tempo:4318" }

// ManagedAccessAliases returns the backend-network service addresses of one
// managed service-access gateway, given its compose service name. The first
// entry is the bare service name — the identity every consumer that shares
// the gateway's networks resolves through the compose project's DNS; the
// second is the stable fully-qualified BaseHarbor access alias, the form
// peers address it by when they reach the gateway over a shared managed
// network. The gateway is the only component that terminates the enforced TLS
// (and, where the policy demands it, verifies client certificates), so these
// identities are what every TLS-verifying client — the host read path
// (tempoHTTPClient) and any datasource endpoint rendered for a container-side
// consumer (internal/metrics) — must name, and they are the names the gateway
// certificate carries. The qualified alias additionally survives the
// gateway's network_mode consumers, where the project-local name is not
// resolvable on its own. Both are service addresses, never loopback
// addresses: a consumer in another network namespace (for example the pinned
// Perses instance) reaches the gateway through them.
func ManagedAccessAliases(gatewayServiceName string) []string {
	name := strings.TrimSpace(gatewayServiceName)
	if name == "" {
		return nil
	}
	return []string{name, name + ".access.baseharbor.internal"}
}

func ProviderEndpoint(files ProviderFiles) (string, error) {
	data, err := os.ReadFile(files.Env)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok && k == "BASEHARBOR_TEMPO_PORT" {
			port, err := strconv.Atoi(strings.TrimSpace(v))
			if err != nil || port < 1 || port > 65535 {
				return "", errors.New("invalid Tempo port")
			}
			return fmt.Sprintf("https://127.0.0.1:%d", port), nil
		}
	}
	return "", errors.New("Tempo port is missing")
}

// TempoAccessSpecForTests exposes the production tempo-access gateway spec
// (the runtime's own rendering input, compose and PKI reconciliation alike) to
// the datasource tests' gateway fixture, so a fixture can never drift from the
// boundary the deployment composes.
func TempoAccessSpecForTests() serviceaccess.HTTPGatewaySpec {
	return tempoAccessSpec()
}

func tempoAccessSpec() serviceaccess.HTTPGatewaySpec {
	return serviceaccess.HTTPGatewaySpec{
		ServiceName: "tempo-access",
		Upstream:    "http://tempo:3200",
		// The gateway's server certificate carries the backend-network
		// aliases ManagedAccessAliases names (0428-091 P1) beside the
		// loopback identity, so a consumer that addresses the boundary by a
		// service address — Perses' datasource proxy and every
		// TLS-verifying client — completes verification against the managed
		// runtime CA. The aliases are service addresses, never routable
		// literals.
		CertificateNames: ManagedAccessAliases("tempo-access"),
		// The compose service definition registers the aliases on the
		// gateway's network membership, so the names the certificate and the
		// datasource URL carry actually resolve to the gateway container.
		NetworkAliases:   ManagedAccessAliases("tempo-access"),
		PublishedPortEnv: "BASEHARBOR_TEMPO_PORT",
		ContainerPort:    8443,
		Networks:         []string{"traces"},
		RequireClient:    true,
	}
}

func tempoHTTPClient(m application.Manifest, files ProviderFiles) (*http.Client, error) {
	policy, err := serviceaccess.Resolve(m.Environment, "tempo", serviceaccess.AuthenticationMTLS)
	if err != nil {
		return nil, err
	}
	material, err := serviceaccess.ExistingTLSMaterial(policy, filepath.Join(files.Dir, "service-access", "pki"))
	if err != nil {
		return nil, fmt.Errorf("load Tempo service access identity: %w", err)
	}
	client, err := serviceaccess.NewHTTPClientForPolicy(material, policy)
	if err != nil {
		return nil, err
	}
	return withTempoHostHeader(client, policy.ServerName), nil
}

type tempoHostHeaderTransport struct {
	base http.RoundTripper
	host string
}

func (t tempoHostHeaderTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Host = t.host
	return t.base.RoundTrip(clone)
}

func withTempoHostHeader(client *http.Client, host string) *http.Client {
	if client == nil || strings.TrimSpace(host) == "" {
		return client
	}
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	copyClient := *client
	copyClient.Transport = tempoHostHeaderTransport{base: base, host: host}
	return &copyClient
}

func VerifyTrace(ctx context.Context, m application.Manifest, traceID string) error {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return err
	}
	return VerifyTraceAt(ctx, m, traceID, dataDir, "")
}

func VerifyTraceAt(ctx context.Context, m application.Manifest, traceID, dataDir, namespace string) error {
	files, _, err := ExistingProviderFilesAt(dataDir, namespace, m)
	if err != nil {
		return err
	}
	endpoint, err := ProviderEndpoint(files)
	if err != nil {
		return err
	}
	client, err := tempoHTTPClient(m, files)
	if err != nil {
		return err
	}
	deadline, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		req, _ := http.NewRequestWithContext(deadline, http.MethodGet, strings.TrimRight(endpoint, "/")+"/api/traces/"+traceID, nil)
		resp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-deadline.Done():
			return fmt.Errorf("Tempo did not return verification trace %s before timeout", traceID)
		case <-ticker.C:
		}
	}
}

func waitReady(ctx context.Context, client *http.Client, endpoint string) error {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/ready", nil)
		resp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
			_ = resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func configYAML() string {
	return `server:
  http_listen_port: 3200
distributor:
  receivers:
    otlp:
      protocols:
        http:
          endpoint: 0.0.0.0:4318
storage:
  trace:
    backend: local
    block:
      version: vParquet4
    wal:
      path: /var/tempo/wal
    local:
      path: /var/tempo/traces
usage_report:
  reporting_enabled: false
`
}

func composeYAML(p Placement) string {
	access := serviceaccess.HTTPGatewayFiles{Caddyfile: "./service-access/Caddyfile", Material: serviceaccess.TLSMaterial{CA: "./service-access/runtime/ca.pem", ServerCertificate: "./service-access/runtime/server.pem", ServerKey: "./service-access/runtime/server-key.pem"}}
	return composeYAMLWithAccess(p, access)
}

func composeYAMLWithAccess(p Placement, access serviceaccess.HTTPGatewayFiles) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf(`services:
  tempo:
    image: %s
    restart: unless-stopped
    read_only: true
    cap_drop: ["ALL"]
    security_opt: ["no-new-privileges:true"]
    tmpfs:
      - /tmp:rw,noexec,nosuid,nodev
    command: ["-config.file=/etc/tempo/tempo.yaml"]
    volumes:
      - ./tempo.yaml:/etc/tempo/tempo.yaml:ro
      - tempo-data:/var/tempo
    ports:
      - "127.0.0.1:${BASEHARBOR_TEMPO_PORT}:3200"
    networks:
      traces:
        aliases: [tempo]
networks:
  traces:
    name: %q
volumes:
  tempo-data:
    name: %q
`, ProviderImage, p.Network, p.Volume))
	text := b.String()
	text = strings.Replace(text, "    ports:\n      - \"127.0.0.1:$"+"{BASEHARBOR_TEMPO_PORT}:3200\"\n", "", 1)
	insert := serviceaccess.HTTPGatewayComposeService(access, tempoAccessSpec())
	text = strings.Replace(text, "networks:\n  traces:\n", insert+"networks:\n  traces:\n", 1)
	return text
}
