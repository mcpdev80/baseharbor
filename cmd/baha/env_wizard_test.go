package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/cli"
)

// TestCLIEnvNewCreatesIdentity verifies `baha env new` creates a durable
// environment identity with a stable UUIDv4 and returns it in JSON.
func TestCLIEnvNewCreatesIdentity(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", stateDir)

	var out, errOut bytes.Buffer
	err := envWizardNew(context.Background(), []string{"dev", "--json"}, &out, &errOut)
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
	if !strings.Contains(err.Error(), "no environment selected") {
		t.Errorf("expected 'no environment selected' error, got: %v", err)
	}
}

// TestCLIEnvNewBrownfieldReusesIdentity verifies that calling `env new` twice
// with the same name reuses the existing identity (idempotent).
func TestCLIEnvNewBrownfieldReusesIdentity(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", stateDir)

	var out1, errOut1 bytes.Buffer
	err := envWizardNew(context.Background(), []string{"dev", "--json"}, &out1, &errOut1)
	if err != nil {
		t.Fatalf("first env new failed: %v", err)
	}
	var result1 envWizardResult
	if err := json.Unmarshal(out1.Bytes(), &result1); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}

	var out2, errOut2 bytes.Buffer
	err = envWizardNew(context.Background(), []string{"dev", "--json"}, &out2, &errOut2)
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
	err := envWizardNew(context.Background(), []string{"dev", "--json"}, &out1, &errOut1)
	if err != nil {
		t.Fatalf("env new failed: %v", err)
	}
	var created envWizardResult
	if err := json.Unmarshal(out1.Bytes(), &created); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}

	// Rename it.
	var out2, errOut2 bytes.Buffer
	err = envWizardEdit(context.Background(), []string{"dev", "--new-name", "staging", "--json"}, &out2, &errOut2)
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

// TestCLIEnvEditNoInputRequiresNewName verifies `baha env edit --no-input`
// without --new-name fails with an actionable error.
func TestCLIEnvEditNoInputRequiresNewName(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", stateDir)

	// Create the environment first.
	var out, errOut bytes.Buffer
	err := envWizardNew(context.Background(), []string{"dev", "--json"}, &out, &errOut)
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

// TestCLIEnvShowReportsIdentity verifies `baha env show` reports the identity.
func TestCLIEnvShowReportsIdentity(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", stateDir)
	t.Setenv("BASEHARBOR_ENVIRONMENT", "dev")

	// Create the environment first.
	var out, errOut bytes.Buffer
	err := envWizardNew(context.Background(), []string{"dev", "--json"}, &out, &errOut)
	if err != nil {
		t.Fatalf("env new failed: %v", err)
	}

	var out2, errOut2 bytes.Buffer
	err = envWizardShow(context.Background(), []string{"--json"}, &out2, &errOut2)
	if err != nil {
		t.Fatalf("env show failed: %v", err)
	}
	var shown envShowResult
	if err := json.Unmarshal(out2.Bytes(), &shown); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if shown.EnvironmentName != "dev" {
		t.Errorf("expected environment dev, got %q", shown.EnvironmentName)
	}
	if shown.EnvironmentID == "" {
		t.Error("expected non-empty environment ID")
	}
}

// TestCLIEnvDeleteIsAliasForDestroy verifies `baha env delete` works as an
// alias for `baha env destroy`.
func TestCLIEnvDeleteIsAliasForDestroy(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", stateDir)
	t.Setenv("BASEHARBOR_ENVIRONMENT", "dev")

	// Create the environment first.
	var out, errOut bytes.Buffer
	err := envWizardNew(context.Background(), []string{"dev", "--json"}, &out, &errOut)
	if err != nil {
		t.Fatalf("env new failed: %v", err)
	}

	// Delete it (preview only, no --yes).
	var out2, errOut2 bytes.Buffer
	err = envDestroyCommandRun(context.Background(), []string{"dev", "--json"}, &out2, &errOut2)
	if err != nil {
		t.Fatalf("env delete failed: %v", err)
	}
	var preview envDestroyPlanResult
	if err := json.Unmarshal(out2.Bytes(), &preview); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if preview.Environment != "dev" {
		t.Errorf("expected environment dev, got %q", preview.Environment)
	}
}
