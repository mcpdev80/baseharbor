package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/devaccess"
	"github.com/mcpdev80/baseharbor/internal/devgateway"
	"github.com/mcpdev80/baseharbor/internal/objectstorage"
	"github.com/mcpdev80/baseharbor/internal/observability"
	"github.com/mcpdev80/baseharbor/internal/openbao"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/runtimebroker"
	"github.com/mcpdev80/baseharbor/internal/runtimeexecutor"
)

func runtimeComponentDataRoot(files application.RuntimeFiles) (string, error) {
	if strings.TrimSpace(files.Namespace) != "" {
		return deployment.TargetStateRoot(files.Namespace)
	}
	return bhruntime.DataDir("")
}

func runtimeBrokerMetricsTarget(m application.Manifest) string {
	return application.MetricsTargetAlias(m, "runtime-broker-provider") + ":8443"
}

var errRuntimeBrokerIncompatible = errors.New("runtime broker image is incompatible")

// envAllowMutableDevelopmentRuntimeImage opts a development deployment into the
// legacy mutable-tag fallback when the artifact endpoint merely could not be
// resolved. Without it, an unpinned reference is never pulled. It cannot
// bypass the endpoint-denial or public-default rejection rules.
const envAllowMutableDevelopmentRuntimeImage = "BASEHARBOR_ALLOW_MUTABLE_DEVELOPMENT_IMAGE"

// allowMutableDevelopmentRuntimeImage reports the explicit operator opt-in for
// the legacy mutable development-image fallback inside
// pullResolvedRuntimeImage. It gates only the unavailable-endpoint class; the
// fail-closed rules for denied endpoints and public-default docker.io hosts are
// unaffected by it.
func allowMutableDevelopmentRuntimeImage() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(envAllowMutableDevelopmentRuntimeImage))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func ensureAndStartRuntimeBroker(ctx context.Context, progress io.Writer, compose bhruntime.RuntimeProvider, platformFiles bhruntime.Files, m application.Manifest, files application.RuntimeFiles) error {
	return ensureAndStartRuntimeBrokerWithCore(ctx, progress, compose, compose, platformFiles, m, files)
}

func ensureAndStartRuntimeBrokerWithCore(ctx context.Context, progress io.Writer, compose, core bhruntime.RuntimeProvider, platformFiles bhruntime.Files, m application.Manifest, files application.RuntimeFiles) error {
	_, err := ensureAndStartRuntimeBrokerWithCoreResult(ctx, progress, compose, core, platformFiles, m, files)
	return err
}

func ensureAndStartRuntimeBrokerWithCoreResult(ctx context.Context, progress io.Writer, compose, core bhruntime.RuntimeProvider, platformFiles bhruntime.Files, m application.Manifest, files application.RuntimeFiles) (runtimeBrokerVerification, error) {
	var verification runtimeBrokerVerification
	err := ensureAndStartRuntimeBrokerWithCoreReport(ctx, progress, compose, core, platformFiles, m, files, &verification)
	return verification, err
}

