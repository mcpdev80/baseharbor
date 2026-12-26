package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/health"
	"github.com/mcpdev80/baseharbor/internal/hosttrust"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

type doctorRepairClass string

const (
	doctorAutoFixable       doctorRepairClass = "auto-fixable"
	doctorNeedsConfirmation doctorRepairClass = "fixable with confirmation"
	doctorNeedsInput        doctorRepairClass = "requires developer input"
	doctorManualAction      doctorRepairClass = "manual/admin action required"
)

type doctorFinding struct {
	Check  health.Check
	Class  doctorRepairClass
	Action string
}

func doctorCommand(ctx context.Context, args []string, out, errOut io.Writer) error {
	filtered, format, err := parseReadOutputArgs(args, "doctor")
	if err != nil {
		return err
	}
	args = filtered
	fix := false
	approved := false
	for _, arg := range args {
		switch arg {
		case "--fix":
			fix = true
		case "--yes":
			approved = true
		default:
			return usageError("unknown argument "+arg, "Usage: baha platform local doctor [--fix --yes]")
		}
	}

	if approved && !fix {
		return usageError("--yes requires --fix", "Use baha platform local doctor --fix --yes to confirm reconvergence of existing Core components.")
	}
	if format == outputJSON && fix {
		return usageError("structured doctor output is read-only", "Use the platform.local.repair operation or the appropriate platform doctor command with --fix.")
	}
	target, err := effectiveTarget(ctx)
	if err != nil {
		return err
	}
	if remoteCoreTarget(target) {
		return remoteCoreDoctorCommand(ctx, target, format, fix, approved, out, errOut)
	}
	if !fix {
		if result, limited, err := inspectCoreBeforeOperatorSetup(ctx, target); err != nil || limited {
			if err != nil {
				return err
			}
			if format == outputJSON {
				if result.State != "not_deployed" {
					// A limited Doctor must not expose engine or provider diagnostics
					// once a Core exists. Report readiness only.
					return writeJSON(out, controlPlaneDoctorReport{Ready: result.Ready})
				}
				// On an empty host the acceptance workflow requires the full Doctor
				// check set ({'os', 'Docker engine', 'core-deployment'}) with every
				// check ready=true, but report.ready=false (Core not deployed yet).
				// The limited path only exposes "Core readiness", which fails the
				// workflow contract. Collect the full Doctor checks here and report
				// ready=false because the Core is not deployed.
				checks := collectControlPlaneDoctorChecks(ctx)
				report := controlPlaneDoctorReport{
					Ready:       false, // Core is not deployed on an empty host
					CoreVersion: version,
					CoreCommit:  commit,
					Checks:      make([]publicControlPlaneCheck, 0, len(checks)),
				}
				// Expose the selected rootless engine on the empty-host preflight too.
				// The acceptance workflow reads docker_engine before any Core is
				// installed; the full inspectControlPlaneDoctor path only runs once a
				// Core exists, so a not-deployed Doctor must still report the
				// verified selected engine here.
				report.DockerEngine, _ = inspectTargetDockerEngine(ctx, target)
				for _, check := range checks {
					report.Checks = append(report.Checks, publicControlPlaneCheck{
						Name:  check.Name,
						Ready: check.OK,
					})
				}
				return writeJSON(out, report)
			}
			fmt.Fprintf(out, "Local Core %s: %s\n", target.Name, result.State)
			if result.Ready {
				fmt.Fprintln(out, "Initialize the first tenant with 'baha access tenant init -e dev'.")
				return nil
			}
			if result.State == "not_deployed" {
				fmt.Fprintln(out, "Run 'baha platform local up' to install the local Core.")
				return nil
			}
			return cli.Presented(errors.New("local Core is not ready"))
		}
	}
	if format == outputJSON {
		if fix {
			return usageError("structured doctor output is read-only", "Use the platform.local.repair operation or the appropriate platform doctor command with --fix.")
		}
		result, err := inspectControlPlaneDoctor(ctx)
		if err != nil {
			return err
		}
		return writeJSON(out, result)
	}
	term := cli.NewTerminal(ctx, out, errOut)
	term.Header("Doctor", "")
	if err := authorizeCurrentMCPContext(ctx, "control-plane.doctor", "", "", ""); err != nil {
		return err
	}
	checks := collectControlPlaneDoctorChecks(ctx)
	ok := renderControlPlaneDoctor(term, checks)
	if ok {
		if controlPlaneNotDeployed(checks) {
			fmt.Fprintln(out, "\nNOT DEPLOYED")
		} else {
			fmt.Fprintln(out, "\nREADY")
		}
		return nil
	}

	findings := classifyDoctorFindings(checks)
	renderDoctorFindings(term, findings)
	if !fix {
		fmt.Fprintln(out, "\nNext:")
		if hasAutoFixableDoctorFinding(findings) {
			fmt.Fprintln(out, "  baha platform local doctor --fix")
		}
		fmt.Fprintln(out, "  baha platform local doctor --json")
		fmt.Fprintf(out, "\nDEGRADED · %d problem(s) require attention\n", len(findings))
		return cli.Presented(errors.New("one or more checks failed"))
	}

	if hasAutoFixableDoctorFinding(findings) {
		if !approved {
			if noInput(ctx) || !readerIsTerminal(os.Stdin) {
				return usageError("doctor --fix requires explicit consent before modifying the Core", "Review the findings and run baha platform local doctor --fix --yes. Only existing runtime components will be reconverged.")
			}
			approved, err = confirmDoctorRepair(os.Stdin, errOut)
			if err != nil {
				return err
			}
			if !approved {
				return usageError("Core repair cancelled; no changes made", "Review the Doctor findings or run 'baha platform local doctor --fix --yes' when ready.")
			}
		}
		term.Section("Repair")
		if err := repairExistingControlPlaneRuntime(ctx, out); err != nil {
			term.Result("FAILED", "repair", err.Error())
		} else {
			term.Result("UPDATED", "repair", "reconverged existing control-plane runtime")
		}
	}

	after := collectControlPlaneDoctorChecks(ctx)
	term.Section("After repair")
	afterOK := renderControlPlaneDoctor(term, after)
	if afterOK {
		fmt.Fprintln(out, "\nREADY")
		return nil
	}

	remaining := classifyDoctorFindings(after)
	renderDoctorFindings(term, remaining)
	fmt.Fprintln(out, "\nNext:")
	fmt.Fprintln(out, "  Resolve the remaining problems above.")
	fmt.Fprintln(out, "  baha platform local doctor --json")
	fmt.Fprintf(out, "\nDEGRADED · %d problem(s) still require attention\n", len(remaining))
	return cli.Presented(errors.New("one or more checks still require action"))
}

