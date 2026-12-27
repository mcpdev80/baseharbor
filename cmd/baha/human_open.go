package main

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os/exec"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/devaccess"
	"github.com/mcpdev80/baseharbor/internal/devgateway"
	"github.com/mcpdev80/baseharbor/internal/hostplatform"
)

func humanOpenCommand(store application.Store) *cli.Command {
	return &cli.Command{
		Name:    "open",
		Summary: "Open a verified HTTPS application endpoint",
		Usage:   "baha app open [--print] [--json]",
		Long:    "Uses the selected repository application and its verified TLS deployment state; never invents a URL or opens an unverified endpoint. --print only emits the URL.",
		Run: func(ctx context.Context, args []string, out, errOut io.Writer) error {
			printOnly, jsonOutput := false, false
			for _, arg := range args {
				switch arg {
				case "--print":
					printOnly = true
				case "--json":
					jsonOutput = true
				default:
					return usageError("unknown open option "+arg, "Use 'baha app open --print' or 'baha app open --json'.")
				}
			}
			resolved, err := resolveApplication(ctx, store, nil, "open")
			if err != nil {
				return err
			}
			if err := authorizeApplicationOperation(ctx, "app.show", resolved); err != nil {
				return err
			}
			endpoint, err := verifiedApplicationOpenURL(ctx, resolved)
			if err != nil {
				if strings.Contains(err.Error(), "no declared HTTP exposure") || strings.Contains(err.Error(), "no verified HTTPS deployment endpoint") {
					return usageError(err.Error(), "Run 'baha app urls' to list every verified application URL and bound service GUI.")
				}
				return err
			}
			if jsonOutput {
				return writeJSON(out, map[string]string{"url": endpoint})
			}
			if printOnly {
				fmt.Fprintln(out, endpoint)
				return nil
			}
			if err := launchApplicationURL(ctx, endpoint); err != nil {
				return usageError("unable to launch the system browser: "+err.Error(), "The verified URL is "+endpoint+". Run 'baha app open --print' to copy it.")
			}
			fmt.Fprintln(out, "Opened "+endpoint)
			return nil
		},
	}
}

func verifiedApplicationOpenURL(ctx context.Context, resolved resolvedApplication) (string, error) {
	if len(resolved.Manifest.Exposures) == 0 {
		return "", usageError("application has no declared HTTP exposure", "Declare an HTTP exposure and run 'baha app up', then retry.")
	}
	_, obs, err := collectApplicationTLSObservation(resolved)
	if err != nil || obs == nil || !obs.Healthy || strings.TrimSpace(obs.Hostname) == "" {
		return "", usageError("application has no verified HTTPS deployment endpoint", "Run 'baha app status' and 'baha app doctor' to inspect exposure/TLS readiness.")
	}
	host := strings.TrimSpace(obs.Hostname)
	if err := validateRuntimeHostname(host); err != nil {
		return "", usageError("application deployment hostname is invalid", "Review the deployment TLS/hostname configuration.")
	}
	if devaccess.Enabled(resolved.Manifest.Environment) && obs.Mode == "local" {
		owner := "app/" + resolved.Manifest.Name + "/" + resolved.Manifest.Environment
		endpoint, err := devgateway.VerifyOwnedRootURL(ctx, resolved.Target.Name, owner, host)
		if err != nil {
			return "", usageError("application has no verified HTTPS deployment endpoint", "Run 'baha app status' and 'baha app doctor' to inspect exposure/TLS readiness.")
		}
		return endpoint, nil
	}
	endpoint := (&url.URL{Scheme: "https", Host: host, Path: "/"}).String()
	return endpoint, nil
}

// launchApplicationURL opens the verified endpoint in the host browser through
// the shared host platform boundary. It preserves the historical Linux guard:
// a missing xdg-open launcher is reported as an error instead of starting a
// command the system cannot resolve.
var launchApplicationURL = func(ctx context.Context, address string) error {
	return hostplatform.NewDefaultBrowserOpen(func(ctx context.Context, command string, args []string) error {
		if command == "xdg-open" {
			if _, err := exec.LookPath(command); err != nil {
				return err
			}
		}
		return exec.CommandContext(ctx, command, args...).Run()
	}).OpenURL(address)
}
