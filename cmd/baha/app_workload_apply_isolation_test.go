package main

import (
	"context"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
)

// TestBuildIsolatedWorkloadEnvironmentSeparatesDeclaredSecrets is the card
// 0429-032 (runtime secret isolation) unit regression for the image-build
// environment split: arbitrary secrets.required/secrets.optional names that
// carry no detectable credential marker (APP_KEY, DB_DSN, JWT_KEY) are removed
// from the build environment as the primary control, and their values are
// collected for defense-in-depth scrubbing of build failure output. Empty
// values are not collected, and the source workload environment is not mutated.
func TestBuildIsolatedWorkloadEnvironmentSeparatesDeclaredSecrets(t *testing.T) {
	resolved := resolvedApplication{Manifest: application.Manifest{
		Secrets: application.SecretRequirements{
			Required: []application.SecretRequirement{{Name: "APP_KEY"}, {Name: "DB_DSN"}},
			Optional: []application.SecretRequirement{{Name: "JWT_KEY"}},
		},
	}}
	environment := map[string]string{
		"APP_KEY":           "s3cret-app-key",
		"DB_DSN":            "postgres://u:s3cret@db:5432/app",
		"JWT_KEY":           "",
		"WORKLOAD_APP_MODE": "workload-value",
	}

	buildEnv, credentialValues := buildIsolatedWorkloadEnvironment(resolved, environment)

	for _, name := range []string{"APP_KEY", "DB_DSN", "JWT_KEY"} {
		if _, present := buildEnv[name]; present {
			t.Fatalf("declared secret %s remained in the isolated build environment", name)
		}
	}
	if buildEnv["WORKLOAD_APP_MODE"] != "workload-value" {
		t.Fatal("non-credential workload configuration was dropped from the build environment")
	}
	if environment["APP_KEY"] != "s3cret-app-key" || environment["DB_DSN"] != "postgres://u:s3cret@db:5432/app" {
		t.Fatal("the source workload environment was mutated")
	}
	joined := strings.Join(credentialValues, "\n")
	if !strings.Contains(joined, "s3cret-app-key") || !strings.Contains(joined, "postgres://u:s3cret@db:5432/app") {
		t.Fatal("declared secret values were not collected for build-failure scrubbing")
	}
	for _, value := range credentialValues {
		if value == "" {
			t.Fatal("an empty secret value was collected for scrubbing")
		}
	}
}

// TestRebuildChangedServicesPassesDeclaredCredentialValuesToBuild pins the
// apply-path wiring of card 0429-032: rebuildChangedServices passes the
// isolated build environment (declared secret keys removed) together with the
// collected secret values to BuildProjectFilesSelectedProgress, so the runtime
// build scrub can redact those values from build failure output even though
// their keys carry no detectable credential marker.
func TestRebuildChangedServicesPassesDeclaredCredentialValuesToBuild(t *testing.T) {
	files := application.RuntimeFiles{Dir: t.TempDir()}
	if err := persistRepositoryWorkloadBuildState(files, map[string]string{"api": "old"}); err != nil {
		t.Fatal(err)
	}
	var gotEnvironment map[string]string
	var gotCredentialValues []string
	var built []string
	compose := &recordingBuildRuntime{build: func(_ context.Context, _, _ string, environment map[string]string, credentialValues []string, services []string, _ func(string), _ ...string) error {
		gotEnvironment = environment
		gotCredentialValues = credentialValues
		built = append(built, services...)
		return nil
	}}
	execution := &repositoryWorkloadExecution{
		compose:                          compose,
		files:                            files,
		workload:                         application.WorkloadFiles{Project: "isolation"},
		buildEnvironment:                 map[string]string{"WORKLOAD_APP_MODE": "workload-value"},
		buildEnvironmentCredentialValues: []string{"s3cret-app-key", "postgres://u:s3cret@db:5432/app"},
		buildFingerprints:                map[string]string{"api": "new"},
		beforeServices:                   map[string]struct{}{},
		buildChanged:                     map[string]struct{}{},
	}
	if err := execution.rebuildChangedServices(context.Background(), &discardWriter{}); err != nil {
		t.Fatal(err)
	}
	if len(built) != 1 || built[0] != "api" {
		t.Fatalf("rebuilds = %v, want [api]", built)
	}
	if _, present := gotEnvironment["APP_KEY"]; present {
		t.Fatal("a declared secret key reached the image-build environment")
	}
	if gotEnvironment["WORKLOAD_APP_MODE"] != "workload-value" {
		t.Fatal("non-credential workload configuration missing from the image-build environment")
	}
	joined := strings.Join(gotCredentialValues, "\n")
	if !strings.Contains(joined, "s3cret-app-key") || !strings.Contains(joined, "postgres://u:s3cret@db:5432/app") {
		t.Fatal("declared secret values were not passed to the image-build scrub path")
	}
}
