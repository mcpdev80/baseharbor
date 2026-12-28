package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	testruntime "github.com/mcpdev80/baseharbor/internal/testsupport/runtimeprovider"
)

// TestSinglePostgresNativeTLSSQLAcceptance verifies actual SQL connectivity
// with TLS verification against the running native control plane. Unlike the
// static certificate/pg_hba checks, this performs real connection attempts and
// validates that PostgreSQL rejects invalid TLS/auth configurations at connection time.
func TestSinglePostgresNativeTLSSQLAcceptance(t *testing.T) {
	if os.Getenv("BASEHARBOR_SINGLE_DEFAULT_NATIVE_ACCEPTANCE") != "1" {
		t.Skip("native SQL/TLS acceptance requires Docker/Podman acceptance")
	}
	kind := strings.ToLower(strings.TrimSpace(os.Getenv("BASEHARBOR_TEST_RUNTIME")))
	if kind != "docker" && kind != "podman" {
		t.Fatalf("native acceptance requires an explicit docker or podman runtime, got %q", kind)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()

	// Reuse the existing trust plane fixture that started the control plane.
	ensureRuntimeIntegrationTrustPlane(t, ctx)
	bootstrapTarget := runtimeIntegrationTrustPlaneTargetName
	if !strings.HasPrefix(bootstrapTarget, "w169-ci-bootstrap-") {
		t.Fatalf("native default acceptance has no owned bootstrap Target: %q", bootstrapTarget)
	}
	t.Setenv("BASEHARBOR_TARGET", bootstrapTarget)

	rt, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatalf("resolve required %s runtime: %v", kind, err)
	}
	files, err := existingTargetRuntimeFiles(ctx)
	if err != nil {
		t.Fatalf("resolve selected control-plane files: %v", err)
	}

	// Read the runtime environment to extract PostgreSQL connection parameters.
	env, err := bhruntime.LoadConfig(files.Env)
	if err != nil {
		t.Fatalf("load runtime config: %v", err)
	}

	// Verify the positive case: connection with correct CA and credentials succeeds.
	t.Run("positive_sql_connection_with_verify_full", func(t *testing.T) {
		result := verifyTLSConnection(t, rt, files, env, "postgres-member-1", true, true, true)
		if !result.success {
			t.Fatalf("expected successful connection with verify-full, got: %s", result.error)
		}
		if !strings.Contains(result.output, "baseharbor_tls_positive_marker") {
			t.Fatalf("expected SQL query to return positive marker, got: %s", result.output)
		}
		t.Logf("✓ Positive case: SQL connection with verify-full succeeded")
	})

	// Negative case 1: Invalid CA (different certificate authority).
	t.Run("reject_connection_with_invalid_ca", func(t *testing.T) {
		result := verifyTLSConnectionWithInvalidCA(t, rt, files, env)
		if result.success {
			t.Fatalf("expected connection to fail with invalid CA, but it succeeded: %s", result.output)
		}
		// Verify the error indicates a certificate/CA validation failure.
		errLower := strings.ToLower(result.error)
		if !strings.Contains(errLower, "certificate") &&
			!strings.Contains(errLower, "certificate verify failed") &&
			!strings.Contains(errLower, "self signed certificate") &&
			!strings.Contains(errLower, "unable to get local issuer") {
			t.Fatalf("expected TLS/CA validation error, got: %s", result.error)
		}
		t.Logf("✓ Negative case 1: Connection with invalid CA rejected: %s", result.error)
	})

	// Negative case 2: Hostname/SAN mismatch (connecting to wrong host).
	t.Run("reject_connection_with_wrong_hostname", func(t *testing.T) {
		result := verifyTLSConnection(t, rt, files, env, "postgres-member-999", true, true, true)
		if result.success {
			t.Fatalf("expected connection to fail with wrong hostname/SAN, but it succeeded: %s", result.output)
		}
		// Verify the error indicates a hostname/SAN mismatch.
		errLower := strings.ToLower(result.error)
		if !strings.Contains(errLower, "hostname") &&
			!strings.Contains(errLower, "subject alternative name") &&
			!strings.Contains(errLower, "verify-full") {
			t.Fatalf("expected hostname/SAN validation error, got: %s", result.error)
		}
		t.Logf("✓ Negative case 2: Connection with wrong hostname rejected: %s", result.error)
	})

	// Negative case 3: Wrong password.
	t.Run("reject_connection_with_wrong_password", func(t *testing.T) {
		result := verifyTLSConnection(t, rt, files, env, "postgres-member-1", true, true, false)
		if result.success {
			t.Fatalf("expected connection to fail with wrong password, but it succeeded: %s", result.output)
		}
		// Verify the error indicates an authentication failure.
		errLower := strings.ToLower(result.error)
		if !strings.Contains(errLower, "password") &&
			!strings.Contains(errLower, "authentication") &&
			!strings.Contains(errLower, "auth") {
			t.Fatalf("expected authentication error, got: %s", result.error)
		}
		t.Logf("✓ Negative case 3: Connection with wrong password rejected: %s", result.error)
	})
}

