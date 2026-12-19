package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/openbao"
	"github.com/mcpdev80/baseharbor/internal/preflight"
)

type runtimeBrokerBuildIdentityState string

const (
	runtimeBrokerBuildIdentityNotApplicable runtimeBrokerBuildIdentityState = "not-applicable"
	runtimeBrokerBuildIdentityMatched       runtimeBrokerBuildIdentityState = "commit-matched"
	runtimeBrokerBuildIdentityDiverged      runtimeBrokerBuildIdentityState = "commit-differs"
	runtimeBrokerBuildIdentityUnavailable   runtimeBrokerBuildIdentityState = "commit-unavailable"
	runtimeBrokerBuildIdentityUnchecked     runtimeBrokerBuildIdentityState = "identity-unchecked"
)

type runtimeBrokerVerification struct {
	buildIdentity runtimeBrokerBuildIdentityState
}

func reportRuntimeBrokerVerification(term *cli.Terminal, verification runtimeBrokerVerification) {
	term.Result(verification.resultState(), "runtime-broker", verification.detail())
}

func runtimeBrokerStatusObservation(verification runtimeBrokerVerification) application.StatusCheck {
	return application.StatusCheck{
		Name: "runtime-broker", OK: true, State: "ready", Detail: verification.detail(),
	}
}

func runtimeBrokerDoctorResult(verification runtimeBrokerVerification) preflight.Result {
	return preflight.Result{Name: "application runtime broker", OK: true, Detail: verification.detail()}
}

func (v runtimeBrokerVerification) detail() string {
	switch v.buildIdentity {
	case runtimeBrokerBuildIdentityMatched:
		return "runtime ready; broker build commit matches the CLI"
	case runtimeBrokerBuildIdentityDiverged:
		return "runtime ready; broker build commit differs from the CLI (version-compatible; commit provenance only)"
	case runtimeBrokerBuildIdentityUnavailable:
		return "runtime ready; broker build commit unavailable, so exact build identity is unverified"
	case runtimeBrokerBuildIdentityUnchecked:
		return "runtime healthcheck passed; broker version and build commit were not checked by the Podman path"
	default:
		return "runtime broker is not required"
	}
}

func (v runtimeBrokerVerification) resultState() string {
	if v.buildIdentity == runtimeBrokerBuildIdentityMatched || v.buildIdentity == runtimeBrokerBuildIdentityNotApplicable {
		return "VERIFIED"
	}
	return "WARN"
}

// Application status-probe budgets are grouped here by operation semantics.
// Provider reconcile and Tempo trace-query budgets remain in their own packages.
const (
	applicationStatusTimeout                  = 120 * time.Second
	applicationRequiredSecretTimeout          = 40 * time.Second
	applicationManagementServiceStatusTimeout = 30 * time.Second
	applicationPostgresProbeTimeout           = 15 * time.Second
	applicationFastServiceStatusTimeout       = 10 * time.Second

	applicationOpenBaoStatusTimeout  = applicationManagementServiceStatusTimeout
	applicationBrokerStatusTimeout   = applicationFastServiceStatusTimeout
	applicationPostgresStatusTimeout = applicationPostgresProbeTimeout
	applicationValkeyStatusTimeout   = applicationFastServiceStatusTimeout
	applicationRabbitMQStatusTimeout = applicationManagementServiceStatusTimeout
	applicationMongoDBStatusTimeout  = applicationManagementServiceStatusTimeout
	applicationLogsStatusTimeout     = applicationFastServiceStatusTimeout

	applicationSharedValkeyStatusTimeout = applicationManagementServiceStatusTimeout
)

func collectApplicationStatus(ctx context.Context, store application.Store, args []string) (application.StatusResult, error) {
	statusCtx, cancelStatus := context.WithTimeout(ctx, applicationStatusTimeout)
	defer cancelStatus()

	collection, done, err := newApplicationStatusCollection(statusCtx, store, args)
	if err != nil || done {
		return collection.result, err
	}
	return finishApplicationStatusCollection(statusCtx, collection), nil
}

