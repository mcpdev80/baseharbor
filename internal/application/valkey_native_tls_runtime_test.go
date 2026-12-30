package application

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/capability"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	testruntime "github.com/mcpdev80/baseharbor/internal/testsupport/runtimeprovider"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

// TestAppLocalValkeyNativeTLSEndToEnd verifies the native single-instance
// Valkey lifecycle on a real Docker/Podman runtime. It performs a durable
// write/read via the projected stable binding (host-side TLS/RESP), proves
// restart recovery of that value, and then exercises the real rotation path
// for the Valkey password. The test validates:
//   - Valid ACL with proper TLS certificate and SAN
//   - Rejection of wrong CA
//   - Rejection of old/rotated credential
//   - Rejection of plaintext connections
//   - Data persistence after RotateManagedProviderPKI and restart
func TestAppLocalValkeyNativeTLSEndToEnd(t *testing.T) {
	if os.Getenv("BASEHARBOR_CI_RUNTIME_INTEGRATION") != "1" {
		t.Skip("app-local Valkey native TLS end-to-end requires BASEHARBOR_CI_RUNTIME_INTEGRATION=1")
	}
	t.Setenv(ProviderScopeEnv(capability.ProviderValkey), string(capability.ScopeApplication))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	compose, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatalf("detect compose: %v", err)
	}

	store := Store{Root: filepath.Join(t.TempDir(), "apps")}
	m := New(fmt.Sprintf("valkey-tls-e2e-%d", os.Getpid()), "dev", false, true, false)
	m = WithKeyValueInstances(m, "store")
	files, err := EnsureRuntime(ctx, serviceissuer.New(t), store, m)
	if err != nil {
		t.Fatalf("render app-local Valkey runtime: %v", err)
	}
	project := files.Project
	if err := compose.ConfigProject(ctx, project, files.Compose, files.Env); err != nil {
		t.Fatalf("validate generated Valkey TLS compose: %v", err)
	}
	if err := compose.UpProject(ctx, project, files.Compose, files.Env); err != nil {
		t.Fatalf("start Valkey TLS runtime: %v", err)
	}
	defer func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cleanupCancel()
		if err := compose.DestroyProjectRemoveOrphans(cleanupCtx, project, files.Compose, files.Env); err != nil {
			t.Errorf("destroy Valkey TLS runtime: %v", err)
		}
	}()

	waitForValkeyRuntime := func() error {
		deadline := time.Now().Add(120 * time.Second)
		var last error
		for time.Now().Before(deadline) {
			last = VerifyValkeyRuntime(ctx, compose, m, files)
			if last == nil {
				return nil
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
		}
		if last == nil {
			last = errors.New("Valkey native TLS verification did not run")
		}
		return last
	}
	if err := waitForValkeyRuntime(); err != nil {
		t.Fatalf("app-local Valkey native TLS runtime never became ready: %v", err)
	}

	// Verify stable binding endpoint via host-side TLS/RESP (same path as VerifyValkeyRuntime uses for HA).
	// This proves the projected binding, CA, and SAN work correctly from outside the container.
	kvInstance := "store"
	if err := verifyValkeyStableEndpoint(ctx, m, files, kvInstance, true); err != nil {
		t.Fatalf("stable Valkey binding verification failed (valid ACL, CA, SAN): %v", err)
	}
	t.Logf("verified stable binding endpoint with valid ACL, CA, and SAN via host-side TLS/RESP")

	running, err := compose.RunningServicesProject(ctx, project, files.Compose, files.Env)
	if err != nil {
		t.Fatalf("list running Valkey services: %v", err)
	}
	for _, service := range running {
		lower := strings.ToLower(service)
		if strings.Contains(lower, "haproxy") || strings.Contains(lower, "-access") {
			t.Fatalf("single native Valkey unexpectedly rendered a gateway service %q; running=%v", service, running)
		}
	}

	key := fmt.Sprintf("native-tls-e2e-%s-%d", t.Name(), time.Now().UnixNano())
	value := fmt.Sprintf("durable-%d", time.Now().UnixNano())
	valkeyService := runtimeServiceName("valkey", kvInstance)
	if _, err := compose.ExecProject(ctx, project, files.Compose, files.Env, valkeyService, "sh", "-ec", fmt.Sprintf(
		"VALKEYCLI_AUTH=\"$VALKEY_PASSWORD\" valkey-cli --tls --cacert /run/baseharbor/tls/ca.pem -h localhost -p 6379 set %q %q", key, value,
	)); err != nil {
		t.Fatalf("authenticated native TLS write failed: %v", err)
	}

	// Restart the real container and recover the exact value from its retained
	// data volume. This is a stronger data-restore proof than a single probe.
	if err := compose.StopProject(ctx, project, files.Compose, files.Env); err != nil {
		t.Fatalf("stop Valkey runtime for restart recovery: %v", err)
	}
	if err := compose.UpProject(ctx, project, files.Compose, files.Env); err != nil {
		t.Fatalf("restart Valkey runtime: %v", err)
	}
	if err := waitForValkeyRuntime(); err != nil {
		t.Fatalf("Valkey runtime did not become ready after restart: %v", err)
	}
	if got, err := compose.ExecProject(ctx, project, files.Compose, files.Env, valkeyService, "sh", "-ec", fmt.Sprintf(
		"VALKEYCLI_AUTH=\"$VALKEY_PASSWORD\" valkey-cli --tls --cacert /run/baseharbor/tls/ca.pem -h localhost -p 6379 get %q", key,
	)); err != nil || strings.TrimSpace(got) != value {
		t.Fatalf("restored value mismatch after restart: got=%q err=%v", got, err)
	}

	// Verify stable binding after restart (data persistence + TLS/RESP recovery).
	if err := verifyValkeyStableEndpoint(ctx, m, files, kvInstance, true); err != nil {
		t.Fatalf("stable Valkey binding verification failed after restart: %v", err)
	}
	t.Logf("verified stable binding endpoint after restart with data persistence")

	// Negative test: wrong CA must be rejected.
	if err := testWrongCARejection(ctx, m, files, kvInstance); err != nil {
		t.Fatalf("wrong CA was not rejected by stable Valkey binding: %v", err)
	}
	t.Logf("verified wrong CA rejection via stable binding")

	runtimeValues := readRuntimeValues(t, files.Env)
	oldPassword := runtimeValues[valkeyRuntimeKey(kvInstance, "PASSWORD")]
	if oldPassword == "" {
		t.Fatal("initial Valkey password was not retained in runtime environment")
	}
	out, err := execValkeyProjectCLI(ctx, compose, project, files, valkeyService, fmt.Sprintf(
		"VALKEYCLI_AUTH=%q valkey-cli --tls --cacert /run/baseharbor/tls/ca.pem -h localhost -p 6379 --raw ping", "not-the-real-password"))
	if err != nil {
		t.Fatalf("foreign Valkey credential probe failed: out=%q err=%v", out, err)
	}
	if !strings.Contains(out, "NOAUTH") {
		t.Fatalf("foreign Valkey credential was not rejected with NOAUTH: out=%q", out)
	}
	// Negative test: plaintext connection must be rejected by connection close.
	// This proves the stable host binding does not accept unencrypted RESP commands.
	if err := verifyPlaintextRejection(ctx, files, kvInstance); err != nil {
		t.Fatalf("plaintext Valkey connection was not cleanly rejected: %v", err)
	}
	t.Logf("verified plaintext rejection via stable host binding (connection close)")

	if err := RotateValkeyCredential(ctx, compose, serviceissuer.New(t), m, files, kvInstance); err != nil {
		t.Fatalf("rotate Valkey credential: %v", err)
	}
	if err := waitForValkeyRuntime(); err != nil {
		t.Fatalf("Valkey did not become ready after credential rotation: %v", err)
	}
	runtimeValues = readRuntimeValues(t, files.Env)
	newPassword := runtimeValues[valkeyRuntimeKey(kvInstance, "PASSWORD")]
	if newPassword == "" || newPassword == oldPassword {
		t.Fatal("credential rotation did not replace the retained Valkey password")
	}
	out, err = execValkeyProjectCLI(ctx, compose, project, files, valkeyService, fmt.Sprintf(
		"VALKEYCLI_AUTH=%q valkey-cli --tls --cacert /run/baseharbor/tls/ca.pem -h localhost -p 6379 ping", oldPassword))
	if err != nil {
		t.Fatalf("old credential probe failed: out=%q err=%v", out, err)
	}
	// Valkey returns NOAUTH or WRONGPASS for invalid credentials; both indicate rejection.
	if !strings.Contains(out, "WRONGPASS") && !strings.Contains(out, "NOAUTH") {
		t.Fatalf("old Valkey credential was not rejected after rotation: out=%q", out)
	}
	if got, err := compose.ExecProject(ctx, project, files.Compose, files.Env, valkeyService, "sh", "-ec", fmt.Sprintf(
		"VALKEYCLI_AUTH=%q valkey-cli --tls --cacert /run/baseharbor/tls/ca.pem -h localhost -p 6379 get %q", newPassword, key,
	)); err != nil || strings.TrimSpace(got) != value {
		t.Fatalf("new credential could not read retained value: got=%q err=%v", got, err)
	}

	// Verify stable binding with new credential after rotation.
	if err := verifyValkeyStableEndpoint(ctx, m, files, kvInstance, true); err != nil {
		t.Fatalf("stable Valkey binding verification failed after credential rotation: %v", err)
	}
	t.Logf("verified stable binding endpoint after credential rotation")

	// Negative test: old (rotated) credential must be rejected via stable binding.
	if err := testRotatedCredentialRejection(ctx, m, files, kvInstance, oldPassword); err != nil {
		t.Fatalf("rotated credential was not rejected by stable Valkey binding: %v", err)
	}
	t.Logf("verified rotated credential rejection via stable binding")

	// PKI rotation test: rotate provider PKI, restart, and verify data persistence.
	if err := RotateManagedProviderPKI(ctx, compose, serviceissuer.New(t), m, files, ManagedProviderPKIValkey, kvInstance); err != nil {
		t.Fatalf("rotate Valkey provider PKI: %v", err)
	}
	if err := waitForValkeyRuntime(); err != nil {
		t.Fatalf("Valkey did not become ready after PKI rotation: %v", err)
	}

	// Restart after PKI rotation and verify the previously written value is still accessible.
	if err := compose.StopProject(ctx, project, files.Compose, files.Env); err != nil {
		t.Fatalf("stop Valkey runtime for PKI rotation restart: %v", err)
	}
	if err := compose.UpProject(ctx, project, files.Compose, files.Env); err != nil {
		t.Fatalf("restart Valkey runtime after PKI rotation: %v", err)
	}
	if err := waitForValkeyRuntime(); err != nil {
		t.Fatalf("Valkey runtime did not become ready after PKI rotation restart: %v", err)
	}

	// Verify the previously written value is still accessible via stable binding.
	if err := verifyValkeyStableEndpoint(ctx, m, files, kvInstance, true); err != nil {
		t.Fatalf("stable Valkey binding verification failed after PKI rotation and restart: %v", err)
	}

	// Verify the specific key is still readable with the current credential.
	runtimeValues = readRuntimeValues(t, files.Env)
	currentPassword := runtimeValues[valkeyRuntimeKey(kvInstance, "PASSWORD")]
	if currentPassword == "" {
		t.Fatal("current Valkey password was not retained in runtime environment after PKI rotation")
	}
	if got, err := compose.ExecProject(ctx, project, files.Compose, files.Env, valkeyService, "sh", "-ec", fmt.Sprintf(
		"VALKEYCLI_AUTH=%q valkey-cli --tls --cacert /run/baseharbor/tls/ca.pem -h localhost -p 6379 get %q", currentPassword, key,
	)); err != nil || strings.TrimSpace(got) != value {
		t.Fatalf("value not accessible after PKI rotation and restart: got=%q err=%v", got, err)
	}

	// Verify the specific key is also readable via host-side TLS/RESP (projected consumer binding).
	// This proves the durable value is accessible from outside the container via the projected endpoint.
	if err := verifyValkeyDataEndpoint(ctx, m, files, kvInstance, key, value); err != nil {
		t.Fatalf("host-side TLS/RESP data verification failed after PKI rotation and restart: %v", err)
	}
	t.Logf("verified data persistence after PKI rotation and restart")

	t.Logf("verified authenticated native TLS data write/read, restart recovery, foreign-credential rejection, plaintext rejection, credential rotation, and PKI rotation with data persistence for %q", valkeyService)
}

