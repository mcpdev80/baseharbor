package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/applicationsecret"
	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/devaccess"
	"github.com/mcpdev80/baseharbor/internal/hostresource"
	"github.com/mcpdev80/baseharbor/internal/identityprovider"
	"github.com/mcpdev80/baseharbor/internal/machine"
	metricsprovider "github.com/mcpdev80/baseharbor/internal/metrics"
	"github.com/mcpdev80/baseharbor/internal/openbao"
	"github.com/mcpdev80/baseharbor/internal/preflight"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
)

type applicationApplyExecution struct {
	resolved         resolvedApplication
	manifest         application.Manifest
	term             *cli.Terminal
	out              io.Writer
	errOut           io.Writer
	secretService    *applicationsecret.Service
	compose          bhruntime.RuntimeProvider
	coreRuntime      bhruntime.RuntimeProvider
	platformFiles    bhruntime.Files
	issuer           serviceaccess.Issuer
	providerPlan     application.ProviderPlan
	providers        *managedProviderPreflightState
	workloadSecurity application.WorkloadSecurityReport
	files            application.RuntimeFiles
}

func newApplicationApplyExecution(ctx context.Context, store application.Store, args []string, out, errOut io.Writer) (*applicationApplyExecution, error) {
	resolved, err := resolveApplication(ctx, store, args, "apply")
	if err != nil {
		return nil, err
	}
	return newApplicationApplyExecutionFromResolved(ctx, resolved, out, errOut)
}

// newApplicationApplyExecutionFromResolved separates resolution (which may run
// before the Target lifecycle lock) from printing and assembly, so an in-lock
// source mutation can rebuild the execution from its authoritative re-read
// without duplicate human output.
func newApplicationApplyExecutionFromResolved(ctx context.Context, resolved resolvedApplication, out, errOut io.Writer) (*applicationApplyExecution, error) {
	m := resolved.Manifest
	term := cli.NewTerminal(ctx, out, errOut)
	term.Header(m.Name, m.Environment)
	term.Info("target", resolved.Target.Name)

	plan, err := application.BuildPlan(m)
	if err != nil {
		return nil, err
	}
	term.Section("Plan")
	term.Info("desired actions", fmt.Sprintf("%d action(s) resolved", len(plan.Actions)))
	if resolved.FromRepository {
		fmt.Fprintf(out, "Manifest: %s (repository source of truth)\n", resolved.ManifestPath)
	}
	if err := printResolvedTracesPlacement(out, m); err != nil {
		return nil, err
	}
	if err := printResolvedMetricsPlacement(out, m); err != nil {
		return nil, err
	}
	if err := printResolvedLogsPlacement(out, resolved); err != nil {
		return nil, err
	}

	return &applicationApplyExecution{
		resolved:  resolved,
		manifest:  m,
		term:      term,
		out:       out,
		errOut:    errOut,
		providers: &managedProviderPreflightState{},
	}, nil
}

