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
			if err := cleaner.RemoveProjectServices(ctx, files.Project, managedOTLPGatewayService); err != nil {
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

	// Resolve the member count to decide the rotation strategy.
	files, err := d.existingProviderFiles()
	if err != nil {
		return fmt.Errorf("resolve current OTLP provider files: %w", err)
	}
	members, err := providertopology.ResolveMembers(files.Compose, ProviderService, 2)
	if err != nil {
		return fmt.Errorf("resolve member count for rotation strategy: %w", err)
	}

	// Phase 1: Ensure the new PKI material exists on disk (without restarting
	// containers). This is the overlap phase where the new CA is prepared.
	newFiles, err := d.ensureProviderFiles(ctx)
	if err != nil {
		return fmt.Errorf("ensure replacement OTLP PKI material: %w", err)
	}

	// Validate the new compose configuration.
	if err := d.runtime.ConfigProject(ctx, newFiles.Project, newFiles.Compose, newFiles.Env); err != nil {
		return fmt.Errorf("validate rotated OTLP configuration: %w", err)
	}

	if members > 1 {
		// HA mode: restart members and gateway in a staggered fashion to preserve
		// ingress. The gateway stays up and routes to surviving members while each
		// member is restarted one at a time with the new PKI material.
		if err := d.rotateHAPKI(ctx, newFiles, members); err != nil {
			return fmt.Errorf("rotate HA OTLP PKI: %w", err)
		}
	} else {
		// Single-member: the collector has reload_interval: 30s for client CA
		// trust, but the server certificate/key are loaded at startup. A single
		// restart is acceptable since there is no HA ingress to preserve.
		if err := d.runtime.ConfigProject(ctx, newFiles.Project, newFiles.Compose, newFiles.Env); err != nil {
			return fmt.Errorf("validate single-member OTLP configuration: %w", err)
		}
		if err := d.runtime.DownProject(ctx, newFiles.Project, newFiles.Compose, newFiles.Env); err != nil {
			return fmt.Errorf("stop single-member OTLP collector: %w", err)
		}
		if err := d.runtime.UpProject(ctx, newFiles.Project, newFiles.Compose, newFiles.Env); err != nil {
			return fmt.Errorf("restart single-member OTLP collector: %w", err)
		}
	}

	// Verify the new identity works before retiring the old CA.
	verifyEndpoint, err := providerEndpoint(newFiles)
	if err != nil {
		return fmt.Errorf("resolve OTLP endpoint after rotation: %w", err)
	}
	client, err := managedOTLPHTTPClient(d.app.Environment, newFiles)
	if err != nil {
		return fmt.Errorf("build client for rotated identity: %w", err)
	}
	verifyCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if err := waitOTLP(verifyCtx, client, verifyEndpoint); err != nil {
		return fmt.Errorf("verify OTLP with new identity before retirement: %w", err)
	}
	d.client = client

	// Phase 2: Retire the old CAs now that the new identity is verified.
	memberPolicy, err := managedOTLSPolicy(d.app.Environment)
	if err != nil {
		return err
	}
	if err := serviceaccess.RetireTLSOverlap(ctx, d.issuer, memberPolicy, managedOTLPPKIDir(newFiles.Dir)); err != nil {
		return fmt.Errorf("retire previous OTLP members CA: %w", err)
	}
	gatewayPolicy := memberPolicy
	gatewayPolicy.ServerName = ManagedOTLSServerName
	if err := serviceaccess.RetireTLSOverlap(ctx, d.issuer, gatewayPolicy, managedOTLPGatewayPKIDir(newFiles.Dir)); err != nil {
		return fmt.Errorf("retire previous OTLP gateway CA: %w", err)
	}

	// Phase 3: After retirement, ensure containers pick up the retired state.
	// For HA the gateway must be restarted as well: it reads its producer trust
	// pool from the projected bytes only at process start, so a running gateway
	// keeps accepting a retired producer certificate long after the retirement
	// wrote the new-only bundle. Members are restarted too, and single-member
	// relies on the collector's reload_interval.
	if members > 1 {
		if err := d.finalizeHARotation(ctx, newFiles); err != nil {
			return fmt.Errorf("finalize HA OTLP rotation: %w", err)
		}
	}

	// Final verification after retirement.
	finalCtx, finalCancel := context.WithTimeout(ctx, 45*time.Second)
	defer finalCancel()
	if err := waitOTLP(finalCtx, client, verifyEndpoint); err != nil {
		return fmt.Errorf("verify OTLP after CA retirement: %w", err)
	}

	return nil
}