func remoteCoreDoctorCommand(ctx context.Context, target deployment.ResolvedTarget, format cliOutputFormat, fix, approved bool, out, errOut io.Writer) error {
	result, err := remoteControlPlaneDoctor(ctx, target)
	if err != nil {
		return err
	}
	if format == outputJSON {
		return writeJSON(out, result)
	}
	term := cli.NewTerminal(ctx, out, errOut)
	term.Header("Doctor", "")
	renderRemoteDoctorReport(term, result)
	if result.Ready {
		fmt.Fprintln(out, "\nREADY")
		return nil
	}
	if !fix {
		fmt.Fprintln(out, "\nNext:")
		if result.UpdateCommand != "" {
			fmt.Fprintf(out, "  %s\n", result.UpdateCommand)
		}
		fmt.Fprintln(out, "  baha platform remote doctor --fix")
		fmt.Fprintln(out, "  baha platform remote doctor --json")
		fmt.Fprintln(out, "\nDEGRADED · remote Core checks require attention")
		return cli.Presented(errors.New("one or more remote Core checks failed"))
	}
	if !approved {
		if noInput(ctx) || !readerIsTerminal(os.Stdin) {
			return usageError("remote Core repair requires explicit consent", "Review the remote doctor checks and run baha platform remote doctor --fix --yes to reconverge existing Core components.")
		}
		approved, err = confirmDoctorRepair(os.Stdin, errOut)
		if err != nil {
			return err
		}
		if !approved {
			return usageError("remote Core repair cancelled; no changes made", "Review the Doctor checks or run baha platform remote doctor --fix --yes when ready.")
		}
	}
	term.Section("Repair")
	if _, err := remoteControlPlaneRepair(ctx, target); err != nil {
		term.Result("FAILED", "repair", err.Error())
		return err
	}
	term.Result("UPDATED", "repair", "reconverged existing remote Core runtime")
	after, err := remoteControlPlaneDoctor(ctx, target)
	if err != nil {
		return err
	}
	term.Section("After repair")
	renderRemoteDoctorReport(term, after)
	if after.Ready {
		fmt.Fprintln(out, "\nREADY")
		return nil
	}
	fmt.Fprintln(out, "\nDEGRADED · remote Core checks still require attention")
	if after.UpdateCommand != "" {
		fmt.Fprintf(out, "Next: %s\n", after.UpdateCommand)
	}
	return cli.Presented(errors.New("one or more remote Core checks still fail"))
}

