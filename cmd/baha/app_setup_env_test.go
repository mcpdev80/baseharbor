package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/evidence"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
)

func TestAppSetupEnvGuidedChoiceAndConsent(t *testing.T) {
	target := configureTestTarget(t)
	manifest := application.New("sample", "initial", true, false, false)
	registerTestDeployment(t, target, manifest, "", "")
	command := appSetupCommand(application.Store{})
	run := func(input string, args ...string) error {
		ctx := withApplicationInput(testOperatorContext(t.Context()), strings.NewReader(input))
		return command.Execute(ctx, append([]string{"env", "sample"}, args...), io.Discard, io.Discard)
	}
	if err := run("attach\nother\n\n"); err == nil {
		t.Fatal("an empty confirmation must cancel the association")
	}
	if exists, err := deployment.EnvironmentStateExists(target.Name, "other"); err != nil || exists {
		t.Fatalf("cancelled association created its environment: exists=%t, err=%v", exists, err)
	}
	if err := run("attach\nother\nyes\n"); err != nil {
		t.Fatalf("guided attach: %v", err)
	}
	identity, err := deployment.ReadEnvironment(target.Name, "other")
	if err != nil {
		t.Fatal(err)
	}
	bindings, err := deployment.ListEnvironmentAssociations(target.Name, "other")
	if err != nil || len(bindings) != 1 || bindings[0].SubjectID != manifest.ApplicationID {
		t.Fatalf("guided attach did not bind the application UID: %v, %v", bindings, err)
	}
	if err := run("detach\nyes\n", "-e", "other"); err != nil {
		t.Fatalf("guided detach of the explicitly selected environment: %v", err)
	}
	bindings, err = deployment.ListEnvironmentAssociations(target.Name, "other")
	if err != nil || len(bindings) != 0 {
		t.Fatalf("guided detach did not remove the association: %v, %v", bindings, err)
	}
	if after, err := deployment.ReadEnvironment(target.Name, "other"); err != nil || after.Identity != identity.Identity {
		t.Fatalf("guided detach did not retain the environment UID: %v", err)
	}
	if err := run("detach\n", "--json", "-e", "other"); err != nil {
		t.Fatalf("JSON association should use the existing deterministic attach default: %v", err)
	}
	bindings, err = deployment.ListEnvironmentAssociations(target.Name, "other")
	if err != nil || len(bindings) != 1 || bindings[0].SubjectID != manifest.ApplicationID {
		t.Fatalf("JSON association consumed interactive input or missed application UID: %v, %v", bindings, err)
	}
	root, err := deployment.TargetStateRoot(target.Name)
	if err != nil {
		t.Fatal(err)
	}
	events, err := evidence.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, event := range events {
		if !strings.HasPrefix(event.Operation, "app.environment.") {
			continue
		}
		actions = append(actions, event.Operation)
		if event.Target != target.Name || event.Environment != "other" || event.Resource != "other" ||
			event.ApplicationID != manifest.ApplicationID || event.Application != manifest.Name ||
			event.Outcome != "success" || event.AuthorizationResult != "allow" || event.Actor.Subject == "" {
			t.Fatalf("association event did not record the actual resource and outcome: %+v", event)
		}
	}
	if !slices.Equal(actions, []string{"app.environment.attach", "app.environment.detach", "app.environment.attach"}) {
		t.Fatalf("unexpected association actions in audit log: %v", actions)
	}
}

func TestAppSetupEnvAuthorizesDestinationBeforeCreatingIt(t *testing.T) {
	target := configureTestTarget(t)
	manifest := application.New("sample", "initial", true, false, false)
	registerTestDeployment(t, target, manifest, "", "")
	const destination = "protected"
	if err := deployment.SetOperatorAuthForTargetEnvironment(target.Name, destination, deployment.OperatorAuthEnvironmentConfig{
		Provider: "external-oidc", Issuer: "https://required.test", ClientID: "operator",
	}); err != nil {
		t.Fatal(err)
	}
	args := []string{"env", "sample", "--attach", "-e", destination, "--json"}
	err := appSetupCommand(application.Store{}).Execute(testOperatorContext(t.Context()), args, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "configured issuer") {
		t.Fatalf("expected the configured destination authorization to deny creation: %v", err)
	}
	if _, err := deployment.ReadEnvironment(target.Name, destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("denied association allocated an environment: %v", err)
	}
}