func (e *applicationApplyExecution) runPreflight(ctx context.Context) error {
	reportApplicationPhase(ctx, "Checking service prerequisites")
	checks := e.preflightChecks()
	needsServiceIssuer := requiresManagedServiceIssuer(e.manifest)

	if application.RequiresRuntimeBroker(e.manifest) {
		checks = append(checks, preflight.Check{Name: "BaseHarbor control-plane runtime", Run: func(context.Context) error {
			var err error
			e.coreRuntime, e.platformFiles, err = resolveApplicationCoreRuntime(ctx, e.resolved, e.compose)
			if err != nil {
				return fmt.Errorf("BaseHarbor control-plane runtime is unavailable: %w", err)
			}
			return nil
		}})
	}
	if needsServiceIssuer {
		checks = append(checks, preflight.Check{Name: "managed service PKI", Run: func(ctx context.Context) error {
			var err error
			e.issuer, err = resolveApplicationServiceIssuer(ctx, e.resolved, e.compose)
			if err != nil {
				return fmt.Errorf("managed service PKI preflight: %w", err)
			}
			return nil
		}})
	}
	if application.RequiresRuntimeBroker(e.manifest) {
		identity := openbao.ApplicationIdentity{Name: e.manifest.Name, Environment: e.manifest.Environment}
		checks = append(checks, preflight.Check{Name: "runtime PKI prerequisites", Run: func(ctx context.Context) error {
			if e.coreRuntime == nil {
				return unavailableApplicationCoreRuntime()
			}
			return openbao.CheckApplicationProvisioning(ctx, e.coreRuntime, e.platformFiles, identity)
		}})
	}

	checks = appendManagedProviderPreflights(checks, &e.compose, e.resolved, e.providers, &e.issuer)

	var results []preflight.Result
	var ok bool
	if err := activity(ctx, e.term, "Checking application prerequisites", func(io.Writer) error {
		results, ok = preflight.RunWithTimeout(ctx, checks, 30*time.Second)
		return nil
	}); err != nil {
		return err
	}
	renderPreflightUX(e.term, results)
	if e.term.Verbose() {
		printWorkloadSecurityFindings(e.out, e.workloadSecurity)
	}
	if !ok {
		for _, result := range results {
			if result.Err != nil {
				return fmt.Errorf("application preflight failed: %w", result.Err)
			}
		}
		return errors.New("application preflight failed")
	}
	if err := prepareUndeclaredProviderCleanup(ctx, e.compose, e.resolved, e.providers, e.issuer); err != nil {
		return fmt.Errorf("prepare obsolete provider cleanup: %w", err)
	}
	return nil
}

func (e *applicationApplyExecution) preflightChecks() []preflight.Check {
	m := e.manifest
	return []preflight.Check{
		{Name: "manifest", Run: func(context.Context) error { return m.Validate() }},
		{Name: "host memory", Run: func(ctx context.Context) error {
			return runApplicationMemoryPreflight(ctx, appApplySecretInput, e.out, e.resolved, hostresource.EstimateApplication(m), true)
		}},
		{Name: "supported services", Run: func(context.Context) error { return application.CheckSupportedRuntimeServices(m) }},
		{Name: "manifest permissions", Run: func(context.Context) error {
			return checkManifestPermissions(e.resolved.ManifestPath, e.resolved.FromRepository)
		}},
		applicationWorkloadContractCheck(e.resolved),
		applicationSharedBackendTopologyCheck(e.resolved),
		{Name: "runtime provider capabilities", Run: func(ctx context.Context) error {
			required := []bhruntime.RuntimeCapability{bhruntime.CapabilityWorkloadLifecycle}
			if m.Services.Secrets || requiresObjectStorageProviderAdmin(m) {
				required = append(required, bhruntime.CapabilityServiceExec)
			}
			var err error
			e.compose, err = detectRuntimeForApplication(ctx, e.resolved, required...)
			if err != nil {
				return err
			}
			_, err = application.ResolveAvailability(m, string(e.compose.Kind()), e.compose.Descriptor().Availability)
			return err
		}},
		{Name: "workload security", Run: func(ctx context.Context) error {
			var err error
			e.workloadSecurity, err = preflightRepositoryWorkloadSecurity(ctx, e.compose, e.resolved)
			return err
		}},
		{Name: "connectivity policy", Run: func(context.Context) error {
			_, err := application.LoadConnectivityRulesAt(e.resolved.TargetStateRoot)
			return err
		}},
		{Name: "provider registry", Run: func(context.Context) error {
			return application.CheckReferenceProviderRegistryAt(e.resolved.TargetStateRoot, m)
		}},
	}
}

