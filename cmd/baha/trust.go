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
	"github.com/mcpdev80/baseharbor/internal/hosttrust"
	platformopenbao "github.com/mcpdev80/baseharbor/internal/openbao"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
)

func trustCommand() *cli.Command {
	cmd := &cli.Command{
		Name:    "trust",
		Summary: "Inspect, export or explicitly install the managed local BaseHarbor CA",
		Usage:   "baha system trust <status|export|install|uninstall> [options]",
		Long:    "Operates only on public trust material for the managed-local issuer. Private CA keys remain inside the issuer provider. External PKI and BYOC trust roots are never claimed or installed as BaseHarbor-owned host trust.",
	}
	cmd.Children = []*cli.Command{
		trustStatusCommand(),
		trustExportCommand(),
		trustInstallCommand(),
		trustUninstallCommand(),
	}
	return cmd
}

func trustStatusCommand() *cli.Command {
	return &cli.Command{
		Name:    "status",
		Summary: "Show whether the managed-local CA is trusted by this host",
		Usage:   "baha system trust status",
		Run: func(ctx context.Context, args []string, out, errOut io.Writer) error {
			filtered, format, err := parseReadOutputArgs(args, "trust status")
			if err != nil {
				return err
			}
			args = filtered
			if len(args) != 0 {
				return usageError("baha system trust status does not accept arguments", "Run 'baha system trust status --help' for usage.")
			}
			result, err := inspectManagedTrust(ctx)
			if err != nil {
				return err
			}
			if format == outputJSON {
				return writeJSON(out, result)
			}
			if result.CoreState == "not_installed" || result.CoreState == "incomplete" {
				fmt.Fprintf(out, "Core: %s; managed-local CA unavailable.\n", strings.ReplaceAll(result.CoreState, "_", " "))
				fmt.Fprintf(out, "Recorded host trust anchors: %d\n", len(result.Anchors))
				for _, anchor := range result.Anchors {
					fmt.Fprintf(out, "PRESERVED  %s (%s; %s; trusted=%t)\n", anchor.Fingerprint, anchor.Backend, anchor.State, anchor.Trusted)
				}
				fmt.Fprintln(out, "Next: "+result.Next)
				return nil
			}
			if !result.Managed {
				fmt.Fprintln(out, "Host trust is operator-owned because the active OpenBao service-access PKI source is not managed-local.")
				return nil
			}
			status := result.Status
			fmt.Fprintln(out, "BaseHarbor managed-local host trust")
			fmt.Fprintf(out, "CA fingerprint: %s\n", status.Fingerprint)
			if status.Trusted {
				fmt.Fprintln(out, "[OK] host trust         CA is trusted")
			} else {
				fmt.Fprintln(out, "[WARN] host trust       CA is not trusted")
			}
			if status.Owned {
				fmt.Fprintf(out, "[OK] ownership          BaseHarbor (%s)\n", status.Backend)
			} else {
				fmt.Fprintln(out, "[INFO] ownership        not BaseHarbor-owned")
			}
			return nil
		},
	}
}

func trustExportCommand() *cli.Command {
	return &cli.Command{
		Name:    "export",
		Summary: "Export only the public managed-local CA certificate",
		Usage:   "baha system trust export --output PATH",
		Long:    "Exports the public CA certificate/bundle for another developer machine or client trust store. Private CA keys and issuer state are never exported.",
		Run: func(ctx context.Context, args []string, out, errOut io.Writer) error {
			filtered, format, err := parseTrustJSONOutputArgs(args)
			if err != nil {
				return err
			}
			args = filtered
			path, err := parseTrustOutputArg(args)
			if err != nil {
				return err
			}
			result, err := exportManagedTrust(ctx, path)
			if err != nil {
				return err
			}
			if format == outputJSON {
				return writeJSON(out, result)
			}
			fmt.Fprintf(out, "Exported public BaseHarbor CA: %s\n", path)
			return nil
		},
	}
}

func trustInstallCommand() *cli.Command {
	return &cli.Command{
		Name:    "install",
		Summary: "Explicitly install the public CA into system and supported browser trust stores",
		Usage:   "baha system trust install --yes",
		Long:    "Installs only the public CA from the selected local or verified remote Core into system trust and detected supported browser stores, and records BaseHarbor ownership. Requires --yes; browser certificate tools must already be installed.",
		Run: func(ctx context.Context, args []string, out, errOut io.Writer) error {
			filtered, format, err := parseReadOutputArgs(args, "trust install")
			if err != nil {
				return err
			}
			args = filtered
			confirmed := false
			for _, arg := range args {
				switch arg {
				case "--yes", "-y":
					confirmed = true
				default:
					return usageError("unknown argument "+arg, "Usage: baha system trust install --yes")
				}
			}
			if !confirmed {
				return usageError("baha system trust install requires explicit --yes consent", "Re-run 'baha system trust install --yes' to modify the host trust store.")
			}
			result, err := installManagedTrust(ctx, confirmed)
			if err != nil {
				return err
			}
			if format == outputJSON {
				return writeJSON(out, result)
			}
			status := result.Status
			if status.Owned {
				fmt.Fprintf(out, "[OK] host trust         installed BaseHarbor-managed CA via %s\n", status.Backend)
			} else {
				fmt.Fprintln(out, "[OK] host trust         CA was already trusted; ownership remains external")
			}
			renderBrowserTrust(out, result.Browsers)
			return nil
		},
	}
}

