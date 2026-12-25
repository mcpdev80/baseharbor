package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/cli"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

type repositoryWorkloadExecution struct {
	compose            bhruntime.RuntimeProvider
	resolved           resolvedApplication
	files              application.RuntimeFiles
	workload           application.WorkloadFiles
	environment        map[string]string
	composeFiles       []string
	expectedServices   []string
	workloadProtocols  map[string]string
	beforeServices     map[string]struct{}
	freshStart         bool
	buildFingerprints  map[string]string
	configFingerprints map[string]string
	buildChanged       map[string]struct{}
	artifactPlan       map[string]ArtifactResolution
	// buildEnvironment holds the workload environment with arbitrary
	// secrets.required/secrets.optional names removed (card 0429-032).
	// It is used exclusively for image builds to keep arbitrary workload
	// credentials out of the build child environment as the primary control.
	buildEnvironment map[string]string
	// buildEnvironmentCredentialValues holds the workload-only credential
	// values that the image-build scrub redacts as defense in depth.
	buildEnvironmentCredentialValues []string
}

func prepareRepositoryWorkloadExecution(ctx context.Context, out io.Writer, compose bhruntime.RuntimeProvider, resolved resolvedApplication, files application.RuntimeFiles) (*repositoryWorkloadExecution, bool, error) {
	workload, found, err := materializeRepositoryWorkload(resolved, files)
	if err != nil || !found {
		return nil, found, err
	}
	environment, err := repositoryWorkloadEnvironment(ctx, resolved, files)
	if err != nil {
		return nil, false, err
	}
	if err := persistRequestedWorkloadPortSelections(ctx, out, workload, files, environment); err != nil {
		return nil, false, err
	}
	composeFiles, err := repositoryWorkloadComposeFiles(ctx, compose, resolved, workload, files, environment)
	if err != nil {
		return nil, false, err
	}
	if _, err := analyzeResolvedRepositoryWorkloadSecurity(ctx, compose, resolved, workload, environment, composeFiles); err != nil {
		return nil, false, fmt.Errorf("workload security preflight before start: %w", err)
	}
	if err := compose.ConfigProjectFilesEnv(ctx, workload.Project, workload.RepositoryRoot, environment, composeFiles...); err != nil {
		return nil, false, fmt.Errorf("validate application workload Compose integration: %w", err)
	}
	activeServices, err := compose.ServicesProjectFilesEnv(ctx, workload.Project, workload.RepositoryRoot, environment, composeFiles...)
	if err != nil {
		return nil, false, fmt.Errorf("resolve application workload services: %w", err)
	}
	expectedServices := activeSelectedWorkloadServices(activeServices, workload.Services)
	if len(expectedServices) == 0 {
		return nil, false, fmt.Errorf("application workload has no active selected Compose services")
	}

	beforeStates, err := compose.ServiceStatesProjectFilesEnv(ctx, workload.Project, workload.RepositoryRoot, environment, composeFiles...)
	if err != nil {
		return nil, false, fmt.Errorf("inspect application workload before start: %w", err)
	}
	beforeServices := make(map[string]struct{}, len(beforeStates))
	for _, state := range beforeStates {
		beforeServices[state.Service] = struct{}{}
	}
	if len(beforeStates) == 0 {
		if err := preflightRepositoryWorkloadPublishedPorts(ctx, runtimeInput, out, workload, files, environment); err != nil {
			return nil, false, err
		}
		// A fixed-port conflict can materialize a deployment-local Compose
		// override. Re-resolve the effective file set before build/start.
		composeFiles, err = repositoryWorkloadComposeFiles(ctx, compose, resolved, workload, files, environment)
		if err != nil {
			return nil, false, err
		}
		if err := compose.ConfigProjectFilesEnv(ctx, workload.Project, workload.RepositoryRoot, environment, composeFiles...); err != nil {
			return nil, false, fmt.Errorf("validate application workload Compose integration after port fallback: %w", err)
		}
	}

	workloadProtocols, err := repositoryWorkloadProtocols(workload)
	if err != nil {
		return nil, false, err
	}
	buildFingerprints, err := resolveRepositoryWorkloadBuildFingerprints(ctx, compose, workload, environment, expectedServices, composeFiles)
	if err != nil {
		return nil, false, fmt.Errorf("resolve application workload build identity: %w", err)
	}
	configFingerprints, err := resolveRepositoryWorkloadConfigFingerprints(ctx, compose, workload, environment, expectedServices, composeFiles)
	if err != nil {
		return nil, false, fmt.Errorf("resolve application workload configuration identity: %w", err)
	}
	// Resolve each service's concrete artifact before anything is built or
	// started: an existing image/release is used first, only a current-checkout
	// service that really declares a build may route to the native build
	// machinery, and an ambiguous selection fails closed here.
	artifactPlan, err := prepareRepositoryWorkloadArtifactResolution(ctx, compose, workload, environment, composeFiles, expectedServices)
	if err != nil {
		return nil, false, fmt.Errorf("resolve application workload artifacts: %w", err)
	}

	// Separate workload-only credentials from non-credential workload
	// configuration for the image-build path (card 0429-032, runtime secret
	// isolation). Arbitrary secrets.required/secrets.optional names and the
	// documented credential keys are isolated from the build child
	// environment as the primary control; their values are collected for
	// defense-in-depth scrubbing of build failure output.
	buildEnvironment, buildEnvironmentCredentialValues := buildIsolatedWorkloadEnvironment(resolved, environment)

	return &repositoryWorkloadExecution{
		compose:                          compose,
		resolved:                         resolved,
		files:                            files,
		workload:                         workload,
		environment:                      environment,
		composeFiles:                     composeFiles,
		expectedServices:                 expectedServices,
		workloadProtocols:                workloadProtocols,
		beforeServices:                   beforeServices,
		freshStart:                       len(beforeStates) == 0,
		buildFingerprints:                buildFingerprints,
		configFingerprints:               configFingerprints,
		buildChanged:                     map[string]struct{}{},
		artifactPlan:                     artifactPlan,
		buildEnvironment:                 buildEnvironment,
		buildEnvironmentCredentialValues: buildEnvironmentCredentialValues,
	}, true, nil
}

