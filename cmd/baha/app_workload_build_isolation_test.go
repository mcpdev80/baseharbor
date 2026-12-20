package main

import (
	"slices"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
)

// requireMapEqual fails the test when got differs from want, reporting the
// offending keys without printing secret values into test output.
func requireMapEqual(t *testing.T, want, got map[string]string) {
	t.Helper()
	if len(want) != len(got) {
		t.Fatalf("environment size = %d, want %d", len(got), len(want))
	}
	for key, wantValue := range want {
		gotValue, ok := got[key]
		if !ok {
			t.Fatalf("environment key %q missing", key)
		}
		if gotValue != wantValue {
			t.Fatalf("environment key %q = %q, want %q", key, gotValue, wantValue)
		}
	}
}

// requireContainsValue fails the test when values does not contain want.
func requireContainsValue(t *testing.T, values []string, want string) {
	t.Helper()
	if !slices.Contains(values, want) {
		t.Fatalf("credential values do not contain the expected value (len=%d)", len(values))
	}
}

// requireAbsentKey fails the test when the key is present in environment.
func requireAbsentKey(t *testing.T, environment map[string]string, key string) {
	t.Helper()
	if _, ok := environment[key]; ok {
		t.Fatalf("environment unexpectedly contains key %q", key)
	}
}

// TestBuildIsolatedWorkloadEnvironmentNoSecrets tests that when no secrets are
// declared, the build environment is the full workload environment unchanged.
func TestBuildIsolatedWorkloadEnvironmentNoSecrets(t *testing.T) {
	resolved := resolvedApplication{
		Manifest: application.Manifest{
			Secrets: application.SecretRequirements{
				Required: []application.SecretRequirement{},
				Optional: []application.SecretRequirement{},
			},
		},
	}

	environment := map[string]string{
		"WORKLOAD_MODE": "production",
		"WORKLOAD_PORT": "8080",
		"DATABASE_HOST": "db.example.com",
	}

	buildEnv, credentialValues := buildIsolatedWorkloadEnvironment(resolved, environment)

	// Build environment should be unchanged.
	requireMapEqual(t, environment, buildEnv)
	// No credential values should be collected.
	if len(credentialValues) != 0 {
		t.Fatalf("credential values collected without declared secrets: %d", len(credentialValues))
	}
}

// TestBuildIsolatedWorkloadEnvironmentWithRequiredSecrets tests that required
// secrets are excluded from the build environment and their values are collected.
func TestBuildIsolatedWorkloadEnvironmentWithRequiredSecrets(t *testing.T) {
	resolved := resolvedApplication{
		Manifest: application.Manifest{
			Secrets: application.SecretRequirements{
				Required: []application.SecretRequirement{
					{Name: "DATABASE_PASSWORD"},
					{Name: "API_KEY"},
				},
				Optional: []application.SecretRequirement{},
			},
		},
	}

	environment := map[string]string{
		"WORKLOAD_MODE":     "production",
		"WORKLOAD_PORT":     "8080",
		"DATABASE_PASSWORD": "super-secret-password-123",
		"API_KEY":           "api-key-xyz-789",
		"DATABASE_HOST":     "db.example.com",
	}

	buildEnv, credentialValues := buildIsolatedWorkloadEnvironment(resolved, environment)

	// Build environment should exclude the secrets.
	if buildEnv["WORKLOAD_MODE"] != "production" {
		t.Fatalf("WORKLOAD_MODE = %q, want %q", buildEnv["WORKLOAD_MODE"], "production")
	}
	if buildEnv["WORKLOAD_PORT"] != "8080" {
		t.Fatalf("WORKLOAD_PORT = %q, want %q", buildEnv["WORKLOAD_PORT"], "8080")
	}
	if buildEnv["DATABASE_HOST"] != "db.example.com" {
		t.Fatalf("DATABASE_HOST = %q, want %q", buildEnv["DATABASE_HOST"], "db.example.com")
	}
	requireAbsentKey(t, buildEnv, "DATABASE_PASSWORD")
	requireAbsentKey(t, buildEnv, "API_KEY")

	// Credential values should be collected (order may vary due to map iteration).
	if len(credentialValues) != 2 {
		t.Fatalf("credential values count = %d, want 2", len(credentialValues))
	}
	requireContainsValue(t, credentialValues, "super-secret-password-123")
	requireContainsValue(t, credentialValues, "api-key-xyz-789")
}

