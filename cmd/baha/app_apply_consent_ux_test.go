package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/machine"
)

// TestApplyFromRepositoryWithNameShowsBetterDiagnosis tests that when a user
// runs `baha app apply j-commerce` from inside a repository that contains
// baseharbor.yaml, but the application "j-commerce" is not registered, the
// error message distinguishes between:
// 1. No application registered with that name
// 2. A manifest exists in the current repository but with a different name
//
// Red-first: this test fails on baseline because the current error message
// says "application j-commerce has no registered deployment" without explaining
// that a manifest was found in the repository.
func TestApplyFromRepositoryWithNameShowsBetterDiagnosis(t *testing.T) {
	configureTestTarget(t)
	
	// Create a repository with a manifest named "demo"
	repoDir := t.TempDir()
	manifestPath := filepath.Join(repoDir, application.RepositoryManifestName)
	m := application.WithWorkloadComponents(
		application.New("demo", "dev", false, false, false),
		"demo-app",
	)
	mustWriteInitializedAuthoredManifest(t, manifestPath, m)
	
	// Change to the repository directory
	originalDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(originalDir)
	
	if err := os.Chdir(repoDir); err != nil {
		t.Fatal(err)
	}
	
	// Try to resolve an application with a DIFFERENT name ("j-commerce")
	// This should fail, but with a better error message that mentions the
	// manifest found in the repository
	ctx := context.Background()
	
	_, err = resolveApplication(ctx, application.DefaultStore(), []string{"j-commerce"}, "apply")
	if err == nil {
		t.Fatal("expected error when resolving unregistered application name")
	}
	
	// Check that the error is the expected "not found" error
	var machineErr *machine.Error
	if !errors.As(err, &machineErr) {
		t.Fatalf("expected machine.Error, got %T: %v", err, err)
	}
	
	if machineErr.Code != machine.ErrorNotFound {
		t.Fatalf("expected ErrorNotFound, got %s", machineErr.Code)
	}
	
	// Red-first check: the error message should mention that a manifest
	// exists in the current repository but with a different name.
	// This is what we want to improve.
	if !strings.Contains(machineErr.Message, "repository") {
		t.Errorf("error message should mention repository context, got: %s", machineErr.Message)
	}
	
	// The error should be actionable: tell the user what manifests are available
	if !strings.Contains(machineErr.Next, "demo") {
		t.Errorf("error should suggest available manifests, got Next: %s", machineErr.Next)
	}
}

// TestApplyWithoutNameResolvesRepositoryManifest tests the baseline behavior:
// `baha app apply` without a name resolves the manifest in the current
// repository. This is the working case that the issue contrasts with the
// named variant.
func TestApplyWithoutNameResolvesRepositoryManifest(t *testing.T) {
	configureTestTarget(t)
	
	// Create a repository with a manifest
	repoDir := t.TempDir()
	manifestPath := filepath.Join(repoDir, application.RepositoryManifestName)
	m := application.WithWorkloadComponents(
		application.New("demo", "dev", false, false, false),
		"demo-app",
	)
	mustWriteInitializedAuthoredManifest(t, manifestPath, m)
	
	originalDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(originalDir)
	
	if err := os.Chdir(repoDir); err != nil {
		t.Fatal(err)
	}
	
	// Resolve without a name: should find the manifest
	ctx := context.Background()
	resolved, err := resolveApplication(ctx, application.DefaultStore(), nil, "apply")
	if err != nil {
		t.Fatalf("resolveApplication without name should succeed: %v", err)
	}
	
	// Verify it found the repository manifest
	if !resolved.FromRepository {
		t.Error("expected FromRepository=true when resolving from repository")
	}
	
	if resolved.Manifest.Name != "demo" {
		t.Errorf("expected manifest name 'demo', got %q", resolved.Manifest.Name)
	}
	
	if resolved.RepositoryRoot == "" {
		t.Error("expected RepositoryRoot to be set")
	}
}

// TestConsentPromptSeparation tests that the candidate consent prompt clearly
// separates the candidate display from the confirmation requirement.
//
// Red-first: the current prompt shows the candidate and says "Re-run with
// --confirm-candidate", but does not explicitly state that this is a separate
// approval step. This test verifies we improve that UX.
func TestConsentPromptSeparation(t *testing.T) {
	r := repoCandidateFixture(t)
	
	var prompt strings.Builder
	promptConfirmCandidateSubmission(context.Background(), r, &prompt)
	
	output := prompt.String()
	
	// Should show the candidate identity
	if !strings.Contains(output, "Candidate to bind") {
		t.Error("prompt should show candidate header")
	}
	
	// Should show the digest
	_, revision := candidateSubmissionForResolvedApp(context.Background(), r)
	if revision == "" {
		t.Fatal("no revision computed")
	}
	
	if !strings.Contains(output, revision) {
		t.Errorf("prompt should contain the digest %q, got: %s", revision, output)
	}
	
	// Red-first check: the prompt should clearly separate the display from
	// the action required. It should say something like:
	// - "This candidate requires explicit confirmation"
	// - "To proceed, re-run with..."
	// The current prompt only says "Re-run with --confirm-candidate"
	
	if !strings.Contains(output, "requires") || !strings.Contains(output, "confirmation") {
		t.Errorf("prompt should explain that confirmation is required, got: %s", output)
	}
}

// TestApplyWithNameInsideRepositorySuggestsCorrectName tests that when a user
// runs `baha app apply wrong-name` inside a repository with "demo" manifest,
// the error suggests the correct name.
func TestApplyWithNameInsideRepositorySuggestsCorrectName(t *testing.T) {
	configureTestTarget(t)
	
	repoDir := t.TempDir()
	manifestPath := filepath.Join(repoDir, application.RepositoryManifestName)
	m := application.WithWorkloadComponents(
		application.New("demo", "dev", false, false, false),
		"demo-app",
	)
	mustWriteInitializedAuthoredManifest(t, manifestPath, m)
	
	originalDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(originalDir)
	
	if err := os.Chdir(repoDir); err != nil {
		t.Fatal(err)
	}
	
	ctx := context.Background()
	
	// Try to apply with wrong name
	_, err = resolveApplication(ctx, application.DefaultStore(), []string{"wrong-name"}, "apply")
	if err == nil {
		t.Fatal("expected error for wrong application name")
	}
	
	var machineErr *machine.Error
	if !errors.As(err, &machineErr) {
		t.Fatalf("expected machine.Error, got %T: %v", err, err)
	}
	
	// Should mention the manifest that was found
	if !strings.Contains(machineErr.Message, "manifest") && !strings.Contains(machineErr.Message, "repository") {
		t.Errorf("error should explain manifest/repository context: %s", machineErr.Message)
	}
	
	// Should suggest the correct name or show what's available
	if !strings.Contains(machineErr.Next, "demo") && !strings.Contains(machineErr.Message, "demo") {
		t.Errorf("error should help user find correct name, got: %s / Next: %s", machineErr.Message, machineErr.Next)
	}
}