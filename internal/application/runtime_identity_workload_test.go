package application

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRuntimeIdentityWorkloadOverrideIsOptionalWithoutConsumers(t *testing.T) {
	m := New("demo", "dev", true, false, true)
	files := RuntimeFiles{Dir: filepath.Join(t.TempDir(), "runtime")}
	files.Bindings = filepath.Join(files.Dir, "bindings")
	workload := WorkloadFiles{Services: []string{"api"}}

	t.Setenv("BASEHARBOR_RUNTIME_API_URL", "")
	path, enabled, err := MaterializeRuntimeIdentityWorkloadOverride(m, workload, files, WorkloadBindingPlan{})
	if err != nil {
		t.Fatalf("unused runtime API should remain optional: %v", err)
	}
	if enabled || path != "" {
		t.Fatalf("runtime identity path=%q enabled=%v, want disabled without consumers", path, enabled)
	}
	if _, err := os.Stat(RuntimeIdentityTokenPath(files)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("runtime token should not be materialized without consumers: %v", err)
	}
}

func TestRuntimeIdentityWorkloadOverrideDefaultsSecureAPIURLForConsumer(t *testing.T) {
	m := WithRuntimePermission(New("demo", "dev", true, false, true), "object-storage.s3/v1", []string{"api"}, "runtime.create")
	files := RuntimeFiles{Dir: filepath.Join(t.TempDir(), "runtime")}
	files.Bindings = filepath.Join(files.Dir, "bindings")
	workload := WorkloadFiles{Services: []string{"api"}}
	plan := WorkloadBindingPlan{RuntimeIdentityServices: []string{"api"}}
	materializeRuntimeMTLSTestFiles(t, files)

	t.Setenv("BASEHARBOR_RUNTIME_API_URL", "")
	path, enabled, err := MaterializeRuntimeIdentityWorkloadOverride(m, workload, files, plan)
	if err != nil {
		t.Fatalf("default runtime API URL should be automatic: %v", err)
	}
	if !enabled {
		t.Fatal("runtime identity override was not enabled")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "BASEHARBOR_RUNTIME_API_URL: \"https://baseharbor-runtime:8443\"") {
		t.Fatalf("override does not use automatic broker URL:\n%s", data)
	}

	t.Setenv("BASEHARBOR_RUNTIME_API_URL", "http://baseharbor.example")
	if _, _, err := MaterializeRuntimeIdentityWorkloadOverride(m, workload, files, plan); !errors.Is(err, ErrRuntimeAPIURL) {
		t.Fatalf("insecure runtime API URL error = %v", err)
	}
}