func (e *repositoryWorkloadExecution) rebuildChangedServices(ctx context.Context, out io.Writer) error {
	buildState, err := loadRepositoryWorkloadBuildState(e.files)
	if err != nil {
		return fmt.Errorf("load application workload build identity: %w", err)
	}
	changed := changedRepositoryWorkloadBuildServices(e.buildFingerprints, buildState)
	if len(e.artifactPlan) > 0 {
		// Artifact resolution gates the native build: only a service whose
		// concrete plan routes to the native build machinery may rebuild, and
		// an existing-image service never triggers a checkout build.
		var gated []string
		for _, service := range changed {
			if decision, ok := e.artifactPlan[service]; ok && decision.Action != ArtifactActionNativeBuild {
				continue
			}
			gated = append(gated, service)
		}
		changed = gated
	}
	for _, service := range changed {
		e.buildChanged[service] = struct{}{}
	}
	if len(e.buildFingerprints) == 0 {
		return nil
	}
	if len(changed) == 0 {
		cli.ReportActivityDetail(out, "source unchanged")
		return nil
	}

	cli.ReportActivityDetail(out, "source changes detected: "+strings.Join(changed, ", "))
	// Use the isolated build environment that excludes arbitrary workload
	// credentials (card 0429-032, runtime secret isolation). The credential
	// values are collected for defense-in-depth scrubbing of build failure
	// output, covering secrets.required/secrets.optional names with no
	// detectable keyword marker.
	// Pass the credential values to providers that support extended scrubbing.
	if err := buildProjectFilesWithCredentialValues(
		ctx,
		e.compose,
		e.workload.Project,
		e.workload.RepositoryRoot,
		e.buildEnvironment,
		changed,
		func(detail string) {
			cli.ReportActivityDetail(out, detail)
		},
		e.buildEnvironmentCredentialValues,
		e.composeFiles...,
	); err != nil {
		return fmt.Errorf("rebuild changed application workload: %w", err)
	}

	var replace []string
	for _, service := range changed {
		if _, existed := e.beforeServices[service]; existed {
			replace = append(replace, service)
		}
	}
	if len(replace) > 0 {
		if err := e.compose.StopProjectFilesSelected(ctx, e.workload.Project, e.workload.RepositoryRoot, e.environment, replace, e.composeFiles...); err != nil {
			return fmt.Errorf("replace changed application workload services: %w", err)
		}
	}
	cli.ReportActivityDetail(out, "rebuilt "+strings.Join(changed, ", "))
	return nil
}

