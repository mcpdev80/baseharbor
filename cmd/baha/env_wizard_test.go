package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/evidence"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
	"go.yaml.in/yaml/v3"
)

// TestEnvironmentWizardNativeRegistryAuthority exercises the command handlers
// with an actual local Docker or Podman engine and no operator account.
func TestEnvironmentWizardNativeRegistryAuthority(t *testing.T) {
	if os.Getenv("BASEHARBOR_ENV_WIZARD_ACCEPTANCE") != "1" {
		t.Skip("requires an isolated native Docker or Podman engine")
	}
	runtime := os.Getenv("BASEHARBOR_TEST_RUNTIME")
	if runtime != "docker" && runtime != "podman" {
		t.Fatalf("unsupported native runtime %q", runtime)
	}
	for _, name := range []string{
		"BASEHARBOR_ENVIRONMENT", operatorauth.EnvIssuer, operatorauth.EnvClientID,
		operatorauth.EnvScopes, operatorauth.EnvCallbackPort,
	} {
		t.Setenv(name, "")
	}
	target := configureIsolatedEmptyRuntimeTarget(t, "wizard-native", runtime)
	ctx := withLocalInvocation(machineNoninteractiveContext(t.Context()), "cli")
	wizard := envWizardCommand()
	run := func(cmd *cli.Command, args ...string) {
		t.Helper()
		var diagnostics bytes.Buffer
		if err := cmd.Execute(ctx, args, io.Discard, &diagnostics); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, diagnostics.String())
		}
	}
	run(wizard, "new", "empty", "--json")
	run(envDestroyCommand(), "destroy", "empty", "--yes", "--json")
	if _, err := deployment.ReadEnvironment(target.Name, "empty"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("verified local delete did not remove the empty environment: %v", err)
	}
	run(wizard, "new", "preview", "--json")
	source, err := deployment.ReadEnvironment(target.Name, "preview")
	if err != nil {
		t.Fatal(err)
	}
	run(wizard, "edit", "preview", "--new-name", "staging", "--json")
	dest, err := deployment.ReadEnvironment(target.Name, "staging")
	if err != nil || dest.Identity != source.Identity {
		t.Fatalf("rename changed environment identity: %+v %v", dest, err)
	}
	manifest := application.New("wizard-app", dest.Name, true, false, false)
	repo := t.TempDir()
	path := filepath.Join(repo, "baseharbor.yaml")
	if err := os.WriteFile(path, []byte("version: 1\napp:\n  name: wizard-app\n  environment: staging\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "compose.yaml"), []byte(corelessHTTPWorkload), 0o600); err != nil {
		t.Fatal(err)
	}
	registered := registerTestDeployment(t, target, manifest, repo, path)
	wizardApp := appSetupCommand(application.Store{})
	run(wizardApp, "env", manifest.Name, "-e", dest.Name, "--attach", "--json")
	bindings, err := deployment.ListEnvironmentAssociations(target.Name, dest.Name)
	if err != nil || len(bindings) != 1 || bindings[0].SubjectID != manifest.ApplicationID {
		t.Fatalf("missing application association: %+v %v", bindings, err)
	}
	run(wizardApp, "env", manifest.Name, "-e", dest.Name, "--edit", "--hostname", "wizard.example.test", "--tls", "local", "--json")
	deploymentRoot, err := deployment.DeploymentRoot(registered.Identity)
	if err != nil {
		t.Fatal(err)
	}
	state, err := loadRepositoryInitStateFromStateRoot(deploymentRoot)
	if err != nil || state.Hostname != "wizard.example.test" {
		t.Fatalf("local edit did not save application deployment settings: %+v %v", state, err)
	}
	run(wizardApp, "env", manifest.Name, "-e", dest.Name, "--detach", "--json")
	bindings, err = deployment.ListEnvironmentAssociations(target.Name, dest.Name)
	if err != nil || len(bindings) != 0 {
		t.Fatalf("detach left an application association: %+v %v", bindings, err)
	}
	var output bytes.Buffer
	err = wizard.Execute(withoutLocalInvocation(ctx), []string{"new", "denied", "--json"}, &output, io.Discard)
	if !errors.Is(err, operatorauth.ErrConfigurationRequired) || output.Len() != 0 {
		t.Fatalf("expected the operator authentication boundary, got %v %q", err, output.String())
	}
	if _, err := deployment.ReadEnvironment(target.Name, "denied"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("denied request registered an environment: %v", err)
	}
	root, err := deployment.TargetStateRoot(target.Name)
	if err != nil {
		t.Fatal(err)
	}
	events, err := evidence.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{}
	for _, event := range events {
		if event.Outcome == "success" && event.AuthorizationResult == "allow" && event.Actor.Identity == "local-runtime/"+target.Name {
			allowed[event.Operation] = true
		}
	}
	for _, operation := range []string{"env.new", "env.edit", "env.destroy", "app.environment.attach", "app.environment.detach", "app.configure"} {
		if !allowed[operation] {
			t.Errorf("missing verified local authorization for %s", operation)
		}
	}
}