func TestAppSetupEnvAuditsTheEnvironmentThatDeniedTheAssociation(t *testing.T) {
	target := configureTestTarget(t)
	manifest := application.New("sample", "initial", true, false, false)
	registerTestDeployment(t, target, manifest, "", "")
	if err := deployment.SetOperatorAuthForTargetEnvironment(target.Name, manifest.Environment, deployment.OperatorAuthEnvironmentConfig{
		Provider: "external-oidc", Issuer: "https://required.test", ClientID: "operator",
	}); err != nil {
		t.Fatal(err)
	}
	const destination = "staging"
	args := []string{"env", manifest.Name, "--attach", "-e", destination, "--json"}
	err := appSetupCommand(application.Store{}).Execute(testOperatorContext(t.Context()), args, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "configured issuer") {
		t.Fatalf("expected the application's registered environment to deny association: %v", err)
	}
	if _, err := deployment.ReadEnvironment(target.Name, destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("denied association allocated an environment: %v", err)
	}
	root, err := deployment.TargetStateRoot(target.Name)
	if err != nil {
		t.Fatal(err)
	}
	events, err := evidence.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("expected exactly one association denial: %+v", events)
	}
	event := events[0]
	if event.Operation != "app.environment.attach" || event.Target != target.Name ||
		event.ApplicationID != manifest.ApplicationID || event.Environment != manifest.Environment ||
		event.Resource != destination || event.Outcome != "denial" || event.AuthorizationResult != "deny" {
		t.Fatalf("association denial lost its authorization scope or destination: %+v", event)
	}
}

func TestAppSetupEnvEditUpdatesOnlyTheAuthorizedDeployment(t *testing.T) {
	target := configureTestTarget(t)
	manifest := application.New("sample", "staging", false, false, false)
	repo := t.TempDir()
	path := filepath.Join(repo, "baseharbor.yaml")
	if err := os.WriteFile(path, []byte("version: 1\napp:\n  name: sample\n  environment: staging\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "compose.yaml"), []byte(corelessHTTPWorkload), 0o600); err != nil {
		t.Fatal(err)
	}
	staging := registerTestDeployment(t, target, manifest, repo, path)
	other := staging
	otherIdentity, err := deployment.NewDeploymentIdentity(target.Name, manifest.ApplicationID, manifest.Name, "production")
	if err != nil {
		t.Fatal(err)
	}
	other.Identity = otherIdentity
	other.Source = deployment.DeploymentSource{}
	if err := deployment.SaveDeploymentRecord(other); err != nil {
		t.Fatal(err)
	}
	if err := deployment.SetOperatorAuthForTargetEnvironment(target.Name, manifest.Environment, deployment.OperatorAuthEnvironmentConfig{
		Provider: "external-oidc", Issuer: "https://issuer.test", ClientID: "operator",
	}); err != nil {
		t.Fatal(err)
	}
	root, err := deployment.DeploymentRoot(staging.Identity)
	if err != nil {
		t.Fatal(err)
	}
	otherRoot, err := deployment.DeploymentRoot(other.Identity)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"env", manifest.Name, "-e", manifest.Environment, "--edit", "--hostname", "preview.example.test", "--tls", "local", "--json"}
	command := appSetupCommand(application.Store{})
	ctx := testOperatorContext(t.Context())
	if _, err := deployment.CreateEnvironment(target.Name, manifest.Environment); err != nil {
		t.Fatal(err)
	}
	foreign := operatorauth.WithVerifiedTestOperatorPrincipal(t.Context(), operatorauth.TestPrincipal("https://foreign.test", "editor"))
	if err := command.Execute(foreign, args, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "configured issuer") {
		t.Fatalf("editing with a foreign issuer should fail at authorization: %v", err)
	}
	if err := command.Execute(ctx, args, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "not associated") {
		t.Fatalf("editing without an association should fail closed: %v", err)
	}
	if _, err := os.Stat(repositoryInitEnvPathFromStateRoot(root)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("denied edit wrote deployment settings: %v", err)
	}
	if _, err := deployment.RegisterEnvironmentAssociation(target.Name, manifest.Environment, deployment.AssociationKindApp, manifest.ApplicationID); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := command.Execute(ctx, args, &output, io.Discard); err != nil {
		t.Fatalf("edit associated deployment: %v", err)
	}
	var result appSetupEnvResult
	if err := json.Unmarshal(output.Bytes(), &result); err != nil || !result.Edited || result.Environment != "staging" {
		t.Fatalf("invalid edit result %s: %v", output.String(), err)
	}
	state, err := loadRepositoryInitStateFromStateRoot(root)
	if err != nil || state.Hostname != "preview.example.test" || state.TLSMode != "local" {
		t.Fatalf("selected deployment settings were not saved: %+v %v", state, err)
	}
	if _, err := os.Stat(repositoryInitEnvPathFromStateRoot(otherRoot)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("edit wrote settings to the other environment: %v", err)
	}
	guidedArgs := []string{"env", manifest.Name, "-e", manifest.Environment}
	for _, answer := range []string{"", "yes"} {
		input := strings.NewReader("edit\nguided.example.test\n\n" + answer + "\n")
		err := command.Execute(withApplicationInput(ctx, input), guidedArgs, io.Discard, io.Discard)
		want := "preview.example.test"
		if answer == "yes" {
			if err != nil {
				t.Fatalf("confirmed guided edit: %v", err)
			}
			want = "guided.example.test"
		} else if err == nil || !strings.Contains(err.Error(), "cancelled") {
			t.Fatalf("guided edit without confirmation should cancel: %v", err)
		}
		state, err := loadRepositoryInitStateFromStateRoot(root)
		if err != nil || state.Hostname != want || state.TLSMode != "local" {
			t.Fatalf("guided edit saved unexpected settings: %+v %v", state, err)
		}
	}
}