func trustUninstallCommand() *cli.Command {
	return &cli.Command{
		Name:    "uninstall",
		Summary: "Remove only BaseHarbor-owned host trust anchors",
		Usage:   "baha system trust uninstall [--yes] [--json]",
		Long:    "Inspects recorded BaseHarbor host-trust ownership before mutation. Removes only matching owned trust anchors; manually installed and unrelated CA certificates remain untouched. Requires explicit consent to uninstall; non-TTY requires --yes.",
		Run: func(ctx context.Context, args []string, out, errOut io.Writer) error {
			filtered, format, err := parseReadOutputArgs(args, "trust uninstall")
			if err != nil {
				return err
			}
			yes := false
			for _, arg := range filtered {
				switch arg {
				case "--yes", "-y":
					yes = true
				default:
					return usageError("unknown trust uninstall argument "+arg, "Usage: baha system trust uninstall [--yes] [--json]")
				}
			}
			if err := authorizeCurrentMCPContext(ctx, "trust.uninstall", "", "", ""); err != nil {
				return err
			}
			records, err := ownedTrustRecords()
			if err != nil {
				return err
			}
			if len(records) == 0 {
				result := trustUninstallResult{ContractVersion: "v1", Removed: 0}
				if format == outputJSON {
					return writeJSON(out, result)
				}
				fmt.Fprintln(out, "[OK] host trust         no BaseHarbor-owned CA anchors recorded; host trust unchanged")
				return nil
			}
			fmt.Fprintf(errOut, "BaseHarbor-owned host trust anchors: %d\n", len(records))
			for _, record := range records {
				fmt.Fprintf(errOut, "  %s (fingerprint %s, backend %s)\n", record.Path, record.Fingerprint, record.Backend)
			}
			if !yes {
				if format == outputJSON || noInput(ctx) || !readerIsTerminal(guidedTrustInput) {
					return usageError("trust uninstall requires explicit approval", "Run 'baha system trust uninstall --yes' after reviewing the owned anchors with 'baha system trust status'.")
				}
				fmt.Fprint(errOut, "Remove ONLY these BaseHarbor-owned CA anchors? [y/N]: ")
				response, err := bufio.NewReader(guidedTrustInput).ReadString('\n')
				if err != nil {
					if errors.Is(err, io.EOF) {
						// Unterminated input with EOF (e.g. an aborted "y" with no
						// trailing newline) is NOT an approval: only complete lines
						// count. Treat EOF as a clean cancel so a partial or empty
						// response can never reach the affirmative check below.
						fmt.Fprintln(out, "Host trust unchanged.")
						return nil
					}
					return err
				}
				answer := strings.ToLower(strings.TrimSpace(response))
				if answer != "y" && answer != "yes" && answer != "ja" && answer != "j" {
					fmt.Fprintln(out, "Host trust unchanged.")
					return nil
				}
			}
			result, err := uninstallManagedTrust(ctx, true)
			if err != nil {
				return err
			}
			if format == outputJSON {
				return writeJSON(out, result)
			}
			fmt.Fprintf(out, "[OK] host trust         removed %d BaseHarbor-owned anchor(s)\n", result.Removed)
			return nil
		},
	}
}

var guidedTrustInput io.Reader = os.Stdin

func parseTrustOutputArg(args []string) (string, error) {
	var path string
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--output", args[i] == "-o":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return "", usageError("--output requires PATH", "Example: baha system trust export --output ./baseharbor-ca.pem")
			}
			i++
			path = strings.TrimSpace(args[i])
		case strings.HasPrefix(args[i], "--output="):
			path = strings.TrimSpace(strings.TrimPrefix(args[i], "--output="))
		default:
			return "", usageError("unknown argument "+args[i], "Usage: baha system trust export --output PATH")
		}
	}
	if path == "" {
		return "", usageError("baha system trust export requires --output PATH", "Example: baha system trust export --output ./baseharbor-ca.pem")
	}
	return path, nil
}