func TestCLIEnvDeleteChecksConfiguredAuthorityForAnEmptyEnvironment(t *testing.T) {
	target := configureTestTarget(t)
	const name = "protected"
	before, err := deployment.CreateEnvironment(target.Name, name)
	if err != nil {
		t.Fatal(err)
	}
	if err := deployment.SetOperatorAuthForTargetEnvironment(target.Name, name, deployment.OperatorAuthEnvironmentConfig{
		Provider: "external-oidc", Issuer: "https://issuer.test", ClientID: "operator",
	}); err != nil {
		t.Fatal(err)
	}
	foreign := operatorauth.WithVerifiedTestOperatorPrincipal(t.Context(), operatorauth.TestPrincipal("https://foreign.test", "editor"))
	var refused bytes.Buffer
	if err := envDestroyCommand().Execute(foreign, []string{"destroy", name, "--yes", "--json"}, &refused, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "configured issuer") || refused.Len() != 0 {
		t.Fatalf("destroy allowed an empty protected environment to be deleted: %v %q", err, refused.String())
	}
	after, err := deployment.ReadEnvironment(target.Name, name)
	if err != nil || after.Identity != before.Identity {
		t.Fatalf("destroy changed the identity of the protected environment: %+v %v", after, err)
	}
	var output bytes.Buffer
	if err := envDestroyCommand().Execute(testOperatorContext(t.Context()), []string{"destroy", name, "--yes", "--json"}, &output, io.Discard); err != nil {
		t.Fatalf("authorized deletion: %v", err)
	}
	if _, err := deployment.ReadEnvironment(target.Name, name); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("authorized deletion left the protected environment: %v", err)
	}
}