func ensureAndStartRuntimeBrokerWithCoreReport(ctx context.Context, progress io.Writer, compose, core bhruntime.RuntimeProvider, platformFiles bhruntime.Files, m application.Manifest, files application.RuntimeFiles, verificationResult *runtimeBrokerVerification) error {
	if !application.RequiresRuntimeBroker(m) {
		if verificationResult != nil {
			verificationResult.buildIdentity = runtimeBrokerBuildIdentityNotApplicable
		}
		return nil
	}
	if core == nil {
		return unavailableApplicationCoreRuntime()
	}
	if compose == nil {
		return errors.New("application workload runtime is unavailable")
	}
	if _, err := ensureMatchingDevelopmentRuntimeImage(ctx, compose, progress); err != nil {
		return err
	}
	runtimeImage := strings.TrimSpace(os.Getenv("BASEHARBOR_RUNTIME_IMAGE"))
	// The refresh pull runs only through pullResolvedRuntimeImage, which is
	// fail-closed: the mutable tag is pulled only when the explicit
	// development opt-in covers a merely-unavailable endpoint.
	refreshMutableImage := runtimebroker.IsMutableDevelopmentImage(runtimeImage)
	if refreshMutableImage {
		cli.ReportActivityDetail(progress, "checking current development runtime image")
		if err := pullResolvedRuntimeImage(ctx, compose, runtimeImage, "edge"); err != nil {
			return fmt.Errorf("refresh development runtime image: %w", err)
		}
	}
	// Candidate CI images must verify their trusted runtime receipt through the
	// fail-closed pull path. This ensures native, docker+podman, and
	// data-capabilities paths verify the candidate receipt live, never skipping
	// verification based on IsMutableDevelopmentImage alone.
	if candidateRuntimeImage.MatchString(runtimeImage) {
		cli.ReportActivityDetail(progress, "verifying candidate runtime image")
		if err := pullResolvedRuntimeImage(ctx, compose, runtimeImage, ""); err != nil {
			return fmt.Errorf("verify candidate runtime image: %w", err)
		}
	}
	// Repository prerequisites already start and recover the selected trust
	// plane. Reapplying its renderer here can restart and seal OpenBao after
	// that verification; broker PKI consumes the existing installation only.
	if err := waitForOpenBaoManagerReady(ctx, core, platformFiles, 30*time.Second); err != nil {
		return fmt.Errorf("verify authenticated OpenBao readiness before broker PKI: %w", err)
	}
	if err := ensureAndStartRuntimeProviderExecutorWithCore(ctx, progress, compose, core, platformFiles, m, files, refreshMutableImage); err != nil {
		return err
	}
	identity := openbao.ApplicationIdentity{Name: m.Name, Environment: m.Environment}
	workloadDNSNames := []string{}
	runtimeServices := map[string]struct{}{}
	for _, service := range application.RuntimeAuthorizedServices(m) {
		runtimeServices[service] = struct{}{}
		workloadDNSNames = append(workloadDNSNames, service)
	}
	for _, source := range m.Metrics.Sources {
		if _, ok := runtimeServices[source.Service]; ok {
			workloadDNSNames = append(workloadDNSNames, application.MetricsTargetAlias(m, source.Service))
		}
	}
	issuer := openbao.NewServiceIssuer(core, platformFiles)
	mtlsFiles, identityChanged, err := openbao.EnsureRuntimeMTLSIdentity(ctx, issuer, identity, files, workloadDNSNames)
	if err != nil {
		return fmt.Errorf("converge runtime mTLS identity: %w", err)
	}
	otlpBinding, hasOTLPBinding, err := application.ExistingRuntimeOTLPBinding(m, files)
	if err != nil {
		return fmt.Errorf("resolve runtime broker OTLP binding: %w", err)
	}
	traceTarget := ""
	traceSecurity := observability.Security{}
	if hasOTLPBinding {
		traceTarget = otlpBinding.ContainerEndpoint
		traceSecurity = observability.Security{
			TLSRequired:       strings.HasPrefix(strings.ToLower(otlpBinding.ContainerEndpoint), "https://"),
			TrustFile:         otlpBinding.CAFile,
			ClientCertificate: otlpBinding.ClientCertFile,
			ClientKey:         otlpBinding.ClientKeyFile,
			ServerName:        "otel-collector",
		}
		if otlpBinding.ClientCertFile != "" && otlpBinding.ClientKeyFile != "" {
			traceSecurity.Authentication = "mtls"
		}
	}
	brokerProject := runtimebroker.ProjectNameForRuntime(m, files)
	if err := application.ReconcileRuntimeComponentObservability(m, application.RuntimeComponentObservability{
		ID:               "runtime-broker:" + brokerProject,
		Provider:         capability.ProviderRuntimeBroker,
		Class:            observability.SourceApplicationProvider,
		Scope:            capability.ScopeApplication,
		OwnerApplication: m.Name,
		MetricsNetwork:   runtimebroker.ObservabilityNetworkNameForRuntime(m, files),
		MetricsTarget:    runtimeBrokerMetricsTarget(m),
		MetricsPath:      "/metrics",
		MetricsSecurity: observability.Security{
			TLSRequired:       true,
			Authentication:    "mtls",
			TrustFile:         mtlsFiles.CA,
			ClientCertificate: mtlsFiles.ClientCert,
			ClientKey:         mtlsFiles.ClientKey,
			ServerName:        "baseharbor-runtime",
		},
		LogsTarget:     observability.RuntimeTarget(brokerProject, runtimebroker.ServiceName),
		TracesTarget:   traceTarget,
		TracesSecurity: traceSecurity,
	}); err != nil {
		return fmt.Errorf("register runtime broker observability: %w", err)
	}
	openbaoCAPath := filepath.Join(filepath.Dir(platformFiles.Compose), "providers", "openbao", "runtime", "ca.pem")
	brokerFiles, err := runtimebroker.Ensure(m, files, mtlsFiles, openbaoCAPath)
	if err != nil {
		return fmt.Errorf("materialize application runtime broker: %w", err)
	}
	project := brokerProject
	if err := compose.ConfigProject(ctx, project, brokerFiles.Compose, files.Env); err != nil {
		return fmt.Errorf("validate application runtime broker: %w", err)
	}
	if identityChanged || refreshMutableImage {
		// Runtime identity files are installed atomically and mutable development
		// images can change behind the same tag. Recreate the broker so readiness
		// always verifies the desired identity rather than a stale container.
		if _, err := runtimebroker.RetireContainer(ctx, compose, m, files); err != nil {
			return fmt.Errorf("recreate application runtime broker for desired identity: %w", err)
		}
	}
	if err := compose.UpProjectProgress(ctx, project, brokerFiles.Compose, files.Env, func(detail string) {
		cli.ReportActivityDetail(progress, detail)
	}); err != nil {
		return fmt.Errorf("start application runtime broker: %w", err)
	}
	cli.ReportActivityDetail(progress, "waiting for runtime broker readiness")
	verifyCtx, cancel := context.WithTimeout(ctx, runtimeReadinessTimeout(compose, 120*time.Second))
	defer cancel()
	var verifyErr error
	for verifyCtx.Err() == nil {
		brokerVerification, err := verifyRuntimeBrokerRunning(verifyCtx, compose, m, files)
		verifyErr = err
		if verifyErr == nil {
			if verificationResult != nil {
				*verificationResult = brokerVerification
			}
			if brokerVerification.buildIdentity != runtimeBrokerBuildIdentityMatched && brokerVerification.buildIdentity != runtimeBrokerBuildIdentityNotApplicable {
				cli.ReportActivityNotice(progress, "WARNING: "+brokerVerification.detail())
			}
			cli.ReportActivityDetail(progress, "runtime broker ready")
			return nil
		}
		if errors.Is(verifyErr, errRuntimeBrokerIncompatible) {
			return verifyErr
		}
		select {
		case <-verifyCtx.Done():
		case <-time.After(time.Second):
		}
	}
	diagnosticCtx, diagnosticCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer diagnosticCancel()
	// The readiness loop's last error says the broker is unhealthy but not WHY.
	// Surface both dependency channels through the shared failure branch.
	return failRuntimeBrokerReadinessWith(diagnosticCtx, compose, m, files, brokerComposePath(brokerFiles, files), verifyErr)
}

