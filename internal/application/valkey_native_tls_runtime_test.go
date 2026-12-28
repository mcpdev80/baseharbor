package application

import (
	"context"
	"errors"
	"fmt"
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
// write/read, proves restart recovery of that value, and then exercises the
// real rotation path for the Valkey password. File and Compose assertions are
// limited to proving that no plaintext gateway/proxy service was rendered;
// they are not accepted as proof of TLS behaviour.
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

	kvInstance := "store"
	key := fmt.Sprintf("native-tls-e2e-%s-%d", t.Name(), time.Now().UnixNano())
	value := fmt.Sprintf("durable-%d", time.Now().UnixNano())
	valkeyService := runtimeServiceName("valkey", kvInstance)
	if _, err := compose.ExecProject(ctx, project, files.Compose, files.Env, valkeyService, "sh", "-ec", fmt.Sprintf(
		"VALKEYCLI_AUTH=\"$VALKEY_PASSWORD\" valkey-cli --tls --cacert /run/baseharbor/tls/ca.pem -h localhost -p 6379 set %q %q", key, value,
	)); err != nil {
		t.Fatalf("authenticated native TLS write failed: %v", err)
	}
	if got, err := compose.ExecProject(ctx, project, files.Compose, files.Env, valkeyService, "sh", "-ec", fmt.Sprintf(
		"VALKEYCLI_AUTH=\"$VALKEY_PASSWORD\" valkey-cli --tls --cacert /run/baseharbor/tls/ca.pem -h localhost -p 6379 get %q", key,
	)); err != nil || strings.TrimSpace(got) != value {
		t.Fatalf("authenticated native TLS read mismatch: got=%q err=%v", got, err)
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
	if _, err := compose.ExecProject(ctx, project, files.Compose, files.Env, valkeyService, "sh", "-ec",
		"valkey-cli -h localhost -p 6379 ping"); err == nil {
		t.Fatal("plaintext Valkey connection was unexpectedly accepted")
	}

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
	if !strings.Contains(out, "WRONGPASS") {
		t.Fatalf("old Valkey credential was not rejected with WRONGPASS after rotation: out=%q", out)
	}
	if got, err := compose.ExecProject(ctx, project, files.Compose, files.Env, valkeyService, "sh", "-ec", fmt.Sprintf(
		"VALKEYCLI_AUTH=%q valkey-cli --tls --cacert /run/baseharbor/tls/ca.pem -h localhost -p 6379 get %q", newPassword, key,
	)); err != nil || strings.TrimSpace(got) != value {
		t.Fatalf("new credential could not read retained value: got=%q err=%v", got, err)
	}

	t.Logf("verified authenticated native TLS data write/read, restart recovery, foreign-credential rejection, plaintext rejection, and credential rotation for %q", valkeyService)
}

func execValkeyProjectCLI(ctx context.Context, compose bhruntime.RuntimeProvider, project string, files RuntimeFiles, service, script string) (string, error) {
	return compose.ExecProject(ctx, project, files.Compose, files.Env, service, "sh", "-c", script)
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