func TestEnvironmentAuditCanBeDisabledIndependentlyOfAuthorization(t *testing.T) {
	target := configureTestTarget(t)
	protected := deployment.OperatorAuthEnvironmentConfig{
		Provider: "external-oidc", Issuer: "https://issuer.test", ClientID: "operator",
	}
	if err := deployment.SetOperatorAuthForTargetEnvironment(target.Name, "preview", protected); err != nil {
		t.Fatal(err)
	}
	configPath, err := deployment.ConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	owner, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err := yaml.Unmarshal(owner, &config); err != nil {
		t.Fatal(err)
	}
	targets := config["targets"].(map[string]any)
	targets[target.Name].(map[string]any)["environment-audit"] = false
	configured, err := yaml.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, configured, 0o600); err != nil {
		t.Fatal(err)
	}

	wizard := envWizardCommand()
	otherIssuer := operatorauth.WithVerifiedTestOperatorPrincipal(t.Context(), operatorauth.TestPrincipal("https://foreign.test", "editor"))
	if err := wizard.Execute(otherIssuer, []string{"new", "preview", "--json"}, io.Discard, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "configured issuer") {
		t.Fatalf("disabled auditing changed the configured issuer check: %v", err)
	}
	if _, err := deployment.ReadEnvironment(target.Name, "preview"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("denied creation registered the environment: %v", err)
	}

	ctx := testOperatorContext(t.Context())
	run := func(cmd *cli.Command, args ...string) {
		t.Helper()
		if err := cmd.Execute(ctx, args, io.Discard, io.Discard); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	run(wizard, "new", "preview", "--json")
	run(wizard, "edit", "preview", "--new-name", "staging", "--json")
	manifest := application.New("wizard-app", "app-home", true, false, false)
	registerTestDeployment(t, target, manifest, "", "")
	wizardApp := appSetupCommand(application.Store{})
	run(wizardApp, "env", manifest.Name, "-e", "staging", "--attach", "--json")
	run(wizardApp, "env", manifest.Name, "-e", "staging", "--detach", "--json")
	run(envDestroyCommand(), "destroy", "staging", "--keep-data", "--yes", "--json")
	if _, err := deployment.ReadEnvironment(target.Name, "staging"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("confirmed deletion left the environment identity: %v", err)
	}
	root, err := deployment.TargetStateRoot(target.Name)
	if err != nil {
		t.Fatal(err)
	}
	events, err := evidence.Load(root)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("disabled environment audit should not create a log, found %d events: %v", len(events), err)
	}
}

// TestCLIEnvNewCreatesIdentity verifies `baha env new` creates a durable
// environment identity with a stable UUIDv4 and returns it in JSON.
func TestCLIEnvNewCreatesIdentity(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", stateDir)

	var out, errOut bytes.Buffer
	err := envWizardNew(testOperatorContext(context.Background()), []string{"dev", "--json"}, &out, &errOut)
	if err != nil {
		t.Fatalf("env new failed: %v", err)
	}

	var result envWizardResult
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatalf("invalid JSON output: %v\noutput: %s", err, out.String())
	}
	if result.Target != "local" {
		t.Errorf("expected target local, got %q", result.Target)
	}
	if result.EnvironmentName != "dev" {
		t.Errorf("expected environment dev, got %q", result.EnvironmentName)
	}
	if result.EnvironmentID == "" {
		t.Error("expected non-empty environment ID")
	}
	if !result.Created {
		t.Error("expected Created=true")
	}

	// Verify the identity file exists.
	envFile := filepath.Join(stateDir, "targets", "local", ".baseharbor", "environments", "dev", "environment.json")
	if _, err := os.Stat(envFile); err != nil {
		t.Errorf("expected environment.json to exist: %v", err)
	}
}

func TestCLIEnvNewRequiresTheSelectedEnvironmentsConfiguredIssuer(t *testing.T) {
	target := configureTestTargetEmpty(t)
	const name = "preview"
	if err := deployment.SetOperatorAuthForTargetEnvironment(target.Name, name, deployment.OperatorAuthEnvironmentConfig{
		Provider: "external-oidc", Issuer: "https://issuer.test", ClientID: "operator",
	}); err != nil {
		t.Fatal(err)
	}
	foreign := operatorauth.WithVerifiedTestOperatorPrincipal(t.Context(), operatorauth.TestPrincipal("https://foreign.test", "editor"))
	operation, _ := machine.OperationByID("env.new")
	oldDecision, err := operatorauth.AuthorizeMachineOperation(foreign, operatorauth.AuthorizationRequest{
		Operation: operation,
		Context:   machine.OperationContext{Target: target.Name, Environment: name},
	})
	if err != nil || !oldDecision.Allowed {
		t.Fatalf("seed an earlier generic authorization: %+v %v", oldDecision, err)
	}
	var output bytes.Buffer
	err = envWizardNew(foreign, []string{name, "--json"}, &output, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "configured issuer") || output.Len() != 0 {
		t.Fatalf("foreign issuer should be denied before creation: %v", err)
	}
	if _, err := deployment.ReadEnvironment(target.Name, name); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("denied creation allocated an environment: %v", err)
	}
	root, err := deployment.TargetStateRoot(target.Name)
	if err != nil {
		t.Fatal(err)
	}
	events, err := evidence.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Outcome != "denial" || events[0].AuthorizationResult != "deny" ||
		events[0].Environment != name || events[0].Actor.Issuer != "https://foreign.test" {
		t.Fatalf("issuer denial was recorded as an earlier authorization: %+v", events)
	}
	if err := envWizardNew(testOperatorContext(t.Context()), []string{name, "--json"}, &output, io.Discard); err != nil {
		t.Fatalf("operator at the configured issuer could not create the environment: %v", err)
	}
}

