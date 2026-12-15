package runtimeexecutor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/openbao"
)

func writeNonEmpty(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureFilesRejectsInjectableRuntimeImage(t *testing.T) {
	root := t.TempDir()
	write := func(name string, contents string) string {
		t.Helper()
		p := filepath.Join(root, name)
		writeNonEmpty(t, p, contents)
		return p
	}
	identity := openbao.RuntimeExecutorMTLSFiles{
		CA:         write("ca.pem", "ca"),
		Cert:       write("executor-cert.pem", "cert"),
		Key:        write("executor-key.pem", "key"),
		ClientCert: write("observer-client-cert.pem", "cc"),
		ClientKey:  write("observer-client-key.pem", "ck"),
	}
	admin := write("s3-admin.env", "ACCESS_KEY_ID=id\nSECRET_ACCESS_KEY=secret\n")
	trust := write("s3-ca.pem", "trust")
	t.Setenv("BASEHARBOR_RUNTIME_IMAGE", "baseharbor-runtime:test\n  inject: \"x\"\n")

	if _, err := EnsureFiles(filepath.Join(root, "data"), identity, admin, "https://seaweedfs-access:8443", trust); err == nil {
		t.Fatalf("EnsureFiles: injecting a second key into the executor image was accepted, want error")
	}
}

func TestEnsureFilesAcceptsCanonicalRuntimeImage(t *testing.T) {
	root := t.TempDir()
	write := func(name string, contents string) string {
		t.Helper()
		p := filepath.Join(root, name)
		writeNonEmpty(t, p, contents)
		return p
	}
	identity := openbao.RuntimeExecutorMTLSFiles{
		CA:         write("ca.pem", "ca"),
		Cert:       write("executor-cert.pem", "cert"),
		Key:        write("executor-key.pem", "key"),
		ClientCert: write("observer-client-cert.pem", "cc"),
		ClientKey:  write("observer-client-key.pem", "ck"),
	}
	admin := write("s3-admin.env", "ACCESS_KEY_ID=id\nSECRET_ACCESS_KEY=secret\n")
	trust := write("s3-ca.pem", "trust")
	t.Setenv("BASEHARBOR_RUNTIME_IMAGE", "ghcr.io/mcpdev80/baseharbor-runtime:0.4.28")

	files, err := EnsureFiles(filepath.Join(root, "data"), identity, admin, "https://seaweedfs-access:8443", trust)
	if err != nil {
		t.Fatalf("EnsureFiles with canonical image returned error: %v", err)
	}
	if files.Image != "ghcr.io/mcpdev80/baseharbor-runtime:0.4.28" {
		t.Fatalf("image = %q, want canonical", files.Image)
	}
}

func TestEnsureFilesRejectsEmptyProject3AdminCredentials(t *testing.T) {
	root := t.TempDir()
	write := func(name string, contents string) string {
		t.Helper()
		p := filepath.Join(root, name)
		writeNonEmpty(t, p, contents)
		return p
	}
	identity := openbao.RuntimeExecutorMTLSFiles{
		CA:         write("ca.pem", "ca"),
		Cert:       write("executor-cert.pem", "cert"),
		Key:        write("executor-key.pem", "key"),
		ClientCert: write("observer-client-cert.pem", "cc"),
		ClientKey:  write("observer-client-key.pem", "ck"),
	}
	// Empty source credential: the projected S3 admin file would be empty.
	admin := write("s3-admin.env", "")
	trust := write("s3-ca.pem", "trust")

	if _, err := EnsureFiles(filepath.Join(root, "data"), identity, admin, "https://seaweedfs-access:8443", trust); err == nil {
		t.Fatalf("EnsureFiles: empty projected S3 admin credentials accepted, want error")
	}
}

func TestRuntimeImageFromEnvironment(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		want    string
		wantErr bool
	}{
		{name: "empty uses default", value: "", want: DefaultImage},
		{name: "canonical tagged registry", value: "ghcr.io/mcpdev80/baseharbor-runtime:0.4.28", want: "ghcr.io/mcpdev80/baseharbor-runtime:0.4.28"},
		{name: "local registry port", value: "localhost:5000/baseharbor-runtime:test", want: "localhost:5000/baseharbor-runtime:test"},
		{name: "IPv6 registry with port", value: "[2001:db8::1]:5000/baseharbor-runtime:0.4.28", want: "[2001:db8::1]:5000/baseharbor-runtime:0.4.28"},
		{name: "IPv6 registry without port", value: "[2001:db8::1]/baseharbor-runtime:0.4.28", want: "[2001:db8::1]/baseharbor-runtime:0.4.28"},
		{name: "digest", value: "baseharbor-runtime@sha256:" + strings.Repeat("a", 64), want: "baseharbor-runtime@sha256:" + strings.Repeat("a", 64)},
		{name: "embedded newline", value: "baseharbor-runtime:test\n  inject: x", wantErr: true},
		{name: "trailing newline", value: "baseharbor-runtime:test\n", wantErr: true},
		{name: "carriage return", value: "baseharbor-runtime:test\r", wantErr: true},
		{name: "NUL", value: "baseharbor-runtime:test\x00", wantErr: true},
		{name: "empty repository component", value: "registry.example/repo//image:tag", wantErr: true},
		{name: "invalid repository component", value: "registry.example/repo/:tag", wantErr: true},
		{name: "trailing repository separator", value: "registry.example/repo_:tag", wantErr: true},
		{name: "invalid registry port", value: "localhost:99999/repo:tag", wantErr: true},
		{name: "zero registry port", value: "localhost:0/repo:tag", wantErr: true},
		{name: "invalid IPv6 registry", value: "[2001:db8::zz]/repo:tag", wantErr: true},
		{name: "bracketed IPv4 is not an IPv6 registry", value: "[192.0.2.1]/repo:tag", wantErr: true},
		{name: "IPv4-mapped IPv6 registry", value: "[::ffff:c000:201]/repo:tag", wantErr: true},
		{name: "invalid tag", value: "baseharbor-runtime:", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := runtimeImageFromEnvironment(tt.value)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("runtimeImageFromEnvironment(%q) accepted invalid value", tt.value)
				}
				return
			}
			if err != nil {
				t.Fatalf("runtimeImageFromEnvironment(%q): %v", tt.value, err)
			}
			if got != tt.want {
				t.Fatalf("image = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestEnsureFilesRejectsMalformedS3AdminCredentialsBeforeProjection(t *testing.T) {
	root := t.TempDir()
	write := func(name, contents string) string {
		t.Helper()
		path := filepath.Join(root, name)
		writeNonEmpty(t, path, contents)
		return path
	}
	identity := openbao.RuntimeExecutorMTLSFiles{
		CA: write("ca.pem", "ca"), Cert: write("executor-cert.pem", "cert"),
		Key: write("executor-key.pem", "key"), ClientCert: write("observer-client-cert.pem", "cc"),
		ClientKey: write("observer-client-key.pem", "ck"),
	}
	admin := write("s3-admin.env", "ACCESS_KEY_ID=id\nSECRET_ACCESS_KEY=\n")
	trust := write("s3-ca.pem", "trust")
	dataDir := filepath.Join(root, "data")
	t.Setenv("BASEHARBOR_RUNTIME_IMAGE", "baseharbor-runtime:test")
	if _, err := EnsureFiles(dataDir, identity, admin, "https://seaweedfs-access:8443", trust); err == nil {
		t.Fatal("EnsureFiles accepted incomplete S3 admin credentials")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "runtime-executor", "s3-admin.env")); !os.IsNotExist(err) {
		t.Fatalf("invalid credentials were projected, stat err = %v", err)
	}
}

func TestComposeYAMLUsesNonRootPreparedStateVolume(t *testing.T) {
	got := composeYAML(
		"baseharbor-runtime:test",
		openbao.RuntimeExecutorMTLSFiles{
			CA:         "/tmp/ca.pem",
			Cert:       "/tmp/executor-cert.pem",
			Key:        "/tmp/executor-key.pem",
			ClientCert: "/tmp/observer-client-cert.pem",
			ClientKey:  "/tmp/observer-client-key.pem",
		},
		"/tmp/s3-admin.env",
		"https://seaweedfs-access:8443",
		"/tmp/s3-ca.pem",
	)

	if strings.Contains(got, "state-init:") {
		t.Fatalf("runtime executor compose unexpectedly contains privileged state init service:\n%s", got)
	}
	for _, want := range []string{
		`command: ["platform", "local", "serve"]`,
		"runtime-resource-state:/var/lib/baseharbor/runtime-resources",
		"read_only: true",
		"cap_drop:",
		"- ALL",
		"healthcheck:",
		"https://baseharbor-runtime-executor:9443/readyz",
		"--cert",
		"/run/baseharbor/observability/client-cert.pem",
		"--key",
		"/run/secrets/observer-client-key",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("runtime executor compose missing %q:\n%s", want, got)
		}
	}
}

