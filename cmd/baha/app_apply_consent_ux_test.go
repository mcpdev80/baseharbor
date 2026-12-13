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

	// Apply-specific check: the guidance should suggest deployment
	if !strings.Contains(machineErr.Next, "apply") {
		t.Errorf("apply diagnosis should suggest deployment via apply, got Next: %s", machineErr.Next)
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

// TestApplyDiagnosisPropagatesRepositoryManifestError tests that the
// name-mismatch diagnosis never turns a real repository-manifest problem into a
// plain "not found".
//
// The diagnosis probe calls application.ResolveRepositoryEnvironment only to
// enrich a "not found" with the manifest name the repository actually carries.
// That probe can itself fail for reasons unrelated to the requested NAME — a
// malformed manifest, or several environment manifests with no explicit
// environment selected. Treating every probe failure as "no manifest here"
// reports a misleading plain not-found and hides the actionable repair, which
// is the same class of wrong diagnosis this card removes. Only
// ErrRepositoryManifestNotFound may fall through to the original error; every
// other probe failure must reach the operator.
func TestApplyDiagnosisPropagatesRepositoryManifestError(t *testing.T) {
	configureTestTarget(t)

	// An unusable repository manifest: it exists, but cannot be parsed. A
	// plain not-found here would hide that the manifest is broken.
	const brokenManifest = "name: demo\n\tbad-indent: true\n"

	t.Run("malformed manifest", func(t *testing.T) {
		repoDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(repoDir, application.RepositoryManifestName), []byte(brokenManifest), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Chdir(repoDir)
		t.Setenv("BASEHARBOR_ENVIRONMENT", "")

		_, err := resolveApplication(context.Background(), application.DefaultStore(), []string{"j-commerce"}, "apply")
		if err == nil {
			t.Fatal("expected error when the repository manifest is malformed")
		}

		// A repository manifest exists, so this must never be presented as a
		// plain "no registered deployment" not-found.
		var machineErr *machine.Error
		if errors.As(err, &machineErr) && machineErr.CauseCode == "application_deployment_not_found" {
			t.Fatalf("malformed repository manifest reported as plain not-found: %v", err)
		}

		// The operator must be told the manifest is unreadable.
		if !strings.Contains(err.Error(), "baseharbor.yaml") {
			t.Fatalf("error should name the unreadable repository manifest, got: %v", err)
		}
	})

	t.Run("ambiguous environment manifests", func(t *testing.T) {
		repoDir := t.TempDir()
		for _, env := range []string{"dev", "prod"} {
			envDir := filepath.Join(repoDir, "envs", env)
			if err := os.MkdirAll(envDir, 0o700); err != nil {
				t.Fatal(err)
			}
			m := application.WithWorkloadComponents(
				application.New("demo-"+env, env, false, false, false),
				"demo-app",
			)
			mustWriteInitializedAuthoredManifest(t, filepath.Join(envDir, application.RepositoryManifestName), m)
		}
		t.Chdir(repoDir)
		t.Setenv("BASEHARBOR_ENVIRONMENT", "")

		_, err := resolveApplication(context.Background(), application.DefaultStore(), []string{"j-commerce"}, "apply")
		if err == nil {
			t.Fatal("expected error when no environment selects one of several manifests")
		}

		// The repair is actionable and must survive: which environment to pick.
		if !strings.Contains(err.Error(), "multiple environment manifests") {
			t.Fatalf("ambiguous environment manifests were swallowed, got: %v", err)
		}
		if !strings.Contains(err.Error(), "--environment") {
			t.Fatalf("error should carry the -e/--environment repair, got: %v", err)
		}
	})
}

// TestShowPlanPreflightDiagnosisDoesNotPushDeployment tests that when a user
// runs `baha app show`, `baha app plan`, or `baha app preflight` with a name
// that doesn't match any registered deployment, but a repository manifest
// exists with a different name, the diagnosis does not push deployment.
// Only apply should receive explicit deployment suggestions.
func TestShowPlanPreflightDiagnosisDoesNotPushDeployment(t *testing.T) {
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
	commands := []string{"show", "plan", "preflight"}

	for _, cmd := range commands {
		t.Run(cmd, func(t *testing.T) {
			_, err := resolveApplication(ctx, application.DefaultStore(), []string{"wrong-name"}, cmd)
			if err == nil {
				t.Fatalf("expected error for %s with wrong application name", cmd)
			}

			var machineErr *machine.Error
			if !errors.As(err, &machineErr) {
				t.Fatalf("expected machine.Error, got %T: %v", err, err)
			}

			if machineErr.Code != machine.ErrorNotFound {
				t.Fatalf("expected ErrorNotFound for %s, got %s", cmd, machineErr.Code)
			}

			// Should mention the manifest/repository context
			if !strings.Contains(machineErr.Message, "manifest") && !strings.Contains(machineErr.Message, "repository") {
				t.Errorf("%s error should explain manifest/repository context: %s", cmd, machineErr.Message)
			}

			// Should NOT push deployment: no "apply" suggestion in Next.
			// Check case-insensitively so "or run 'baha app apply'" is also caught.
			if strings.Contains(strings.ToLower(machineErr.Next), "baha app apply") {
				t.Errorf("%s diagnosis should not push deployment, got Next: %s", cmd, machineErr.Next)
			}

			// Should still be helpful: mention the repository manifest name
			if !strings.Contains(machineErr.Next, "demo") && !strings.Contains(machineErr.Message, "demo") {
				t.Errorf("%s error should help user understand available manifests, got: %s / Next: %s", cmd, machineErr.Message, machineErr.Next)
			}
		})
	}
}

// TestApplyWithNameMatchingManifestNotMisreportedAsMismatch tests that when a
// user runs `baha app apply demo` inside a repository whose manifest is also
// named "demo" (but no deployment is registered on the target), the error does
// NOT claim a name mismatch. The name is correct; the application simply has
// not been deployed yet.
func TestApplyWithNameMatchingManifestNotMisreportedAsMismatch(t *testing.T) {
	configureTestTarget(t)

	repoDir := t.TempDir()
	manifestPath := filepath.Join(repoDir, application.RepositoryManifestName)
	m := application.WithWorkloadComponents(
		application.New("demo", "dev", false, false, false),
		"demo-app",
	)
	mustWriteInitializedAuthoredManifest(t, manifestPath, m)

	t.Chdir(repoDir)
	t.Setenv("BASEHARBOR_ENVIRONMENT", "")

	ctx := context.Background()

	_, err := resolveApplication(ctx, application.DefaultStore(), []string{"demo"}, "apply")
	if err == nil {
		t.Fatal("expected error when applying a named app that has no registered deployment")
	}

	var machineErr *machine.Error
	if !errors.As(err, &machineErr) {
		t.Fatalf("expected machine.Error, got %T: %v", err, err)
	}

	// The cause must be plain not-found, NOT a name mismatch.
	if machineErr.CauseCode == "application_name_mismatch_in_repository" {
		t.Errorf("name %q matches the repository manifest, so the error must not claim a mismatch: %+v", "demo", machineErr)
	}
	if machineErr.CauseCode != "application_deployment_not_found" {
		t.Errorf("expected application_deployment_not_found, got %q", machineErr.CauseCode)
	}

	// The message should still be informative: mention that the repository has
	// a manifest.
	if !strings.Contains(machineErr.Message, "repository") && !strings.Contains(machineErr.Message, "manifest") {
		t.Errorf("error should mention the repository manifest, got: %s", machineErr.Message)
	}

	// For apply, the guidance should suggest deployment.
	if !strings.Contains(machineErr.Next, "apply") {
		t.Errorf("apply diagnosis should suggest deployment via apply, got Next: %s", machineErr.Next)
	}

	// Resource must include the environment when set.
	if machineErr.Resource == "" {
		t.Error("expected non-empty Resource in the error")
	}
}

// TestApplyWithNameMatchingManifestAndEnvironment tests the same name-matches
// case with an explicit environment, verifying the Resource includes it.
func TestApplyWithNameMatchingManifestAndEnvironment(t *testing.T) {
	configureTestTarget(t)

	repoDir := t.TempDir()
	manifestPath := filepath.Join(repoDir, application.RepositoryManifestName)
	m := application.WithWorkloadComponents(
		application.New("demo", "dev", false, false, false),
		"demo-app",
	)
	mustWriteInitializedAuthoredManifest(t, manifestPath, m)

	t.Chdir(repoDir)
	t.Setenv("BASEHARBOR_ENVIRONMENT", "dev")

	ctx := context.Background()

	_, err := resolveApplication(ctx, application.DefaultStore(), []string{"demo"}, "apply")
	if err == nil {
		t.Fatal("expected error when applying a named app that has no registered deployment")
	}

	var machineErr *machine.Error
	if !errors.As(err, &machineErr) {
		t.Fatalf("expected machine.Error, got %T: %v", err, err)
	}

	// Must not claim a name mismatch.
	if machineErr.CauseCode == "application_name_mismatch_in_repository" {
		t.Errorf("name %q matches the manifest, must not claim mismatch: %+v", "demo", machineErr)
	}

	// Resource should include the environment.
	if !strings.Contains(machineErr.Resource, "dev") {
		t.Errorf("Resource should include the environment when set, got: %s", machineErr.Resource)
	}

	// Message should mention the environment.
	if !strings.Contains(machineErr.Message, "dev") {
		t.Errorf("Message should mention the environment, got: %s", machineErr.Message)
	}
}

// TestShowWithNameMatchingManifestDoesNotPushDeployment verifies that
// inspection commands (show/plan/preflight) with a name that matches the
// repository manifest get a neutral diagnostic without suggesting deployment.
func TestShowWithNameMatchingManifestDoesNotPushDeployment(t *testing.T) {
	configureTestTarget(t)

	repoDir := t.TempDir()
	manifestPath := filepath.Join(repoDir, application.RepositoryManifestName)
	m := application.WithWorkloadComponents(
		application.New("demo", "dev", false, false, false),
		"demo-app",
	)
	mustWriteInitializedAuthoredManifest(t, manifestPath, m)

	t.Chdir(repoDir)
	t.Setenv("BASEHARBOR_ENVIRONMENT", "")

	ctx := context.Background()

	for _, cmd := range []string{"show", "plan", "preflight"} {
		t.Run(cmd, func(t *testing.T) {
			_, err := resolveApplication(ctx, application.DefaultStore(), []string{"demo"}, cmd)
			if err == nil {
				t.Fatalf("expected error for %s with unregistered app name", cmd)
			}

			var machineErr *machine.Error
			if !errors.As(err, &machineErr) {
				t.Fatalf("expected machine.Error, got %T: %v", err, err)
			}

			// Must not claim a name mismatch.
			if machineErr.CauseCode == "application_name_mismatch_in_repository" {
				t.Errorf("%s: name matches manifest, must not claim mismatch: %+v", cmd, machineErr)
			}

			// Must NOT push deployment.
			if strings.Contains(strings.ToLower(machineErr.Next), "baha app apply") {
				t.Errorf("%s diagnosis should not push deployment, got Next: %s", cmd, machineErr.Next)
			}
		})
	}
}
