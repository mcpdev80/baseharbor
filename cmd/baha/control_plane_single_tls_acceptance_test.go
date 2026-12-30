package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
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
	// The restart persistence subtest drives control-plane stop/restart, which
	// authorizes through the managed-environment operator boundary. Carry the
	// same explicit test-operator context the other native lifecycle tests use.
	ctx = testOperatorContext(ctx)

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

	// Load control-plane credentials (correct source for PostgreSQL auth).
	credentials, err := bhruntime.LoadControlPlaneCredentials(files)
	if err != nil {
		t.Fatalf("load control-plane credentials: %v", err)
	}

	// Verify the positive case: connection with correct CA and credentials succeeds.
	t.Run("positive_sql_connection_with_verify_full", func(t *testing.T) {
		result := verifyTLSConnection(t, rt, files, credentials, "postgres-member-1", true, true, true)
		if !result.success {
			t.Fatalf("expected successful connection with verify-full, got: %s", result.error)
		}
		if !strings.Contains(result.output, "baseharbor_tls_positive_marker") {
			t.Fatalf("expected SQL query to return positive marker, got: %s", result.output)
		}
		t.Logf("✓ Positive case: SQL connection with verify-full succeeded")
	})

	// Negative case 1: Invalid CA (different certificate authority).
	// Use a genuinely foreign CA file to trigger certificate validation error.
	t.Run("reject_connection_with_invalid_ca", func(t *testing.T) {
		// Use verify-full with a foreign CA that doesn't match the server cert.
		result := verifyTLSConnectionWithForeignCA(t, rt, files, credentials)
		if result.success {
			t.Fatalf("expected connection to fail with invalid CA, but it succeeded: %s", result.output)
		}
		// Verify the error indicates a certificate chain validation failure, not just a missing file.
		errLower := strings.ToLower(result.error)
		if !strings.Contains(errLower, "self signed certificate") &&
			!strings.Contains(errLower, "unable to get local issuer") &&
			!strings.Contains(errLower, "certificate verify failed") {
			t.Fatalf("expected TLS/CA chain validation error (self signed, unable to get issuer, or verify failed), got: %s", result.error)
		}
		t.Logf("✓ Negative case 1: Connection with invalid CA rejected: %s", result.error)
	})

	// Negative case 2: Hostname/SAN mismatch (connecting to a real host with a wrong libpq hostname).
	// Use hostaddr (the real IP) and host (a wrong name) to trigger hostname verification failure.
	// This tests that verify-full checks the certificate SAN against the provided hostname, not the IP.
	t.Run("reject_connection_with_wrong_hostname", func(t *testing.T) {
		// Use verify-full with a wrong hostname but real IP address via hostaddr.
		result := verifyTLSConnectionWithWrongHostname(t, rt, files, credentials)
		if result.success {
			t.Fatalf("expected connection to fail with wrong hostname, but it succeeded: %s", result.output)
		}
		// Verify the error indicates a hostname/SAN verification failure.
		errLower := strings.ToLower(result.error)
		if !strings.Contains(errLower, "hostname") &&
			!strings.Contains(errLower, "subject alternative name") &&
			!strings.Contains(errLower, "certificate is not valid for") &&
			!strings.Contains(errLower, "x509: certificate is valid for") {
			t.Fatalf("expected hostname/SAN verification error, got: %s", result.error)
		}
		t.Logf("✓ Negative case 2: Connection with wrong hostname rejected: %s", result.error)
	})

	// Negative case 3: Wrong password.
	t.Run("reject_connection_with_wrong_password", func(t *testing.T) {
		result := verifyTLSConnection(t, rt, files, credentials, "postgres-member-1", true, true, false)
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

	// Persistence proof: write marker, stop, restart, verify marker survives.
	t.Run("restart_preserves_postgres_data", func(t *testing.T) {
		marker := fmt.Sprintf("persist-test-%d", time.Now().Unix())

		// Write a unique marker via authenticated verify-full SQL.
		// psql -c executes the SQL text directly; $1/$2 placeholders are not
		// supported, so embed the marker value using SQL string literals.
		const insertSQL = `CREATE TABLE IF NOT EXISTS persistence_marker (
			id TEXT PRIMARY KEY,
			value TEXT NOT NULL,
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		);
		INSERT INTO persistence_marker (id, value)
		VALUES ('MARKER', 'MARKER')
		ON CONFLICT (id) DO UPDATE SET value = EXCLUDED.value`

		// Password goes via stdin; SQL (with marker embedded) goes via script arguments.
		sqlWithMarker := strings.ReplaceAll(insertSQL, "MARKER", marker)
		_, err := rt.ExecProjectInput(
			context.Background(),
			files.Project,
			files.Compose,
			files.Env,
			[]byte(credentials.PostgresPassword+"\n"),
			"postgres-admin",
			"sh",
			"-ec",
			`IFS= read -r PGPASSWORD; export PGPASSWORD PGCONNECT_TIMEOUT=5 PGSSLMODE=verify-full PGSSLROOTCERT=/run/baseharbor/postgres-ca/ca.pem; psql --no-psqlrc -h "$1" -p 5432 -U "$2" -d postgres -v ON_ERROR_STOP=1 -Atqc "$3"`,
			"--", "postgres", credentials.PostgresUser, sqlWithMarker,
		)
		if err != nil {
			t.Fatalf("write persistence marker before stop: %v", err)
		}

		// Stop the Core with data-preserving plan (approvedNativeCoreStop).
		stopOut := &bytes.Buffer{}
		if err := approvedNativeCoreStop(t, ctx, stopOut); err != nil {
			t.Fatalf("approved native core stop: %v\n%s", err, stopOut.String())
		}

		// Restart the same isolated Core.
		restartOut := &bytes.Buffer{}
		if err := runtimeUpExisting(ctx, restartOut, ""); err != nil {
			t.Fatalf("restart control plane: %v\n%s", err, restartOut.String())
		}
		if !strings.Contains(restartOut.String(), "control-plane runtime started and ready") {
			t.Fatalf("restart output did not report verified readiness: %q", restartOut.String())
		}

		// Reload runtime files after restart.
		restartedFiles, err := existingTargetRuntimeFiles(ctx)
		if err != nil {
			t.Fatalf("load runtime files after restart: %v", err)
		}

		// Read back the marker and compare exactly.
		// psql -c executes SQL text directly; embed the marker using a string literal.
		selectSQL := fmt.Sprintf("SELECT value FROM persistence_marker WHERE id = '%s'", marker)
		readbackDeadline := time.Now().Add(30 * time.Second)
		var readbackSucceeded bool
		var lastErr error
		for time.Now().Before(readbackDeadline) {
			output, err := rt.ExecProjectInput(
				context.Background(),
				restartedFiles.Project,
				restartedFiles.Compose,
				restartedFiles.Env,
				[]byte(credentials.PostgresPassword+"\n"),
				"postgres-admin",
				"sh",
				"-ec",
				`IFS= read -r PGPASSWORD; export PGPASSWORD PGCONNECT_TIMEOUT=5 PGSSLMODE=verify-full PGSSLROOTCERT=/run/baseharbor/postgres-ca/ca.pem; psql --no-psqlrc -h "$1" -p 5432 -U "$2" -d postgres -v ON_ERROR_STOP=1 -Atqc "$3"`,
				"--", "postgres", credentials.PostgresUser, selectSQL,
			)
			if err != nil {
				lastErr = err
				select {
				case <-ctx.Done():
					break
				case <-time.After(250 * time.Millisecond):
				}
				continue
			}

			value := strings.TrimSpace(output)
			if value != marker {
				lastErr = fmt.Errorf("marker mismatch: wrote %q, read %q", marker, value)
				select {
				case <-ctx.Done():
					break
				case <-time.After(250 * time.Millisecond):
				}
				continue
			}

			readbackSucceeded = true
			break
		}

		if !readbackSucceeded {
			t.Fatalf("persistence marker readback did not succeed within 30s: %v", lastErr)
		}

		t.Logf("✓ Persistence verified: marker %q survived Core stop and restart", marker)
	})

	// Migration proof: verify the control plane stays on the retained canonical
	// route (postgres/HAProxy) and that data persists across a restart. Card
	// 0430-011 keeps this route, so the upgrade/migration must not switch it to
	// a direct member endpoint.
	t.Run("migration_preserves_postgres_data_and_endpoint", func(t *testing.T) {
		// Phase 1: Verify the retained canonical route is active.
		composeContent, err := os.ReadFile(files.Compose)
		if err != nil {
			t.Fatalf("read compose file: %v", err)
		}

		composeStr := string(composeContent)

		// Check that postgres-init keeps the retained canonical route.
		if !strings.Contains(composeStr, "PGHOST: postgres\n") {
			t.Fatalf("expected the retained canonical route (PGHOST: postgres), but found a different configuration")
		}
		if strings.Contains(composeStr, "PGHOST: postgres-member-1") {
			t.Fatalf("configuration unexpectedly switched PGHOST to a direct member; the proxy route is retained")
		}

		t.Logf("✓ Phase 1: Confirmed the retained canonical route is active (PGHOST: postgres)")

		// Phase 2: Write a marker over the stable TLS DSN (the retained route).
		marker := fmt.Sprintf("migration-test-%d", time.Now().Unix())

		const insertSQL = `CREATE TABLE IF NOT EXISTS migration_marker (
			id TEXT PRIMARY KEY,
			value TEXT NOT NULL,
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		);
		INSERT INTO migration_marker (id, value)
		VALUES ('MARKER', 'MARKER')
		ON CONFLICT (id) DO UPDATE SET value = EXCLUDED.value`

		sqlWithMarker := strings.ReplaceAll(insertSQL, "MARKER", marker)

		_, err = rt.ExecProjectInput(
			context.Background(),
			files.Project,
			files.Compose,
			files.Env,
			[]byte(credentials.PostgresPassword+"\n"),
			"postgres-admin",
			"sh",
			"-ec",
			`IFS= read -r PGPASSWORD; export PGPASSWORD PGCONNECT_TIMEOUT=5 PGSSLMODE=verify-full PGSSLROOTCERT=/run/baseharbor/postgres-ca/ca.pem; psql --no-psqlrc -h "$1" -p 5432 -U "$2" -d postgres -v ON_ERROR_STOP=1 -Atqc "$3"`,
			"--", "postgres", credentials.PostgresUser, sqlWithMarker,
		)
		if err != nil {
			t.Fatalf("write migration marker: %v", err)
		}

		t.Logf("✓ Phase 2: Wrote marker %q via the stable TLS DSN", marker)

		// Phase 3: Stop and restart to simulate migration scenario.
		stopOut := &bytes.Buffer{}
		if err := approvedNativeCoreStop(t, ctx, stopOut); err != nil {
			t.Fatalf("approved native core stop: %v\n%s", err, stopOut.String())
		}

		t.Logf("✓ Phase 3: Core stopped")

		// Restart with the same (new) configuration.
		restartOut := &bytes.Buffer{}
		if err := runtimeUpExisting(ctx, restartOut, ""); err != nil {
			t.Fatalf("restart control plane: %v\n%s", err, restartOut.String())
		}
		if !strings.Contains(restartOut.String(), "control-plane runtime started and ready") {
			t.Fatalf("restart output did not report verified readiness: %q", restartOut.String())
		}

		t.Logf("✓ Phase 4: Core restarted on the retained route")

		// Reload runtime files after restart.
		restartedFiles, err := existingTargetRuntimeFiles(ctx)
		if err != nil {
			t.Fatalf("load runtime files after restart: %v", err)
		}

		// Phase 5: Verify the marker survived the restart.
		selectSQL := fmt.Sprintf("SELECT value FROM migration_marker WHERE id = '%s'", marker)
		readbackDeadline := time.Now().Add(30 * time.Second)
		var readbackSucceeded bool
		var lastErr error

		for time.Now().Before(readbackDeadline) {
			output, err := rt.ExecProjectInput(
				context.Background(),
				restartedFiles.Project,
				restartedFiles.Compose,
				restartedFiles.Env,
				[]byte(credentials.PostgresPassword+"\n"),
				"postgres-admin",
				"sh",
				"-ec",
				`IFS= read -r PGPASSWORD; export PGPASSWORD PGCONNECT_TIMEOUT=5 PGSSLMODE=verify-full PGSSLROOTCERT=/run/baseharbor/postgres-ca/ca.pem; psql --no-psqlrc -h "$1" -p 5432 -U "$2" -d postgres -v ON_ERROR_STOP=1 -Atqc "$3"`,
				"--", "postgres", credentials.PostgresUser, selectSQL,
			)
			if err != nil {
				lastErr = err
				select {
				case <-ctx.Done():
					break
				case <-time.After(250 * time.Millisecond):
				}
				continue
			}

			value := strings.TrimSpace(output)
			if value != marker {
				lastErr = fmt.Errorf("marker mismatch after migration: wrote %q, read %q", marker, value)
				select {
				case <-ctx.Done():
					break
				case <-time.After(250 * time.Millisecond):
				}
				continue
			}

			readbackSucceeded = true
			break
		}

		if !readbackSucceeded {
			t.Fatalf("marker readback after migration did not succeed within 30s: %v", lastErr)
		}

		t.Logf("✓ Phase 5: Verified marker %q survived migration restart", marker)

		// Phase 6: Verify OpenBao is ready and can access PostgreSQL.
		openbaoCheckDeadline := time.Now().Add(60 * time.Second)
		var openbaoReady bool
		var openbaoErr error

		for time.Now().Before(openbaoCheckDeadline) {
			_, err := rt.ExecProjectInput(
				context.Background(),
				restartedFiles.Project,
				restartedFiles.Compose,
				restartedFiles.Env,
				nil, // No stdin needed for this check
				"openbao-admin",
				"sh",
				"-ec",
				`export BAO_ADDR=https://openbao:8200 BAO_CACERT=/run/baseharbor/openbao/ca.pem
				 baas status 2>/dev/null || bao status 2>&1 | grep -q "Initialized.*true"`,
			)
			if err == nil {
				openbaoReady = true
				break
			}
			openbaoErr = err
			select {
			case <-ctx.Done():
				break
			case <-time.After(2 * time.Second):
			}
		}

		if !openbaoReady {
			t.Fatalf("OpenBao did not become ready after migration within 60s: %v", openbaoErr)
		}

		t.Logf("✓ Phase 6: Verified OpenBao is ready after migration")

		t.Logf("✓ Migration test completed successfully")
		t.Logf("  - Configuration verified: postgres-init keeps the retained route (PGHOST: postgres)")
		t.Logf("  - Data persistence verified: marker survived restart")
		t.Logf("  - OpenBao readiness verified")
	})
}

type tlsTestResult struct {
	success bool
	output  string
	error   string
}

// verifyTLSConnection attempts a real SQL connection with configurable TLS/auth parameters.
// Uses stdin for password delivery to avoid command-line exposure (safe pattern from probeControlPlanePostgresTLS).
func verifyTLSConnection(
	t *testing.T,
	rt bhruntime.RuntimeProvider,
	files bhruntime.Files,
	credentials bhruntime.ControlPlaneCredentials,
	targetHost string,
	useVerifyFull bool,
	useValidCA bool,
	useCorrectPassword bool,
) tlsTestResult {
	t.Helper()

	// Build script using safe stdin pattern for password.
	// Script reads password from stdin, then executes psql with environment variables.
	const script = `IFS= read -r PGPASSWORD
export PGPASSWORD PGCONNECT_TIMEOUT=5
if [ "$USE_VALID_CA" = "1" ]; then
  export PGSSLROOTCERT=/run/baseharbor/postgres-ca/ca.pem
else
  # Invalid CA: use non-existent cert path to trigger validation error
  export PGSSLROOTCERT=/tmp/nonexistent-ca-for-test.pem
fi
if [ "$USE_VERIFY_FULL" = "1" ]; then
  export PGSSLMODE=verify-full
else
  export PGSSLMODE=require
fi
exec psql --no-psqlrc -h "$1" -p 5432 -U "$2" -d postgres -v ON_ERROR_STOP=1 -Atqc 'SELECT '"'"'baseharbor_tls_positive_marker'"'"' AS marker'`

	// Determine which password to use.
	password := credentials.PostgresPassword
	if !useCorrectPassword {
		password = "definitely-wrong-password-12345"
	}

	// Build stdin: first line is password, rest are script arguments.
	stdinContent := password + "\n"

	// Pass environment flags and script arguments.
	// Note: arguments come after "--" in ExecProjectInput.
	useValidCAFlag := "0"
	if useValidCA {
		useValidCAFlag = "1"
	}
	useVerifyFullFlag := "0"
	if useVerifyFull {
		useVerifyFullFlag = "1"
	}

	// We need to pass environment variables through the script itself since ExecProjectInput
	// doesn't support direct env injection. Embed them as assignments in the script.
	fullScript := "export USE_VALID_CA=" + useValidCAFlag + " USE_VERIFY_FULL=" + useVerifyFullFlag + "\n" + script

	output, err := rt.ExecProjectInput(
		context.Background(),
		files.Project,
		files.Compose,
		files.Env,
		[]byte(stdinContent),
		"postgres-admin",
		"sh",
		"-ec",
		fullScript,
		"--", targetHost, credentials.PostgresUser,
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

// verifyTLSConnectionWithForeignCA attempts a connection with a genuinely foreign CA file.
// This triggers certificate validation failure with a real CA mismatch, not just a missing file.
//
// The foreign CA is minted here, in Go, and handed to the service over stdin.
// The postgres-admin service runs the pinned postgres:18-alpine image, which
// ships neither openssl nor any other certificate tool, so generating the CA
// inside the container is not an option this test can rely on. Minting it here
// keeps the negative genuine: the trust store genuinely contains an unrelated
// certificate authority, so libpq rejects the server chain instead of the test
// merely observing a missing file.
func verifyTLSConnectionWithForeignCA(
	t *testing.T,
	rt bhruntime.RuntimeProvider,
	files bhruntime.Files,
	credentials bhruntime.ControlPlaneCredentials,
) tlsTestResult {
	t.Helper()

	foreignCA, err := generateForeignCAForTLSNegative(t)
	if err != nil {
		return tlsTestResult{error: err.Error()}
	}

	// The service reads the password and then the foreign CA, both over stdin.
	const script = `IFS= read -r PGPASSWORD
FOREIGN_CA=""
while IFS= read -r line; do FOREIGN_CA="${FOREIGN_CA}${line}
"; done
export PGPASSWORD PGCONNECT_TIMEOUT=5 PGSSLMODE=verify-full

printf '%s' "$FOREIGN_CA" > /tmp/test-foreign-ca.pem
export PGSSLROOTCERT=/tmp/test-foreign-ca.pem
psql --no-psqlrc -h "$1" -p 5432 -U "$2" -d postgres -v ON_ERROR_STOP=1 -Atqc 'SELECT 1'
EXIT_CODE=$?

# Cleanup
rm -f /tmp/test-foreign-ca.pem

exit $EXIT_CODE`

	stdinContent := credentials.PostgresPassword + "\n" + string(foreignCA)

	output, err := rt.ExecProjectInput(
		context.Background(),
		files.Project,
		files.Compose,
		files.Env,
		[]byte(stdinContent),
		"postgres-admin",
		"sh",
		"-ec",
		script,
		"--", "postgres-member-1", credentials.PostgresUser,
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

// verifyTLSConnectionWithWrongHostname attempts a connection with a wrong hostname but real IP.
// This triggers hostname/SAN verification failure in verify-full mode.
func verifyTLSConnectionWithWrongHostname(
	t *testing.T,
	rt bhruntime.RuntimeProvider,
	files bhruntime.Files,
	credentials bhruntime.ControlPlaneCredentials,
) tlsTestResult {
	t.Helper()

	// Build script that uses PGHOSTADDR (real IP) and host (wrong name) to trigger SAN mismatch.
	// The script first resolves postgres-member-1 to get its IP, then connects with a wrong hostname.
	const script = `IFS= read -r PGPASSWORD
export PGPASSWORD PGCONNECT_TIMEOUT=5 PGSSLMODE=verify-full PGSSLROOTCERT=/run/baseharbor/postgres-ca/ca.pem

# Resolve the real IP of postgres-member-1
REAL_IP=$(getent hosts postgres-member-1 | awk '{print $1}' | head -1)
if [ -z "$REAL_IP" ]; then
  echo "Failed to resolve postgres-member-1" >&2
  exit 1
fi

# Use PGHOSTADDR to bypass DNS but keep wrong hostname for cert verification
export PGHOSTADDR="$REAL_IP"

# Connect with wrong hostname; PGHOSTADDR ensures we reach the server, but cert SAN won't match
psql --no-psqlrc -h wrong-hostname-not-in-cert -p 5432 -U "$1" -d postgres -v ON_ERROR_STOP=1 -Atqc 'SELECT 1'
`

	// Pass password via stdin (safe pattern).
	stdinContent := credentials.PostgresPassword + "\n"

	output, err := rt.ExecProjectInput(
		context.Background(),
		files.Project,
		files.Compose,
		files.Env,
		[]byte(stdinContent),
		"postgres-admin",
		"sh",
		"-ec",
		script,
		"--", credentials.PostgresUser,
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

// generateForeignCAForTLSNegative mints a short-lived self-signed certificate
// authority that signs nothing the control plane trusts. It exists because the
// postgres-admin service image carries no certificate tooling, so the foreign
// trust store has to be produced by the test itself.
func generateForeignCAForTLSNegative(t *testing.T) ([]byte, error) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}

	template := &x509.Certificate{
		SerialNumber:          big.NewInt(430011),
		Subject:               pkix.Name{CommonName: "baseharbor-test-foreign-ca"},
		NotBefore:             time.Now().UTC().Add(-time.Minute),
		NotAfter:              time.Now().UTC().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), nil
}