func TestProjectContainerReadableSecretPreservesProtectedSource(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "executor")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "admin.env")
	if err := os.WriteFile(source, []byte("ACCESS_KEY_ID=a\nSECRET_ACCESS_KEY=b\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	projected, err := projectContainerReadableSecret(dir, source, "s3-admin.env", "S3 admin credentials")
	if err != nil {
		t.Fatal(err)
	}

	sourceInfo, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	if got := sourceInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("source mode = %o, want 600", got)
	}
	projectedInfo, err := os.Stat(projected)
	if err != nil {
		t.Fatal(err)
	}
	if got := projectedInfo.Mode().Perm(); got != 0o644 {
		t.Fatalf("projection mode = %o, want 644 inside protected directory", got)
	}
	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("projection directory mode = %o, want 700", got)
	}
}

func TestProjectContainerReadablePublicFileAcceptsReadableTrustBundle(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "executor")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "ca.pem")
	if err := os.WriteFile(source, []byte("ca"), 0o644); err != nil {
		t.Fatal(err)
	}

	projected, err := projectContainerReadablePublicFile(dir, source, "s3-ca.pem", "S3 trust bundle")
	if err != nil {
		t.Fatal(err)
	}
	projectedInfo, err := os.Stat(projected)
	if err != nil {
		t.Fatal(err)
	}
	if got := projectedInfo.Mode().Perm(); got != 0o644 {
		t.Fatalf("projection mode = %o, want 644", got)
	}
}