// rotateHAPKI restarts HA members in a staggered fashion while keeping the
// gateway and at least one member available. Each member is stopped, its PKI
// material is already on disk from ensureProviderFiles, and it is restarted.
// The gateway continues routing to surviving members throughout.
func (d *Driver) rotateHAPKI(ctx context.Context, files ProviderFiles, members int) error {
	memberNames := providertopology.Names(ProviderService, members)
	environment := map[string]string{}
	if data, err := os.ReadFile(files.Env); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if key, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
				environment[strings.TrimSpace(key)] = strings.TrimSpace(value)
			}
		}
	}

	// Stop and restart each member individually. The gateway stays up and
	// routes to whichever members are still running.
	for _, name := range memberNames {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		// Stop this member.
		if err := d.stopProjectService(ctx, files, environment, name); err != nil {
			return fmt.Errorf("stop member %s during rotation: %w", name, err)
		}
		// Start this member with the new PKI material.
		if err := d.startProjectService(ctx, files, environment, name); err != nil {
			return fmt.Errorf("start member %s during rotation: %w", name, err)
		}
		// Brief pause to let the member become ready before restarting the next.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}

	// Restart the gateway to pick up any changes to its upstream trust.
	if err := d.stopProjectService(ctx, files, environment, managedOTLPGatewayService); err != nil {
		return fmt.Errorf("stop gateway during rotation: %w", err)
	}
	if err := d.startProjectService(ctx, files, environment, managedOTLPGatewayService); err != nil {
		return fmt.Errorf("start gateway during rotation: %w", err)
	}

	return nil
}

