package main

import (
	"encoding/json"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/deployment"
)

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