func (e *applicationApplyExecution) prepareManagedRuntime(ctx context.Context) error {
	if err := materializeApplicationServiceIssuer(e.issuer); err != nil {
		return fmt.Errorf("prepare managed service PKI: %w", err)
	}
	files, err := application.EnsureRuntime(ctx, e.issuer, e.resolved.Store, e.manifest)
	if err != nil {
		return err
	}
	e.files = files

	if devaccess.Enabled(e.manifest.Environment) &&
		(e.manifest.Services.SQLManagementUI ||
			e.manifest.Services.CacheManagementUI ||
			e.manifest.Services.KeyValueManagementUI ||
			e.manifest.Services.MessagingManagementUI ||
			e.manifest.Services.DocumentDatabaseManagementUI ||
			e.manifest.Services.ObjectStorageManagementUI ||
			e.manifest.Services.SecretsManagementUI ||
			e.manifest.Services.IdentityManagementUI ||
			e.manifest.Services.ObservabilityManagementUI ||
			hasManagedDevelopmentIdentity(e.manifest)) {
		credentials, err := ensureAuthoritativeDeveloperCredentials(ctx, e.resolved.Target.Name, e.manifest.Environment)
		if err != nil {
			return fmt.Errorf("prepare developer access: %w", err)
		}
		if err := application.ApplyDevelopmentManagementUICredentials(ctx, e.issuer, e.files, e.manifest, credentials.Username, credentials.Password); err != nil {
			return fmt.Errorf("project developer access into management UIs: %w", err)
		}
	}

	if application.HasApplicationScopedRuntimeServices(e.manifest) {
		if err := e.compose.ConfigProject(ctx, files.Project, files.Compose, files.Env); err != nil {
			return err
		}
	}
	if application.HasSharedBackends(e.manifest) {
		if err := activity(ctx, e.term, "Deploying SQL and cache providers", func(progress io.Writer) error {
			cli.ReportActivityDetail(progress, "reconciling Target-owned PostgreSQL/Valkey provider runtime")
			_, err := application.ReconcileSharedBackends(
				ctx,
				e.compose,
				e.issuer,
				e.resolved.TargetStateRoot,
				e.resolved.Target.Name,
				e.manifest,
				e.files,
				e.providerPlan,
			)
			return err
		}); err != nil {
			return err
		}
	}
	if err := activity(ctx, e.term, "Reconciling object storage", func(progress io.Writer) error {
		return convergeManagedObjectStorage(ctx, progress, e.providers.objectStorage)
	}); err != nil {
		return err
	}
	if err := activity(ctx, e.term, "Reconciling application identity", func(progress io.Writer) error {
		return provisionManagedIdentityBeforeExposure(ctx, progress, e.providers.identity, e.providers.exposure)
	}); err != nil {
		return err
	}
	if devaccess.Enabled(e.manifest.Environment) && requiresManagedDevelopmentOperatorRealm(e.manifest) {
		credentials, err := ensureAuthoritativeDeveloperCredentials(ctx, e.resolved.Target.Name, e.manifest.Environment)
		if err != nil {
			return fmt.Errorf("load developer access for OIDC: %w", err)
		}
		if err := activity(ctx, e.term, "Reconciling developer OIDC access", func(io.Writer) error {
			_, err := identityprovider.EnsureManagedDevelopmentAccess(
				ctx,
				e.compose,
				e.issuer,
				e.resolved.TargetStateRoot,
				e.resolved.Target.Name,
				e.resolved.Target.Name,
				credentials.Username,
				credentials.Password,
			)
			return err
		}); err != nil {
			return err
		}
	}
	if err := e.prepareApplicationSecrets(ctx); err != nil {
		return err
	}
	services := []string{}
	if e.manifest.Services.DocumentDatabase {
		services = append(services, "document database")
	}
	if e.manifest.Services.MessagingQueue || e.manifest.Services.MessagingPubSub || e.manifest.Services.MessagingStream {
		services = append(services, "messaging")
	}
	label := "Starting managed application services"
	if len(services) > 0 {
		label = "Deploying " + strings.Join(services, " and ")
	}
	if err := activity(ctx, e.term, label, func(progress io.Writer) error {
		return startManagedRuntime(ctx, progress, e.compose, e.manifest, e.files)
	}); err != nil {
		return classifyOperationalFailure(err, "managed application services")
	}
	return nil
}