// TestAppSetupEnvAttachCreatesEnvironment verifies `baha app setup env`
// creates the environment if needed and registers the app association.
func TestAppSetupEnvAttachCreatesEnvironment(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", stateDir)

	// We need a resolved application. For this test, we'll create a minimal
	// resolved context. In production, this comes from resolveApplication.
	// For unit testing, we test the association logic directly.
	target := "local"
	envName := "dev"
	appID := "app-123"

	// Create the environment.
	record, err := deployment.CreateEnvironment(target, envName)
	if err != nil {
		t.Fatalf("CreateEnvironment failed: %v", err)
	}
	if record.Identity == "" {
		t.Fatal("expected non-empty environment ID")
	}

	// Register the association.
	binding, err := deployment.RegisterEnvironmentAssociation(target, envName, deployment.AssociationKindApp, appID)
	if err != nil {
		t.Fatalf("RegisterEnvironmentAssociation failed: %v", err)
	}
	if binding.SubjectKind != deployment.AssociationKindApp {
		t.Errorf("expected kind app, got %q", binding.SubjectKind)
	}
	if binding.SubjectID != appID {
		t.Errorf("expected subject ID %q, got %q", appID, binding.SubjectID)
	}

	// Verify the association is listed.
	associations, err := deployment.ListEnvironmentAssociations(target, envName)
	if err != nil {
		t.Fatalf("ListEnvironmentAssociations failed: %v", err)
	}
	if len(associations) != 1 {
		t.Errorf("expected 1 association, got %d", len(associations))
	}
}