// brokerComposePath names the broker compose file for the diagnostics
// channels, falling back to the application compose file when the broker state
// cannot be re-read (the failure case this diagnostic path exists for).
func brokerComposePath(brokerFiles runtimebroker.Files, files application.RuntimeFiles) string {
	if strings.TrimSpace(brokerFiles.Compose) != "" {
		return brokerFiles.Compose
	}
	return files.Compose
}

// failRuntimeBrokerReadiness is the test entry point into the readiness
// failure branch below (same code the ensure path returns).
func failRuntimeBrokerReadiness(ctx context.Context, compose bhruntime.RuntimeProvider, m application.Manifest, files application.RuntimeFiles, verifyErr error) error {
	return failRuntimeBrokerReadinessWith(ctx, compose, m, files, files.Compose, verifyErr)
}

func failRuntimeBrokerReadinessWith(ctx context.Context, compose bhruntime.RuntimeProvider, m application.Manifest, files application.RuntimeFiles, brokerCompose string, verifyErr error) error {
	// The broker names its failing dependency on two channels: the /readyz body
	// (writeNotReady in internal/controlplaneruntime/server.go) and its container
	// log ("dependency=openbao" / "dependency=runtime-executor" in
	// internal/controlplaneruntime/server_run.go). Surface both here, each
	// bounded, so the CLI failure text carries the dependency name.
	project := runtimebroker.ProjectNameForRuntime(m, files)
	return fmt.Errorf("application runtime broker readiness failed: %w; runtime diagnostics:\n%s",
		verifyErr, runtimeBrokerReadinessDiagnostics(ctx, compose, project, brokerCompose, files.Env))
}

