package metrics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/observability"
	"github.com/mcpdev80/baseharbor/internal/providertopology"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
)

type PrometheusInstance struct {
	Endpoint   string
	HTTPClient *http.Client
}

type PrometheusTarget struct {
	Application string
	Environment string
	Source      string
	Service     string
	Scheme      string
	Port        int
	Path        string
}

type PrometheusRealization interface {
	Apply(context.Context) (PrometheusInstance, error)
	Existing(context.Context) (PrometheusInstance, error)
	RegisterTarget(context.Context, PrometheusTarget) error
	Destroy(context.Context) error
}

type runtimePrometheusRealization struct {
	runtime   Runtime
	app       application.Manifest
	issuer    serviceaccess.Issuer
	runtimeCA string
	dataDir   string
	namespace string
}

func newRuntimePrometheusRealization(runtime Runtime, app application.Manifest, issuer serviceaccess.Issuer, runtimeCA, dataDir, namespace string) PrometheusRealization {
	return &runtimePrometheusRealization{
		runtime: runtime, app: app, issuer: issuer, runtimeCA: strings.TrimSpace(runtimeCA),
		dataDir: strings.TrimSpace(dataDir), namespace: strings.TrimSpace(namespace),
	}
}

func (r *runtimePrometheusRealization) placement() (Placement, error) {
	if r.dataDir != "" && r.dataDir != "." {
		return PlacementForAt(r.dataDir, r.namespace, r.app)
	}
	return PlacementFor(r.app)
}

func (r *runtimePrometheusRealization) ensureProviderFiles(ctx context.Context) (ProviderFiles, error) {
	if r.dataDir != "" && r.dataDir != "." {
		return EnsureProviderFilesWithRuntimeCAAt(ctx, r.issuer, r.dataDir, r.namespace, r.app, r.runtimeCA)
	}
	return EnsureProviderFilesWithRuntimeCA(ctx, r.issuer, r.app, r.runtimeCA)
}

func (r *runtimePrometheusRealization) existingProviderFiles() (ProviderFiles, error) {
	if r.dataDir != "" && r.dataDir != "." {
		return ExistingProviderFilesAt(r.dataDir, r.namespace, r.app)
	}
	return ExistingProviderFiles(r.app)
}

func (r *runtimePrometheusRealization) Apply(ctx context.Context) (PrometheusInstance, error) {
	reconcileCtx, cancel := context.WithTimeout(ctx, providerReconcileTimeout)
	defer cancel()

	placement, err := r.placement()
	if err != nil {
		return PrometheusInstance{}, err
	}
	files, err := r.ensureProviderFiles(reconcileCtx)
	if err != nil {
		return PrometheusInstance{}, err
	}
	if cleaner, ok := r.runtime.(legacyServiceCleaner); ok {
		if err := cleaner.RemoveProjectServices(reconcileCtx, placement.Project, "prometheus-access", "baseharbor-internal-prometheus-access"); err != nil {
			return PrometheusInstance{}, fmt.Errorf("remove legacy Prometheus access gateway: %w", err)
		}
	}
	if err := r.runtime.ConfigProject(reconcileCtx, placement.Project, files.Compose, files.Env); err != nil {
		return PrometheusInstance{}, fmt.Errorf("validate Prometheus provider configuration: %w", err)
	}
	if err := r.runtime.UpProject(reconcileCtx, placement.Project, files.Compose, files.Env); err != nil {
		return PrometheusInstance{}, fmt.Errorf("start Prometheus provider: %w", err)
	}
	instance, err := r.instance(files)
	if err != nil {
		return PrometheusInstance{}, err
	}
	if err := waitReady(reconcileCtx, instance.HTTPClient, instance.Endpoint); err != nil {
		if diagnostics, ok := r.runtime.(runtimeDiagnostics); ok {
			diagnosticCtx, diagnosticCancel := context.WithTimeout(context.Background(), 5*time.Second)
			detail := diagnostics.DiagnosticsProject(diagnosticCtx, placement.Project, files.Compose, files.Env)
			diagnosticCancel()
			if strings.TrimSpace(detail) != "" {
				return PrometheusInstance{}, fmt.Errorf("wait for Prometheus readiness: %w\n%s", err, detail)
			}
		}
		return PrometheusInstance{}, fmt.Errorf("wait for Prometheus readiness: %w", err)
	}
	if err := reloadPrometheusMembers(reconcileCtx, r.runtime, placement.Project, files); err != nil {
		return PrometheusInstance{}, fmt.Errorf("reload Prometheus configuration: %w", err)
	}
	if err := waitReady(reconcileCtx, instance.HTTPClient, instance.Endpoint); err != nil {
		return PrometheusInstance{}, fmt.Errorf("wait for Prometheus after configuration reload: %w", err)
	}
	return instance, nil
}

// Prometheus accepts SIGHUP as its internal configuration reload signal.
// Validate every member first; a malformed configuration must not cause a
// partially reloaded HA provider. This uses the runtime control plane, not any
// consumer-visible network endpoint or credential.
type prometheusReloadExecutor interface {
	ExecProject(context.Context, string, string, string, string, ...string) (string, error)
}