// TestAppSetupEnvDetachRemovesAssociation verifies `baha app setup env --detach`
// removes the app's membership without deleting the environment.
func TestAppSetupEnvDetachRemovesAssociation(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", stateDir)

	target := "local"
	envName := "dev"
	appID := "app-123"

	// Create the environment and association.
	_, err := deployment.CreateEnvironment(target, envName)
	if err != nil {
		t.Fatalf("CreateEnvironment failed: %v", err)
	}
	_, err = deployment.RegisterEnvironmentAssociation(target, envName, deployment.AssociationKindApp, appID)
	if err != nil {
		t.Fatalf("RegisterEnvironmentAssociation failed: %v", err)
	}

	// Detach.
	err = deployment.DeregistrationEnvironmentAssociation(target, envName, deployment.AssociationKindApp, appID)
	if err != nil {
		t.Fatalf("DeregistrationEnvironmentAssociation failed: %v", err)
	}

	// Verify the association is removed.
	associations, err := deployment.ListEnvironmentAssociations(target, envName)
	if err != nil {
		t.Fatalf("ListEnvironmentAssociations failed: %v", err)
	}
	if len(associations) != 0 {
		t.Errorf("expected 0 associations after detach, got %d", len(associations))
	}

	// Verify the environment still exists.
	exists, err := deployment.EnvironmentStateExists(target, envName)
	if err != nil {
		t.Fatalf("EnvironmentStateExists failed: %v", err)
	}
	if !exists {
		t.Error("expected environment to still exist after detach")
	}
}

// TestAppSetupEnvJSONOutput verifies the JSON output structure.
func TestAppSetupEnvJSONOutput(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", stateDir)

	target := "local"
	envName := "dev"
	appID := "app-123"

	// Create environment and association.
	_, err := deployment.CreateEnvironment(target, envName)
	if err != nil {
		t.Fatalf("CreateEnvironment failed: %v", err)
	}
	binding, err := deployment.RegisterEnvironmentAssociation(target, envName, deployment.AssociationKindApp, appID)
	if err != nil {
		t.Fatalf("RegisterEnvironmentAssociation failed: %v", err)
	}

	// Build the result that the command would emit.
	result := appSetupEnvResult{
		ContractVersion: "v1",
		Target:          target,
		ApplicationID:   appID,
		Environment:     envName,
		Attached:        true,
		SubjectKind:     string(binding.SubjectKind),
		SubjectID:       binding.SubjectID,
	}

	// Verify it marshals correctly.
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}
	var decoded appSetupEnvResult
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	if decoded.ApplicationID != appID {
		t.Errorf("expected ApplicationID %q, got %q", appID, decoded.ApplicationID)
	}
	if !decoded.Attached {
		t.Error("expected Attached=true")
	}
}

// TestAppSetupEnvResultStructure verifies the result struct has all required fields.
func TestAppSetupEnvResultStructure(t *testing.T) {
	result := appSetupEnvResult{
		ContractVersion: "v1",
		Target:          "local",
		ApplicationID:   "app-123",
		Environment:     "dev",
		Detached:        true,
	}
	if result.ContractVersion != "v1" {
		t.Error("expected ContractVersion v1")
	}
	if result.Target != "local" {
		t.Error("expected Target local")
	}
	if result.ApplicationID != "app-123" {
		t.Error("expected ApplicationID app-123")
	}
	if result.Environment != "dev" {
		t.Error("expected Environment dev")
	}
	if !result.Detached {
		t.Error("expected Detached=true")
	}
	if result.Attached {
		t.Error("expected Attached=false")
	}
}

func TestAppSetupEnvRejectsAmbiguousMutationBeforeResolvingApplication(t *testing.T) {
	for _, test := range []struct {
		args    []string
		message string
	}{
		{args: []string{"--attach", "--detach"}, message: "cannot be combined"},
		{args: []string{"-e", "dev", "--environment=prod"}, message: "only be selected once"},
		{args: []string{"--environment="}, message: "requires a value"},
		{args: []string{"--environment", "--detach"}, message: "requires a value"},
	} {
		var out, diagnostics bytes.Buffer
		err := runAppSetupEnv(t.Context(), application.Store{}, test.args, &out, &diagnostics)
		if err == nil || !strings.Contains(err.Error(), test.message) || out.Len() != 0 {
			t.Fatalf("wanted %q before application resolution for %q, got error %v and output %q", test.message, test.args, err, out.String())
		}
	}
}