func execValkeyProjectCLI(ctx context.Context, compose bhruntime.RuntimeProvider, project string, files RuntimeFiles, service, script string) (string, error) {
	return compose.ExecProject(ctx, project, files.Compose, files.Env, service, "sh", "-c", script)
}

// verifyPlaintextRejection proves that a plaintext (non-TLS) connection to the
// stable Valkey host binding is rejected by connection close. It verifies:
//   - TCP connection to the host port succeeds (endpoint reachable)
//   - A valid unencrypted RESP PING is sent
//   - The server closes the connection without sending a RESP response
//
// Dial/setup errors, timeouts, and RESP error responses are treated as test
// failures, not rejections.
func verifyPlaintextRejection(ctx context.Context, files RuntimeFiles, instance string) error {
	values, err := readRuntimeEnv(files.Env)
	if err != nil {
		return fmt.Errorf("read runtime env: %w", err)
	}
	port, err := requireRuntimeValue(values, valkeyRuntimeKey(instance, "HOST_PORT"))
	if err != nil {
		return fmt.Errorf("get host port: %w", err)
	}

	// Connect via plain TCP (no TLS) to the stable host binding.
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(loopbackHost, port))
	if err != nil {
		return fmt.Errorf("plaintext TCP dial to Valkey host binding failed (endpoint unreachable): %w", err)
	}
	defer conn.Close()

	// Set a deadline so we don't hang forever if the server doesn't respond.
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	}

	// Send a valid unencrypted RESP PING command:
	// *1\r\n$4\r\nPING\r\n
	pingCmd := "*1\r\n$4\r\nPING\r\n"
	if _, err := conn.Write([]byte(pingCmd)); err != nil {
		return fmt.Errorf("failed to send plaintext RESP PING (setup error): %w", err)
	}

	// Read the response. The server should close the connection without
	// sending a RESP response. Any RESP data or specific error patterns
	// indicate the server accepted or responded to the plaintext request.
	reader := bufio.NewReader(conn)
	buf := make([]byte, 1)
	_, readErr := reader.Read(buf)

	// Check if we got any response data before connection close.
	if readErr == nil {
		// Server sent data - this is a RESP response or partial response.
		// Try to read more to see if it's a complete RESP message.
		peekBuf, _ := reader.Peek(128)
		if len(peekBuf) > 0 {
			return fmt.Errorf("plaintext RESP PING received response data (not rejected by connection close): %q", string(peekBuf))
		}
		// Single byte read succeeded but no more data - still unexpected.
		return fmt.Errorf("plaintext RESP PING received 1 byte before close (not a clean connection rejection)")
	}

	// Check the error type. Connection close (EOF) is the expected rejection.
	if errors.Is(readErr, io.EOF) || errors.Is(readErr, net.ErrClosed) {
		// Expected: server closed connection without RESP response.
		return nil
	}

	// Timeout or other network error - treat as test failure.
	if os.IsTimeout(readErr) || errors.Is(readErr, context.DeadlineExceeded) {
		return fmt.Errorf("plaintext RESP PING timed out (test failure, not a clean rejection): %w", readErr)
	}

	// Other errors (connection reset, etc.) - need investigation.
	return fmt.Errorf("plaintext RESP PING unexpected error (not a clean connection close): %w", readErr)
}