func renderRemoteDoctorReport(term *cli.Terminal, report controlPlaneDoctorReport) {
	term.Section("Remote Core")
	for _, check := range report.Checks {
		state := "OK"
		if !check.Ready {
			state = "FAILED"
		}
		term.Result(state, check.Name, check.Message)
	}
}

func appendControlPlaneAvailabilityDoctor(ctx context.Context, checks []health.Check) []health.Check {
	checks = appendHostTrustOwnershipDoctor(checks)
	report, err := collectControlPlaneAvailability(ctx, checks)
	if err != nil {
		return append(checks, health.Check{Name: "control-plane-ha", OK: false, Message: "real Core provider topology unavailable: " + err.Error()})
	}
	return append(checks, health.Check{
		Name:    "Core availability",
		OK:      report.Satisfied,
		Message: controlPlaneAvailabilitySummary(report.Detail(), report.Satisfied),
	})
}

func renderControlPlaneDoctor(term *cli.Terminal, checks []health.Check) bool {
	ok := true
	term.Section("Core")
	for _, check := range checks {
		state := "OK"
		if !check.OK {
			state = "FAILED"
			ok = false
		}
		detail := ""
		if !check.OK || term.Verbose() || check.Name == "Core availability" || check.Name == "Docker engine" {
			detail = check.Message
		}
		term.Result(state, check.Name, detail)
	}
	return ok
}

func classifyDoctorFindings(checks []health.Check) []doctorFinding {
	findings := make([]doctorFinding, 0)
	for _, check := range checks {
		if check.OK {
			continue
		}
		finding := doctorFinding{Check: check, Class: doctorManualAction, Action: "inspect the failed prerequisite and correct it manually"}
		switch check.Name {
		case "target-selection":
			finding.Class = doctorNeedsInput
			finding.Action = "run baha target list, then baha context use NAME"
		case "selected-runtime":
			finding.Action = "start or configure the selected runtime; rerun baha platform local doctor"
		case "target-access":
			finding.Class = doctorNeedsInput
			finding.Action = "reconnect the authenticated remote Target and rerun baha platform remote doctor"
		case "host-trust-ownership":
			finding.Class = doctorManualAction
			finding.Action = "inspect the host-trust ownership state; do not delete or overwrite unverified records. If ownership is valid, use 'baha system trust uninstall --yes' for explicit cleanup."
		case "container-runtime":
			finding.Action = "start or install Docker/Podman, then rerun 'baha platform local doctor'"
		case "compose":
			finding.Action = "enable the Compose integration for Docker"
		case "quadlet":
			finding.Action = "install or enable Podman Quadlet and the user systemd session"
		case "runtime-config":
			finding.Action = "repair or deliberately recreate the local BaseHarbor runtime configuration"
		case "postgres":
			finding.Class = doctorAutoFixable
			finding.Action = "reconverge the existing BaseHarbor control-plane runtime"
		case "openbao":
			switch {
			case strings.Contains(check.Message, "not reachable"):
				finding.Class = doctorAutoFixable
				finding.Action = "reconverge the existing BaseHarbor control-plane runtime"
			case strings.Contains(check.Message, "not initialized"):
				finding.Class = doctorNeedsInput
				finding.Action = "run 'baha platform secrets bootstrap --recovery-file PATH' with an operator-selected recovery path"
			case strings.Contains(check.Message, "sealed"):
				finding.Class = doctorNeedsInput
				finding.Action = "run 'baha platform secrets unseal --recovery-file PATH' with the operator-held recovery file"
			default:
				finding.Action = "inspect OpenBao health before making any security-sensitive change"
			}
		}
		findings = append(findings, finding)
	}
	return findings
}

