package objectstorage

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

func TestPhysicalBucketNameIsStableAndBounded(t *testing.T) {
	m := application.Manifest{
		Version:     application.CurrentVersion,
		Name:        "very-long-application-name-with-many-segments",
		Environment: "production",
	}
	first := PhysicalBucketName(m, "large-object-storage-bucket-name")
	second := PhysicalBucketName(m, "large-object-storage-bucket-name")
	if first != second {
		t.Fatalf("bucket name is not deterministic: %q vs %q", first, second)
	}
	if len(first) > 63 {
		t.Fatalf("bucket name length = %d, want <= 63: %q", len(first), first)
	}
	if !strings.HasPrefix(first, "bh-") {
		t.Fatalf("bucket name = %q, want BaseHarbor prefix", first)
	}
}

func TestSeaweedFSInstanceTrustBundleContainsPEM(t *testing.T) {
	state := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", state)

	files, err := EnsureProviderFiles(context.Background(), serviceissuer.New(t))
	if err != nil {
		t.Fatal(err)
	}
	instance, err := seaweedFSInstanceFromFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(instance.TrustBundle), "-----BEGIN CERTIFICATE-----") {
		t.Fatalf("runtime-neutral trust bundle does not contain PEM certificate")
	}
	if strings.Contains(string(instance.TrustBundle), filepath.Join("service-access", "pki", "ca.pem")) {
		t.Fatalf("runtime-neutral trust bundle contains CA path instead of PEM contents: %q", string(instance.TrustBundle))
	}
}

func TestServiceTrustBundleReturnsCAPath(t *testing.T) {
	state := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", state)

	files, err := EnsureProviderFiles(context.Background(), serviceissuer.New(t))
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := ServiceTrustBundle(files)
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(bundle) {
		t.Fatalf("trust bundle path = %q, want absolute path", bundle)
	}
	data, err := os.ReadFile(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "-----BEGIN CERTIFICATE-----") {
		t.Fatalf("trust bundle file does not contain PEM certificate")
	}
}

func TestEnsureProviderFilesUsesIAMWithoutGlobalS3Credentials(t *testing.T) {
	state := t.TempDir()
	t.Setenv("BASEHARBOR_STATE_DIR", state)

	files, err := EnsureProviderFiles(context.Background(), serviceissuer.New(t))
	if err != nil {
		t.Fatal(err)
	}
	env, err := os.ReadFile(files.Env)
	if err != nil {
		t.Fatal(err)
	}
	envText := string(env)
	if !strings.Contains(envText, "BASEHARBOR_SEAWEEDFS_PORT=") {
		t.Fatalf("provider environment missing selected port: %s", envText)
	}
	for _, forbidden := range []string{"ACCESS_KEY", "SECRET_KEY", "AWS_"} {
		if strings.Contains(envText, forbidden) {
			t.Fatalf("provider environment contains global S3 credential material %q: %s", forbidden, envText)
		}
	}
	info, err := os.Stat(files.Env)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("provider environment mode = %o, want 600", info.Mode().Perm())
	}

	compose, err := os.ReadFile(files.Compose)
	if err != nil {
		t.Fatal(err)
	}
	composeText := string(compose)
	for _, want := range []string{
		"- server",
		"- -s3=true",
		"- -s3.iam=true",
		"- -s3.iam.readOnly=false",
		"- -master.peers=seaweedfs-node-1:9333",
		"- -master.defaultReplication=000",
		"- -filer.defaultReplicaPlacement=000",
		"seaweedfs-node-1:",
	} {
		if !strings.Contains(composeText, want) {
			t.Fatalf("SeaweedFS IAM compose missing %q:\n%s", want, composeText)
		}
	}
	if strings.Contains(composeText, "seaweedfs-node-2") || strings.Contains(composeText, "seaweedfs-node-3") {
		t.Fatal("default provider created HA replicas")
	}
	if strings.Contains(composeText, "AWS_ACCESS_KEY_ID") || strings.Contains(composeText, "AWS_SECRET_ACCESS_KEY") {
		t.Fatalf("provider compose contains global S3 credentials:\n%s", composeText)
	}
	caddyfile, err := os.ReadFile(filepath.Join(files.Dir, "service-access", "config", "Caddyfile"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(caddyfile), "reverse_proxy http://seaweedfs-node-1:8333") {
		t.Fatalf("SeaweedFS stable frontend is not configured with single S3 member:\n%s", string(caddyfile))
	}
}