// TestBuildIsolatedWorkloadEnvironmentWithOptionalSecrets tests that optional
// secrets are also excluded from the build environment and their values collected.
func TestBuildIsolatedWorkloadEnvironmentWithOptionalSecrets(t *testing.T) {
	resolved := resolvedApplication{
		Manifest: application.Manifest{
			Secrets: application.SecretRequirements{
				Required: []application.SecretRequirement{},
				Optional: []application.SecretRequirement{
					{Name: "OPTIONAL_TOKEN"},
					{Name: "TELEMETRY_KEY"},
				},
			},
		},
	}

	environment := map[string]string{
		"WORKLOAD_MODE":  "development",
		"OPTIONAL_TOKEN": "optional-token-456",
		"TELEMETRY_KEY":  "telemetry-key-789",
		"LOG_LEVEL":      "debug",
	}

	buildEnv, credentialValues := buildIsolatedWorkloadEnvironment(resolved, environment)

	// Build environment should exclude the optional secrets.
	if buildEnv["WORKLOAD_MODE"] != "development" {
		t.Fatalf("WORKLOAD_MODE = %q, want %q", buildEnv["WORKLOAD_MODE"], "development")
	}
	if buildEnv["LOG_LEVEL"] != "debug" {
		t.Fatalf("LOG_LEVEL = %q, want %q", buildEnv["LOG_LEVEL"], "debug")
	}
	requireAbsentKey(t, buildEnv, "OPTIONAL_TOKEN")
	requireAbsentKey(t, buildEnv, "TELEMETRY_KEY")

	// Credential values should be collected.
	if len(credentialValues) != 2 {
		t.Fatalf("credential values count = %d, want 2", len(credentialValues))
	}
	requireContainsValue(t, credentialValues, "optional-token-456")
	requireContainsValue(t, credentialValues, "telemetry-key-789")
}

// TestBuildIsolatedWorkloadEnvironmentEmptySecretValues tests that empty secret
// values are not collected as credential values.
func TestBuildIsolatedWorkloadEnvironmentEmptySecretValues(t *testing.T) {
	resolved := resolvedApplication{
		Manifest: application.Manifest{
			Secrets: application.SecretRequirements{
				Required: []application.SecretRequirement{
					{Name: "EMPTY_SECRET"},
					{Name: "NON_EMPTY_SECRET"},
				},
				Optional: []application.SecretRequirement{},
			},
		},
	}

	environment := map[string]string{
		"WORKLOAD_MODE":    "test",
		"EMPTY_SECRET":     "",
		"NON_EMPTY_SECRET": "actual-value",
	}

	buildEnv, credentialValues := buildIsolatedWorkloadEnvironment(resolved, environment)

	// Build environment should exclude both secrets.
	requireAbsentKey(t, buildEnv, "EMPTY_SECRET")
	requireAbsentKey(t, buildEnv, "NON_EMPTY_SECRET")

	// Only non-empty credential values should be collected.
	if len(credentialValues) != 1 {
		t.Fatalf("credential values count = %d, want 1", len(credentialValues))
	}
	requireContainsValue(t, credentialValues, "actual-value")
}