// TestCLIEnvNewNoInputRequiresName verifies `baha env new --no-input` without
// a NAME fails with an actionable error.
func TestCLIEnvNewNoInputRequiresName(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", stateDir)

	ctx := cli.WithOutputOptions(context.Background(), cli.OutputOptions{NonInteractive: true})
	var out, errOut bytes.Buffer
	err := envWizardNew(ctx, []string{"--json"}, &out, &errOut)
	if err == nil {
		t.Fatal("expected error for env new --no-input without NAME")
	}
	if !strings.Contains(err.Error(), "environment NAME is required") {
		t.Errorf("expected missing name error, got: %v", err)
	}
}

func TestCLIEnvWizardHonorsExplicitTarget(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("BASEHARBOR_TARGET", "local")
	cfg := deployment.Config{Version: deployment.ConfigVersion, Targets: map[string]deployment.TargetDefinition{
		"sandbox": {Runtime: deployment.RuntimeDefinition{Provider: "docker"}, Access: deployment.TargetAccess{Reference: "local"}},
	}, Access: map[string]deployment.AccessDefinition{"local": {Provider: "local", Reference: "local"}}}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	ctx := withTargetOverride(testOperatorContext(context.Background()), "sandbox")
	for _, command := range []struct {
		name string
		run  func(context.Context, []string, io.Writer, io.Writer) error
		args []string
	}{
		{"new", envWizardNew, []string{"work", "--json"}},
		{"show", envWizardShow, []string{"work", "--json"}},
		{"edit", envWizardEdit, []string{"work", "--new-name", "next", "--json"}},
	} {
		var out bytes.Buffer
		if err := command.run(ctx, command.args, &out, io.Discard); err != nil {
			t.Fatalf("env %s failed: %v", command.name, err)
		}
		var result envWizardResult
		if err := json.Unmarshal(out.Bytes(), &result); err != nil || result.Target != "sandbox" {
			t.Fatalf("env %s selected the wrong target: %s (%v)", command.name, out.String(), err)
		}
	}
	if _, err := deployment.ReadEnvironment("local", "work"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unselected target received an environment: %v", err)
	}
}

func TestCLIEnvDeleteScopesPreviewAndApplyToExplicitTarget(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("BASEHARBOR_TARGET", "local")
	cfg := deployment.Config{Version: deployment.ConfigVersion, Targets: map[string]deployment.TargetDefinition{
		"sandbox": {Runtime: deployment.RuntimeDefinition{Provider: "docker"}, Access: deployment.TargetAccess{Reference: "local"}},
	}, Access: map[string]deployment.AccessDefinition{"local": {Provider: "local", Reference: "local"}}}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	const name = "preview"
	unselected, err := deployment.CreateEnvironment("local", name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := deployment.CreateEnvironment("sandbox", name); err != nil {
		t.Fatal(err)
	}
	ctx := withTargetOverride(testOperatorContext(t.Context()), "sandbox")
	var output bytes.Buffer
	if err := envDestroyCommand().Execute(ctx, []string{"destroy", name, "--json"}, &output, io.Discard); err != nil {
		t.Fatal(err)
	}
	var preview envDestroyPlanResult
	if err := json.Unmarshal(output.Bytes(), &preview); err != nil || preview.Target != "sandbox" {
		t.Fatalf("delete preview selected the wrong target: %s (%v)", output.String(), err)
	}
	output.Reset()
	if err := envDestroyCommand().Execute(ctx, []string{"destroy", name, "--yes", "--json"}, &output, io.Discard); err != nil {
		t.Fatal(err)
	}
	var result envDestroyResult
	if err := json.Unmarshal(output.Bytes(), &result); err != nil || !result.Success || result.Target != "sandbox" {
		t.Fatalf("delete did not apply to the requested target: %s (%v)", output.String(), err)
	}
	if _, err := deployment.ReadEnvironment("sandbox", name); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("selected environment still exists: %v", err)
	}
	current, err := deployment.ReadEnvironment("local", name)
	if err != nil || current.Identity != unselected.Identity {
		t.Fatalf("same-named environment on the activated target was modified: %v", err)
	}
}

