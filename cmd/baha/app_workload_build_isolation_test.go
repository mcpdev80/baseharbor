package main

import (
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/stretchr/testify/assert"
)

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

	// Build environment should be unchanged
	assert.Equal(t, environment, buildEnv)
	// No credential values should be collected
	assert.Empty(t, credentialValues)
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

	// Build environment should exclude the secrets
	assert.Equal(t, "production", buildEnv["WORKLOAD_MODE"])
	assert.Equal(t, "8080", buildEnv["WORKLOAD_PORT"])
	assert.Equal(t, "db.example.com", buildEnv["DATABASE_HOST"])
	assert.NotContains(t, buildEnv, "DATABASE_PASSWORD")
	assert.NotContains(t, buildEnv, "API_KEY")

	// Credential values should be collected (order may vary due to map iteration)
	assert.Len(t, credentialValues, 2)
	assert.Contains(t, credentialValues, "super-secret-password-123")
	assert.Contains(t, credentialValues, "api-key-xyz-789")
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

	// Build environment should exclude the optional secrets
	assert.Equal(t, "development", buildEnv["WORKLOAD_MODE"])
	assert.Equal(t, "debug", buildEnv["LOG_LEVEL"])
	assert.NotContains(t, buildEnv, "OPTIONAL_TOKEN")
	assert.NotContains(t, buildEnv, "TELEMETRY_KEY")

	// Credential values should be collected
	assert.Len(t, credentialValues, 2)
	assert.Contains(t, credentialValues, "optional-token-456")
	assert.Contains(t, credentialValues, "telemetry-key-789")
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

	// Build environment should exclude both secrets
	assert.NotContains(t, buildEnv, "EMPTY_SECRET")
	assert.NotContains(t, buildEnv, "NON_EMPTY_SECRET")

	// Only non-empty credential values should be collected
	assert.Len(t, credentialValues, 1)
	assert.Contains(t, credentialValues, "actual-value")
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

	// Build environment should exclude all secrets regardless of naming
	assert.Equal(t, "production", buildEnv["WORKLOAD_MODE"])
	assert.Equal(t, "9000", buildEnv["WORKLOAD_PORT"])
	assert.NotContains(t, buildEnv, "APP_KEY")
	assert.NotContains(t, buildEnv, "JWT_SIGNING_KEY")
	assert.NotContains(t, buildEnv, "CUSTOM_DSN")

	// All non-empty credential values should be collected
	assert.Len(t, credentialValues, 3)
	assert.Contains(t, credentialValues, "app-key-value-123")
	assert.Contains(t, credentialValues, "jwt-signing-key-456")
	assert.Contains(t, credentialValues, "postgresql://user:pass@host:5432/db")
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

	// Build environment should exclude all declared secrets
	assert.Equal(t, "production", buildEnv["WORKLOAD_MODE"])
	assert.Equal(t, "info", buildEnv["LOG_LEVEL"])
	assert.NotContains(t, buildEnv, "DATABASE_PASSWORD")
	assert.NotContains(t, buildEnv, "API_SECRET_TOKEN")
	assert.NotContains(t, buildEnv, "APP_SIGNING_KEY")
	assert.NotContains(t, buildEnv, "CUSTOM_CONFIG")

	// All credential values should be collected
	assert.Len(t, credentialValues, 4)
	assert.Contains(t, credentialValues, "db-pass-789")
	assert.Contains(t, credentialValues, "api-token-abc")
	assert.Contains(t, credentialValues, "signing-key-xyz")
	assert.Contains(t, credentialValues, "config-value-123")
}