func (e *repositoryWorkloadExecution) recreateConfigurationChangedServices(ctx context.Context, out io.Writer) error {
	state, err := loadRepositoryWorkloadConfigState(e.files)
	if err != nil {
		return fmt.Errorf("load application workload configuration identity: %w", err)
	}
	changed := changedRepositoryWorkloadConfigServices(e.configFingerprints, state)
	if len(changed) == 0 {
		return nil
	}

	var recreate []string
	for _, service := range changed {
		if _, rebuilt := e.buildChanged[service]; rebuilt {
			continue
		}
		if _, existed := e.beforeServices[service]; !existed {
			continue
		}
		recreate = append(recreate, service)
	}
	if len(recreate) == 0 {
		return nil
	}

	cli.ReportActivityDetail(out, "configuration changes detected: "+strings.Join(recreate, ", "))
	if err := e.compose.UpProjectFilesSelectedForceRecreateNoBuild(ctx, e.workload.Project, e.workload.RepositoryRoot, e.environment, recreate, e.composeFiles...); err != nil {
		return fmt.Errorf("recreate configuration-changed application workload services: %w", err)
	}
	cli.ReportActivityDetail(out, "recreated "+strings.Join(recreate, ", "))
	return nil
}

func (e *repositoryWorkloadExecution) start(ctx context.Context, out io.Writer) error {
	var startServices []string
	if e.workload.Partial || len(application.WorkloadComponentNames(e.resolved.Manifest)) > 0 {
		startServices = e.expectedServices
	}
	if err := startRepositoryWorkloadWithPortFallback(ctx, runtimeInput, out, e.compose, e.workload, e.files, e.environment, startServices, e.composeFiles); err != nil {
		// A failed workload start (for example a Quadlet unit whose
		// Notify=healthy never reports readiness) is a fail-closed lifecycle
		// failure: applyRepositoryWorkload cleans the workload up right after
		// this returns, and cleanup removes the container, health and Quadlet
		// state a later diagnosis would need. Capture the diagnostic BEFORE
		// cleanup so a start failure reports observed runtime state instead of
		// failing without diagnosis (card 0429-052, native Podman bug-hunt
		// 2026-12-24). Mirrors the readiness-timeout path in waitReady.
		return e.withFailureDiagnostic(ctx, fmt.Errorf("start application workload: %w", err), nil)
	}
	return nil
}

