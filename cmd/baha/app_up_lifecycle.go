package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/applicationsecret"
	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/hostresource"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/openbao"
	"github.com/mcpdev80/baseharbor/internal/preflight"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
)

type applicationUpExecution struct {
	resolved         resolvedApplication
	manifest         application.Manifest
	term             *cli.Terminal
	out              io.Writer
	files            application.RuntimeFiles
	compose          bhruntime.RuntimeProvider
	before           []bhruntime.ProjectResource
	coreRuntime      bhruntime.RuntimeProvider
	platformFiles    bhruntime.Files
	issuer           serviceaccess.Issuer
	providers        *managedProviderPreflightState
	workloadSecurity application.WorkloadSecurityReport
}

func executeApplicationUpLifecycle(ctx context.Context, store application.Store, args []string, out, errOut io.Writer) error {
	execution, err := newApplicationUpExecution(ctx, store, args, out, errOut)
	if err != nil {
		return err
	}
	if isRemoteApplication(execution.resolved) {
		return executeRemoteApplicationApply(ctx, execution.resolved, out)
	}
	unlock, err := lockApplicationTargetLifecycle(execution.resolved, false)
	if err != nil {
		return err
	}
	defer unlock()
	if err := requireResolvedApplicationCore(ctx, execution.resolved, applicationInput(ctx, runtimeInput), out); err != nil {
		return err
	}
	if err := authorizeApplicationProviderChanges(ctx, execution.resolved, applicationInput(ctx, runtimeInput), out); err != nil {
		return err
	}
	if err := materializeResolvedApplicationBroker(ctx, execution.resolved, applicationInput(ctx, runtimeInput), out); err != nil {
		return err
	}
	if err := execution.runPreflight(ctx); err != nil {
		return err
	}
	if err := execution.startManagedRuntime(ctx); err != nil {
		return err
	}
	if err := execution.verifyManagedRuntime(ctx); err != nil {
		return err
	}
	if err := execution.convergeApplicationRuntime(ctx); err != nil {
		return err
	}
	if err := execution.reconcileDevelopmentCanonicalRoutes(ctx); err != nil {
		return err
	}
	return execution.finalize(ctx)
}

func newApplicationUpExecution(ctx context.Context, store application.Store, args []string, out, errOut io.Writer) (*applicationUpExecution, error) {
	resolved, err := resolveApplication(ctx, store, args, "up")
	if err != nil {
		return nil, err
	}
	m := resolved.Manifest
	term := cli.NewTerminal(ctx, out, errOut)
	term.Header(m.Name, m.Environment)
	term.Info("target", resolved.Target.Name)
	if err := printResolvedTracesPlacement(out, m); err != nil {
		return nil, err
	}
	if err := printResolvedMetricsPlacement(out, m); err != nil {
		return nil, err
	}
	if err := printResolvedLogsPlacement(out, resolved); err != nil {
		return nil, err
	}
	if isRemoteApplication(resolved) {
		return &applicationUpExecution{resolved: resolved, manifest: m, term: term, out: out, providers: &managedProviderPreflightState{}}, nil
	}
	files, err := application.ExistingRuntimeFiles(resolved.Store, m)
	if err != nil {
		return nil, err
	}
	return &applicationUpExecution{
		resolved:  resolved,
		manifest:  m,
		term:      term,
		out:       out,
		files:     files,
		providers: &managedProviderPreflightState{},
	}, nil
}

func (e *applicationUpExecution) runPreflight(ctx context.Context) error {
	checks := e.preflightChecks()
	if application.RequiresRuntimeBroker(e.manifest) {
		checks = append(checks, preflight.Check{Name: "runtime PKI prerequisites", Run: func(ctx context.Context) error {
			if e.coreRuntime == nil {
				return unavailableApplicationCoreRuntime()
			}
			identity := openbao.ApplicationIdentity{Name: e.manifest.Name, Environment: e.manifest.Environment}
			return openbao.CheckApplicationProvisioning(ctx, e.coreRuntime, e.platformFiles, identity)
		}})
		if e.manifest.Services.Secrets {
			checks = append(checks,
				preflight.Check{Name: "OpenBao application scope", Run: func(ctx context.Context) error {
					if e.coreRuntime == nil {
						return unavailableApplicationCoreRuntime()
					}
					identity := openbao.ApplicationIdentity{Name: e.manifest.Name, Environment: e.manifest.Environment}
					return openbao.InspectApplicationScope(ctx, e.coreRuntime, e.platformFiles, identity, openbao.ApplicationCredentialsPath(e.files.Dir))
				}},
				preflight.Check{Name: "required application secrets", Run: func(ctx context.Context) error {
					if e.coreRuntime == nil {
						return unavailableApplicationCoreRuntime()
					}
					return checkRequiredApplicationSecrets(ctx, e.coreRuntime, e.platformFiles, manifestWithoutManagedSecretSources(e.manifest), e.files)
				}},
			)
		}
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
				return fmt.Errorf("application up preflight failed: %w", result.Err)
			}
		}
		return errors.New("application up preflight failed")
	}
	if err := prepareUndeclaredProviderCleanup(ctx, e.compose, e.resolved, e.providers, e.issuer); err != nil {
		return fmt.Errorf("prepare obsolete provider cleanup: %w", err)
	}
	return nil
}