// runtimeBrokerReadinessDiagnostics assembles the fail-closed diagnostic block
// for broker readiness. Security rule: NO raw content (body, log lines, exec
// errors) reaches the error text. The two channels emit fixed text only, and
// where the contract names a dependency it is a validated NAME (a restricted
// token). The readyz body is reduced to name/status/version; a non-JSON body
// reports only its byte length; the log channel reports a bounded count and
// the known dependency names it mentions, never raw log lines.
func runtimeBrokerReadinessDiagnostics(ctx context.Context, compose bhruntime.RuntimeProvider, project, composeFile, envFile string) string {
	var b strings.Builder
	logs, logsErr := compose.LogsProject(ctx, project, composeFile, envFile, runtimebroker.ServiceName)
	if logsErr != nil {
		// Only a fixed phrase: the exec error string itself may carry paths or
		// environment details and must not be widened into the error text.
		fmt.Fprintf(&b, "broker container logs unavailable (channel failed)\n")
	} else {
		// Raw log lines can carry value-bearers (tokens, paths, environment
		// statements), so the content is NOT echoed. Only a bounded shape and
		// the dependency names from the FIXED vocabulary survive — the same
		// closed set /readyz uses, matched against whole tokens.
		lines := 0
		if trimmed := strings.TrimSpace(logs); trimmed != "" {
			lines = strings.Count(trimmed, "\n") + 1
		}
		fmt.Fprintf(&b, "broker container log tail: %d line(s), content redacted by security rule\n", lines)
		for _, dependency := range []string{"openbao", "runtime-executor", "database"} {
			if logMentionsDependency(logs, dependency) {
				fmt.Fprintf(&b, "broker container log mentions dependency=%s\n", dependency)
			}
		}
	}
	if summary := lastReadyzDependency(ctx, compose, project, composeFile, envFile); summary != "" {
		fmt.Fprintf(&b, "broker /readyz (last): %s\n", summary)
	}
	return strings.TrimSpace(b.String())
}

// logMentionsDependency reports whether a log stream contains the whole-token
// dependency name (bounded by non-token characters), never echoing any other
// content.
func logMentionsDependency(logs, dependency string) bool {
	for _, line := range strings.Split(logs, "\n") {
		for _, field := range strings.FieldsFunc(line, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-')
		}) {
			if strings.EqualFold(field, dependency) {
				return true
			}
		}
	}
	return false
}

// safeDependencyName accepts only the dependency names the readiness contract
// documents (openbao, runtime-executor, database). Anything else — including a
// hostile or malformed body — collapses to a fixed placeholder, so an
// attacker-controlled field can never smuggle a value into the error text.
func safeDependencyName(value string) string {
	switch trimmed := strings.ToLower(strings.TrimSpace(value)); trimmed {
	case "openbao", "runtime-executor", "database":
		return trimmed
	default:
		return "unknown"
	}
}

// safeBuildToken keeps short build-identity tokens (version/commit strings)
// and rejects anything that looks like content: a token must match a strict
// character class and be bounded.
func safeBuildToken(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 40 {
		return ""
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_') {
			return ""
		}
	}
	return value
}

// lastReadyzDependency performs one mTLS readiness probe and reports only
// fixed text plus validated names: the status (a closed set), the dependency
// NAME (validated against the documented contract set) and build tokens that
// pass a strict character class. A raw body — or any part of it — never
// reaches the output: a non-JSON body is reported by byte length only, and a
// probe/exec error is reported as a fixed phrase.
func lastReadyzDependency(ctx context.Context, compose bhruntime.RuntimeProvider, project, composeFile, envFile string) string {
	out, err := compose.ExecProject(ctx, project, composeFile, envFile, runtimebroker.ServiceName,
		"curl", "--silent", "--show-error", "--connect-timeout", "1", "--max-time", "4",
		"--resolve", "baseharbor-runtime:8443:127.0.0.1",
		"--cacert", "/run/baseharbor/identity/ca.pem",
		"--cert", "/run/secrets/probe-client-cert",
		"--key", "/run/secrets/probe-client-key",
		runtimebroker.RuntimeURL+"/readyz",
	)
	if err != nil {
		return "readyz probe failed (error detail redacted by security rule)"
	}
	var ready struct {
		Status     string `json:"status"`
		Dependency string `json:"dependency"`
		Version    string `json:"version"`
		Commit     string `json:"commit"`
	}
	if jsonErr := json.Unmarshal([]byte(out), &ready); jsonErr != nil {
		// A valid-JSON body whose fields are all unusable (hostile
		// dependency, unparseable status) still reported at least
		// "status=unknown", so the non-JSON note carries the same minimum
		// signal; the byte length is a number, never content.
		return fmt.Sprintf("readyz body is not JSON (content redacted, status=unknown, body-length=%d bytes)", len(out))
	}
	summary := "status=" + safeReadyzStatus(ready.Status)
	if dependency := safeDependencyName(ready.Dependency); ready.Dependency != "" && dependency != "unknown" {
		summary += " dependency=" + dependency
	} else if strings.TrimSpace(ready.Dependency) != "" {
		summary += " dependency=unknown"
	}
	if version := safeBuildToken(ready.Version); version != "" {
		summary += " version=" + version
	}
	if buildCommit := safeBuildToken(ready.Commit); buildCommit != "" {
		summary += " commit=" + buildCommit
	}
	return summary
}