// TestBuildIsolatedWorkloadEnvironmentNonKeywordSecretNames tests that secrets
// with names that don't contain credential markers (APP_KEY, JWT_KEY, etc.) are
// still properly isolated from the build environment.
func TestBuildIsolatedWorkloadEnvironmentNonKeywordSecretNames(t *testing.T) {
	resolved := resolvedApplication{
		Manifest: application.Manifest{
			Secrets: application.SecretRequirements{
				Required: []application.SecretRequirement{
					{Name: "APP_KEY"},
					{Name: "JWT_SIGNING_KEY"},
				},
				Optional: []application.SecretRequirement{
					{Name: "CUSTOM_DSN"},
				},
			},
		},
	}

	environment := map[string]string{
		"WORKLOAD_MODE":   "production",
		"APP_KEY":         "app-key-value-123",
		"JWT_SIGNING_KEY": "jwt-signing-key-456",
		"CUSTOM_DSN":      "postgresql://user:pass@host:5432/db",
		"WORKLOAD_PORT":   "9000",
	}

	buildEnv, credentialValues := buildIsolatedWorkloadEnvironment(resolved, environment)

	// Build environment should exclude all secrets regardless of naming.
	if buildEnv["WORKLOAD_MODE"] != "production" {
		t.Fatalf("WORKLOAD_MODE = %q, want %q", buildEnv["WORKLOAD_MODE"], "production")
	}
	if buildEnv["WORKLOAD_PORT"] != "9000" {
		t.Fatalf("WORKLOAD_PORT = %q, want %q", buildEnv["WORKLOAD_PORT"], "9000")
	}
	requireAbsentKey(t, buildEnv, "APP_KEY")
	requireAbsentKey(t, buildEnv, "JWT_SIGNING_KEY")
	requireAbsentKey(t, buildEnv, "CUSTOM_DSN")

	// All non-empty credential values should be collected.
	if len(credentialValues) != 3 {
		t.Fatalf("credential values count = %d, want 3", len(credentialValues))
	}
	requireContainsValue(t, credentialValues, "app-key-value-123")
	requireContainsValue(t, credentialValues, "jwt-signing-key-456")
	requireContainsValue(t, credentialValues, "postgresql://user:pass@host:5432/db")
}

// TestBuildIsolatedWorkloadEnvironmentMixedSecrets tests a realistic scenario
// with both credential-marked and non-credential-marked secret names.
func TestBuildIsolatedWorkloadEnvironmentMixedSecrets(t *testing.T) {
	resolved := resolvedApplication{
		Manifest: application.Manifest{
			Secrets: application.SecretRequirements{
				Required: []application.SecretRequirement{
					{Name: "DATABASE_PASSWORD"}, // Has marker
					{Name: "API_SECRET_TOKEN"},  // Has marker
				},
				Optional: []application.SecretRequirement{
					{Name: "APP_SIGNING_KEY"}, // No marker
					{Name: "CUSTOM_CONFIG"},   // No marker
				},
			},
		},
	}

	environment := map[string]string{
		"WORKLOAD_MODE":     "production",
		"DATABASE_PASSWORD": "db-pass-789",
		"API_SECRET_TOKEN":  "api-token-abc",
		"APP_SIGNING_KEY":   "signing-key-xyz",
		"CUSTOM_CONFIG":     "config-value-123",
		"LOG_LEVEL":         "info",
	}

	buildEnv, credentialValues := buildIsolatedWorkloadEnvironment(resolved, environment)

	// Build environment should exclude all declared secrets.
	if buildEnv["WORKLOAD_MODE"] != "production" {
		t.Fatalf("WORKLOAD_MODE = %q, want %q", buildEnv["WORKLOAD_MODE"], "production")
	}
	if buildEnv["LOG_LEVEL"] != "info" {
		t.Fatalf("LOG_LEVEL = %q, want %q", buildEnv["LOG_LEVEL"], "info")
	}
	requireAbsentKey(t, buildEnv, "DATABASE_PASSWORD")
	requireAbsentKey(t, buildEnv, "API_SECRET_TOKEN")
	requireAbsentKey(t, buildEnv, "APP_SIGNING_KEY")
	requireAbsentKey(t, buildEnv, "CUSTOM_CONFIG")

	// All credential values should be collected.
	if len(credentialValues) != 4 {
		t.Fatalf("credential values count = %d, want 4", len(credentialValues))
	}
	requireContainsValue(t, credentialValues, "db-pass-789")
	requireContainsValue(t, credentialValues, "api-token-abc")
	requireContainsValue(t, credentialValues, "signing-key-xyz")
	requireContainsValue(t, credentialValues, "config-value-123")
}