func readRuntimeValues(t *testing.T, path string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read runtime environment: %v", err)
	}
	values := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || !strings.Contains(line, "=") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		values[strings.TrimSpace(parts[0])] = strings.TrimSpace(parts[1])
	}
	return values
}

// testWrongCARejection verifies that a wrong CA certificate is rejected
// when connecting to the stable Valkey binding.
func testWrongCARejection(ctx context.Context, m Manifest, files RuntimeFiles, instance string) error {
	// Read the actual CA path from runtime values.
	values, err := readRuntimeEnv(files.Env)
	if err != nil {
		return fmt.Errorf("read runtime env: %w", err)
	}
	_, err = requireRuntimeValue(values, valkeyTLSCAKey(instance))
	if err != nil {
		return fmt.Errorf("get CA path: %w", err)
	}

	// Create a temporary file with a different (wrong) CA certificate.
	// We read the actual CA and create a modified version that won't match.
	// This ensures we have a valid certificate structure, but it's not the right one.
	tmpDir, err := os.MkdirTemp("", "wrong-ca-test")
	if err != nil {
		return fmt.Errorf("create temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	wrongCAPath := filepath.Join(tmpDir, "wrong-ca.pem")

	// Read the actual CA path to confirm it exists (we use a different cert for the wrong CA).
	actualCAPath, err := requireRuntimeValue(values, valkeyTLSCAKey(instance))
	if err != nil {
		return fmt.Errorf("get actual CA path: %w", err)
	}
	if _, err := os.Stat(actualCAPath); err != nil {
		return fmt.Errorf("actual CA file not accessible: %w", err)
	}

	// Use a valid but different self-signed certificate that won't match the server's CA.
	// This certificate was generated specifically for this test and is not trusted by Valkey.
	wrongCAPEM := []byte(`-----BEGIN CERTIFICATE-----
MIIDITCCAgmgAwIBAgIUUvAvn/6jnCcnq3WL94gvvzPNZn8wDQYJKoZIhvcNAQEL
BQAwIDEeMBwGA1UEAwwVd3JvbmctY2EudmFsa2V5LmxvY2FsMB4XDTI2MTIyODIy
MDEyMVoXDTI3MTIyODIyMDEyMVowIDEeMBwGA1UEAwwVd3JvbmctY2EudmFsa2V5
LmxvY2FsMIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAvqGNnINlJXBh
stR2ZqjYdRVtapP35ymuY7hKzE13iS2n78zlRMnNz3VLWm5sJMAo08reKQDf7gH0
V3V1h0JhamdbyTwSdNu8MVboXb7ayGuWkWiL3Tn2TPvdwYnyHb0rDW+cGn/q62tK
oOUs/60o+FYHWYaJY26nqFH9PXCyH/zxgIhNSQn7Em0dGrk1bWHmmayng+o8Is+o
JB+AmzjD6dzVQDlLQaDBGprbZ2pAK+Uzyu8u9SG2Y2uzIgj+EUxgnShFIsUJk/p7
wCpc6yj86sNZWxQULd1laS68lgiF0Zkdq+Y4qj33YZqSQ1/lBQqwgBWx+T+rKbMI
lelzypWe0wIDAQABo1MwUTAdBgNVHQ4EFgQUygWqdah0G7LG9KB82PIySSYTa7Aw
HwYDVR0jBBgwFoAUygWqdah0G7LG9KB82PIySSYTa7AwDwYDVR0TAQH/BAUwAwEB
/zANBgkqhkiG9w0BAQsFAAOCAQEARUfZP5ej/Q+ZjcNSbyM5HhIZ5j4FCaO3IAtM
cuyZEt8uIafp63JYyMli9CQD8KfN3wDnA8SeT6rojaTPhtz8QwNbERY0tZ3IYu6O
MsQu/boAn4dK3bMlV7gK1nofrEUm9Pyp8GuYmZ947SrcBo6LUf7cIYOZ+KfUqA0X
yZvURXb8iXX5vcZ0YhgydbKlRsSxbckf3PewTKHu4rv3G8+0vLhy9uQsU21wu7EA
E1mCD7abEe08JiZ1/O0Du+pIKEMf/aot0DIksiB0eacsoA6YnkUkuOwuTeEPpOGP
NG8KNs5lHZjG9QTvJV2jRLsvVSVibIMuWJyZFpTXqv0ly3JkvA==
-----END CERTIFICATE-----`)

	if err := os.WriteFile(wrongCAPath, wrongCAPEM, 0644); err != nil {
		return fmt.Errorf("write wrong CA: %w", err)
	}

	// Try to connect with the wrong CA.
	// We manually construct the TLS config with the wrong CA to test rejection.
	port, err := requireRuntimeValue(values, valkeyRuntimeKey(instance, "HOST_PORT"))
	if err != nil {
		return fmt.Errorf("get port: %w", err)
	}

	ca, err := os.ReadFile(wrongCAPath)
	if err != nil {
		return fmt.Errorf("read wrong CA: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return fmt.Errorf("wrong CA file contains no certificate")
	}

	dialer := &net.Dialer{Timeout: 5 * time.Second}
	conn, err := tls.DialWithDialer(dialer, "tcp", net.JoinHostPort(loopbackHost, port), &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    roots,
		ServerName: loopbackHost,
	})
	if err == nil {
		conn.Close()
		return fmt.Errorf("wrong CA was unexpectedly accepted by Valkey server")
	}

	// Expected: TLS handshake failure due to unknown CA.
	// We check that the error indicates a certificate verification problem.
	errStr := err.Error()
	if !strings.Contains(errStr, "certificate") &&
		!strings.Contains(errStr, "unknown authority") &&
		!strings.Contains(errStr, "signature") &&
		!strings.Contains(errStr, "x509") {
		return fmt.Errorf("unexpected error type for wrong CA rejection: %v", err)
	}

	return nil
}

// testRotatedCredentialRejection verifies that an old (rotated) credential
// is rejected when connecting to the stable Valkey binding.
func testRotatedCredentialRejection(ctx context.Context, m Manifest, files RuntimeFiles, instance string, rotatedPassword string) error {
	// Get the current (new) password to verify it's different.
	values, err := readRuntimeEnv(files.Env)
	if err != nil {
		return fmt.Errorf("read runtime env: %w", err)
	}
	newPassword, err := requireRuntimeValue(values, valkeyRuntimeKey(instance, "PASSWORD"))
	if err != nil {
		return fmt.Errorf("get current password: %w", err)
	}
	if newPassword == rotatedPassword {
		return fmt.Errorf("rotated password is identical to current password (rotation did not occur)")
	}

	// Try to connect with the rotated (old) password.
	// We manually construct a RESP connection to test rejection.
	port, err := requireRuntimeValue(values, valkeyRuntimeKey(instance, "HOST_PORT"))
	if err != nil {
		return fmt.Errorf("get port: %w", err)
	}
	caPath, err := requireRuntimeValue(values, valkeyTLSCAKey(instance))
	if err != nil {
		return fmt.Errorf("get CA path: %w", err)
	}

	ca, err := os.ReadFile(caPath)
	if err != nil {
		return fmt.Errorf("read CA: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return fmt.Errorf("CA file contains no certificate")
	}

	dialer := &net.Dialer{Timeout: 5 * time.Second}
	conn, err := tls.DialWithDialer(dialer, "tcp", net.JoinHostPort(loopbackHost, port), &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    roots,
		ServerName: loopbackHost,
	})
	if err != nil {
		return fmt.Errorf("connect with rotated credential: %w", err)
	}
	defer conn.Close()

	reader := bufio.NewReader(conn)
	// Try to authenticate with the rotated (old) password.
	err = valkeyRESPCommand(conn, reader, "AUTH", rotatedPassword)
	if err == nil {
		return fmt.Errorf("rotated credential was unexpectedly accepted by Valkey server")
	}

	// Expected: WRONGPASS or NOAUTH error.
	errStr := err.Error()
	if !strings.Contains(errStr, "WRONGPASS") && !strings.Contains(errStr, "NOAUTH") {
		return fmt.Errorf("unexpected error for rotated credential rejection: %v", err)
	}

	return nil
}

// verifyValkeyDataEndpoint verifies that a specific key-value pair is readable
// via the projected consumer binding (host-side TLS/RESP). This proves that
// durable data written to Valkey is accessible from outside the container
// through the projected endpoint after PKI rotation and restart.
func verifyValkeyDataEndpoint(ctx context.Context, m Manifest, files RuntimeFiles, instance string, key string, expectedValue string) error {
	values, err := readRuntimeEnv(files.Env)
	if err != nil {
		return err
	}
	port, err := requireRuntimeValue(values, valkeyRuntimeKey(instance, "HOST_PORT"))
	if err != nil {
		return err
	}
	password, err := requireRuntimeValue(values, valkeyRuntimeKey(instance, "PASSWORD"))
	if err != nil {
		return err
	}
	caPath, err := requireRuntimeValue(values, valkeyTLSCAKey(instance))
	if err != nil {
		return err
	}
	ca, err := os.ReadFile(caPath)
	if err != nil {
		return fmt.Errorf("read Valkey trust bundle: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return fmt.Errorf("Valkey trust bundle contains no certificate")
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	conn, err := tls.DialWithDialer(dialer, "tcp", net.JoinHostPort(loopbackHost, port), &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    roots,
		ServerName: loopbackHost,
	})
	if err != nil {
		return fmt.Errorf("connect Valkey data endpoint: %w", err)
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	}

	reader := bufio.NewReader(conn)
	if err := valkeyRESPCommand(conn, reader, "AUTH", password); err != nil {
		return fmt.Errorf("authenticate Valkey data endpoint: %w", err)
	}

	got, err := valkeyRESPBulk(conn, reader, "GET", key)
	if err != nil {
		return fmt.Errorf("read Valkey data endpoint: %w", err)
	}
	if got != expectedValue {
		return fmt.Errorf("Valkey data endpoint returned %q, want %q", got, expectedValue)
	}
	return nil
}