func reloadPrometheusMembers(ctx context.Context, runtime Runtime, project string, files ProviderFiles) error {
	executor, ok := runtime.(prometheusReloadExecutor)
	if !ok {
		return errors.New("Prometheus runtime does not support internal member reload")
	}
	members, err := providertopology.ResolveMembers(files.Compose, "prometheus", 2)
	if err != nil {
		return err
	}
	names := providertopology.Names("prometheus", members)
	for _, name := range names {
		if _, err := executor.ExecProject(ctx, project, files.Compose, files.Env, name,
			"/bin/promtool", "check", "config", "/etc/prometheus/prometheus.yml"); err != nil {
			return fmt.Errorf("validate Prometheus member %s configuration: %w", name, err)
		}
	}
	for _, name := range names {
		if _, err := executor.ExecProject(ctx, project, files.Compose, files.Env, name,
			"/bin/sh", "-ec", "kill -HUP 1"); err != nil {
			return fmt.Errorf("signal Prometheus member %s reload: %w", name, err)
		}
	}
	return nil
}

func (r *runtimePrometheusRealization) Existing(context.Context) (PrometheusInstance, error) {
	files, err := r.existingProviderFiles()
	if err != nil {
		return PrometheusInstance{}, err
	}
	return r.instance(files)
}

func (r *runtimePrometheusRealization) RegisterTarget(_ context.Context, target PrometheusTarget) error {
	if strings.TrimSpace(target.Application) == "" || strings.TrimSpace(target.Environment) == "" ||
		strings.TrimSpace(target.Source) == "" || strings.TrimSpace(target.Service) == "" {
		return errors.New("Prometheus target identity is incomplete")
	}
	if target.Port < 1 || target.Port > 65535 || !strings.HasPrefix(target.Path, "/") {
		return errors.New("Prometheus target endpoint is incomplete")
	}
	if target.Scheme != "http" && target.Scheme != "https" {
		return fmt.Errorf("Prometheus target has unsupported scheme %q", target.Scheme)
	}
	files, err := r.existingProviderFiles()
	if err != nil {
		return err
	}
	source := observability.MetricsSource{
		ID:               observability.ApplicationMetricsSourceID(target.Application, target.Environment, target.Source),
		Provider:         capability.ProviderPrometheus,
		Class:            observability.SourceApplication,
		Scope:            capability.ScopeApplication,
		OwnerApplication: target.Application,
		Network:          application.MetricsProviderNetworkNameForNamespace(r.app, r.namespace),
		Target:           net.JoinHostPort(application.MetricsTargetAliasFor(target.Application, target.Environment, target.Service), strconv.Itoa(target.Port)),
		Path:             target.Path,
		Scheme:           target.Scheme,
		Verification:     capability.ObservabilityVerifyBackend,
	}
	canonicalName := appTargetFileName(source)
	if canonicalName == "" {
		return fmt.Errorf("Prometheus target %q has no canonical application target filename", source.ID)
	}
	address := net.JoinHostPort(application.MetricsTargetAliasFor(target.Application, target.Environment, target.Service), strconv.Itoa(target.Port))
	data, err := json.MarshalIndent([]targetGroup{{
		Targets: []string{address},
		Labels:  applicationTargetLabels(target.Application, target.Environment, target.Source, target.Path, target.Scheme),
	}}, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	// The legacy unprefixed <app>--<env>--<source>.json file was written by the
	// earlier registration writer for this exact identity. Prove it is a duplicate
	// owned by this identity before anything is projected; an ambiguous, malformed
	// or conflicting file at the legacy slot fails closed and leaves every
	// existing file untouched.
	legacyName := targetFileNameFor(target.Application, target.Environment, target.Source)
	legacy := targetGroup{
		Targets: []string{address},
		Labels: map[string]string{
			"job":                       "baseharbor-applications",
			"baseharbor_application":    target.Application,
			"baseharbor_environment":    target.Environment,
			"baseharbor_service":        target.Service,
			"baseharbor_source":         target.Source,
			"baseharbor_source_class":   string(observability.SourceApplication),
			"baseharbor_metrics_path":   target.Path,
			"baseharbor_metrics_scheme": target.Scheme,
		},
	}
	if err := validateOwnedLegacyTargetFile(files.TargetsDir, legacyName, legacy); err != nil {
		return err
	}
	path := filepath.Join(files.TargetsDir, canonicalName)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("write Prometheus target: %w", err)
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("replace Prometheus target: %w", err)
	}
	// The canonical replacement is in place; retire the proven legacy duplicate.
	// A crash between the rename and this removal converges on the next
	// registration: the legacy file still matches the owned payload and is then
	// removed without rewriting anything.
	if err := removeProvenLegacyTargetFile(files.TargetsDir, legacyName); err != nil {
		return err
	}
	return observability.Update(source)
}

func (r *runtimePrometheusRealization) Destroy(ctx context.Context) error {
	placement, err := r.placement()
	if err != nil {
		return err
	}
	if placement.Scope == capability.ScopeExternal {
		return nil
	}
	files, err := r.existingProviderFiles()
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return r.runtime.DestroyProject(ctx, placement.Project, files.Compose, files.Env)
}

func (r *runtimePrometheusRealization) instance(files ProviderFiles) (PrometheusInstance, error) {
	endpoint, err := ProviderEndpoint(files)
	if err != nil {
		return PrometheusInstance{}, err
	}
	client, err := providerHTTPClient(r.app, files)
	if err != nil {
		return PrometheusInstance{}, err
	}
	return PrometheusInstance{Endpoint: endpoint, HTTPClient: client}, nil
}

// targetFileNameFor derives the legacy unprefixed <app>--<env>--<source>.json
// filename the earlier registration writer produced. It exists only so the
// legacy-duplicate migration can locate the file to prove and retire; new
// target files use the canonical name derived from the registry source grammar
// (appTargetFileName).
func targetFileNameFor(applicationName, environment, source string) string {
	m := application.Manifest{Name: applicationName, Environment: environment}
	return targetFilePrefix(m) + source + ".json"
}
