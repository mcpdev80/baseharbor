package telemetry

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/observability"
	"github.com/mcpdev80/baseharbor/internal/providertopology"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
)

type OTLPInstance struct {
	HostEndpoint      string
	WorkloadEndpoint  string
	TrustBundle       []byte
	ClientCertificate []byte
	ClientKey         []byte
	HTTPClient        *http.Client
	Network           string
	ObservationID     string
}

type OTLPRealization interface {
	Apply(context.Context) (OTLPInstance, error)
	Existing(context.Context) (OTLPInstance, error)
	Destroy(context.Context) error
}

type runtimeOTLPRealization struct {
	runtime       Runtime
	app           application.Manifest
	issuer        serviceaccess.Issuer
	traceEndpoint string
	traceNetwork  string
	dataDir       string
	namespace     string
}

func newRuntimeOTLPRealization(runtime Runtime, app application.Manifest, issuer serviceaccess.Issuer, dataDir, namespace string) OTLPRealization {
	return &runtimeOTLPRealization{
		runtime: runtime, app: app, issuer: issuer,
		dataDir: strings.TrimSpace(dataDir), namespace: strings.TrimSpace(namespace),
	}
}

func (r *runtimeOTLPRealization) SetTraceBackend(endpoint, network string) {
	r.traceEndpoint = strings.TrimSpace(endpoint)
	r.traceNetwork = strings.TrimSpace(network)
}

func (r *runtimeOTLPRealization) providerFiles(ctx context.Context, ensure bool) (ProviderFiles, error) {
	if ensure {
		if r.dataDir != "" && r.dataDir != "." {
			return EnsureProviderFilesWithTraceBackendForEnvironmentAt(ctx, r.issuer, r.traceEndpoint, r.traceNetwork, r.app.Environment, r.dataDir, r.namespace, application.AvailabilityIntent(r.app).Resolve("telemetry"))
		}
		return EnsureProviderFilesWithTraceBackendForEnvironment(ctx, r.issuer, r.traceEndpoint, r.traceNetwork, r.app.Environment, application.AvailabilityIntent(r.app).Resolve("telemetry"))
	}
	if r.dataDir != "" && r.dataDir != "." {
		return ExistingProviderFilesAt(r.dataDir, r.namespace)
	}
	return ExistingProviderFiles()
}

func (r *runtimeOTLPRealization) Apply(ctx context.Context) (OTLPInstance, error) {
	files, err := r.providerFiles(ctx, true)
	if err != nil {
		return OTLPInstance{}, err
	}
	
	// Validate the new compose configuration before attempting any cleanup.
	// This ensures the new layout is valid before we remove the old gateway.
	if err := r.runtime.ConfigProject(ctx, files.Project, files.Compose, files.Env); err != nil {
		return OTLPInstance{}, fmt.Errorf("validate OpenTelemetry Collector configuration: %w", err)
	}
	
	// Remove the legacy gateway service only for verified single-member transitions.
	// In HA mode (members > 1), the gateway is still required for failover and must
	// be preserved. We check the member count from the newly rendered compose.
	members, err := providertopology.ResolveMembers(files.Compose, ProviderService, 2)
	if err != nil {
		return OTLPInstance{}, fmt.Errorf("resolve member count for gateway cleanup: %w", err)
	}
	
	if members == 1 {
		// Single-member transition: remove the old gateway service if it exists.
		if cleaner, ok := r.runtime.(legacyServiceCleaner); ok {
			if err := cleaner.RemoveProjectServices(ctx, files.Project, "otel-collector-access"); err != nil {
				return OTLPInstance{}, fmt.Errorf("remove legacy OpenTelemetry access gateway: %w", err)
			}
		}
	}
	// In HA mode (members > 1), the gateway is preserved for failover support.
	
	if err := r.runtime.UpProject(ctx, files.Project, files.Compose, files.Env); err != nil {
		return OTLPInstance{}, fmt.Errorf("start OpenTelemetry Collector: %w", err)
	}
	instance, err := r.instance(files)
	if err != nil {
		return OTLPInstance{}, err
	}
	readyCtx, readyCancel := context.WithTimeout(ctx, 45*time.Second)
	err = waitOTLP(readyCtx, instance.HTTPClient, instance.HostEndpoint)
	readyCancel()
	if err != nil {
		detail := ""
		if diagnostics, ok := r.runtime.(interface {
			DiagnosticsProject(context.Context, string, string, string) string
		}); ok {
			diagnosticCtx, diagnosticCancel := context.WithTimeout(context.Background(), 5*time.Second)
			detail = strings.TrimSpace(diagnostics.DiagnosticsProject(diagnosticCtx, files.Project, files.Compose, files.Env))
			diagnosticCancel()
		}
		if detail != "" {
			return OTLPInstance{}, fmt.Errorf("wait for OpenTelemetry Collector readiness: %w\n%s", err, detail)
		}
		return OTLPInstance{}, fmt.Errorf("wait for OpenTelemetry Collector readiness: %w", err)
	}
	return instance, nil
}

func (r *runtimeOTLPRealization) Existing(ctx context.Context) (OTLPInstance, error) {
	files, err := r.providerFiles(ctx, false)
	if err != nil {
		return OTLPInstance{}, err
	}
	return r.instance(files)
}

func (r *runtimeOTLPRealization) Destroy(ctx context.Context) error {
	var dataDir string
	if r.dataDir != "" && r.dataDir != "." {
		dataDir = filepath.Clean(r.dataDir)
	}
	if dataDir == "" {
		return DestroySharedProvider(ctx, r.runtime)
	}
	return DestroySharedProviderAt(ctx, r.runtime, dataDir, r.namespace)
}