// TestCLIEnvNewBrownfieldReusesIdentity verifies that calling `env new` twice
// with the same name reuses the existing identity (idempotent).
func TestCLIEnvNewBrownfieldReusesIdentity(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", stateDir)

	var out1, errOut1 bytes.Buffer
	err := envWizardNew(testOperatorContext(context.Background()), []string{"dev", "--json"}, &out1, &errOut1)
	if err != nil {
		t.Fatalf("first env new failed: %v", err)
	}
	var result1 envWizardResult
	if err := json.Unmarshal(out1.Bytes(), &result1); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}

	var out2, errOut2 bytes.Buffer
	err = envWizardNew(testOperatorContext(context.Background()), []string{"dev", "--json"}, &out2, &errOut2)
	if err != nil {
		t.Fatalf("second env new failed: %v", err)
	}
	var result2 envWizardResult
	if err := json.Unmarshal(out2.Bytes(), &result2); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}

	if result1.EnvironmentID != result2.EnvironmentID {
		t.Errorf("expected same ID on brownfield open, got %q then %q", result1.EnvironmentID, result2.EnvironmentID)
	}
}

// TestCLIEnvEditPreservesIdentity verifies `baha env edit` renames the
// environment while preserving the stable ID.
func TestCLIEnvEditPreservesIdentity(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", stateDir)

	// Create the environment first.
	var out1, errOut1 bytes.Buffer
	err := envWizardNew(testOperatorContext(context.Background()), []string{"dev", "--json"}, &out1, &errOut1)
	if err != nil {
		t.Fatalf("env new failed: %v", err)
	}
	var created envWizardResult
	if err := json.Unmarshal(out1.Bytes(), &created); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}

	// Rename it.
	var out2, errOut2 bytes.Buffer
	err = envWizardEdit(testOperatorContext(t.Context()), []string{"dev", "--new-name", "staging", "--json"}, &out2, &errOut2)
	if err != nil {
		t.Fatalf("env edit failed: %v", err)
	}
	var renamed envWizardResult
	if err := json.Unmarshal(out2.Bytes(), &renamed); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}

	if renamed.EnvironmentID != created.EnvironmentID {
		t.Errorf("expected ID preserved after rename, got %q -> %q", created.EnvironmentID, renamed.EnvironmentID)
	}
	if renamed.EnvironmentName != "staging" {
		t.Errorf("expected name staging, got %q", renamed.EnvironmentName)
	}
	if !renamed.Renamed {
		t.Error("expected Renamed=true")
	}
}