func (e *repositoryWorkloadExecution) cleanup(ctx context.Context) {
	timeout := 30 * time.Second
	if ctx.Err() != nil {
		timeout = 2 * time.Second
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()

	if e.freshStart {
		_ = e.compose.DownProjectFilesEnv(cleanupCtx, e.workload.Project, e.workload.RepositoryRoot, e.environment, e.composeFiles...)
		return
	}
	var newlyCreated []string
	for _, service := range e.expectedServices {
		if _, existed := e.beforeServices[service]; !existed {
			newlyCreated = append(newlyCreated, service)
		}
	}
	if len(newlyCreated) > 0 {
		_ = e.compose.StopProjectFilesSelected(cleanupCtx, e.workload.Project, e.workload.RepositoryRoot, e.environment, newlyCreated, e.composeFiles...)
	}
}

func (e *repositoryWorkloadExecution) waitReady(ctx context.Context, out io.Writer) error {
	cli.ReportActivityDetail(out, "waiting for workload service and HTTP/TLS readiness")
	fmt.Fprintf(out, "[WAIT] workload          waiting up to %s for service and HTTP/TLS readiness\n", repositoryWorkloadReadinessTimeout)

	initState, err := loadRepositoryInitState(e.workload.RepositoryRoot)
	if err != nil {
		return fmt.Errorf("load repository deployment state for readiness: %w", err)
	}

	verifyCtx, cancel := context.WithTimeout(ctx, repositoryWorkloadReadinessTimeout)
	defer cancel()
	var lastStatus repositoryWorkloadStatus
	var lastErr error
	for verifyCtx.Err() == nil {
		states, stateErr := e.compose.ServiceStatesProjectFilesEnv(verifyCtx, e.workload.Project, e.workload.RepositoryRoot, e.environment, e.composeFiles...)
		if stateErr != nil {
			lastErr = stateErr
		} else {
			exposures := inspectWorkloadExposures(verifyCtx, e.expectedServices, states, initState.Hostname, e.workloadProtocols)
			services := attachWorkloadExposures(buildWorkloadServiceStatuses(e.expectedServices, states), exposures)
			lastStatus = repositoryWorkloadStatus{Found: true, Workload: e.workload, Services: services, Exposures: exposures}
			if terminalErr := terminalWorkloadServiceError(services); terminalErr != nil {
				return e.withFailureDiagnostic(verifyCtx, terminalErr, services)
			}
			lastErr = workloadExposureReadinessError(exposures)
		}
		if lastErr == nil && lastStatus.Ready() {
			return e.recordReady(out, lastStatus)
		}
		if lastErr == nil && lastStatus.RunningUnverified() {
			return e.recordRunningUnverified(out, lastStatus)
		}
		select {
		case <-verifyCtx.Done():
		case <-time.After(repositoryWorkloadReadinessPollInterval):
		}
	}
	// The readiness timeout is a fail-closed lifecycle failure like a terminal
	// service error: applyRepositoryWorkload cleans the workload up right after
	// this returns, and cleanup removes the container, health and Quadlet state
	// a later diagnosis would need. Capture the diagnostic BEFORE cleanup so a
	// timeout (for example a healthcheck that never passes under sleep
	// infinity) reports observed container state instead of failing without
	// diagnosis (card 0429-052, native Podman bug-hunt 2026-12-24).
	if lastErr != nil {
		return e.withFailureDiagnostic(verifyCtx,
			fmt.Errorf("verify application workload readiness after %s: %w", repositoryWorkloadReadinessTimeout, lastErr),
			lastStatus.Services)
	}
	var serviceDetails []string
	for _, service := range lastStatus.Services {
		serviceDetails = append(serviceDetails, service.Service+"="+formatWorkloadServiceStatus(service))
	}
	return e.withFailureDiagnostic(verifyCtx,
		fmt.Errorf(
			"application workload did not reach readiness within %s; services=%d/%d exposures=%d/%d; observed: %s",
			repositoryWorkloadReadinessTimeout,
			lastStatus.ReadyCount(),
			len(e.expectedServices),
			lastStatus.ExposureReadyCount(),
			len(lastStatus.Exposures),
			strings.Join(serviceDetails, ", "),
		),
		lastStatus.Services)
}

func (e *repositoryWorkloadExecution) withFailureDiagnostic(ctx context.Context, cause error, services []workloadServiceStatus) error {
	type workloadLogProvider interface {
		LogsProjectFilesEnv(context.Context, string, string, map[string]string, []string, ...string) (string, error)
	}
	// workloadDiagnosticProvider is the richer fail-closed diagnostic channel:
	// container state, health and Quadlet/Compose state in one block, mirroring
	// PodmanProvider.DiagnosticsProject / Compose.DiagnosticsProject (card
	// 0429-052). Providers without it keep the historical logs-only capture.
	type workloadDiagnosticProvider interface {
		DiagnosticsProjectFilesEnv(context.Context, string, string, map[string]string, ...string) string
	}
	failed := make([]string, 0, len(services))
	for _, service := range services {
		if service.Terminal || service.ExitCode != 0 {
			failed = append(failed, service.Service)
		}
	}
	if len(failed) == 0 {
		failed = append(failed, e.expectedServices...)
	}
	// The diagnostic channel inspects several units and containers; keep a
	// bounded budget that survives an already-expired readiness context.
	diagCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if diag, ok := e.compose.(workloadDiagnosticProvider); ok {
		details := sanitizeWorkloadDiagnostic(diag.DiagnosticsProjectFilesEnv(diagCtx, e.workload.Project, e.workload.RepositoryRoot, e.environment, e.composeFiles...), e.environment)
		if details == "" {
			return cause
		}
		return fmt.Errorf("%w; runtime diagnostic:\n%s", cause, details)
	}
	provider, ok := e.compose.(workloadLogProvider)
	if !ok {
		return cause
	}
	logs, err := provider.LogsProjectFilesEnv(diagCtx, e.workload.Project, e.workload.RepositoryRoot, e.environment, failed, e.composeFiles...)
	if err != nil {
		return fmt.Errorf("%w; runtime diagnostic capture failed: %v", cause, err)
	}
	logs = sanitizeWorkloadDiagnostic(logs, e.environment)
	if logs == "" {
		return cause
	}
	return fmt.Errorf("%w; runtime output:\n%s", cause, logs)
}

func sanitizeWorkloadDiagnostic(logs string, environment map[string]string) string {
	logs = strings.ToValidUTF8(logs, "�")
	for _, value := range environment {
		if strings.TrimSpace(value) != "" && len(value) >= 6 {
			logs = strings.ReplaceAll(logs, value, "<redacted>")
		}
	}
	logs = strings.TrimSpace(logs)
	if len(logs) > 8192 {
		logs = logs[len(logs)-8192:]
		logs = "[truncated]\n" + logs
	}
	return logs
}

func (e *repositoryWorkloadExecution) invalidateFailedBuildCandidate() error {
	if len(e.buildChanged) == 0 {
		return nil
	}
	if err := os.Remove(repositoryWorkloadBuildStatePath(e.files)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (e *repositoryWorkloadExecution) recordRunningUnverified(out io.Writer, status repositoryWorkloadStatus) error {
	cli.ReportActivityDetail(out, "workload running; readiness unverified")
	fmt.Fprintf(out, "[RUNNING] workload       %d Compose service(s) running; readiness unverified\n", len(e.expectedServices))
	if len(e.buildFingerprints) > 0 {
		if err := persistRepositoryWorkloadBuildState(e.files, e.buildFingerprints); err != nil {
			return fmt.Errorf("record workload build identity: %w", err)
		}
	}
	if len(e.artifactPlan) > 0 {
		if err := persistRepositoryWorkloadArtifactState(e.files, e.artifactPlan); err != nil {
			return fmt.Errorf("record workload artifact resolutions: %w", err)
		}
	}
	if len(e.configFingerprints) > 0 {
		if err := persistRepositoryWorkloadConfigState(e.files, e.configFingerprints); err != nil {
			return fmt.Errorf("record workload configuration identity: %w", err)
		}
	}
	fmt.Fprintf(out, "Workload Compose: %s\n", e.workload.Compose)
	return nil
}

func (e *repositoryWorkloadExecution) recordReady(out io.Writer, status repositoryWorkloadStatus) error {
	cli.ReportActivityDetail(out, "workload ready")
	fmt.Fprintf(out, "[READY] workload         %d Compose service(s) ready\n", len(e.expectedServices))
	if len(status.Exposures) > 0 {
		fmt.Fprintf(out, "[READY] exposure         %d/%d published HTTP/TLS endpoint(s) ready\n", status.ExposureReadyCount(), len(status.Exposures))
	}
	if len(e.buildFingerprints) > 0 {
		if err := persistRepositoryWorkloadBuildState(e.files, e.buildFingerprints); err != nil {
			return fmt.Errorf("record verified workload build identity: %w", err)
		}
	}
	if len(e.artifactPlan) > 0 {
		if err := persistRepositoryWorkloadArtifactState(e.files, e.artifactPlan); err != nil {
			return fmt.Errorf("record verified workload artifact resolutions: %w", err)
		}
	}
	if len(e.configFingerprints) > 0 {
		if err := persistRepositoryWorkloadConfigState(e.files, e.configFingerprints); err != nil {
			return fmt.Errorf("record verified workload configuration identity: %w", err)
		}
	}
	fmt.Fprintf(out, "Workload Compose: %s\n", e.workload.Compose)
	return nil
}

// buildIsolatedWorkloadEnvironment separates workload-only credentials from
// non-credential workload configuration for the image-build path (card
// 0429-032, runtime secret isolation). It returns:
//   - a build environment with arbitrary secrets.required/secrets.optional
//     names removed (the primary control that keeps them out of the build
//     child environment), and
//   - the workload-only credential values collected from the declared secret
//     names (for defense-in-depth scrubbing of build failure output).
//
// The documented credential keys (connection URLs, telemetry headers, any key
// carrying a credential marker) are already filtered by the runtime layer's
// credentialEnvironmentKey vocabulary; this helper adds the arbitrary
// secrets.required/secrets.optional names that carry no detectable marker.
func buildIsolatedWorkloadEnvironment(resolved resolvedApplication, environment map[string]string) (map[string]string, []string) {
	// Collect all secret names the manifest declares (required and optional).
	var secretNames []string
	secretNames = append(secretNames, application.RequiredSecretNames(resolved.Manifest)...)
	secretNames = append(secretNames, application.OptionalSecretNames(resolved.Manifest)...)

	if len(secretNames) == 0 {
		// No secrets declared; the build environment is the full workload
		// environment unchanged.
		return environment, nil
	}

	// Build a set of secret names for O(1) lookup.
	secretNameSet := make(map[string]struct{}, len(secretNames))
	for _, name := range secretNames {
		secretNameSet[name] = struct{}{}
	}

	// Create the isolated build environment by excluding all declared secret
	// names. The runtime layer's credentialEnvironmentKey filter already drops
	// keys with credential markers; this removes the arbitrary names that
	// carry no marker (APP_KEY, JWT_KEY, SIGNING_KEY, DB_DSN, etc.).
	buildEnv := make(map[string]string, len(environment))
	credentialValues := make([]string, 0, len(secretNames))
	for key, value := range environment {
		if _, isSecret := secretNameSet[key]; isSecret {
			// This is a declared secret; collect its value for scrubbing and
			// exclude it from the build environment.
			if value != "" {
				credentialValues = append(credentialValues, value)
			}
			continue
		}
		// Non-secret workload configuration; keep it in the build environment.
		buildEnv[key] = value
	}

	return buildEnv, credentialValues
}

// buildProviderWithCredentialValues is an optional interface that providers
// can implement to receive additional credential values for build-error
// scrubbing (card 0429-032, runtime secret isolation). This allows providers
// to redact workload-only credential values that were collected from
// secrets.required/secrets.optional names carrying no detectable marker.
type buildProviderWithCredentialValues interface {
	BuildProjectFilesSelectedProgressWithCredentialValues(
		ctx context.Context,
		project, workdir string,
		environment map[string]string,
		services []string,
		onProgress func(string),
		credentialValues []string,
		composeFiles ...string,
	) error
}

// buildProjectFilesWithCredentialValues calls BuildProjectFilesSelectedProgress
// on the provider, passing additional credential values if the provider supports
// it. If the provider does not implement the extended interface, it falls back
// to the standard BuildProjectFilesSelectedProgress method.
func buildProjectFilesWithCredentialValues(
	ctx context.Context,
	provider bhruntime.RuntimeProvider,
	project, workdir string,
	environment map[string]string,
	services []string,
	onProgress func(string),
	credentialValues []string,
	composeFiles ...string,
) error {
	// Try the extended interface first
	if extended, ok := provider.(buildProviderWithCredentialValues); ok {
		return extended.BuildProjectFilesSelectedProgressWithCredentialValues(
			ctx, project, workdir, environment, services, onProgress, credentialValues, composeFiles...,
		)
	}

	// Fall back to standard interface
	return provider.BuildProjectFilesSelectedProgress(
		ctx, project, workdir, environment, services, onProgress, composeFiles...,
	)
}
