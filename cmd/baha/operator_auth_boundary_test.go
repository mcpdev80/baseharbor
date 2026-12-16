package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
)

func TestOperatorAuthBoundaryEnvironmentNamesFailClosed(t *testing.T) {
	t.Setenv(operatorauth.EnvIssuer, "")
	t.Setenv(operatorauth.EnvClientID, "")
	t.Setenv(operatorauth.EnvScopes, "")
	t.Setenv(operatorauth.EnvCallbackPort, "")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	ctx := operatorauth.WithEnforcement(context.Background())
	ctx = cli.WithOutputOptions(ctx, cli.OutputOptions{NonInteractive: true})

	for _, environment := range []string{"dev", "test", "prod"} {
		err := ensureOperatorAuthForBoundary(ctx, "local", environment)
		if !errors.Is(err, operatorauth.ErrConfigurationRequired) {
			t.Fatalf("%s must fail closed without operator OIDC configuration, got %v", environment, err)
		}
	}
}

func TestMissingOperatorConfigurationKeepsExitAndRemediationAcrossInputModes(t *testing.T) {
	clearTargetCreateOperatorAuthEnvironment(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("BASEHARBOR_TARGET", "")
	t.Chdir(t.TempDir())
	for _, command := range [][]string{
		{"app", "list"},
		{"target", "new", "denied", "--runtime-provider", "docker", "--access", "local-docker", "--reference", "local", "--docker-mode", "rootless"},
	} {
		for _, options := range [][]string{{"--plain"}, {"--plain", "--no-input"}, {"--json"}, {"--json", "--no-input"}} {
			args := append(append([]string(nil), command...), options...)
			var out, diagnostics bytes.Buffer
			err := runWithIO(t.Context(), args, &out, &diagnostics)
			classified := machine.Classify(classifyMachineCLIError(err))
			if cli.ResolveProcessExitCode(err) != 1 || !errors.Is(err, operatorauth.ErrConfigurationRequired) || out.Len() != 0 ||
				classified.Code != machine.ErrorAuthenticationFailed || classified.CauseCode != "operator_oidc_configuration_required" ||
				!strings.Contains(classified.Next, "Configure operator OIDC") {
				t.Errorf("%v: stdout %q, error %v (exit %d), classified %+v", args, out.String(), err, cli.ResolveProcessExitCode(err), classified)
			}
			var plain bytes.Buffer
			formatCLIError(&plain, err)
			if !strings.Contains(plain.String(), "Configure operator OIDC") {
				t.Errorf("%v: missing configuration guidance in human output %q", args, plain.String())
			}
		}
	}
}