func (e *applicationApplyExecution) prepareApplicationSecrets(ctx context.Context) error {
	if !e.manifest.Services.Secrets {
		return nil
	}
	identity := openbao.ApplicationIdentity{Name: e.manifest.Name, Environment: e.manifest.Environment}
	credentialsPath := openbao.ApplicationCredentialsPath(e.files.Dir)
	if err := activity(ctx, e.term, "Preparing application secret scope", func(io.Writer) error {
		return openbao.EnsureApplicationScope(ctx, e.coreRuntime, e.platformFiles, identity, credentialsPath)
	}); err != nil {
		return err
	}
	generated, err := reconcileGeneratedApplicationSecrets(ctx, e.coreRuntime, e.platformFiles, e.manifest, e.files)
	if err != nil {
		return fmt.Errorf("generated secrets reconciliation failed: %w", err)
	}
	for _, name := range generated {
		fmt.Fprintf(e.out, "[OK] generated-secret  %s materialized in managed secret storage\n", name)
	}
	e.secretService = applicationsecret.NewForApplicationRuntime(e.resolved.Store, e.coreRuntime, e.platformFiles, e.manifest, e.files)
	sourcedSecrets, err := reconcileTargetDevelopmentCredentialSecrets(ctx, e.secretService, e.resolved.Target.Name, e.manifest)
	if err != nil {
		return fmt.Errorf("synchronize Target development credentials into application secrets: %w", err)
	}
	if sourcedSecrets > 0 {
		fmt.Fprintf(e.out, "[OK] target-development-secrets  %d value(s) synchronized and verified from OpenBao\n", sourcedSecrets)
	}
	if err := resolveMissingRequiredSecretsInteractive(ctx, e.secretService, e.coreRuntime, e.platformFiles, e.manifest, e.files, e.out); err != nil {
		return err
	}
	if err := checkRequiredApplicationSecrets(ctx, e.coreRuntime, e.platformFiles, e.manifest, e.files); err != nil {
		return fmt.Errorf("required secrets check failed: %w", err)
	}
	if devaccess.Enabled(e.manifest.Environment) && e.manifest.Services.SecretsManagementUI {
		credentials, err := ensureAuthoritativeDeveloperCredentials(ctx, e.resolved.Target.Name, e.manifest.Environment)
		if err != nil {
			return fmt.Errorf("load developer access for OpenBao: %w", err)
		}
		if err := openbao.EnsureDevelopmentUserpass(ctx, e.coreRuntime, e.platformFiles, credentials.Username, credentials.Password); err != nil {
			return fmt.Errorf("reconcile OpenBao developer access: %w", err)
		}
	}
	return nil
}

// managedRuntimeVerificationTimeout bounds one backend-readiness verification
// of the application lifecycle (card 0429-036). The budget is unchanged; the
// timeout now reports the bounded window and the last observed service states
// instead of surfacing as an unexplained wait.
const managedRuntimeVerificationTimeout = 60 * time.Second

func (e *applicationApplyExecution) verifyManagedRuntime(ctx context.Context) error {
	verifyCtx, verifyCancel := context.WithTimeout(ctx, managedRuntimeVerificationTimeout)
	defer verifyCancel()

	var verifyErr error
	if err := activity(ctx, e.term, "Waiting for backend readiness", func(progress io.Writer) error {
		cli.ReportActivityDetail(progress, "checking managed service readiness")
		for verifyCtx.Err() == nil {
			verifyErr = verifyDesiredRuntimeServices(verifyCtx, e.compose, e.manifest, e.files)
			if verifyErr == nil && application.HasSharedBackends(e.manifest) {
				verifyErr = application.VerifySharedBackends(
					verifyCtx,
					e.compose,
					e.resolved.TargetStateRoot,
					e.resolved.Target.Name,
					e.manifest,
				)
			}
			if verifyErr == nil && e.manifest.Services.Secrets {
				identity := openbao.ApplicationIdentity{Name: e.manifest.Name, Environment: e.manifest.Environment}
				verifyErr = openbao.CheckApplicationScope(verifyCtx, e.coreRuntime, e.platformFiles, identity, openbao.ApplicationCredentialsPath(e.files.Dir))
				if verifyErr == nil {
					verifyErr = checkRequiredApplicationSecrets(verifyCtx, e.coreRuntime, e.platformFiles, e.manifest, e.files)
				}
			}
			if verifyErr == nil {
				cli.ReportActivityDetail(progress, "managed services ready")
				break
			}
			select {
			case <-verifyCtx.Done():
			case <-time.After(time.Second):
			}
		}
		if verifyErr != nil {
			// Ensure context.DeadlineExceeded is properly wrapped for classification
			if ctxErr := verifyCtx.Err(); ctxErr != nil {
				return errors.Join(verifyErr, ctxErr)
			}
			return fmt.Errorf("application verification failed: %w", verifyErr)
		}
		return nil
	}); err != nil {
		return e.classifyManagedRuntimeVerificationFailure(err)
	}
	return nil
}