func TestCLIEnvEditProtectsBothSelectors(t *testing.T) {
	target := configureTestTargetEmpty(t)
	source, err := deployment.CreateEnvironment(target.Name, "preview")
	if err != nil {
		t.Fatal(err)
	}
	sourcePolicy := deployment.OperatorAuthEnvironmentConfig{
		Provider: "external-oidc", Issuer: "https://issuer.test", ClientID: "operator",
	}
	destinationPolicy := sourcePolicy
	destinationPolicy.Issuer = "https://foreign.test"
	for name, policy := range map[string]deployment.OperatorAuthEnvironmentConfig{
		source.Name: sourcePolicy,
		"staging":   destinationPolicy,
	} {
		if err := deployment.SetOperatorAuthForTargetEnvironment(target.Name, name, policy); err != nil {
			t.Fatal(err)
		}
	}
	foreign := operatorauth.WithVerifiedTestOperatorPrincipal(t.Context(), operatorauth.TestPrincipal(destinationPolicy.Issuer, "editor"))
	operator := testOperatorContext(t.Context())
	args := []string{source.Name, "--new-name", "staging", "--json"}
	for _, ctx := range []context.Context{foreign, operator} {
		var output bytes.Buffer
		if err := envWizardEdit(ctx, args, &output, io.Discard); err == nil ||
			!strings.Contains(err.Error(), "configured issuer") || output.Len() != 0 {
			t.Fatalf("rename without both issuers was not denied: %v", err)
		}
		if current, err := deployment.ReadEnvironment(target.Name, source.Name); err != nil || current.Identity != source.Identity {
			t.Fatalf("denied rename changed the source: %+v %v", current, err)
		}
		if _, err := deployment.ReadEnvironment(target.Name, "staging"); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("denied rename wrote the destination: %v", err)
		}
	}
	_, previousConfig, err := deployment.LoadConfigForMutation()
	if err != nil {
		t.Fatal(err)
	}
	if err := deployment.DeleteOperatorAuthForTargetEnvironment(target.Name, "staging"); err != nil {
		t.Fatal(err)
	}
	if _, err := deployment.EditEnvironmentWithOperatorAuth(source, "staging", previousConfig); !errors.Is(err, deployment.ErrConfigurationChanged) {
		t.Fatalf("rename accepted a changed configuration: %v", err)
	}
	conflictingPolicy := sourcePolicy
	conflictingPolicy.ClientID = "different-client"
	if err := deployment.SetOperatorAuthForTargetEnvironment(target.Name, "staging", conflictingPolicy); err != nil {
		t.Fatal(err)
	}
	if err := envWizardEdit(operator, args, io.Discard, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "operator authentication settings differ") {
		t.Fatalf("rename accepted conflicting policies at the same issuer: %v", err)
	}
	if err := deployment.DeleteOperatorAuthForTargetEnvironment(target.Name, "staging"); err != nil {
		t.Fatal(err)
	}
	if err := envWizardEdit(operator, args, io.Discard, io.Discard); err != nil {
		t.Fatalf("rename by the authorized operator: %v", err)
	}
	if current, err := deployment.ReadEnvironment(target.Name, "staging"); err != nil || current.Identity != source.Identity {
		t.Fatalf("authorized rename changed identity: %+v %v", current, err)
	}
	for _, name := range []string{source.Name, "staging"} {
		policy, found, err := deployment.OperatorAuthForTargetEnvironment(target.Name, name)
		if err != nil || !found || policy.Issuer != sourcePolicy.Issuer || policy.ClientID != sourcePolicy.ClientID {
			t.Fatalf("operator authentication protection for %q: %+v %v", name, policy, err)
		}
	}
}

// TestCLIEnvEditNoInputRequiresNewName verifies `baha env edit --no-input`
// without --new-name fails with an actionable error.
func TestCLIEnvEditNoInputRequiresNewName(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", stateDir)

	// Create the environment first.
	var out, errOut bytes.Buffer
	err := envWizardNew(testOperatorContext(context.Background()), []string{"dev", "--json"}, &out, &errOut)
	if err != nil {
		t.Fatalf("env new failed: %v", err)
	}

	ctx := cli.WithOutputOptions(context.Background(), cli.OutputOptions{NonInteractive: true})
	var out2, errOut2 bytes.Buffer
	err = envWizardEdit(ctx, []string{"dev", "--json"}, &out2, &errOut2)
	if err == nil {
		t.Fatal("expected error for env edit --no-input without --new-name")
	}
	if !strings.Contains(err.Error(), "new environment name is required") {
		t.Errorf("expected 'new environment name is required' error, got: %v", err)
	}
}