func TestEnsureFilesProjectsExecutorPrivateKeyForNonRootRuntime(t *testing.T) {
	root := t.TempDir()
	write := func(name string, mode os.FileMode) string {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte(name), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	identity := openbao.RuntimeExecutorMTLSFiles{
		CA:         write("ca.pem", 0o644),
		Cert:       write("executor-cert.pem", 0o644),
		Key:        write("executor-key.pem", 0o600),
		ClientCert: write("observer-client-cert.pem", 0o644),
		ClientKey:  write("observer-client-key.pem", 0o600),
	}
	admin := filepath.Join(root, "s3-admin.env")
	if err := os.WriteFile(admin, []byte("ACCESS_KEY_ID=test-access\nSECRET_ACCESS_KEY=test-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	trust := write("s3-ca.pem", 0o644)
	t.Setenv("BASEHARBOR_RUNTIME_IMAGE", "baseharbor-runtime:test")

	files, err := EnsureFiles(filepath.Join(root, "data"), identity, admin, "https://seaweedfs-access:8443", trust)
	if err != nil {
		t.Fatal(err)
	}

	projected := filepath.Join(files.Dir, "executor-key.pem")
	info, err := os.Stat(projected)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o644 {
		t.Fatalf("projected executor key mode = %o, want 644", got)
	}
	sourceInfo, err := os.Stat(identity.Key)
	if err != nil {
		t.Fatal(err)
	}
	if got := sourceInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("canonical executor key mode = %o, want 600", got)
	}
	compose, err := os.ReadFile(files.Compose)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(compose), projected) {
		t.Fatalf("runtime executor compose does not use projected private key:\n%s", compose)
	}
}

func TestComposeYAMLMountsObserverIdentityWithoutOTLP(t *testing.T) {
	got := composeYAML(
		"baseharbor-runtime:test",
		openbao.RuntimeExecutorMTLSFiles{
			CA:         "/tmp/ca.pem",
			Cert:       "/tmp/executor-cert.pem",
			Key:        "/tmp/executor-key.pem",
			ClientCert: "/tmp/observer-client-cert.pem",
			ClientKey:  "/tmp/observer-client-key.pem",
		},
		"/tmp/s3-admin.env",
		"https://seaweedfs-access:8443",
		"/tmp/s3-ca.pem",
	)

	for _, want := range []string{
		"/run/baseharbor/observability/client-cert.pem:ro",
		"observer-client-key",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("runtime executor compose missing observer mTLS binding %q without OTLP:\n%s", want, got)
		}
	}
	if strings.Contains(got, "OTEL_EXPORTER_OTLP_ENDPOINT") {
		t.Fatalf("runtime executor compose unexpectedly enables OTLP without binding:\n%s", got)
	}
}