// finalizeHARotation restarts the members AND the gateway after CA retirement
// so every container re-reads the new-only trust projection. The gateway is
// restarted too, not left running: its producer trust pool and its client
// identity are read from the projected bytes when the Caddy process starts, so
// a gateway left running would keep accepting producers the retirement has
// already dropped. It is restarted LAST, after the projection is regenerated and
// after every member is back, so ingress keeps routing to a live member
// throughout and the new trust is only adopted once the members present it.
func (d *Driver) finalizeHARotation(ctx context.Context, files ProviderFiles) error {
	members, err := providertopology.ResolveMembers(files.Compose, ProviderService, 2)
	if err != nil {
		return err
	}
	if members <= 1 {
		return nil // No HA to finalize.
	}

	// Regenerate the runtime projection before restarting containers so they
	// mount the updated PKI material. The projection is what the containers
	// actually read at /run/baseharbor/tls.
	if err := d.regenerateRuntimeProjection(files); err != nil {
		return fmt.Errorf("regenerate runtime projection before HA finalization: %w", err)
	}

	memberNames := providertopology.Names(ProviderService, members)
	environment := map[string]string{}
	if data, err := os.ReadFile(files.Env); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if key, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
				environment[strings.TrimSpace(key)] = strings.TrimSpace(value)
			}
		}
	}

	for _, name := range memberNames {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if err := d.stopProjectService(ctx, files, environment, name); err != nil {
			return fmt.Errorf("stop member %s after retirement: %w", name, err)
		}
		if err := d.startProjectService(ctx, files, environment, name); err != nil {
			return fmt.Errorf("start member %s after retirement: %w", name, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}

	// Restart the gateway last so it adopts the regenerated, new-only trust
	// projection and presents the current upstream client identity, while at
	// least one member has already been serving throughout.
	if err := d.stopProjectService(ctx, files, environment, managedOTLPGatewayService); err != nil {
		return fmt.Errorf("stop gateway after retirement: %w", err)
	}
	if err := d.startProjectService(ctx, files, environment, managedOTLPGatewayService); err != nil {
		return fmt.Errorf("start gateway after retirement: %w", err)
	}
	return nil
}

// stopProjectService stops a single Compose service within the project.
// It requires the runtime to support selected service operations.
type selectedServiceStopper interface {
	StopProjectFilesSelected(ctx context.Context, project, workdir string, environment map[string]string, services []string, composeFiles ...string) error
}

type selectedServiceStarter interface {
	UpProjectFilesSelected(ctx context.Context, project, workdir string, environment map[string]string, services []string, composeFiles ...string) error
}

func (d *Driver) stopProjectService(ctx context.Context, files ProviderFiles, environment map[string]string, service string) error {
	if stopper, ok := d.runtime.(selectedServiceStopper); ok {
		return stopper.StopProjectFilesSelected(ctx, files.Project, files.Dir, environment, []string{service}, files.Compose)
	}
	// Fallback: if the runtime does not support selected operations, we cannot
	// do a staggered rotation. This should not happen in production.
	return fmt.Errorf("runtime does not support selected service stop for staggered rotation")
}

func (d *Driver) startProjectService(ctx context.Context, files ProviderFiles, environment map[string]string, service string) error {
	if starter, ok := d.runtime.(selectedServiceStarter); ok {
		return starter.UpProjectFilesSelected(ctx, files.Project, files.Dir, environment, []string{service}, files.Compose)
	}
	return fmt.Errorf("runtime does not support selected service start for staggered rotation")
}

// regenerateRuntimeProjection recreates the runtime projection from the
// current PKI material. This ensures the containers mount the updated PKI
// material after rotation.
func (d *Driver) regenerateRuntimeProjection(files ProviderFiles) error {
	policy, err := managedOTLSPolicy(d.app.Environment)
	if err != nil {
		return err
	}

	// Regenerate member runtime projection.
	// The PKI is at files.Dir/members/service-access/pki
	// The runtime projection must be at files.Dir/members/service-access/runtime
	memberServiceAccessDir := filepath.Join(files.Dir, "members", "service-access")
	memberPKIDir := filepath.Join(memberServiceAccessDir, "pki")
	// Read the PROTECTED SOURCE, not the projection: ExistingTLSMaterial prefers
	// a complete projection beside the source, so re-projecting through it would
	// copy the projection onto itself and preserve a CA the retirement already
	// dropped from the source.
	memberMaterial, err := serviceaccess.SourcePKIMaterial(policy, memberPKIDir)
	if err != nil {
		return fmt.Errorf("resolve member PKI material: %w", err)
	}
	if _, err := serviceaccess.ProjectGatewayMaterial(memberServiceAccessDir, memberMaterial); err != nil {
		return fmt.Errorf("project member runtime material: %w", err)
	}

	// Regenerate gateway runtime projection.
	// The PKI is at files.Dir/service-access/pki
	// The runtime projection must be at files.Dir/service-access/runtime
	gatewayServiceAccessDir := filepath.Join(files.Dir, "service-access")
	gatewayPKIDir := filepath.Join(gatewayServiceAccessDir, "pki")
	gatewayPolicy := policy
	gatewayPolicy.ServerName = ManagedOTLSServerName
	gatewayMaterial, err := serviceaccess.SourcePKIMaterial(gatewayPolicy, gatewayPKIDir)
	if err != nil {
		return fmt.Errorf("resolve gateway PKI material: %w", err)
	}
	if _, err := serviceaccess.ProjectGatewayMaterial(gatewayServiceAccessDir, gatewayMaterial); err != nil {
		return fmt.Errorf("project gateway runtime material: %w", err)
	}

	return nil
}
