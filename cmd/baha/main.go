package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/development"
	"github.com/mcpdev80/baseharbor/internal/localhosts"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
	"github.com/mcpdev80/baseharbor/internal/orgconfig"
	"github.com/mcpdev80/baseharbor/internal/shared"
)

var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--baseharbor-hosts-write" {
		var change localhosts.Change
		decoder := json.NewDecoder(io.LimitReader(os.Stdin, 1024*1024))
		decoder.DisallowUnknownFields()
		err := decoder.Decode(&change)
		if err == nil && decoder.Decode(new(any)) != io.EOF {
			err = errors.New("invalid hosts writer request")
		}
		if err == nil {
			err = localhosts.ApplySystem(change)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	signal.Ignore(syscall.SIGPIPE)
	ctx, stop := interruptibleProcessContext()
	defer stop()

	if os.Getenv("BASEHARBOR_RUNTIME_IMAGE") == "" {
		_ = os.Setenv("BASEHARBOR_RUNTIME_IMAGE", defaultRuntimeImage(version))
	}

	shared.SetWriterRelease(version)
	err := runWithIO(ctx, os.Args[1:], os.Stdout, os.Stderr)
	if err == nil {
		return
	}
	if errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, "Interrupted.")
		os.Exit(cli.ResolveProcessExitCode(err))
	}
	if requestsJSONOutput(os.Args[1:]) && !cli.IsPresented(err) {
		_ = writeJSON(os.Stderr, machine.ResultError(classifyMachineCLIError(err)))
		os.Exit(cli.ResolveProcessExitCode(err))
	}
	formatCLIErrorVerbose(os.Stderr, err, hasVerboseArgument(os.Args[1:]))
	os.Exit(cli.ResolveProcessExitCode(err))
}

// interruptibleProcessContext cancels the command on the first registered
// signal. If the command returns from that cancellation, main maps
// context.Canceled through cli.ResolveProcessExitCode to 130. If the command
// does not return before the grace timer or another signal arrives, the handler
// uses cli.ResolveSignalExitCode for that escalation path.
func interruptibleProcessContext() (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	signals := make(chan os.Signal, 2)
	done := make(chan struct{})
	var stopOnce sync.Once
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)

	go func() {
		seen := false
		for sig := range signals {
			exitCode := cli.ResolveSignalExitCode(sig)
			if !seen {
				seen = true
				cancel()
				go func(code int) {
					timer := time.NewTimer(2 * time.Second)
					defer timer.Stop()
					select {
					case <-done:
						return
					case <-timer.C:
						os.Exit(code)
					}
				}(exitCode)
				continue
			}
			signal.Stop(signals)
			os.Exit(exitCode)
		}
	}()

	stop := func() {
		stopOnce.Do(func() {
			signal.Stop(signals)
			cancel()
			close(done)
		})
	}
	return ctx, stop
}

func defaultRuntimeImage(buildVersion string) string {
	versionTag := strings.TrimPrefix(strings.TrimSpace(buildVersion), "v")
	if versionTag != "" && (!runtimeImageTag.MatchString(versionTag) || unstampedRuntimeDevelopment.MatchString(versionTag)) {
		return ""
	}
	if versionTag == "" || versionTag == "dev" || strings.HasPrefix(versionTag, "dev-") || strings.Contains(versionTag, "dirty") {
		versionTag = "edge"
	}
	return "ghcr.io/mcpdev80/baseharbor-runtime:" + versionTag
}

var runtimeImageTag = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)

var unstampedRuntimeDevelopment = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:\.[0-9]+)?-(?:dev|hf[0-9]+)$`)

func run(args []string) error {
	return runWithIO(context.Background(), args, os.Stdout, os.Stderr)
}

func runWithIO(ctx context.Context, args []string, out, errOut io.Writer) error {
	_ = includeInstalledORASOnPath()
	filtered, opts, target, err := extractGlobalOutputOptions(args)
	if err != nil {
		return err
	}

	ctx = withTargetOverride(ctx, target)
	ctx = cli.WithOutputOptions(ctx, opts)
	ctx = operatorauth.WithEnforcementIfAbsent(ctx)
	membershipProvider := newCLIOperatorMembershipProvider()
	defer membershipProvider.Close()
	ctx = operatorauth.WithMembershipProviderIfAbsent(ctx, membershipProvider)
	root := rootCommand()
	operationArgs := legacyCLIArguments(root, filtered)
	ctx = withCIIntegrationOperator(ctx, operationArgs)
	ctx = operatorauth.WithInteractive(ctx, os.Stdin, out, errOut)
	ctx = localCLIProviderConsentContext(ctx, operationArgs)
	ctx = withLocalInvocation(ctx, "cli")
	if operation := cliLocalWorkloadOperation(operationArgs); operation != "" {
		ctx = localWorkloadScope(ctx, operation)
	}
	return root.Execute(ctx, filtered, out, errOut)
}

func cliLocalWorkloadOperation(args []string) string {
	if len(args) > 1 && args[0] == "app" {
		return applicationBoundaryOperation(args[1])
	}
	// The root `plan` command is a read-only shorthand for `app plan`, and its
	// authorization path must receive the same local-runtime scope.
	if len(args) > 0 && args[0] == "plan" {
		return "plan"
	}
	// The root `up` command is a deployment apply and must use the same
	// invocation-local runtime grant as `app apply`.
	if len(args) > 0 && args[0] == "up" {
		return "apply"
	}
	// The root quick `init` authors portable source exactly like `baha app
	// init --quick` (both persist the adoption through
	// persistRepositoryApplication, machine operation app.adopt), so the
	// invocation must carry the same local-workload scope; without it an
	// isolated local Target is denied and asked for an OIDC operator. The
	// interactive wizard form keeps its own operator-auth path untouched.
	if len(args) > 0 && args[0] == "init" && (len(args) == 1 || quickAdoptionOnlyArguments(args[1:])) {
		return "app.adopt"
	}
	return ""
}

