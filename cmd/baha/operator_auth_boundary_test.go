package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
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

func TestOperatorAuthHeadlessTenantInitConfigurationPath(t *testing.T) {
	clearTargetCreateOperatorAuthEnvironment(t)
	target := configureIsolatedTestTarget(t).Name
	ctx := cli.WithOutputOptions(t.Context(), cli.OutputOptions{NonInteractive: true})
	const environment = "dev"
	_, err := resolveExplicitOperatorLoginConfig(ctx, target, environment, true, false)
	if !errors.Is(err, operatorauth.ErrConfigurationRequired) || !strings.Contains(machine.Classify(err).Next, "--configure-managed-keycloak --no-browser") {
		t.Fatalf("headless tenant init must name its explicit configuration path: %v", err)
	}
	if _, found, err := resolveStoredOperatorAuthBoundary(target, environment); err != nil || found {
		t.Fatalf("denial persisted operator configuration: found=%t err=%v", found, err)
	}
	external := operatorauth.Config{Provider: "external-oidc", Issuer: "https://identity.example.test", ClientID: "operator"}
	if err := persistOperatorAuthBoundary(target, environment, external); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveExplicitOperatorLoginConfig(ctx, target, environment, true, true); err == nil {
		t.Fatal("explicit managed setup must not replace an existing external provider")
	}
	if got, err := resolveExplicitOperatorLoginConfig(ctx, target, environment, true, false); err != nil || got.Issuer != external.Issuer {
		t.Fatalf("configured external provider = %v, %v", got, err)
	}
	managed := operatorauth.Config{Provider: "managed-keycloak", Issuer: "https://operator.localhost/realms/dev", ClientID: "operator"}
	if err := persistOperatorAuthBoundary(target, environment, managed); err != nil {
		t.Fatal(err)
	}
	if got, err := resolveExplicitOperatorLoginConfig(ctx, target, environment, true, true); err != nil || got.Issuer != managed.Issuer {
		t.Fatalf("existing managed provider should be reused: %v, %v", got, err)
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

func TestInstallationDestroyJSONDoesNotStartInteractiveOperatorLogin(t *testing.T) {
	clearTargetCreateOperatorAuthEnvironment(t)
	target := configureIsolatedTestTarget(t)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("BASEHARBOR_NO_BROWSER", "1")
	t.Chdir(t.TempDir())

	issuer := startManagedOperatorOIDCServer(t, "editor")
	t.Setenv("BASEHARBOR_OPERATOR_OIDC_AUTH_CODE_FILE", "")
	if err := persistOperatorAuthBoundary(target.Name, "dev", operatorauth.Config{
		Provider: "external-oidc", Issuer: issuer, ClientID: "baseharbor-cli",
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	var out, diagnostics bytes.Buffer
	err := runWithIO(ctx, []string{"platform", "destroy", "--yes", "--json"}, &out, &diagnostics)
	if !errors.Is(err, operatorauth.ErrAuthenticationRequired) ||
		machine.Classify(err).CauseCode != "operator_authentication_required" {
		t.Fatalf("destroy error = %v, want structured missing-session error", err)
	}
	if strings.Contains(out.String()+diagnostics.String(), "authorization URL:") {
		t.Fatal("JSON destroy started an interactive operator login")
	}
	if _, found, err := resolveStoredOperatorAuthBoundary(target.Name, "dev"); err != nil || !found {
		t.Fatalf("target auth configuration was changed by denied destroy: found=%t err=%v", found, err)
	}
}

func TestDestroyCommandsWithoutInteractiveInputRequireOperatorSession(t *testing.T) {
	clearTargetCreateOperatorAuthEnvironment(t)
	target := configureIsolatedTestTarget(t)
	t.Setenv("BASEHARBOR_NO_BROWSER", "1")
	t.Chdir(t.TempDir())
	manifest := application.WithWorkloadComponents(application.New("shop", "dev", true, false, false), "api")
	mustWriteInitializedAuthoredManifest(t, application.RepositoryManifestName, manifest)

	issuer := startManagedOperatorOIDCServer(t, "editor")
	t.Setenv("BASEHARBOR_OPERATOR_OIDC_AUTH_CODE_FILE", "")
	if err := persistOperatorAuthBoundary(target.Name, "dev", operatorauth.Config{
		Provider: "external-oidc", Issuer: issuer, ClientID: "baseharbor-cli",
	}); err != nil {
		t.Fatal(err)
	}
	stdin, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	defer writer.Close()
	originalStdin := os.Stdin
	os.Stdin = stdin
	defer func() { os.Stdin = originalStdin }()

	tests := []struct {
		name        string
		args        []string
		useCodeFile bool
	}{
		{"app-json", []string{"app", "setup", "destroy", "--yes", "--json"}, false},
		{"app-json-code-file", []string{"app", "setup", "destroy", "--yes", "--json"}, true},
		{"platform-plain-pipe", []string{"platform", "destroy", "--yes", "--plain"}, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if test.useCodeFile {
				t.Setenv("BASEHARBOR_OPERATOR_OIDC_AUTH_CODE_FILE", t.TempDir()+"/missing-code")
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			var out, diagnostics bytes.Buffer
			err := runWithIO(ctx, test.args, &out, &diagnostics)
			classified := machine.Classify(classifyMachineCLIError(err))
			if ctx.Err() != nil || !errors.Is(err, operatorauth.ErrAuthenticationRequired) ||
				classified.CauseCode != "operator_authentication_required" {
				t.Fatalf("destroy error = %v, classified as %+v, want prompt missing-session error", err, classified)
			}
			if strings.Contains(out.String()+diagnostics.String(), "authorization URL:") {
				t.Fatal("destroy started an interactive operator login")
			}
		})
	}
}