// safeReadyzStatus maps the status to the contract's closed set.
func safeReadyzStatus(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "ready":
		return "ready"
	case "not_ready":
		return "not_ready"
	default:
		return "unknown"
	}
}

func ensureAndStartRuntimeProviderExecutor(ctx context.Context, progress io.Writer, compose bhruntime.RuntimeProvider, platformFiles bhruntime.Files, m application.Manifest, files application.RuntimeFiles, refreshMutableImage bool) error {
	return ensureAndStartRuntimeProviderExecutorWithCore(ctx, progress, compose, compose, platformFiles, m, files, refreshMutableImage)
}

func ensureAndStartRuntimeProviderExecutorWithCore(ctx context.Context, progress io.Writer, compose, core bhruntime.RuntimeProvider, platformFiles bhruntime.Files, m application.Manifest, files application.RuntimeFiles, refreshMutableImage bool) error {
	if !requiresRuntimeObjectStorageExecutor(m) {
		return nil
	}
	if core == nil {
		return unavailableApplicationCoreRuntime()
	}
	if platformFiles.Compose == "" || platformFiles.Env == "" {
		return errors.New("BaseHarbor control-plane runtime is required for runtime provider executor PKI")
	}
	issuer := openbao.NewServiceIssuer(core, platformFiles)
	dataDir, err := runtimeComponentDataRoot(files)
	if err != nil {
		return fmt.Errorf("resolve target data directory for runtime executor: %w", err)
	}
	providerFiles, _, adminCredentialsPath, err := objectstorage.ExistingReadySharedProviderAt(ctx, dataDir, files.Namespace)
	if err != nil {
		providerFiles, _, adminCredentialsPath, err = objectstorage.EnsureSharedProviderAt(ctx, compose, issuer, dataDir, files.Namespace)
		if err != nil {
			return fmt.Errorf("converge runtime object-storage provider: %w", err)
		}
	}
	s3Endpoint, err := objectstorage.ServiceContainerEndpoint(providerFiles)
	if err != nil {
		return fmt.Errorf("resolve runtime object-storage HTTPS endpoint: %w", err)
	}
	s3Trust, err := objectstorage.ServiceTrustBundle(providerFiles)
	if err != nil {
		return fmt.Errorf("resolve runtime object-storage trust bundle: %w", err)
	}
	identityDir := filepath.Join(dataDir, "runtime-executor", "identity")
	identity, identityChanged, err := openbao.EnsureRuntimeExecutorMTLSIdentity(ctx, issuer, identityDir)
	if err != nil {
		return fmt.Errorf("converge runtime executor mTLS identity: %w", err)
	}
	var observabilityBinding []runtimeexecutor.ObservabilityBinding
	if binding, found, bindErr := application.ExistingRuntimeOTLPBinding(m, files); bindErr != nil {
		return fmt.Errorf("resolve runtime executor OTLP binding: %w", bindErr)
	} else if found && binding.Provider == capability.ProviderOTelCollector {
		observabilityBinding = append(observabilityBinding, runtimeexecutor.ObservabilityBinding{
			Endpoint:   binding.ContainerEndpoint,
			CA:         identity.CA,
			ClientCert: identity.ClientCert,
			ClientKey:  identity.ClientKey,
		})
	}
	traceTarget := ""
	traceSecurity := observability.Security{}
	if len(observabilityBinding) > 0 {
		traceTarget = observabilityBinding[0].Endpoint
		traceSecurity = observability.Security{
			TLSRequired:       true,
			Authentication:    "mtls",
			TrustFile:         observabilityBinding[0].CA,
			ClientCertificate: observabilityBinding[0].ClientCert,
			ClientKey:         observabilityBinding[0].ClientKey,
			ServerName:        "otel-collector",
		}
	}
	executorFiles, err := runtimeexecutor.EnsureFilesAt(dataDir, files.Namespace, identity, adminCredentialsPath, s3Endpoint, s3Trust, observabilityBinding...)
	if err != nil {
		return fmt.Errorf("materialize runtime provider executor: %w", err)
	}
	if err := application.ReconcileRuntimeComponentObservability(m, application.RuntimeComponentObservability{
		ID:             "runtime-executor:" + executorFiles.Project,
		Provider:       capability.ProviderRuntimeExecutor,
		Class:          observability.SourcePlatformProvider,
		Scope:          capability.ScopeShared,
		MetricsNetwork: executorFiles.ControlNetwork,
		MetricsTarget:  "baseharbor-runtime-executor:9443",
		MetricsPath:    "/metrics",
		MetricsSecurity: observability.Security{
			TLSRequired:       true,
			Authentication:    "mtls",
			TrustFile:         identity.CA,
			ClientCertificate: identity.ClientCert,
			ClientKey:         identity.ClientKey,
			ServerName:        openbao.RuntimeExecutorDNSName,
		},
		LogsTarget:     observability.RuntimeTarget(executorFiles.Project, runtimeexecutor.ServiceName),
		TracesTarget:   traceTarget,
		TracesSecurity: traceSecurity,
	}); err != nil {
		return fmt.Errorf("register runtime executor observability: %w", err)
	}
	if err := compose.ConfigProject(ctx, executorFiles.Project, executorFiles.Compose, executorFiles.Env); err != nil {
		return fmt.Errorf("validate runtime provider executor: %w", err)
	}
	if identityChanged || refreshMutableImage {
		if err := compose.DownProject(ctx, executorFiles.Project, executorFiles.Compose, executorFiles.Env); err != nil {
			return fmt.Errorf("recreate runtime provider executor for desired identity: %w", err)
		}
	}
	if err := compose.UpProjectProgress(ctx, executorFiles.Project, executorFiles.Compose, executorFiles.Env, func(detail string) {
		cli.ReportActivityDetail(progress, detail)
	}); err != nil {
		return fmt.Errorf("start runtime provider executor: %w", err)
	}
	if err := waitRuntimeProviderExecutorReady(ctx, compose, executorFiles, runtimeReadinessTimeout(compose, 75*time.Second)); err != nil {
		return err
	}
	return nil
}