func extractGlobalOutputOptions(args []string) ([]string, cli.OutputOptions, string, error) {
	opts := cli.OutputOptions{}
	filtered := make([]string, 0, len(args))
	target := ""
	passthrough := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if passthrough {
			filtered = append(filtered, arg)
			continue
		}
		if arg == "--" {
			passthrough = true
			filtered = append(filtered, arg)
			continue
		}
		switch arg {
		case "-q", "--quiet":
			opts.Quiet = true
		case "-v", "--verbose":
			opts.Verbose = true
		case "--no-color":
			opts.NoColor = true
		case "--plain":
			opts.Plain = true
		case "--no-input":
			opts.NonInteractive = true
		case "-t", "--target":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return nil, opts, target, usageError("--target requires NAME", "Example: baha --target docker-dev app status")
			}
			i++
			target = strings.TrimSpace(args[i])
		default:
			if strings.HasPrefix(arg, "--target=") {
				target = strings.TrimSpace(strings.TrimPrefix(arg, "--target="))
				if target == "" {
					return nil, opts, target, usageError("--target requires NAME", "Example: baha --target=docker-dev app status")
				}
				continue
			}
			filtered = append(filtered, arg)
		}
	}
	if opts.Quiet && opts.Verbose {
		return nil, opts, target, usageError("--quiet and --verbose cannot be used together", "Choose concise output or diagnostic output, not both.")
	}
	if value := strings.TrimSpace(os.Getenv("BASEHARBOR_REDUCED_MOTION")); value != "" && value != "0" && !strings.EqualFold(value, "false") {
		opts.ReducedMotion = true
	}
	return filtered, opts, target, nil
}

func formatCLIError(w io.Writer, err error) {
	formatCLIErrorVerbose(w, err, false)
}

func formatCLIErrorVerbose(w io.Writer, err error, verbose bool) {
	if errors.Is(err, syscall.EPIPE) {
		return
	}
	if cli.IsPresented(err) {
		return
	}
	if errors.Is(err, operatorauth.ErrConfigurationRequired) || errors.Is(err, operatorauth.ErrAuthenticationRequired) {
		err = classifyMachineCLIError(err)
	}
	var operational *machine.Error
	if errors.As(err, &operational) {
		fmt.Fprintln(w, "Error")
		fmt.Fprintf(w, "  %s\n", operational.Message)
		if operational.Resource != "" {
			fmt.Fprintln(w, "\nAffected")
			fmt.Fprintf(w, "  %s\n", operational.Resource)
		}
		if operational.Remediation != "" {
			fmt.Fprintln(w, "\nResolution")
			fmt.Fprintf(w, "  %s\n", operational.Remediation)
		}
		if strings.TrimSpace(operational.Next) != "" {
			fmt.Fprintln(w, "\nWhat to do")
			fmt.Fprintf(w, "  %s\n", operational.Next)
		}
		if verbose && operational.Cause != nil {
			fmt.Fprintln(w, "\nDetails")
			fmt.Fprintf(w, "  %v\n", operational.Cause)
		}
		return
	}
	fmt.Fprintf(w, "Error: %v\n", err)
	var usage *cli.UsageError
	if errors.As(err, &usage) {
		if strings.TrimSpace(usage.Hint) != "" {
			fmt.Fprintln(w, "\nNext:")
			fmt.Fprintf(w, "  %s\n", strings.TrimSpace(usage.Hint))
		}
		return
	}

	var actionable interface{ NextAction() string }
	if errors.As(err, &actionable) && actionable.NextAction() != "" {
		fmt.Fprintln(w, "\nNext:")
		fmt.Fprintf(w, "  %s\n", actionable.NextAction())
	}

}

func hasVerboseArgument(args []string) bool {
	for _, arg := range args {
		if arg == "-v" || arg == "--verbose" {
			return true
		}
	}
	return false
}