func (e *applicationUpExecution) preflightChecks() []preflight.Check {
	m := e.manifest
	return []preflight.Check{
		{Name: "manifest", Run: func(context.Context) error { return m.Validate() }},
		{Name: "host memory", Run: func(ctx context.Context) error {
			return runApplicationMemoryPreflight(ctx, runtimeInput, e.out, e.resolved, hostresource.EstimateApplication(m), true)
		}},
		{Name: "supported desired services", Run: func(context.Context) error { return application.CheckSupportedRuntimeServices(m) }},
		{Name: "manifest permissions", Run: func(context.Context) error {
			return checkManifestPermissions(e.resolved.ManifestPath, e.resolved.FromRepository)
		}},
		applicationWorkloadContractCheck(e.resolved),
		applicationSharedBackendTopologyCheck(e.resolved),
		{Name: "runtime permissions", Run: func(context.Context) error { return application.CheckRuntimePermissions(e.files) }},
		{Name: "managed runtime definition", Run: func(context.Context) error { return application.CheckManagedRuntimeDefinition(e.files, m) }},
		{Name: "runtime provider capabilities", Run: func(ctx context.Context) error {
			required := []bhruntime.RuntimeCapability{
				bhruntime.CapabilityWorkloadLifecycle,
				bhruntime.CapabilityResourceOwnership,
			}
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
		{Name: "BaseHarbor control-plane runtime", Run: func(ctx context.Context) error {
			if !application.RequiresRuntimeBroker(m) {
				return nil
			}
			var err error
			e.coreRuntime, e.platformFiles, err = resolveApplicationCoreRuntime(ctx, e.resolved, e.compose)
			if err != nil {
				return fmt.Errorf("BaseHarbor control-plane runtime is unavailable: %w", err)
			}
			return nil
		}},
		{Name: "managed service PKI", Run: func(ctx context.Context) error {
			if !requiresManagedServiceIssuer(m) {
				return nil
			}
			var err error
			e.issuer, err = resolveApplicationServiceIssuer(ctx, e.resolved, e.compose)
			if err != nil {
				return fmt.Errorf("managed service PKI preflight: %w", err)
			}
			return nil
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
		{Name: "runtime configuration", Run: func(ctx context.Context) error {
			if !application.HasApplicationScopedRuntimeServices(m) {
				return nil
			}
			return e.compose.ConfigProject(ctx, e.files.Project, e.files.Compose, e.files.Env)
		}},
		{Name: "runtime ownership", Run: func(ctx context.Context) error {
			var err error
			e.before, err = application.InspectOwnedRuntimeResourcesForFiles(ctx, e.compose, m, e.files)
			return err
		}},
		{Name: "persistent data volumes", Run: func(context.Context) error {
			for _, volume := range application.ExpectedPersistentRuntimeResourcesForProject(m, e.files.ResourceProject) {
				if !application.ResourceNamedExists(e.before, volume) {
					return fmt.Errorf("managed %s is missing; refusing to recreate persistent state during app up", volume.Name)
				}
			}
			return nil
		}},
	}
}

func (e *applicationUpExecution) startManagedRuntime(ctx context.Context) error {
	if e.manifest.Services.Secrets && hasManagedDevelopmentSecretSources(e.manifest) {
		secretService := applicationsecret.NewForApplicationRuntime(e.resolved.Store, e.coreRuntime, e.platformFiles, e.manifest, e.files)
		count, err := reconcileTargetDevelopmentCredentialSecrets(ctx, secretService, e.resolved.Target.Name, e.manifest)
		if err != nil {
			return fmt.Errorf("synchronize Target development credentials into application secrets: %w", err)
		}
		fmt.Fprintf(e.out, "[OK] target-development-secrets  %d value(s) synchronized and verified from OpenBao\n", count)
	}
	if err := materializeApplicationServiceIssuer(e.issuer); err != nil {
		return fmt.Errorf("prepare managed service PKI: %w", err)
	}
	if err := application.EnsureBackendServiceAccess(ctx, e.issuer, e.files, e.manifest); err != nil {
		return fmt.Errorf("reconcile managed backend service access: %w", err)
	}
	if application.HasApplicationScopedRuntimeServices(e.manifest) {
		if err := activity(ctx, e.term, "Starting managed application services", func(progress io.Writer) error {
			return e.compose.UpProjectProgress(ctx, e.files.Project, e.files.Compose, e.files.Env, func(detail string) {
				cli.ReportActivityDetail(progress, detail)
			})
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
	return nil
}

func (e *applicationUpExecution) verifyManagedRuntime(ctx context.Context) error {
	verifyCtx, verifyCancel := context.WithTimeout(ctx, managedRuntimeVerificationTimeout)
	defer verifyCancel()

	err := activity(ctx, e.term, "Waiting for backend readiness", func(progress io.Writer) error {
		cli.ReportActivityDetail(progress, "checking managed service readiness")
		var verifyErr error
		for verifyCtx.Err() == nil {
			verifyErr = verifyDesiredRuntimeServices(verifyCtx, e.compose, e.manifest, e.files)
			if verifyErr == nil && e.manifest.Services.Secrets {
				identity := openbao.ApplicationIdentity{Name: e.manifest.Name, Environment: e.manifest.Environment}
				verifyErr = openbao.CheckApplicationScope(verifyCtx, e.coreRuntime, e.platformFiles, identity, openbao.ApplicationCredentialsPath(e.files.Dir))
				if verifyErr == nil {
					verifyErr = checkRequiredApplicationSecrets(verifyCtx, e.coreRuntime, e.platformFiles, e.manifest, e.files)
				}
			}
			if verifyErr == nil {
				cli.ReportActivityDetail(progress, "managed services ready")
				return nil
			}
			select {
			case <-verifyCtx.Done():
				// Ensure context.DeadlineExceeded is properly wrapped for classification
				if ctxErr := verifyCtx.Err(); ctxErr != nil {
					return errors.Join(verifyErr, ctxErr)
				}
				return fmt.Errorf("application verification failed: %w", verifyErr)
			case <-time.After(time.Second):
			}
		}
		return fmt.Errorf("application verification timed out: %w", verifyCtx.Err())
	})
	if err != nil {
		return e.classifyUpManagedRuntimeVerificationFailure(err)
	}
	return nil
}

// classifyUpManagedRuntimeVerificationFailure keeps the 'baha app up'
// backend-readiness failure concrete instead of an unexplained wait
// (card 0429-036). A genuine deadline reports the bounded budget, the last
// observed runtime service states and the concrete next step, while every
// other failure keeps its existing message and classification. The diagnostic
// inspection is bounded and never modifies the runtime.
func (e *applicationUpExecution) classifyUpManagedRuntimeVerificationFailure(err error) error {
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

func (e *applicationUpExecution) convergeApplicationRuntime(ctx context.Context) error {
	renderRuntimeReady(e.term, e.manifest)
	if err := activity(ctx, e.term, "Reconciling trace storage", func(progress io.Writer) error {
		return convergeManagedTracesBeforeTelemetry(ctx, progress, e.providers.traces)
	}); err != nil {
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
	if err := activity(ctx, e.term, "Starting repository workload", func(progress io.Writer) error {
		_, err := applyRepositoryWorkload(ctx, progress, e.compose, e.resolved, e.files)
		return err
	}); err != nil {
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
	return nil
}

func (e *applicationUpExecution) reconcileDevelopmentCanonicalRoutes(ctx context.Context) error {
	apply := &applicationApplyExecution{
		resolved:      e.resolved,
		manifest:      e.manifest,
		term:          e.term,
		out:           e.out,
		compose:       e.compose,
		coreRuntime:   e.coreRuntime,
		platformFiles: e.platformFiles,
		issuer:        e.issuer,
		files:         e.files,
	}
	if err := apply.reconcileDevelopmentCanonicalRoutes(ctx); err != nil {
		return fmt.Errorf("reconcile development canonical routes after application restart: %w", err)
	}
	return nil
}

func (e *applicationUpExecution) finalize(ctx context.Context) error {
	if err := application.ReconcileReferenceProviderRegistryAt(e.resolved.TargetStateRoot, e.manifest, managedLogsRegistryResources(e.providers.logs)...); err != nil {
		return fmt.Errorf("record provider registry after successful restart: %w", err)
	}
	if err := recordRepositoryAppliedFingerprint(ctx, e.resolved, e.files); err != nil {
		return fmt.Errorf("record successfully started repository desired state: %w", err)
	}
	status, _, err := collectResolvedApplicationStatus(ctx, e.resolved)
	if err != nil {
		return fmt.Errorf("observe application after restart: %w", err)
	}
	if err := recordObservedDeployment(e.resolved, observedApplicationState(status), status.Ready); err != nil {
		return fmt.Errorf("record application after restart: %w", err)
	}
	e.term.Section("Application")
	return reportApplicationConvergence(e.term, status)
}