func (r *runtimeOTLPRealization) instance(files ProviderFiles) (OTLPInstance, error) {
	hostEndpoint, err := providerEndpoint(files)
	if err != nil {
		return OTLPInstance{}, err
	}
	client, err := managedOTLPHTTPClient(r.app.Environment, files)
	if err != nil {
		return OTLPInstance{}, err
	}
	// The reader and the instance contract resolve the SAME reconciled identity:
	// the shared member PKI under the member state tree, through the one policy
	// the writer used. A second Resolve here could only disagree with the
	// writer about the server name or the client duty.
	_, material, err := managedOTLSTLSMaterial(r.app.Environment, files)
	if err != nil {
		return OTLPInstance{}, err
	}
	read := func(path string) ([]byte, error) {
		path = strings.TrimSpace(path)
		if path == "" {
			return nil, nil
		}
		return os.ReadFile(path)
	}
	ca, err := read(material.CA)
	if err != nil {
		return OTLPInstance{}, err
	}
	cert, err := read(material.ClientCertificate)
	if err != nil {
		return OTLPInstance{}, err
	}
	key, err := read(material.ClientKey)
	if err != nil {
		return OTLPInstance{}, err
	}
	// The workload-visible identity is the stable service name the shared
	// certificate carries. It is the name the Collector presents and the name
	// the reader verifies, so one value describes both endpoints.
	containerHost := ManagedOTLSServerName
	return OTLPInstance{
		HostEndpoint:      hostEndpoint,
		WorkloadEndpoint:  "https://" + containerHost + ":4318",
		TrustBundle:       ca,
		ClientCertificate: cert,
		ClientKey:         key,
		HTTPClient:        client,
		Network:           files.Network,
		ObservationID:     "opentelemetry-collector:" + files.Project,
	}, nil
}

func registerOTLPObservation(app application.Manifest, instance OTLPInstance) error {
	metricsPolicy, err := application.MetricsPolicy(app)
	if err != nil {
		return err
	}
	metricsEnabled := (application.HasMetricsSources(app) || application.HasRuntimeMetricsPermissions(app)) &&
		metricsPolicy.Enabled && metricsPolicy.Collect[application.MetricsSourcePlatformProvider]
	signals := map[string]observability.ProviderSignalRuntime{}
	if metricsEnabled {
		signals["collector-metrics"] = observability.ProviderSignalRuntime{
			Network: instance.Network,
			Target:  "otel-collector-metrics:8888",
		}
	}
	return observability.RegisterProviderSignals(observability.ProviderSignalRegistration{
		ID:         instance.ObservationID,
		Descriptor: capability.OTelCollectorIntegration,
		Class:      observability.SourcePlatformProvider,
		Scope:      capability.ScopeShared,
		Enabled:    map[observability.SignalKind]bool{observability.SignalMetrics: metricsEnabled},
		Signals:    signals,
	})
}

func (d *Driver) RotatePKI(ctx context.Context) error {
	if d.runtime == nil || d.issuer == nil {
		return errors.New("managed OTLP PKI rotation requires runtime and issuer")
	}
	reconcile := func() (ProviderFiles, error) {
		files, err := d.ensureProviderFiles(ctx)
		if err != nil {
			return ProviderFiles{}, err
		}
		if err := d.runtime.ConfigProject(ctx, files.Project, files.Compose, files.Env); err != nil {
			return ProviderFiles{}, err
		}
		// Bring down existing containers so the next UpProject starts fresh
		// containers with the updated PKI material. Without this, running
		// containers keep their old server certificates and the TLS handshake
		// fails after the CA rotates.
		if err := d.runtime.DownProject(ctx, files.Project, files.Compose, files.Env); err != nil {
			return ProviderFiles{}, err
		}
		if err := d.runtime.UpProject(ctx, files.Project, files.Compose, files.Env); err != nil {
			return ProviderFiles{}, err
		}
		endpoint, err := providerEndpoint(files)
		if err != nil {
			return ProviderFiles{}, err
		}
		client, err := managedOTLPHTTPClient(d.app.Environment, files)
		if err != nil {
			return ProviderFiles{}, err
		}
		verifyCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		if err := waitOTLP(verifyCtx, client, endpoint); err != nil {
			return ProviderFiles{}, fmt.Errorf("verify OTLP after PKI reconcile: %w", err)
		}
		d.client = client
		return files, nil
	}

	files, err := reconcile()
	if err != nil {
		return fmt.Errorf("reconcile replacement OTLP PKI with overlap: %w", err)
	}
	// HA mode creates two managed identities: the member tree and the gateway
	// tree. Both must retire after successful verification to complete rotation.
	memberPolicy, err := managedOTLSPolicy(d.app.Environment)
	if err != nil {
		return err
	}
	if err := serviceaccess.RetireTLSOverlap(ctx, d.issuer, memberPolicy, managedOTLPPKIDir(files.Dir)); err != nil {
		return fmt.Errorf("retire previous OTLP members CA: %w", err)
	}
	// The gateway reconciles under its own state tree with the same policy but
	// different server name. Retire it as well so both old CAs are removed.
	gatewayPolicy := memberPolicy
	gatewayPolicy.ServerName = ManagedOTLSServerName
	if err := serviceaccess.RetireTLSOverlap(ctx, d.issuer, gatewayPolicy, managedOTLPGatewayPKIDir(files.Dir)); err != nil {
		return fmt.Errorf("retire previous OTLP gateway CA: %w", err)
	}
	if _, err := reconcile(); err != nil {
		return fmt.Errorf("reconcile OTLP after CA retirement: %w", err)
	}
	return nil
}