func renderDoctorFindings(term *cli.Terminal, findings []doctorFinding) {
	if len(findings) == 0 {
		return
	}
	term.Section("Problems")
	for _, finding := range findings {
		state := "FAILED"
		if finding.Class == doctorAutoFixable {
			state = "REPAIRABLE"
		}
		term.Result(state, finding.Check.Name, finding.Action)
	}
}

func hasAutoFixableDoctorFinding(findings []doctorFinding) bool {
	for _, finding := range findings {
		if finding.Class == doctorAutoFixable {
			return true
		}
	}
	return false
}

func repairExistingControlPlaneRuntime(parent context.Context, out io.Writer) error {
	if err := authorizeCurrentMCPContext(parent, "control-plane.repair", "", "", ""); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()

	files, err := existingTargetRuntimeFiles(ctx)
	if err != nil {
		return fmt.Errorf("runtime is not initialized: %w", err)
	}
	target, err := effectiveTarget(ctx)
	if err != nil {
		return err
	}
	runtimeProvider, err := detectRuntimeForTarget(ctx, target)
	if err != nil {
		return err
	}
	if err := runtimeProvider.Config(ctx, files.Compose, files.Env); err != nil {
		return err
	}
	if err := runtimeProvider.Up(ctx, files.Compose, files.Env); err != nil {
		return err
	}
	fmt.Fprintln(out, "Repair applied: existing runtime definition converged without changing configuration.")
	return nil
}

func appendHostTrustOwnershipDoctor(checks []health.Check) []health.Check {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return append(checks, health.Check{Name: "host-trust-ownership", OK: false, Message: "host trust state directory unavailable: " + err.Error()})
	}
	records, err := hosttrust.StateRecords(dataDir)
	if err != nil {
		return append(checks, health.Check{Name: "host-trust-ownership", OK: false, Message: "host trust ownership state invalid: " + err.Error()})
	}
	if len(records) == 0 {
		return append(checks, health.Check{Name: "host-trust-ownership", OK: true, Message: "no BaseHarbor-owned host CA anchors"})
	}
	return append(checks, health.Check{Name: "host-trust-ownership", OK: true, Message: fmt.Sprintf("%d recorded BaseHarbor-owned CA anchor(s); inspect with 'baha system trust status', remove explicitly with 'baha system trust uninstall'", len(records))})
}

func confirmDoctorRepair(in io.Reader, out io.Writer) (bool, error) {
	fmt.Fprintln(out, "Planned action: reconverge the EXISTING selected Core runtime. No reinstall or destructive reset.")
	fmt.Fprint(out, "Approve repair for this run? [y/N]: ")
	answer, err := bufio.NewReader(in).ReadString('\n')
	if err != nil {
		return false, fmt.Errorf("read repair consent: %w; use --fix --yes in non-interactive mode", err)
	}
	normalized := strings.ToLower(strings.TrimSpace(answer))
	return normalized == "y" || normalized == "yes" || normalized == "j" || normalized == "ja", nil
}