func TestRuntimeIdentityWorkloadOverrideScopesTokenAndFileSecrets(t *testing.T) {
	m := WithRequiredSecrets(WithRuntimePermission(New("demo", "dev", false, false, true), "object-storage.s3/v1", []string{"api"}, "runtime.create"), "TLS_KEY_FILE")
	files := RuntimeFiles{Dir: filepath.Join(t.TempDir(), "runtime")}
	files.Bindings = filepath.Join(files.Dir, "bindings")
	if err := os.MkdirAll(SecretFileHostDir(files), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(SecretFileHostPath(files, "TLS_KEY_FILE"), []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	materializeRuntimeMTLSTestFiles(t, files)
	workload := WorkloadFiles{Services: []string{"web", "worker", "api"}}
	plan := WorkloadBindingPlan{
		RuntimeIdentityServices: []string{"api"},
		FileSecretsByService: map[string][]string{
			"api": {"TLS_KEY_FILE"},
		},
	}
	t.Setenv("BASEHARBOR_RUNTIME_API_URL", "https://baseharbor.example/runtime/")

	path, enabled, err := MaterializeRuntimeIdentityWorkloadOverride(m, workload, files, plan)
	if err != nil {
		t.Fatal(err)
	}
	if !enabled {
		t.Fatal("runtime binding override was not enabled")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{
		"api:",
		"BASEHARBOR_RUNTIME_API_URL: \"https://baseharbor.example/runtime\"",
		"BASEHARBOR_RUNTIME_TOKEN_FILE: \"/run/secrets/baseharbor-runtime-token\"",
		"BASEHARBOR_RUNTIME_CA_FILE: \"/run/secrets/baseharbor-runtime-ca\"",
		"BASEHARBOR_RUNTIME_CLIENT_CERT_FILE: \"/run/secrets/baseharbor-runtime-client-cert\"",
		"BASEHARBOR_RUNTIME_CLIENT_KEY_FILE: \"/run/secrets/baseharbor-runtime-client-key\"",
		"TLS_CERT_FILE: \"/run/secrets/baseharbor-tls-cert\"",
		"TLS_KEY_FILE: \"/run/secrets/baseharbor-tls-key\"",
		"baseharbor-tls-cert:",
		"baseharbor-tls-key:",
		"baseharbor-runtime-client-key:",
		":/run/baseharbor/bindings/secrets/TLS_KEY_FILE:ro",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("override missing %q:\n%s", want, text)
		}
	}
	// With an explicit runtime permission the authorized service uses its own
	// service-scoped token secret, never the shared legacy app token.
	serviceSecret := runtimeServiceIdentitySecretName("api")
	if !strings.Contains(text, serviceSecret+":") {
		t.Fatalf("service-scoped token secret definition missing:\n%s", text)
	}
	if strings.Contains(text, "baseharbor-runtime-token:\n") {
		t.Fatalf("explicit permission unexpectedly used the shared legacy app token:\n%s", text)
	}
	for _, unwanted := range []string{"web:", "worker:"} {
		if strings.Contains(text, unwanted) {
			t.Fatalf("non-consuming service received protected binding %q:\n%s", unwanted, text)
		}
	}
	// With an explicit runtime permission the service-scoped identity token is
	// materialized (owner-only); the shared legacy app token is not.
	serviceTokenPath := RuntimeServiceIdentityTokenPath(files, "api")
	info, err := os.Stat(serviceTokenPath)
	if err != nil {
		t.Fatalf("service-scoped runtime identity token must be materialized: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("service token mode = %o, want 600", info.Mode().Perm())
	}
	if _, err := os.Stat(RuntimeIdentityTokenPath(files)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("shared legacy app token must not be materialized with an explicit permission: %v", err)
	}
	canonicalSecretInfo, err := os.Stat(SecretFileHostPath(files, "TLS_KEY_FILE"))
	if err != nil {
		t.Fatal(err)
	}
	if got := canonicalSecretInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("canonical application secret mode = %o, want 600", got)
	}
	projectedSecretInfo, err := os.Stat(filepath.Join(files.Bindings, "runtime-workload", "file-secrets", "TLS_KEY_FILE"))
	if err != nil {
		t.Fatal(err)
	}
	if got := projectedSecretInfo.Mode().Perm(); got != 0o644 {
		t.Fatalf("runtime application secret projection mode = %o, want 644", got)
	}
	projectionDir := filepath.Join(files.Bindings, "runtime-workload")
	projectionDirInfo, err := os.Stat(projectionDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := projectionDirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("runtime workload projection directory mode = %o, want 700", got)
	}
	// The authorized service uses its own service-scoped token projection; the
	// shared legacy app token is never projected.
	for _, name := range []string{
		serviceSecret,
		"baseharbor-runtime-ca",
		"baseharbor-runtime-client-cert",
		"baseharbor-runtime-client-key",
		"baseharbor-tls-cert",
		"baseharbor-tls-key",
	} {
		projectedInfo, err := os.Stat(filepath.Join(projectionDir, name))
		if err != nil {
			t.Fatalf("runtime workload projection %s must exist: %v", name, err)
		}
		if got := projectedInfo.Mode().Perm(); got != 0o644 {
			t.Fatalf("runtime workload projection %s mode = %o, want 644", name, got)
		}
	}
	if _, err := os.Stat(filepath.Join(projectionDir, "baseharbor-runtime-token")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("shared legacy app token must never be projected with an explicit permission")
	}
	overrideInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if overrideInfo.Mode().Perm() != 0o600 {
		t.Fatalf("override mode = %o, want 600", overrideInfo.Mode().Perm())
	}
}

func materializeRuntimeMTLSTestFiles(t *testing.T, files RuntimeFiles) {
	t.Helper()
	dir := RuntimeMTLSHostDir(files)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ca.pem", "client-cert.pem", "client-key.pem", "workload-cert.pem", "workload-key.pem"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("test"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRuntimeIdentityWorkloadOverrideUsesServiceScopedTokenForExplicitPermission(t *testing.T) {
	m := New("demo", "dev", false, false, true)
	m = WithRuntimePermission(m, "object-storage.s3/v1", []string{"api"}, "runtime.create")
	files := RuntimeFiles{Dir: filepath.Join(t.TempDir(), "runtime")}
	files.Bindings = filepath.Join(files.Dir, "bindings")
	materializeRuntimeMTLSTestFiles(t, files)
	workload := WorkloadFiles{Services: []string{"api"}}
	plan := WorkloadBindingPlan{RuntimeIdentityServices: []string{"api"}}

	path, enabled, err := MaterializeRuntimeIdentityWorkloadOverride(m, workload, files, plan)
	if err != nil {
		t.Fatal(err)
	}
	if !enabled {
		t.Fatal("runtime identity override was not enabled")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	serviceSecret := runtimeServiceIdentitySecretName("api")
	if !strings.Contains(text, "source: "+serviceSecret) {
		t.Fatalf("explicit runtime permission did not use service-scoped token %q:\n%s", serviceSecret, text)
	}
	if strings.Contains(text, "source: baseharbor-runtime-token\n") {
		t.Fatalf("explicit runtime permission unexpectedly fell back to legacy app token:\n%s", text)
	}
	if !strings.Contains(text, serviceSecret+":") {
		t.Fatalf("service-scoped token secret definition missing:\n%s", text)
	}

	// The public manifest load path must reject ambiguous cross-permission
	// grants before runtime identity materialization can consume them.
	invalid := runtimeManifestForCrossPermissionRegression(t)
	manifestPath := filepath.Join(t.TempDir(), RepositoryManifestName)
	if err := os.WriteFile(manifestPath, []byte(invalid.AuthoredYAML()), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadManifestFile(manifestPath); err == nil {
		t.Fatal("manifest load accepted a workload component granted under two runtime permissions")
	} else {
		for _, want := range []string{`workload component "api"`, "database.sql/v1", "object-storage.s3/v1"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("manifest load rejection must identify service and both conflicting permissions (%q missing): %v", want, err)
			}
		}
	}
}

// runtimeManifestForCrossPermissionRegression builds a manifest with one
// runtime permission per capability that both grant the same workload service,
// which the acceptance rule rejects as an ambiguous cross-permission grant.
func runtimeManifestForCrossPermissionRegression(t *testing.T) Manifest {
	t.Helper()
	m := New("demo", "dev", false, false, true)
	m = WithRuntimePermission(m, "object-storage.s3/v1", []string{"api"}, "runtime.create")
	m = WithRuntimePermission(m, "database.sql/v1", []string{"api"}, "runtime.get")
	return m
}

func TestRuntimeIdentityWorkloadOverrideRejectsCrossPermissionDuplicateService(t *testing.T) {
	m := runtimeManifestForCrossPermissionRegression(t)
	err := m.Validate()
	if err == nil {
		t.Fatal("expected validateRuntimePermissions to reject a service granted under two runtime permissions")
	}
	if !strings.Contains(err.Error(), `workload component "api"`) {
		t.Fatalf("duplicate permission error must identify service api, got: %v", err)
	}
	for _, want := range []string{"database.sql/v1", "object-storage.s3/v1"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("duplicate permission error must identify both conflicting capabilities (%q missing): %v", want, err)
		}
	}
}

// TestRuntimeIdentityWorkloadOverrideDistinctServicesRemainsValid confirms the
// cross-permission guard only rejects the ambiguous duplicate: distinct services
// in distinct permissions stay valid.
func TestRuntimeIdentityWorkloadOverrideDistinctServicesRemainsValid(t *testing.T) {
	m := New("demo", "dev", false, false, true)
	m = WithRuntimePermission(m, "object-storage.s3/v1", []string{"api"}, "runtime.create")
	m = WithRuntimePermission(m, "database.sql/v1", []string{"db"}, "runtime.get")
	if err := m.Validate(); err != nil {
		t.Fatalf("distinct services in distinct permissions must remain valid, got: %v", err)
	}
}