func TestCLIEnvEditRejectsAmbiguousMutationSelectors(t *testing.T) {
	for _, test := range []struct {
		name   string
		args   []string
		global string
	}{
		{name: "duplicate destination", args: []string{"--new-name", "next", "--new-name=other"}},
		{name: "explicit blank destination", args: []string{"--new-name=", "--new-name", "next"}},
		{name: "duplicate target", args: []string{"-t", "sandbox", "-t", "local", "--new-name", "next"}},
		{name: "explicit blank target", args: []string{"-t", "", "--new-name", "next"}},
		{name: "missing destination before target flag", args: []string{"--new-name", "-t", "local"}},
		{name: "blank source selector", args: []string{"", "--new-name", "next"}},
		{name: "conflicting global target", args: []string{"-t", "local", "--new-name", "next"}, global: "sandbox"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
			t.Setenv("BASEHARBOR_TARGET", "local")
			before, err := deployment.CreateEnvironment("local", "current")
			if err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			args := append([]string{"edit", "current", "--json"}, test.args...)
			ctx := t.Context()
			if test.global != "" {
				ctx = withTargetOverride(ctx, test.global)
			}
			err = envWizardCommand().Execute(ctx, args, &output, io.Discard)
			var usage *cli.UsageError
			if !errors.As(err, &usage) || output.Len() != 0 {
				t.Fatalf("expected selector usage error without a mutation result, got %v and %q", err, output.String())
			}
			if after, err := deployment.ReadEnvironment("local", "current"); err != nil || after.Identity != before.Identity {
				t.Fatalf("ambiguous request changed its source: %v", err)
			}
			for _, name := range []string{"next", "other"} {
				if _, err := deployment.ReadEnvironment("local", name); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("ambiguous request populated destination %q: %v", name, err)
				}
			}
		})
	}
}

// TestCLIEnvShowReportsIdentity verifies the human and machine output contracts.
func TestCLIEnvShowReportsIdentity(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("BASEHARBOR_ENVIRONMENT", "dev")
	t.Setenv("BASEHARBOR_TARGET", "local")
	record, err := deployment.CreateEnvironment("local", "dev")
	if err != nil {
		t.Fatal(err)
	}
	human := "Environment  dev\nID           " + record.Identity + "\nTarget       local\n"
	machineJSON := `{"contract_version":"v1","target":"local","environment_id":"` + record.Identity + `","environment_name":"dev"}` + "\n"
	for _, tt := range []struct {
		name string
		args []string
		want string
		exit int
	}{
		{name: "default", want: human},
		{name: "plain", args: []string{"--plain"}, want: human},
		{name: "no color", args: []string{"--no-color"}, want: human},
		{name: "quiet", args: []string{"--quiet"}, want: human},
		{name: "json flag", args: []string{"--json"}, want: machineJSON},
		{name: "short output", args: []string{"-o", "json"}, want: machineJSON},
		{name: "long output", args: []string{"--output", "json"}, want: machineJSON},
		{name: "plain json", args: []string{"--plain", "--json"}, want: machineJSON},
		{name: "invalid format", args: []string{"--output", "yaml"}, exit: 2},
		{name: "unknown environment", args: []string{"missing"}, exit: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var out, diagnostics bytes.Buffer
			args := append([]string{"env", "show"}, tt.args...)
			err := runWithIO(t.Context(), args, &out, &diagnostics)
			if cli.ExitCode(err) != tt.exit || out.String() != tt.want || diagnostics.Len() != 0 {
				t.Fatalf("%v: stdout %q, diagnostics %q, error %v (exit %d)", args, out.String(), diagnostics.String(), err, cli.ExitCode(err))
			}
		})
	}
}