type tlsTestResult struct {
	success bool
	output  string
	error   string
}

// verifyTLSConnection attempts a real SQL connection with configurable TLS/auth parameters.
func verifyTLSConnection(
	t *testing.T,
	rt bhruntime.RuntimeProvider,
	files bhruntime.Files,
	env bhruntime.Config,
	targetHost string,
	useVerifyFull bool,
	useValidCA bool,
	useCorrectPassword bool,
) tlsTestResult {
	t.Helper()

	// Build the SQL script that will be executed inside postgres-admin container.
	var script strings.Builder

	// Set up environment variables based on the test scenario.
	if useValidCA {
		script.WriteString("export PGSSLROOTCERT=/run/baseharbor/postgres-ca/ca.pem\n")
	} else {
		// Generate an invalid CA certificate.
		script.WriteString(`
INVALID_CA=$(mktemp /tmp/invalid-ca.XXXXXX)
openssl ecparam -genkey -name prime256v1 -out /tmp/invalid-ca-key.pem 2>/dev/null
openssl req -new -x509 -key /tmp/invalid-ca-key.pem -out "$INVALID_CA" -days 1 -subj "/CN=Invalid Test CA" 2>/dev/null
export PGSSLROOTCERT="$INVALID_CA"
`)
	}

	if useVerifyFull {
		script.WriteString("export PGSSLMODE=verify-full\n")
	} else {
		script.WriteString("export PGSSLMODE=require\n")
	}

	if useCorrectPassword {
		script.WriteString("export PGPASSWORD='" + env.PostgresPassword + "'\n")
	} else {
		script.WriteString("export PGPASSWORD='definitely-wrong-password-12345'\n")
	}

	// Attempt connection and execute a query that returns a marker.
	script.WriteString(`
psql --no-psqlrc -h ` + targetHost + ` -p 5432 -U postgres -d postgres \
  -Atq -v ON_ERROR_STOP=1 \
  -c "SELECT 'baseharbor_tls_positive_marker' AS marker" 2>&1
`)

	// Execute the script inside the postgres-admin container.
	stdin := []byte("\n")
	output, err := rt.ExecProjectInput(
		context.Background(),
		files.Project,
		files.Compose,
		files.Env,
		stdin,
		"postgres-admin",
		"sh",
		"-ec",
		script.String(),
	)

	result := tlsTestResult{
		success: err == nil,
		output:  output,
	}
	if err != nil {
		result.error = err.Error()
	}

	return result
}

// verifyTLSConnectionWithInvalidCA attempts a connection with an explicitly invalid CA.
func verifyTLSConnectionWithInvalidCA(
	t *testing.T,
	rt bhruntime.RuntimeProvider,
	files bhruntime.Files,
	env bhruntime.Config,
) tlsTestResult {
	t.Helper()

	// Build a script that generates an invalid CA and attempts connection.
	script := `
set -e

# Generate an invalid CA certificate (different from the legitimate one).
INVALID_CA=$(mktemp /tmp/invalid-ca.XXXXXX)
openssl ecparam -genkey -name prime256v1 -out /tmp/invalid-ca-key.pem 2>/dev/null
openssl req -new -x509 -key /tmp/invalid-ca-key.pem -out "$INVALID_CA" -days 1 -subj "/CN=Invalid Test CA" 2>/dev/null

export PGSSLMODE=verify-full
export PGSSLROOTCERT="$INVALID_CA"
export PGPASSWORD='` + env.PostgresPassword + `'

# Attempt connection - should fail due to invalid CA.
psql --no-psqlrc -h postgres-member-1 -p 5432 -U postgres -d postgres \
  -Atq -v ON_ERROR_STOP=1 -c "SELECT 1" 2>&1
`

	stdin := []byte("\n")
	output, err := rt.ExecProjectInput(
		context.Background(),
		files.Project,
		files.Compose,
		files.Env,
		stdin,
		"postgres-admin",
		"sh",
		"-ec",
		script,
	)

	result := tlsTestResult{
		success: err == nil,
		output:  output,
	}
	if err != nil {
		result.error = err.Error()
	}

	return result
}