func collectResolvedApplicationStatus(ctx context.Context, resolved resolvedApplication) (application.StatusResult, repositoryWorkloadStatus, error) {
	if isRemoteApplication(resolved) {
		result, err := collectRemoteApplicationStatus(ctx, resolved)
		return result, repositoryWorkloadStatus{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, applicationStatusTimeout)
	defer cancel()
	collection, done, err := newResolvedApplicationStatusCollection(ctx, resolved)
	if err != nil || done {
		return collection.result, collection.workloadStatus, err
	}
	return finishApplicationStatusCollection(ctx, collection), collection.workloadStatus, nil
}

func finishApplicationStatusCollection(statusCtx context.Context, collection *applicationStatusCollection) application.StatusResult {
	if collection.componentsStopped(statusCtx) {
		collection.result.State = "stopped"
		collection.result.Ready = false
		return collection.result
	}
	collection.collectManagedServiceChecks(statusCtx)
	collection.collectWorkloadChecks()
	collection.collectLogsCheck(statusCtx)
	collection.collectExposureCheck(statusCtx)
	collection.collectCanonicalDevelopmentCheck(statusCtx)
	return collection.result
}

func renderApplicationStatus(ctx context.Context, out, errOut io.Writer, result application.StatusResult) {
	renderApplicationStatusWithExtra(ctx, out, errOut, result, nil)
}

func renderApplicationStatusWithExtra(ctx context.Context, out, errOut io.Writer, result application.StatusResult, extra func(*cli.Terminal)) {
	renderDockerEngine(out, result.DockerEngine)
	term := cli.NewTerminal(ctx, out, errOut)
	term.Header(result.Application, result.Environment)
	term.Section("Application")
	if result.State == "not_applied" {
		term.Result("NOT APPLIED", "application", "no BaseHarbor-managed application runtime state exists")
		fmt.Fprintln(out, "\nNOT APPLIED")
		fmt.Fprintln(out, "\nNext:")
		fmt.Fprintln(out, "  baha app up")
		fmt.Fprintln(out, "  baha app up")
		return
	}
	if result.State == "stopped" {
		term.Result("STOPPED", "application", "persistent application state preserved")
		fmt.Fprintln(out, "\nSTOPPED")
		return
	}

	applicationState := "DEGRADED"
	applicationDetail := "one or more managed capabilities, bindings or workload checks need attention"
	if result.Ready {
		applicationState = "READY"
		applicationDetail = "BaseHarbor-managed capabilities, bindings and workload readiness verified"
	} else if !applicationStatusHasFailures(result) && result.HasUnverified() {
		applicationState = "RUNNING"
		applicationDetail = "workload is running; readiness remains unverified"
	}
	term.Result(applicationState, "application", applicationDetail)

	sections := map[string][]application.StatusCheck{}
	order := []string{"Services", "Workload", "Observability", "Exposure", "Other"}
	for _, check := range result.Checks {
		section := "Other"
		switch {
		case strings.HasPrefix(check.Name, "postgres"), strings.HasPrefix(check.Name, "valkey"), strings.HasPrefix(check.Name, "secrets"), strings.HasPrefix(check.Name, "runtime-broker"), strings.HasPrefix(check.Name, "object-storage"), strings.HasPrefix(check.Name, "required-secret"):
			section = "Services"
		case strings.HasPrefix(check.Name, "workload"):
			section = "Workload"
		case strings.HasPrefix(check.Name, "logs"), strings.HasPrefix(check.Name, "telemetry"), strings.HasPrefix(check.Name, "traces"), strings.HasPrefix(check.Name, "metrics"):
			section = "Observability"
		case strings.Contains(check.Name, "exposure"):
			section = "Exposure"
		}
		sections[section] = append(sections[section], check)
	}
	for _, section := range order {
		checks := sections[section]
		if len(checks) == 0 {
			continue
		}
		term.Section(section)
		for _, check := range checks {
			state := "READY"
			if section == "Observability" {
				state = "VERIFIED"
			}
			if isAdvisoryPersesAlertEvaluator(check) && check.State == persesAlertEvaluatorStateNotConfigured {
				state = "NOT CONFIGURED"
			} else if check.State == "unverified" || isAdvisoryPersesAlertEvaluator(check) {
				state = "UNVERIFIED"
			} else if !check.OK {
				state = "FAILED"
			}
			term.Result(state, check.Name, statusHumanDetail(term, check))
		}
	}
	if extra != nil {
		extra(term)
	}

	if result.Ready {
		fmt.Fprintln(out, "\nREADY")
	} else if !applicationStatusHasFailures(result) && result.HasUnverified() {
		fmt.Fprintln(out, "\nRUNNING")
		fmt.Fprintln(out, "Readiness: UNVERIFIED")
	} else {
		fmt.Fprintln(out, "\nDEGRADED")
		fmt.Fprintln(out, "\nNext:")
		fmt.Fprintln(out, "  baha app up # rebuild the failed/degraded workload (unit is not active)")
		fmt.Fprintln(out, "  baha app setup destroy # or remove it if the workload is gone for good")
		fmt.Fprintln(out, "  baha app doctor # see which managed capability or workload check failed")
	}
}

func statusHumanDetail(term *cli.Terminal, check application.StatusCheck) string {
	return statusHumanDetailValue(check, term.Verbose())
}

func statusHumanDetailValue(check application.StatusCheck, verbose bool) string {
	if verbose || check.OK {
		if !verbose {
			switch check.Name {
			case "postgres":
				return "authenticated and ready"
			case "valkey":
				return "authenticated and ready"
			case "secrets":
				return "OpenBao application scope ready"
			case "runtime-broker":
				if check.Detail == "runtime ready; broker build commit matches the CLI" {
					return "mTLS readiness verified"
				}
				return check.Detail
			case "managed-exposure":
				return "configured endpoint(s) ready"
			}
		}
		return check.Detail
	}

	switch {
	case check.Name == "secrets":
		return "OpenBao application scope unavailable"
	case check.Name == "runtime-broker":
		return "runtime broker is not ready"
	case check.Name == "workload" && strings.Contains(strings.ToLower(check.Detail), "openbao"):
		return "required secrets unavailable because OpenBao is not running"
	case strings.HasPrefix(check.Name, "workload/") && check.State == "unverified":
		return "workload is running; readiness has no positive verification signal"
	case strings.HasPrefix(check.Name, "workload/"):
		return "workload service is not ready"
	case check.Name == "logs":
		return "log ingestion is not ready"
	case check.Name == "telemetry/otlp":
		return "telemetry endpoint is not ready"
	case check.Name == "object-storage":
		return "object storage is not ready"
	default:
		return check.Detail
	}
}

func appStatusCommand(store application.Store) *cli.Command {
	return &cli.Command{
		Name:    "status",
		Summary: "Show application runtime, readiness and version status",
		Usage:   "baha app status [NAME] [-c COMPONENT[,COMPONENT]] [-o json|--output json]",
		Long:    "Reports materialized backend state, repository workload state, protocol-level readiness and the unified version section (wanted/applied/observed reference dimensions plus component rows with their source-model provenance). Human and structured output are rendered from the same secret-safe readiness result. An unknown -c component fails closed.",
		Run: func(ctx context.Context, args []string, out, errOut io.Writer) error {
			selected, filtered, err := parseComponentSelectorArgs(args, "status")
			if err != nil {
				return err
			}
			filtered, format, err := parseReadOutputArgs(filtered, "app status")
			if err != nil {
				return err
			}
			result, err := collectApplicationStatusResult(ctx, store, filtered)
			if err != nil {
				return err
			}
			if err := applyStatusComponentSelector(&result, selected); err != nil {
				return err
			}
			if format == outputJSON {
				if err := writeJSON(out, result); err != nil {
					return err
				}
			} else {
				renderApplicationStatusWithExtra(ctx, out, errOut, result.StatusResult, func(term *cli.Terminal) {
					renderStatusVersions(out, result)
					term.Section("Access")
					term.Info("operator mode", result.OperatorAuth.Mode)
					term.Info("operator status", result.OperatorAuth.Status)
					term.Info("operator session", result.OperatorAuth.Session)
					if result.OperatorAuth.Provider != "" {
						term.Info("operator provider", result.OperatorAuth.Provider)
					}
					if result.OperatorAuth.Principal != "" {
						term.Info("operator principal", result.OperatorAuth.Principal)
					}
					if len(result.ManagementUI) > 0 {
						term.Section("Management UIs")
						for _, surface := range result.ManagementUI {
							term.Info(surface.Service, surface.URL+" · "+string(surface.Purpose)+" · "+surface.Authentication)
						}
					}
				})
			}
			return applicationStatusCommandError(result.StatusResult)
		},
	}
}

func applicationStatusCommandError(result application.StatusResult) error {
	if result.State == "stopped" || result.State == "not_applied" {
		return nil
	}
	if !result.Ready && applicationStatusHasFailures(result) {
		return cli.Presented(errors.New("application is not ready"))
	}
	return nil
}

func applicationStatusHasFailures(result application.StatusResult) bool {
	result.Checks = slices.DeleteFunc(slices.Clone(result.Checks), isAdvisoryPersesAlertEvaluator)
	return result.HasFailures()
}

// renderStatusVersions emits the unified version section of the human status
// view (card 0428-062). A deployment without any recorded reference dimension
// renders one compact UNCLEAR line instead of an empty table.
func renderStatusVersions(out io.Writer, result applicationStatusResult) {
	if result.Versions.Stages.Wanted == nil && result.Versions.Stages.Applied == nil && result.Versions.Stages.Observed == nil && len(result.Versions.Components) == 0 {
		return
	}
	if result.State == "not_applied" {
		return
	}
	if !result.Versions.Stages.AnyRecorded() && len(result.Versions.Components) == 0 {
		fmt.Fprintln(out, "\nVersions: UNCLEAR (no reference dimension recorded yet)")
		for _, warning := range result.VersionWarnings {
			fmt.Fprintf(out, "[WARN] %s\n", warning)
		}
		return
	}
	renderVersionsSection(out, result.Versions, result.VersionWarnings)
}

// applyStatusComponentSelector filters the unified component rows inside the
// status result by -c selections shared across status/version/versions. An
// unknown selection fails closed.
func applyStatusComponentSelector(result *applicationStatusResult, selected []string) error {
	if len(selected) == 0 {
		return nil
	}
	if err := requireKnownComponentSelections(selected, result.Versions.Components, "status"); err != nil {
		return err
	}
	result.Versions.Components = filterComponentRows(result.Versions.Components, selected)
	return nil
}

func appDoctorCommand(store application.Store) *cli.Command {
	return &cli.Command{
		Name:    "doctor",
		Summary: "Diagnose an application's runtime",
		Usage:   "baha app doctor [NAME] [-o json|--output json]",
		Long:    "Checks desired state, local runtime files, runtime configuration, backend service state, repository workload state, authenticated protocol readiness, managed OpenBao secret scope health, per-application mTLS broker readiness and required-secret presence/usability. Without NAME it resolves the nearest repository baseharbor.yaml.",
		Run: func(ctx context.Context, args []string, out, errOut io.Writer) error {
			filtered, format, err := parseReadOutputArgs(args, "app doctor")
			if err != nil {
				return err
			}
			if target, targetErr := effectiveTarget(ctx); targetErr != nil {
				return targetErr
			} else if target.AccessProvider != "" && target.AccessProvider != "local" {
				nameArgs, environment, splitErr := extractApplicationEnvironment(filtered, "doctor")
				if splitErr != nil {
					return splitErr
				}
				if len(nameArgs) == 0 {
					if name, repositoryEnvironment, ok := currentRepositoryApplicationSelector(); ok {
						nameArgs = []string{name}
						if environment == "" {
							environment = repositoryEnvironment
						}
					}
				}
				if len(nameArgs) == 0 {
					return usageError("remote app doctor needs an application name", "Pass NAME or run inside a repository with baseharbor.yaml.")
				}
				if len(nameArgs) == 1 {
					if environment == "" {
						environment = "dev"
					}
					result, readErr := remoteMachineRead(ctx, target, "doctor", nameArgs[0], environment, nil)
					if readErr != nil {
						return readErr
					}
					var doctor applicationDoctorResult
					if err := json.Unmarshal(result, &doctor); err != nil || doctor.ContractVersion != machine.ContractVersion ||
						doctor.Target != target.Name || doctor.Application != nameArgs[0] || doctor.Environment != environment {
						return errors.New("remote Core application doctor does not match the selected application")
					}
					if format == outputJSON {
						if err := writeJSON(out, doctor); err != nil {
							return err
						}
					} else {
						renderApplicationDoctor(ctx, out, errOut, application.Manifest{Name: doctor.Application, Environment: doctor.Environment}, doctor.Checks, repositoryWorkloadStatus{}, nil,
							application.WorkloadSecurityReport{}, doctor.Healthy, doctor.ServiceTLS, nil, nil, nil)
					}
					if !doctor.Healthy {
						return cli.Presented(errors.New("application doctor found one or more failures"))
					}
					return nil
				}
			}
			resolved, resolveErr := resolveApplication(ctx, store, filtered, "doctor")
			if resolveErr != nil {
				return resolveErr
			}
			if isRemoteApplication(resolved) {
				result, readErr := remoteMachineRead(ctx, resolved.Target, "doctor", resolved.Manifest.Name, resolved.Manifest.Environment, nil)
				if readErr != nil {
					return readErr
				}
				var doctor applicationDoctorResult
				if err := json.Unmarshal(result, &doctor); err != nil || doctor.ContractVersion != machine.ContractVersion ||
					doctor.Target != resolved.Target.Name || doctor.Application != resolved.Manifest.Name || doctor.Environment != resolved.Manifest.Environment {
					return errors.New("remote Core application doctor does not match the selected application")
				}
				if format == outputJSON {
					if err := writeJSON(out, doctor); err != nil {
						return err
					}
				} else {
					renderApplicationDoctor(ctx, out, errOut, resolved.Manifest, doctor.Checks, repositoryWorkloadStatus{}, nil,
						application.WorkloadSecurityReport{}, doctor.Healthy, doctor.ServiceTLS, nil, nil, nil)
				}
				if !doctor.Healthy {
					return cli.Presented(errors.New("application doctor found one or more failures"))
				}
				return nil
			}
			result, err := collectApplicationDoctor(ctx, store, filtered)
			if err != nil {
				return err
			}
			if format == outputJSON {
				if err := writeJSON(out, result); err != nil {
					return err
				}
			} else {
				renderCollectedApplicationDoctor(ctx, out, errOut, result)
			}
			if result.State == "not_applied" {
				return nil
			}
			if !result.Healthy {
				return cli.Presented(errors.New("application doctor found one or more failures"))
			}
			return nil
		},
	}
}

func renderCollectedApplicationDoctor(ctx context.Context, out, errOut io.Writer, result applicationDoctorResult) {
	renderDockerEngine(out, result.DockerEngine)
	if result.State == "not_applied" {
		term := cli.NewTerminal(ctx, out, errOut)
		term.Header(result.Application, result.Environment)
		term.Section("Application")
		term.Result("NOT APPLIED", "application", "no BaseHarbor-managed application runtime state exists")
		fmt.Fprintln(out, "\nNext:")
		fmt.Fprintln(out, "  baha app up")
		fmt.Fprintln(out, "  baha app up")
		fmt.Fprintln(out, "\nNOT APPLIED")
		return
	}
	renderApplicationDoctor(
		ctx,
		out,
		errOut,
		result.manifest,
		result.Checks,
		result.workloadStatus,
		result.requiredSecretStatuses,
		result.workloadSecurity,
		result.Healthy,
		result.ServiceTLS,
		result.serviceTLSErr,
		result.tlsStatus,
		result.tlsErr,
	)
}

func renderApplicationDoctor(
	ctx context.Context,
	out io.Writer,
	errOut io.Writer,
	m application.Manifest,
	results []preflight.Result,
	workload repositoryWorkloadStatus,
	requiredSecrets []openbao.RequiredSecretStatus,
	workloadSecurity application.WorkloadSecurityReport,
	healthy bool,
	serviceTLS []application.BackendTLSLifecycleObservation,
	serviceTLSErr error,
	tlsStatus *applicationTLSStatus,
	tlsErr error,
) {
	term := cli.NewTerminal(ctx, out, errOut)
	term.Header(m.Name, m.Environment)

	sections := map[string][]preflight.Result{}
	order := []string{"Core", "Services", "Workload", "Observability", "Exposure"}
	for _, result := range results {
		section := applicationDoctorSection(result.Name)
		sections[section] = append(sections[section], result)
	}
	for _, section := range order {
		items := sections[section]
		if len(items) == 0 {
			continue
		}
		term.Section(section)
		for _, result := range items {
			state := "OK"
			if !result.OK {
				state = "FAILED"
			}
			detail := ""
			if !result.OK || term.Verbose() || strings.HasSuffix(result.Name, "-topology") ||
				(result.Name == "application runtime broker" && result.Detail != "runtime ready; broker build commit matches the CLI") {
				detail = doctorHumanDetail(term, result)
			}
			term.Result(state, result.Name, detail)
		}
	}

	if workload.Found && len(workload.Services) > 0 {
		term.Section("Workload services")
		for _, service := range workload.Services {
			state := "READY"
			if service.Readiness == "unverified" {
				state = "UNVERIFIED"
			} else if !service.Ready {
				state = "FAILED"
			}
			term.Result(state, service.Service, formatWorkloadServiceStatus(service))
		}
	}

	if len(requiredSecrets) > 0 {
		term.Section("Required secrets")
		for _, status := range requiredSecrets {
			state := "READY"
			detail := "present and usable"
			if !status.Present || !status.Usable {
				state = "MISSING"
				detail = "missing or unusable"
			} else if status.Generated {
				detail = "present and usable · managed generation enabled"
			}
			term.Result(state, status.Name, detail)
		}
	}

	if term.Verbose() {
		printWorkloadSecurityFindings(out, workloadSecurity)
	}
	if serviceTLSErr != nil {
		term.Section("Service TLS")
		term.Result("FAILED", "lifecycle", serviceTLSErr.Error())
	} else {
		renderServiceTLSLifecycle(term, serviceTLS)
	}
	if tlsStatus != nil || tlsErr != nil {
		term.Section("TLS")
		if tlsErr != nil {
			term.Result("FAILED", "certificate", conciseTLSStatusError(tlsErr))
		} else {
			renderApplicationTLSStatus(term, *tlsStatus)
		}
	}

	if healthy && serviceTLSErr == nil && tlsErr == nil {
		if workload.RunningUnverified() {
			fmt.Fprintln(out, "\nRUNNING")
			fmt.Fprintln(out, "Readiness: UNVERIFIED")
			return
		}
		fmt.Fprintln(out, "\nREADY")
		return
	}
	fmt.Fprintln(out, "\nNext:")
	fmt.Fprintln(out, "  baha app status --verbose")
	fmt.Fprintln(out, "  baha app doctor --verbose")
	fmt.Fprintln(out, "  baha app doctor --fix")
	fmt.Fprintln(out, "\nDEGRADED · one or more checks require attention")
}

func doctorHumanDetail(term *cli.Terminal, result preflight.Result) string {
	return doctorHumanDetailValue(result, term.Verbose())
}

func doctorHumanDetailValue(result preflight.Result, verbose bool) string {
	if verbose || result.OK {
		return result.Detail
	}
	lowerName := strings.ToLower(result.Name)
	lowerDetail := strings.ToLower(result.Detail)
	switch {
	case strings.Contains(lowerName, "managed runtime definition"):
		return "runtime definition differs from BaseHarbor-managed state"
	case strings.Contains(lowerName, "openbao application scope"):
		return "OpenBao application scope unavailable"
	case strings.Contains(lowerName, "application runtime broker"):
		return "runtime broker is not ready"
	case strings.Contains(lowerName, "required application secrets"):
		return "required secrets could not be verified because OpenBao is unavailable"
	case strings.Contains(lowerName, "workload security") && strings.Contains(lowerDetail, "required variable"):
		if strings.Contains(lowerDetail, "secret_key") {
			return "workload requires a BaseHarbor/OpenBao managed secret before security preflight can complete"
		}
		return "workload requires a missing environment value before security preflight can complete"
	case strings.Contains(lowerName, "repository workload") && strings.Contains(lowerDetail, "openbao"):
		return "workload cannot resolve required secrets because OpenBao is unavailable"
	default:
		return result.Detail
	}
}

func applicationDoctorSection(name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.Contains(lower, "postgres"),
		strings.Contains(lower, "valkey"),
		strings.Contains(lower, "openbao"),
		strings.Contains(lower, "secret"),
		strings.Contains(lower, "broker"),
		strings.Contains(lower, "object-storage"),
		strings.Contains(lower, "running services"):
		return "Services"
	case strings.Contains(lower, "workload"):
		return "Workload"
	case strings.Contains(lower, "log"),
		strings.Contains(lower, "telemetry"),
		strings.Contains(lower, "otlp"),
		strings.Contains(lower, "metric"),
		strings.Contains(lower, "trace"):
		return "Observability"
	case strings.Contains(lower, "exposure"),
		strings.Contains(lower, "http"),
		strings.Contains(lower, "tls"):
		return "Exposure"
	default:
		return "Core"
	}
}

func ownerOnly(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s is accessible by group or others (%o)", path, info.Mode().Perm())
	}
	return nil
}

func containsString(values []string, wanted string) bool {
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == wanted || strings.HasPrefix(value, wanted+"-") {
			return true
		}
	}
	return false
}

func applicationComponentsStopped(managedRunning, workloadRunning []string, workloadFound, brokerRunning, exposureRunning bool) bool {
	if len(managedRunning) != 0 || brokerRunning || exposureRunning {
		return false
	}
	if workloadFound && len(workloadRunning) != 0 {
		return false
	}
	return true
}