// classifyManagedRuntimeVerificationFailure keeps the backend-readiness failure
// concrete instead of an unexplained wait (card 0429-036): a genuine deadline
// reports the bounded budget, the last observed runtime service states and the
// concrete next step, while every other failure keeps its existing message and
// classification. The diagnostic inspection is bounded and never modifies the
// runtime; it only observes service state already available to 'baha app ps'.
func (e *applicationApplyExecution) classifyManagedRuntimeVerificationFailure(err error) error {
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	typed := &machine.Error{
		Code:        machine.ErrorTimeout,
		CauseCode:   "backend_readiness_timeout",
		Message:     fmt.Sprintf("Managed backend readiness was not verified within %s.", managedRuntimeVerificationTimeout),
		Remediation: string(machine.RemediationOperatorReview),
		Next:        "Run 'baha app doctor' to inspect the failed checks, then retry 'baha app up'.",
		Retryable:   true,
		Cause:       err,
	}
	if states, stateErr := managedRuntimeVerificationStates(e.compose, e.manifest, e.files); stateErr == nil && len(states) > 0 {
		typed.Message += " Last observed runtime state: " + strings.Join(states, ", ") + "."
	}
	return typed
}

// managedRuntimeVerificationTimeoutDiagnostic bounds the diagnostic state inspection
// after a verification timeout. This is intentionally short: the diagnostic must never
// become the bottleneck when the runtime is already struggling.
const managedRuntimeVerificationTimeoutDiagnostic = 5 * time.Second

// managedRuntimeVerificationStates renders a bounded, secret-safe snapshot of
// the last observed managed runtime service states for a timed-out readiness
// verification. It never returns runtime error text that could carry values;
// an unavailable inspection stays absent instead of failing the diagnostic.
func managedRuntimeVerificationStates(compose bhruntime.RuntimeProvider, m application.Manifest, files application.RuntimeFiles) ([]string, error) {
	if compose == nil || !application.HasApplicationScopedRuntimeServices(m) {
		return nil, nil
	}
	environment, err := application.RuntimeEnvironment(files)
	if err != nil {
		return nil, err
	}
	diagnosticCtx, cancel := context.WithTimeout(context.WithoutCancel(context.Background()), managedRuntimeVerificationTimeoutDiagnostic)
	defer cancel()
	states, err := compose.ServiceStatesProjectFilesEnv(diagnosticCtx, files.Project, files.Dir, environment, files.Compose)
	if err != nil {
		return nil, err
	}
	if len(states) == 0 {
		return nil, nil
	}
	details := make([]string, 0, len(states))
	for _, state := range states {
		detail := state.Service + "=" + strings.ToLower(strings.TrimSpace(state.State))
		if health := strings.TrimSpace(state.Health); health != "" {
			detail += " health=" + strings.ToLower(health)
		}
		if state.ExitCode != 0 {
			detail += fmt.Sprintf(" exit_code=%d", state.ExitCode)
		}
		details = append(details, detail)
	}
	sort.Strings(details)
	return details, nil
}