func currentManagedTrustBundle(ctx context.Context) (serviceaccess.TrustBundle, bool, error) {
	target, err := effectiveTarget(ctx)
	if err != nil {
		return serviceaccess.TrustBundle{}, false, err
	}
	if target.AccessProvider != "" && target.AccessProvider != "local" {
		core, err := dialVerifiedRemoteCore(ctx, target.Name, target.RuntimeProvider, target.TenantID)
		if err != nil {
			return serviceaccess.TrustBundle{}, true, err
		}
		defer core.client.CloseIdleConnections()
		return serviceaccess.TrustBundle{PEM: core.trustPEM, IssuerReference: "core/" + core.installation}, true, nil
	}

	policy, err := serviceaccess.Resolve("prod", "openbao", serviceaccess.AuthenticationNative)
	if err != nil {
		return serviceaccess.TrustBundle{}, false, err
	}
	if policy.PKISource != serviceaccess.PKIManagedLocal {
		return serviceaccess.TrustBundle{}, false, nil
	}

	checkCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	compose, files, err := openBaoRuntime(checkCtx)
	if err != nil {
		return serviceaccess.TrustBundle{}, true, err
	}
	state, err := platformopenbao.Inspect(checkCtx, compose, files)
	if err != nil {
		return serviceaccess.TrustBundle{}, true, err
	}
	if !state.Initialized || state.Sealed {
		return serviceaccess.TrustBundle{}, true, errors.New("managed-local CA is unavailable until OpenBao is initialized and unsealed")
	}
	if err := platformopenbao.CheckManager(checkCtx, compose, files); err != nil {
		return serviceaccess.TrustBundle{}, true, errors.New("managed-local CA is unavailable because OpenBao manager authentication is not ready")
	}
	issuer := platformopenbao.NewServiceIssuer(compose, files)
	bundle, err := issuer.TrustBundle(checkCtx)
	if err != nil {
		return serviceaccess.TrustBundle{}, true, err
	}
	return bundle, true, nil
}

func maybeOfferManagedHostTrustWhenReady(ctx context.Context, in io.Reader, out io.Writer, opts runtimeUpOptions) error {
	policy, err := serviceaccess.Resolve("prod", "openbao", serviceaccess.AuthenticationNative)
	if err != nil {
		return err
	}
	if policy.PKISource != serviceaccess.PKIManagedLocal {
		return nil
	}
	checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	compose, files, err := openBaoRuntime(checkCtx)
	if err != nil {
		return nil
	}
	state, err := platformopenbao.Inspect(checkCtx, compose, files)
	if err != nil || !state.Initialized || state.Sealed {
		if opts.TrustHostCA {
			fmt.Fprintln(out, "[INFO] host trust       deferred until OpenBao is initialized and unsealed")
		}
		return nil
	}
	if err := platformopenbao.CheckManager(checkCtx, compose, files); err != nil {
		if opts.TrustHostCA {
			fmt.Fprintln(out, "[INFO] host trust       deferred until OpenBao manager authentication is ready")
		}
		return nil
	}
	return maybeOfferManagedHostTrust(ctx, in, out, opts)
}

func maybeOfferManagedHostTrust(ctx context.Context, in io.Reader, out io.Writer, opts runtimeUpOptions) error {
	bundle, managed, err := currentManagedTrustBundle(ctx)
	if err != nil {
		return err
	}
	if !managed {
		return nil
	}
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return err
	}
	status, err := hosttrust.Inspect(dataDir, bundle.PEM)
	if err != nil {
		return err
	}
	if status.Trusted {
		return nil
	}
	if opts.TrustHostCA {
		_, err := hosttrust.Install(ctx, dataDir, bundle.PEM, bundle.IssuerReference, nil)
		if err != nil {
			return fmt.Errorf("install managed-local CA into host trust: %w", err)
		}
		fmt.Fprintln(out, "[OK] host trust         managed-local CA installed after explicit opt-in")
		return nil
	}

	if opts.Yes || noInput(ctx) || !readerIsTerminal(in) {
		fmt.Fprintln(out, "[INFO] host trust       managed-local CA is not trusted by this host")
		fmt.Fprintln(out, "       To opt in explicitly: baha system trust install --yes")
		return nil
	}

	reader := bufio.NewReader(in)
	fmt.Fprintln(out)
	fmt.Fprintln(out, "BaseHarbor uses a managed local CA for HTTPS/TLS endpoints.")
	fmt.Fprintln(out, "Trusting it on this host avoids per-tool CA configuration.")
	fmt.Fprint(out, "Install the BaseHarbor CA into the host trust store? [y/N]: ")
	answer, readErr := reader.ReadString('\n')
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return readErr
	}
	answer = strings.ToLower(strings.TrimSpace(answer))
	if answer != "y" && answer != "yes" && answer != "j" && answer != "ja" {
		fmt.Fprintln(out, "Host trust unchanged. Public CA export remains available with 'baha system trust export --output PATH'.")
		return nil
	}
	_, err = hosttrust.Install(ctx, dataDir, bundle.PEM, bundle.IssuerReference, nil)
	if err != nil {
		return fmt.Errorf("install managed-local CA into host trust: %w", err)
	}
	fmt.Fprintln(out, "[OK] host trust         managed-local CA installed")
	return nil
}

func parseTrustJSONOutputArgs(args []string) ([]string, cliOutputFormat, error) {
	filtered := make([]string, 0, len(args))
	format := outputHuman
	for _, arg := range args {
		if arg == "--json" {
			format = outputJSON
		} else {
			filtered = append(filtered, arg)
		}
	}
	return filtered, format, nil
}