func runtimeReadinessTimeout(compose bhruntime.RuntimeProvider, base time.Duration) time.Duration {
	if compose != nil && compose.Kind() == bhruntime.ProviderPodman {
		return base * 49 / 20
	}
	return base
}

func waitRuntimeProviderExecutorReady(ctx context.Context, compose bhruntime.RuntimeProvider, files runtimeexecutor.Files, timeout time.Duration) error {
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var lastState string
	for {
		containers, err := compose.ListRuntimeContainers(waitCtx)
		if err == nil {
			found := false
			for _, container := range containers {
				if container.Project != files.Project || container.Service != runtimeexecutor.ServiceName {
					continue
				}
				found = true
				if !container.Running {
					lastState = "container is not running"
					break
				}
				health := strings.ToLower(strings.TrimSpace(container.Health))
				switch health {
				case "healthy":
					return nil
				case "unhealthy":
					lastState = "healthcheck is unhealthy"
				default:
					lastState = "healthcheck is " + strings.TrimSpace(container.Health)
					if health == "" {
						lastState = "healthcheck has no status yet"
					}
				}
				break
			}
			if !found {
				lastState = "container is missing"
			}
		} else {
			lastState = err.Error()
		}

		select {
		case <-waitCtx.Done():
			details := strings.TrimSpace(compose.DiagnosticsProject(context.Background(), files.Project, files.Compose, files.Env))
			if details != "" {
				return fmt.Errorf("runtime provider executor is not ready (%s); runtime diagnostics:\n%s", lastState, details)
			}
			return fmt.Errorf("runtime provider executor is not ready (%s)", lastState)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func waitRuntimeBrokerReady(ctx context.Context, compose bhruntime.RuntimeProvider, m application.Manifest, files application.RuntimeFiles, timeout time.Duration) error {
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var lastErr error
	for {
		_, lastErr = verifyRuntimeBrokerRunning(waitCtx, compose, m, files)
		if lastErr == nil {
			return nil
		}
		select {
		case <-waitCtx.Done():
			return fmt.Errorf("application runtime broker did not become ready within %s: %w", timeout, lastErr)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func verifyRuntimeBrokerRunning(ctx context.Context, compose bhruntime.RuntimeProvider, m application.Manifest, files application.RuntimeFiles) (runtimeBrokerVerification, error) {
	if !application.RequiresRuntimeBroker(m) {
		return runtimeBrokerVerification{buildIdentity: runtimeBrokerBuildIdentityNotApplicable}, nil
	}
	if compose.Kind() == bhruntime.ProviderPodman {
		project := runtimebroker.ProjectNameForRuntime(m, files)
		containers, err := compose.ListRuntimeContainers(ctx)
		if err != nil {
			return runtimeBrokerVerification{}, fmt.Errorf("inspect Podman runtime broker container state: %w", err)
		}
		for _, container := range containers {
			if container.Project != project || container.Service != runtimebroker.ServiceName {
				continue
			}
			if !container.Running {
				return runtimeBrokerVerification{}, errors.New("application runtime broker container is not running")
			}
			switch strings.ToLower(strings.TrimSpace(container.Health)) {
			case "healthy":
				return runtimeBrokerVerification{buildIdentity: runtimeBrokerBuildIdentityUnchecked}, nil
			case "unhealthy":
				return runtimeBrokerVerification{}, errors.New("application runtime broker healthcheck is unhealthy")
			case "", "starting":
				return runtimeBrokerVerification{}, errors.New("application runtime broker healthcheck is not ready")
			default:
				return runtimeBrokerVerification{}, fmt.Errorf("application runtime broker healthcheck state %q is not ready", container.Health)
			}
		}
		return runtimeBrokerVerification{}, errors.New("application runtime broker container is missing")
	}
	brokerFiles, err := runtimebroker.Existing(files)
	if err != nil {
		return runtimeBrokerVerification{}, fmt.Errorf("application runtime broker state is missing: %w", err)
	}
	project := runtimebroker.ProjectNameForRuntime(m, files)
	containers, err := compose.ListRuntimeContainers(ctx)
	if err != nil {
		return runtimeBrokerVerification{}, fmt.Errorf("inspect application runtime broker container: %w", err)
	}
	brokerFound := false
	for _, container := range containers {
		if container.Project != project || container.Service != runtimebroker.ServiceName {
			continue
		}
		brokerFound = true
		if !container.Running {
			return runtimeBrokerVerification{}, errors.New("application runtime broker container is not running")
		}
		health := strings.ToLower(strings.TrimSpace(container.Health))
		if health != "" && health != "healthy" {
			return runtimeBrokerVerification{}, fmt.Errorf("application runtime broker container health is %s", health)
		}
		break
	}
	if !brokerFound {
		return runtimeBrokerVerification{}, errors.New("application runtime broker container is missing")
	}
	probeCtx, probeCancel := context.WithTimeout(ctx, 5*time.Second)
	defer probeCancel()
	out, err := compose.ExecProject(probeCtx, project, brokerFiles.Compose, files.Env, runtimebroker.ServiceName,
		"curl", "--silent", "--show-error", "--connect-timeout", "1", "--max-time", "4",
		"--resolve", "baseharbor-runtime:8443:127.0.0.1",
		"--cacert", "/run/baseharbor/identity/ca.pem",
		"--cert", "/run/secrets/probe-client-cert",
		"--key", "/run/secrets/probe-client-key",
		runtimebroker.RuntimeURL+"/readyz",
	)
	if err != nil {
		return runtimeBrokerVerification{}, fmt.Errorf("application runtime broker mTLS readiness probe failed: %w", err)
	}
	var ready struct {
		Status     string `json:"status"`
		Dependency string `json:"dependency"`
		Version    string `json:"version"`
		Commit     string `json:"commit"`
	}
	if err := json.Unmarshal([]byte(out), &ready); err != nil {
		return runtimeBrokerVerification{}, errors.New("application runtime broker readiness response is invalid")
	}
	if ready.Status != "ready" {
		if strings.TrimSpace(ready.Dependency) != "" {
			return runtimeBrokerVerification{}, fmt.Errorf("application runtime broker dependency %s is not ready", ready.Dependency)
		}
		return runtimeBrokerVerification{}, errors.New("application runtime broker readiness response is not ready")
	}
	identityState, err := verifyRuntimeBrokerBuildIdentity(ready.Version, ready.Commit)
	if err != nil {
		return runtimeBrokerVerification{}, err
	}
	if strings.TrimSpace(brokerFiles.DocsURL) != "" {
		if err := verifyRuntimeBrokerDocs(ctx, brokerFiles.DocsURL, files); err != nil {
			return runtimeBrokerVerification{}, err
		}
	}
	return runtimeBrokerVerification{buildIdentity: identityState}, nil
}

func verifyRuntimeBrokerBuildIdentity(actualVersion, actualCommit string) (runtimeBrokerBuildIdentityState, error) {
	expectedVersion := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(version), "v"))
	expectedCommit := strings.TrimSpace(commit)
	actualVersion = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(actualVersion), "v"))
	actualCommit = strings.TrimSpace(actualCommit)
	developmentPair := expectedVersion == "dev" && actualVersion == "edge"
	if actualVersion == "" {
		return "", fmt.Errorf("%w: build identity is missing", errRuntimeBrokerIncompatible)
	}
	if expectedVersion != "" && actualVersion != expectedVersion {
		if !developmentPair {
			return "", fmt.Errorf("%w: runtime version %s incompatible with CLI version %s", errRuntimeBrokerIncompatible, actualVersion, expectedVersion)
		}
	}
	// Commit differences are provenance, not a compatibility contract: patch- or
	// docs-only CLI rebuilds may use the same version as the published runtime.
	if !hasRuntimeBuildCommit(expectedCommit) || !hasRuntimeBuildCommit(actualCommit) {
		return runtimeBrokerBuildIdentityUnavailable, nil
	}
	if strings.EqualFold(expectedCommit, actualCommit) {
		return runtimeBrokerBuildIdentityMatched, nil
	}
	return runtimeBrokerBuildIdentityDiverged, nil
}

func hasRuntimeBuildCommit(value string) bool {
	value = strings.TrimSpace(value)
	return value != "" && !strings.EqualFold(value, "none") && !strings.EqualFold(value, "unknown")
}

func verifyRuntimeBrokerDocs(ctx context.Context, docsURL string, files application.RuntimeFiles) error {
	caPEM, err := os.ReadFile(filepath.Join(files.Bindings, "runtime-identity", "ca.pem"))
	if err != nil {
		return fmt.Errorf("read Runtime Docs CA certificate: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		return errors.New("Runtime Docs CA certificate is invalid")
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    roots,
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, docsURL, nil)
	if err != nil {
		return fmt.Errorf("build Runtime Docs readiness request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("Runtime Docs HTTPS readiness failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		return fmt.Errorf("Runtime Docs HTTPS readiness returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func printRuntimeBrokerDocs(out io.Writer, target string, m application.Manifest, files application.RuntimeFiles) {
	brokerFiles, err := runtimebroker.Existing(files)
	if err != nil || strings.TrimSpace(brokerFiles.DocsURL) == "" {
		return
	}
	url := strings.TrimSpace(brokerFiles.DocsURL)
	if requiresDevelopmentGateway(m) {
		if host, hostErr := devaccess.ApplicationHost(target, m.Name, "api"); hostErr == nil {
			url = devgateway.URLForTarget(target, host) + "/swagger/"
		}
	}
	fmt.Fprintf(out, "[INFO] runtime-broker    Swagger/OpenAPI: %s\n", url)
}

func destroyRuntimeBroker(ctx context.Context, compose bhruntime.RuntimeProvider, m application.Manifest, files application.RuntimeFiles) error {
	if !application.RequiresRuntimeBroker(m) {
		return nil
	}
	brokerFiles, err := runtimebroker.Existing(files)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("application runtime broker state is missing: %w", err)
	}
	project := runtimebroker.ProjectNameForRuntime(m, files)
	if err := compose.DestroyProject(ctx, project, brokerFiles.Compose, files.Env); err != nil {
		return fmt.Errorf("destroy application runtime broker: %w", err)
	}
	services, err := compose.RunningServicesProject(ctx, project, brokerFiles.Compose, files.Env)
	if err != nil {
		return fmt.Errorf("verify application runtime broker destruction: %w", err)
	}
	if len(services) != 0 {
		return errors.New("verify application runtime broker destruction: broker is still running")
	}
	return nil
}

func stopRuntimeBroker(ctx context.Context, compose bhruntime.RuntimeProvider, m application.Manifest, files application.RuntimeFiles) error {
	if !application.RequiresRuntimeBroker(m) {
		return nil
	}
	brokerFiles, err := runtimebroker.Existing(files)
	if err != nil {
		return fmt.Errorf("application runtime broker state is missing: %w", err)
	}
	if err := compose.StopProject(ctx, runtimebroker.ProjectNameForRuntime(m, files), brokerFiles.Compose, files.Env); err != nil {
		return fmt.Errorf("stop application runtime broker: %w", err)
	}
	services, err := compose.RunningServicesProject(ctx, runtimebroker.ProjectNameForRuntime(m, files), brokerFiles.Compose, files.Env)
	if err != nil {
		return fmt.Errorf("verify application runtime broker stop: %w", err)
	}
	if len(services) != 0 {
		return errors.New("verify application runtime broker stop: broker is still running")
	}
	return nil
}