// reloadPersesDatasource runs the datasource reload for the Perses surface.
// The materialization itself happened at the apply boundary inside
// application.EnsureRuntime (ensurePersesDatasourceRuntime, before the compose
// render and the Perses start); deselection is teardown there, never a silent
// skip here, so an unselected surface never keeps serving a stale datasource.
// The provider start can precede the materialization of this same apply, so
// the reload makes the started Perses re-walk its provisioning sources: the
// rendered config sets provisioning.enable_watch (the file loader watches the
// folders), and the explicit reconcile POST is the deterministic trigger.
// SIGHUP is NOT used: the pinned release's signal listener handles only
// SIGINT/SIGTERM, so kill -HUP tears the container down (measured on
// perses:v0.55.1, exit 129). Verification afterwards is fail-closed: the
// datasource exists in the LIVE API with the rendered endpoint, and its
// health query succeeds through the proxy (0428-083 F4/timeline).
func (e *applicationApplyExecution) reloadPersesDatasource(ctx context.Context) error {
	if !application.PersesUITLSRequired(e.manifest) {
		return nil
	}
	return activity(ctx, e.term, "Reloading Perses datasource provisioning", func(progress io.Writer) error {
		if err := reloadPersesProvisioning(ctx, e.compose, e.manifest, e.files); err != nil {
			return err
		}
		cli.ReportActivityDetail(progress, "Perses Prometheus datasource provisioned")
		return metricsprovider.VerifyPersesPrometheusDatasourceHealth(ctx, e.manifest)
	})
}

// reloadPersesProvisioning keeps the apply-path seam of the Perses datasource
// reload. The rendered config carries provisioning.enable_watch=true: the
// pinned release's provisioning file watcher re-applies datasource-folder
// changes on its own (measured in the container acceptance on the pinned
// image). SIGHUP is NOT used: the distroless image's signal listener handles
// only SIGINT/SIGTERM, so kill -HUP tears the container down (measured: exit
// 129), and the image ships no shell or CLI to reconcile through either. The
// verification that closes the reload is the fail-closed live-API existence +
// proxy-health check below, which waits until the datasource is loaded and
// answers its health query through the Perses proxy.
func reloadPersesProvisioning(_ context.Context, _ bhruntime.RuntimeProvider, _ application.Manifest, _ application.RuntimeFiles) error {
	return nil
}

func (e *applicationApplyExecution) convergeApplicationRuntime(ctx context.Context) error {
	renderRuntimeReady(e.term, e.manifest)

	if err := e.reloadPersesDatasource(ctx); err != nil {
		return err
	}
	if err := activity(ctx, e.term, "Reconciling trace storage", func(progress io.Writer) error {
		return convergeManagedTracesBeforeTelemetry(ctx, progress, e.providers.traces)
	}); err != nil {
		return err
	}
	if err := requireManagedTelemetryPrepared(e.manifest, e.providers.telemetry); err != nil {
		return err
	}
	if err := activity(ctx, e.term, "Reconciling telemetry transport", func(progress io.Writer) error {
		return convergeManagedTelemetry(ctx, progress, e.providers.telemetry)
	}); err != nil {
		return err
	}
	if application.RequiresRuntimeBroker(e.manifest) {
		var brokerVerification runtimeBrokerVerification
		if err := activity(ctx, e.term, "Starting secure runtime broker", func(progress io.Writer) error {
			var err error
			brokerVerification, err = ensureAndStartRuntimeBrokerWithCoreResult(ctx, progress, e.compose, e.coreRuntime, e.platformFiles, e.manifest, e.files)
			return err
		}); err != nil {
			return err
		}
		reportRuntimeBrokerVerification(e.term, brokerVerification)
		printRuntimeBrokerDocs(e.out, e.resolved.Target.Name, e.manifest, e.files)
	}
	if err := activity(ctx, e.term, "Verifying trace ingestion", func(progress io.Writer) error {
		return verifyManagedTracesAfterTelemetry(ctx, progress, e.providers.traces)
	}); err != nil {
		return err
	}
	if err := activity(ctx, e.term, "Reconciling log collection", func(progress io.Writer) error {
		return convergeManagedLogsBeforeWorkload(ctx, progress, e.files, e.providers.logs)
	}); err != nil {
		return err
	}
	if err := activity(ctx, e.term, "Reconciling metrics collection", func(progress io.Writer) error {
		return convergeManagedMetricsBeforeWorkload(ctx, progress, e.providers.metrics)
	}); err != nil {
		return err
	}
	if err := e.startRepositoryWorkload(ctx); err != nil {
		return err
	}
	if err := reconcileConnectivityForManifest(ctx, e.out, e.compose, e.resolved); err != nil {
		return fmt.Errorf("reconcile cross-application connectivity: %w", err)
	}
	if err := activity(ctx, e.term, "Verifying metrics ingestion", func(progress io.Writer) error {
		return verifyManagedMetricsAfterWorkload(ctx, progress, e.providers.metrics)
	}); err != nil {
		return err
	}
	if err := activity(ctx, e.term, "Verifying log ingestion", func(progress io.Writer) error {
		return verifyManagedLogsAfterWorkload(ctx, progress, e.providers.logs)
	}); err != nil {
		return err
	}
	if err := activity(ctx, e.term, "Verifying application exposure", func(progress io.Writer) error {
		return convergeManagedExposure(ctx, progress, e.providers.exposure)
	}); err != nil {
		return err
	}
	if err := activity(ctx, e.term, "Verifying identity callback access", func(progress io.Writer) error {
		return verifyManagedIdentityAfterExposure(ctx, progress, e.providers.identity, e.providers.exposure)
	}); err != nil {
		return err
	}
	if requiresDevelopmentGateway(e.manifest) {
		if err := activity(ctx, e.term, "Reconciling canonical development routes", func(io.Writer) error {
			return e.reconcileDevelopmentCanonicalRoutes(ctx)
		}); err != nil {
			return err
		}
	}
	return nil
}