func TestSignedS3RequestUsesSigV4AndPathStyle(t *testing.T) {
	var gotMethod, gotPath, gotAuth, gotHash, gotDate, gotBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		gotMethod = r.Method
		gotPath = r.URL.EscapedPath()
		gotAuth = r.Header.Get("Authorization")
		gotHash = r.Header.Get("X-Amz-Content-Sha256")
		gotDate = r.Header.Get("X-Amz-Date")
		gotBody = string(body)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	credentials := application.ObjectStorageCredentials{
		AccessKeyID:     "BASEHARBORTESTKEY",
		SecretAccessKey: "baseharbor-test-secret",
	}
	status, _, err := signedS3Request(
		context.Background(),
		server.Client(),
		server.URL,
		http.MethodPut,
		"assets",
		"folder/probe.txt",
		credentials,
		[]byte("probe"),
	)
	if err != nil {
		t.Fatal(err)
	}
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if gotMethod != http.MethodPut || gotPath != "/assets/folder/probe.txt" || gotBody != "probe" {
		t.Fatalf("request = method %s path %s body %q", gotMethod, gotPath, gotBody)
	}
	if !strings.HasPrefix(gotAuth, "AWS4-HMAC-SHA256 Credential=BASEHARBORTESTKEY/") {
		t.Fatalf("authorization header = %q", gotAuth)
	}
	if gotHash == "" || gotDate == "" {
		t.Fatalf("SigV4 headers missing: hash=%q date=%q", gotHash, gotDate)
	}
}

func TestSeaweedFSProviderRunsUnprivileged(t *testing.T) {
	text := providerComposeYAML()
	for _, want := range []string{
		"read_only: true",
		"cap_drop: [\"ALL\"]",
		"cap_add: [\"CHOWN\", \"SETGID\", \"SETUID\"]",
		"no-new-privileges:true",
		"/tmp:rw,noexec,nosuid,nodev",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("SeaweedFS provider missing %q:\n%s", want, text)
		}
	}
}

func TestSeaweedFSProviderUsesQualifiedImageReference(t *testing.T) {
	text := providerComposeYAML()
	if !strings.Contains(text, "image: "+ProviderImage) {
		t.Fatalf("SeaweedFS provider compose does not use qualified ProviderImage %q:\n%s", ProviderImage, text)
	}
	if strings.Contains(text, "image: chrislusf/seaweedfs:") {
		t.Fatalf("SeaweedFS provider compose contains unqualified image reference:\n%s", text)
	}
}

func TestSeaweedFSReferenceImageIsPinned(t *testing.T) {
	if ProviderImage != "docker.io/chrislusf/seaweedfs:4.59" {
		t.Fatalf("unexpected SeaweedFS reference image %q", ProviderImage)
	}
}

func TestSeaweedFSManagementUIUsesHardenedWritableTmpfs(t *testing.T) {
	base := providerComposeYAML()
	access := serviceaccess.HTTPGatewayFiles{
		Caddyfile: "/tmp/admin-access/config/Caddyfile",
		Material: serviceaccess.TLSMaterial{
			CA:                "/tmp/admin-access/runtime/ca.pem",
			ServerCertificate: "/tmp/admin-access/runtime/server.pem",
			ServerKey:         "/tmp/admin-access/runtime/server-key.pem",
		},
	}
	got := providerComposeWithManagementUI(base, access)
	if count := strings.Count(got, "/tmp:rw,noexec,nosuid,nodev"); count < 3 {
		t.Fatalf("SeaweedFS HA compose has %d hardened /tmp mounts, want at least 3:\n%s", count, got)
	}
	for _, service := range []string{"seaweedfs-admin-1:"} {
		index := strings.Index(got, service)
		if index < 0 {
			t.Fatalf("management UI service %s missing", service)
		}
		block := got[index:]
		if end := strings.Index(block, "\n\n"); end >= 0 {
			block = block[:end]
		}
		if !strings.Contains(block, "/tmp:rw,noexec,nosuid,nodev") {
			t.Fatalf("%s missing hardened writable /tmp:\n%s", service, block)
		}
		if !strings.Contains(block, "cap_add: [\"CHOWN\", \"SETGID\", \"SETUID\"]") {
			t.Fatalf("%s missing the minimal capabilities needed by the image entrypoint to drop privileges:\n%s", service, block)
		}
	}
}

type eventuallyVisibleSeaweedFS struct {
	lists int
}

func (f *eventuallyVisibleSeaweedFS) Apply(context.Context) (SeaweedFSInstance, error) {
	return SeaweedFSInstance{}, nil
}
func (f *eventuallyVisibleSeaweedFS) Existing(context.Context) (SeaweedFSInstance, error) {
	return SeaweedFSInstance{}, nil
}
func (f *eventuallyVisibleSeaweedFS) Admin(_ context.Context, command string) (string, error) {
	if command == "s3.bucket.list" {
		f.lists++
		if f.lists < 3 {
			return "", nil
		}
		return "bh-demo-dev-uploads\n", nil
	}
	return "", nil
}
func (f *eventuallyVisibleSeaweedFS) Destroy(context.Context) error { return nil }

func TestWaitBucketExistsToleratesSeaweedFSReadAfterWriteLag(t *testing.T) {
	realization := &eventuallyVisibleSeaweedFS{}
	driver := NewDriverWithRealization(realization, application.Manifest{}, application.RuntimeFiles{})
	if err := driver.waitBucketExists(context.Background(), "bh-demo-dev-uploads"); err != nil {
		t.Fatal(err)
	}
	if realization.lists < 3 {
		t.Fatalf("bucket visibility checks = %d, want retries before success", realization.lists)
	}
}