func classifyMachineCLIError(err error) error {
	if err == nil {
		return nil
	}
	var usage *cli.UsageError
	if errors.As(err, &usage) {
		return machine.Wrap(machine.ErrorValidationFailed, err, usage.Hint, false)
	}
	if errors.Is(err, development.ErrWorkspaceModelMissing) {
		return &machine.Error{
			Code:        machine.ErrorSourceMissing,
			CauseCode:   "workspace_not_initialized",
			Message:     "No workspace source model is configured for this application.",
			Remediation: string(machine.RemediationRequiresDeveloperInput),
			Next:        "Run 'baha app source init --source ID=REPOSITORY --component NAME=ID' and retry.",
			Cause:       err,
		}
	}
	if errors.Is(err, development.ErrWorkspaceSourceMissing) {
		return &machine.Error{
			Code:        machine.ErrorSourceMissing,
			CauseCode:   "workspace_source_missing",
			Message:     err.Error(),
			Remediation: string(machine.RemediationRequiresDeveloperInput),
			Next:        "Run 'baha app source map SOURCE PATH' and retry. BaseHarbor will not clone or mutate Git state in v0.4.18.",
			Cause:       err,
		}
	}
	if errors.Is(err, application.ErrRepositoryManifestNotFound) {
		return &machine.Error{
			Code:      machine.ErrorSourceMissing,
			CauseCode: "repository_manifest_not_found",
			Message:   err.Error(),
			Next:      "Run the workspace operation inside a repository containing baseharbor.yaml, or pass an explicit manifest path.",
			Cause:     err,
		}
	}
	if errors.Is(err, orgconfig.ErrNotConfigured) {
		return &machine.Error{
			Code:      machine.ErrorValidationFailed,
			CauseCode: "organization_not_configured",
			Message:   err.Error(),
			Next:      "Run 'baha platform organization set' and retry.",
			Cause:     err,
		}
	}
	if errors.Is(err, orgconfig.ErrUnsupportedSource) {
		return &machine.Error{
			Code:      machine.ErrorUnsupported,
			CauseCode: "organization_source_unsupported",
			Message:   err.Error(),
			Next:      "Use one of the supported organization source kinds: oci, git, local or system.",
			Cause:     err,
		}
	}
	// The public-default policy sentinel is deliberately wrapped together with
	// ErrSourceUnavailable by orgconfig. Resolve that specific policy first so
	// the broader outage arm below cannot turn a configuration denial into a
	// retryable provider failure. The central registry owns its canonical
	// policy code and remediation.
	if errors.Is(err, orgconfig.ErrOrgSourceRegistryDefault) {
		return machine.Classify(err)
	}
	if errors.Is(err, orgconfig.ErrSourceUnavailable) {
		return &machine.Error{
			Code:      machine.ErrorProviderUnavailable,
			CauseCode: "organization_source_unavailable",
			Message:   err.Error(),
			Retryable: true,
			Next:      "Verify the configured organization source and network/runtime access, then retry.",
			Cause:     err,
		}
	}
	// The edit/machine adapters classify internally (conflict/cancel/denied/
	// unsupported/partial) as private appMachineError values. Route every origin
	// through the shared typed machine error owner so the public CLI/JSON/MCP
	// boundary surfaces a concrete Code, CauseCode and remediation instead of
	// the internal_error fallthrough. No guard is weakened: each origin keeps its
	// fail-closed semantics.
	var machineErr *appMachineError
	if errors.As(err, &machineErr) {
		return classifyAppMachineError(machineErr)
	}
	// The machine-command surface authenticates through the operatorauth
	// session/authorization boundary (LoadSession, AuthorizeMachineOperation);
	// their sentinel denials reach the CLI JSON surface only from these
	// classified entry points. The registry in error_surface.go already maps
	// them; error_surface_sentinel_test.go proves that reachability set.
	classified := machine.Classify(err)
	if classified.Code == machine.ErrorAuthenticationFailed && classified.CauseCode != "operator_oidc_configuration_required" && errors.Is(err, operatorauth.ErrConfigurationRequired) {
		problem := *classified
		problem.CauseCode = "operator_oidc_configuration_required"
		problem.Next = "On a ready local Core without a tenant, run 'baha access tenant init -e ENV'. " + problem.Next
		return &problem
	}
	if classified.Code == machine.ErrorAuthenticationFailed && classified.CauseCode == "" && errors.Is(err, operatorauth.ErrAuthenticationRequired) {
		classified.CauseCode = "operator_authentication_required"
	}
	// Canonicalize operator-auth denials at the CLI/JSON/MCP boundary. Keeping
	// this here preserves transport-specific guidance on machine HTTP routes.
	if classified != nil && classified.Code == machine.ErrorAuthenticationFailed &&
		classified.CauseCode == "operator_authentication_required" {
		classified.Next = machine.CanonicalAuthenticationNext()
	}
	return classified
}