func (e *applicationApplyExecution) startRepositoryWorkload(ctx context.Context) error {
	if err := activity(ctx, e.term, "Starting repository workload", func(progress io.Writer) error {
		_, err := applyRepositoryWorkload(ctx, progress, e.compose, e.resolved, e.files)
		return err
	}); err != nil {
		resource := "repository workload"
		components := application.WorkloadComponentNames(e.manifest)
		if len(components) == 1 {
			resource = components[0]
		}
		return classifyOperationalFailure(err, resource)
	}
	return nil
}

func (e *applicationApplyExecution) recordVerifiedDeployment(ctx context.Context) error {
	if err := recordRepositoryAppliedFingerprint(ctx, e.resolved, e.files); err != nil {
		return fmt.Errorf("record successfully applied repository desired state: %w", err)
	}

	// Poll for application readiness with a bounded timeout. Podman/Quadlet
	// services can take longer to become ready than Docker, and the initial
	// status check may observe services still starting up. This preserves
	// fail-closed semantics while giving services time to complete initialization.
	maxWait := 10 * time.Second
	pollInterval := 500 * time.Millisecond
	deadline := time.Now().Add(maxWait)

	var status application.StatusResult
	var err error

	for time.Now().Before(deadline) {
		status, _, err = collectResolvedApplicationStatus(ctx, e.resolved)
		if err != nil {
			return fmt.Errorf("observe application after convergence: %w", err)
		}
		if status.Ready {
			break
		}
		time.Sleep(pollInterval)
	}

	if err := recordAppliedDeploymentObservation(ctx, e.resolved, e.files, observedApplicationState(status), status.Ready); err != nil {
		return fmt.Errorf("record verified target deployment: %w", err)
	}
	e.term.Section("Application")
	if e.resolved.FromRepository && !e.term.Quiet() {
		fmt.Fprintln(e.out, "  Environment contract: baha app data env --path")
	}
	return reportApplicationConvergence(e.term, status)
}

func (e *applicationApplyExecution) recordRealizedProviders() error {
	registryResources := managedLogsRegistryResources(e.providers.logs)
	registryResources = append(registryResources, managedTracesRegistryResources(e.providers.traces)...)
	if err := application.ReconcileReferenceProviderRegistryAt(e.resolved.TargetStateRoot, e.manifest, registryResources...); err != nil {
		return fmt.Errorf("record provider registry after provider realization: %w", err)
	}
	return nil
}

func (e *applicationApplyExecution) retainPendingProviderOwners() error {
	resources := managedLogsRegistryResources(e.providers.logs)
	resources = append(resources, managedTracesRegistryResources(e.providers.traces)...)
	if err := application.RetainPendingProviderOwnersAt(e.resolved.TargetStateRoot, e.manifest, resources...); err != nil {
		return fmt.Errorf("retain pending provider owners before runtime mutation: %w", err)
	}
	return nil
}
