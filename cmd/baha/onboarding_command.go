package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/onboardingwizard"
)

func platformRemoteConnectCommand() *cli.Command {
	return &cli.Command{
		Name:    "connect",
		Summary: "Connect a workstation to a remote Core",
		Usage:   "baha platform remote connect [PRIVATE_FILE [--target-name NAME] [--trust-host-ca|--skip-host-trust] [--configure-hosts|--skip-hosts]]",
		Long:    "Redeem a private one-use invitation, or open the guided connection workflow without a file. With --target NAME, verify and attach the selected configured Core.",
		Run:     runPlatformRemoteConnect,
	}
}

func runPlatformRemoteConnect(ctx context.Context, args []string, out, errOut io.Writer) error {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return runOnboardImport(ctx, args, out)
	}
	filtered, format, err := parseReadOutputArgs(args, "platform remote connect")
	if err != nil {
		return err
	}
	target := targetOverrideFromContext(ctx)
	forced := target != ""
	for i := 0; i < len(filtered); i++ {
		if filtered[i] == "--target" {
			if i+1 >= len(filtered) {
				return usageError("--target requires a value", "Run baha platform remote connect --target NAME.")
			}
			target = strings.TrimSpace(filtered[i+1])
			forced = true
			i++
			continue
		}
		if strings.HasPrefix(filtered[i], "-") {
			return unknownOptionUsage("baha platform remote connect", filtered[i], "--target", "--json")
		}
		return usageError("baha platform remote connect accepts at most one --target", "Run 'baha platform remote connect --help'.")
	}
	if noInput(ctx) {
		if target == "" {
			return usageError("platform remote connect requires --target or a private invitation in non-interactive mode", "Run baha platform remote connect --target NAME, or run it in a terminal for the guided path.")
		}
		if trustedLocalConnection(ctx, target) {
			// A repeat operation with valid reusable access continues
			// silently and persists nothing again.
			return finishOnboardOutput(out, format, onboardingwizard.Decision{Mode: onboardingwizard.ModeAttach, Target: target})
		}
		if err := registerOnboardingConnection(ctx, target); err != nil {
			return err
		}
		return finishOnboardOutput(out, format, onboardingwizard.Decision{Mode: onboardingwizard.ModeAttach, Target: target})
	}
	// An explicit --target is an intentional machine-style attach: the
	// wizard preselects the Target and the command executes the verified
	// effect path directly (verify-then-persist). A repeat with valid
	// reusable access persists nothing again. The human guided flow runs
	// only without an explicit Target.
	if forced {
		if trustedLocalConnection(ctx, target) {
			return finishOnboardOutput(out, format, onboardingwizard.Decision{Mode: onboardingwizard.ModeAttach, Target: target})
		}
		if err := registerOnboardingConnection(ctx, target); err != nil {
			return err
		}
		return finishOnboardOutput(out, format, onboardingwizard.Decision{Mode: onboardingwizard.ModeAttach, Target: target})
	}
	decision, err := onboardingwizard.Run(ctx, onboardingwizard.Input{
		In:       onboardingInput,
		Out:      out,
		Discover: onboardingAdapters.Discover,
	})
	if err != nil {
		if errors.Is(err, onboardingwizard.ErrCancel) {
			fmt.Fprintln(out, "Cancelled. No changes were made.")
			return nil
		}
		return err
	}
	if err := commitOnboardingDecision(ctx, decision, out); err != nil {
		return err
	}
	return finishOnboardOutput(out, format, decision)
}

func finishOnboardOutput(out io.Writer, format cliOutputFormat, decision onboardingwizard.Decision) error {
	if format != outputJSON {
		return nil
	}
	return writeJSON(out, map[string]any{
		"contract_version": machine.ContractVersion,
		"mode":             string(decision.Mode),
		"target":           decision.Target,
		"app":              string(decision.App),
		"persistence":      string(decision.Persistence),
	})
}

func runOnboardInitialTenant(ctx context.Context, args []string, out, errOut io.Writer) error {
	args, caFile, authCodeFile, noBrowser, err := parseLoginTrustArgs(args)
	if err != nil {
		return err
	}
	environment := "dev"
	slug, name := "baseharbor", "BaseHarbor"
	advanced := false
	configureManaged := false
	for i := 0; i < len(args); i++ {
		if args[i] == "--configure-managed-keycloak" {
			configureManaged = true
			continue
		}
		if i+1 >= len(args) {
			return usageError(args[i]+" requires a value", "Use --environment, --tenant-slug or --tenant-name with a value.")
		}
		flag, value := args[i], strings.TrimSpace(args[i+1])
		i++
		switch flag {
		case "-e", "--environment":
			environment = value
		case "--tenant-slug":
			slug, advanced = value, true
		case "--tenant-name":
			name, advanced = value, true
		default:
			return unknownOptionUsage("baha access tenant init", flag, "-e", "--environment", "--tenant-slug", "--tenant-name", "--configure-managed-keycloak")
		}
	}
	if strings.TrimSpace(environment) == "" {
		return usageError("operator environment cannot be empty", "Select the existing authentication environment.")
	}
	// A normal interactive installation asks only one decision; advanced
	// settings remain optional. The user must still complete a real OIDC login.
	if !advanced && !configureManaged && !noInput(ctx) && readerIsTerminal(onboardingInput) {
		reader := bufio.NewReader(onboardingInput)
		fmt.Fprintln(out, "Initial Core operator and tenant setup:")
		fmt.Fprintln(out, "  1. Recommended: managed Keycloak, tenant baseharbor")
		fmt.Fprintln(out, "  2. Customize: choose tenant name and slug (OIDC provider follows)")
		selection, err := promptLine(reader, out, "Selection", "1")
		if err != nil {
			return err
		}
		switch selection {
		case "1", "":
		case "2":
			slug, err = promptLine(reader, out, "Tenant slug", "baseharbor")
			if err != nil {
				return err
			}
			name, err = promptLine(reader, out, "Tenant name", "BaseHarbor")
			if err != nil {
				return err
			}
		default:
			return usageError("unsupported initial tenant setup choice", "Choose 1 or 2.")
		}
	}
	loginArgs := []string{"-e", environment, "--init-tenant", "--tenant-slug", slug, "--tenant-name", name}
	if caFile != "" {
		loginArgs = append(loginArgs, "--ca", caFile)
	}
	if authCodeFile != "" {
		loginArgs = append(loginArgs, "--auth-code-file", authCodeFile)
	}
	if noBrowser {
		loginArgs = append(loginArgs, "--no-browser")
	}
	return operatorLogin(true, configureManaged).Run(ctx, loginArgs, out, errOut)
}