func TestUnifiedEnvironmentWizardRoutes(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	ctx := testOperatorContext(t.Context())
	root := rootCommand()
	run := func(args ...string) []byte {
		t.Helper()
		var output, diagnostics bytes.Buffer
		if err := root.Execute(ctx, args, &output, &diagnostics); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, diagnostics.String())
		}
		return output.Bytes()
	}

	var created envWizardResult
	if err := json.Unmarshal(run("env", "new", "registry-probe", "--json"), &created); err != nil || created.EnvironmentID == "" {
		t.Fatalf("environment wizard did not create an identity: %+v, %v", created, err)
	}
	var shown envShowResult
	if err := json.Unmarshal(run("env", "show", "registry-probe", "--json"), &shown); err != nil || shown.EnvironmentID != created.EnvironmentID {
		t.Fatalf("environment show did not report the same identity: %+v, %v", shown, err)
	}

	var preview envDestroyPlanResult
	if err := json.Unmarshal(run("env", "destroy", "registry-probe", "--json"), &preview); err != nil || preview.Environment != "registry-probe" {
		t.Fatalf("environment destroy did not preview the registered environment: %+v, %v", preview, err)
	}
	var output, diagnostics bytes.Buffer
	err := root.Execute(ctx, []string{"env", "delete", "registry-probe", "--json"}, &output, &diagnostics)
	if cli.ExitCode(err) != 2 || !strings.Contains(err.Error(), `unknown command "delete"`) || output.Len() != 0 {
		t.Fatalf("retired env delete must fail before dispatch: %v, output %q", err, output.String())
	}
	if _, err := deployment.ReadEnvironment(created.Target, "registry-probe"); err != nil {
		t.Fatalf("preview changed the registered environment: %v", err)
	}
	if help := run("app", "setup", "env", "--help"); !bytes.Contains(help, []byte("baha app setup env")) {
		t.Fatalf("application environment setup help is missing:\n%s", help)
	}
}

func TestCLIEnvShowDoesNotAllocateMissingIdentity(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("BASEHARBOR_ENVIRONMENT", "missing")
	var out, errOut bytes.Buffer
	runErr := envWizardShow(t.Context(), []string{"--json"}, &out, &errOut)
	exists, err := deployment.EnvironmentStateExists("local", "missing")
	if err != nil {
		t.Fatal(err)
	}
	if exists || runErr == nil || out.Len() != 0 {
		t.Fatalf("show must reject a missing identity without creation or output: exists=%t err=%v output=%q", exists, runErr, out.String())
	}
}

func TestEnvWizardAuditDoesNotInferAuthorizationFromSuccess(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var diagnostics bytes.Buffer
	ctx := operatorauth.WithAuthorizationDecision(t.Context(), operatorauth.AuthorizationDecision{
		Operation: "env.new", Allowed: true,
		Context: operatorauth.OperationContext{Target: "local", Environment: "other"},
	})
	recordEnvironmentRegistryAudit(ctx, &diagnostics, "local", "env.new", "dev", "dev", "success", "environment created or opened")
	root, err := targetStateRoot("local")
	if err != nil {
		t.Fatal(err)
	}
	events, err := evidence.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.Operation == "env.new" && event.Environment == "dev" {
			if event.Outcome != "success" || event.AuthorizationResult != "" || event.Actor.Identity != "" {
				t.Fatalf("unexpected wizard event outcome=%q authorization=%q", event.Outcome, event.AuthorizationResult)
			}
			return
		}
	}
	t.Fatal("no audit event for the environment wizard")
}

func TestEnvWizardPromptRequiresExplicitRenameConfirmation(t *testing.T) {
	for _, test := range []struct {
		input string
		want  string
	}{
		{input: "staging\nyes\n", want: "staging"},
		{input: "staging\nn\n"},
		{input: "staging\n\n"},
		{input: "staging\n"},
		{input: "dev\n"},
		{input: "\n"},
	} {
		var output bytes.Buffer
		got, err := promptEnvRename(bufio.NewReader(strings.NewReader(test.input)), &output, "dev")
		if got != test.want || (test.want == "" && !errors.Is(err, io.EOF)) || (test.want != "" && err != nil) {
			t.Errorf("prompt %q returned %q, %v, want %q", test.input, got, err, test.want)
		}
	}
}
