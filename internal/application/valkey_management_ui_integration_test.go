package application

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/runtime/contract"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	"github.com/mcpdev80/baseharbor/internal/testsupport/runtimeprovider"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

func TestDurableValkeyManagementUIRuntimeAcceptanceInCI(t *testing.T) {
	if os.Getenv("BASEHARBOR_VALKEY_UI_ACCEPTANCE") != "1" {
		t.Skip("durable Valkey management UI acceptance requires BASEHARBOR_VALKEY_UI_ACCEPTANCE=1")
	}
	useApplicationScopedDataProviders(t)

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()

	runtime, err := runtimeprovider.Resolve(ctx)
	if err != nil {
		t.Fatal(err)
	}
	store := Store{Root: filepath.Join(t.TempDir(), "apps"), Namespace: "valkey-ui-acceptance"}
	m := Manifest{
		Version:       CurrentVersion,
		ApplicationID: MustNewApplicationID(),
		Name:          "valkey-ui-ci",
		Environment:   "dev",
		Services: Services{
			KeyValue:             true,
			KeyValueManagementUI: true,
		},
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	files, err := EnsureRuntime(ctx, serviceissuer.New(t), store, m)
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.ConfigProject(ctx, files.Project, files.Compose, files.Env); err != nil {
		t.Fatal(err)
	}
	if err := runtime.UpProject(ctx, files.Project, files.Compose, files.Env); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if t.Failed() && os.Getenv("BASEHARBOR_VALKEY_UI_KEEP_ON_FAILURE") == "1" {
			return
		}
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cleanupCancel()
		if err := runtime.DestroyProject(cleanupCtx, files.Project, files.Compose, files.Env); err != nil {
			t.Errorf("destroy durable Valkey UI runtime: %v", err)
		}
	}()

	deadline := time.Now().Add(120 * time.Second)
	for {
		uiErr := VerifyApplicationManagementUIs(ctx, m, files)
		valkeyErr := VerifyValkeyRuntime(ctx, runtime, m, files)
		if uiErr == nil && valkeyErr == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("durable Valkey management UI never became ready: ui=%v valkey=%v", uiErr, valkeyErr)
		}
		time.Sleep(time.Second)
	}

	surfaces, _, err := ApplicationManagementUISurfaces(m, files)
	if err != nil {
		t.Fatal(err)
	}
	if len(surfaces) != 1 || surfaces[0].Service != "key-value" || surfaces[0].Authentication != "http-basic" {
		t.Fatalf("unexpected durable Valkey management surfaces: %#v", surfaces)
	}

	running, err := runtime.RunningServicesProject(ctx, files.Project, files.Compose, files.Env)
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(running)
	// The application-local single Valkey realization runs exactly three
	// services: the native Valkey member, the cache UI, and the UI access
	// gateway. There is no separate valkey-access service; the UI reaches the
	// member through its network alias, which is not a running service.
	want := []string{"cache-ui", "cache-ui-access", "valkey"}
	if len(running) != len(want) {
		t.Fatalf("unexpected durable Valkey UI runtime services: got %#v want %#v", running, want)
	}
	for i := range want {
		if running[i] != want[i] {
			t.Fatalf("unexpected durable Valkey UI runtime services: got %#v want %#v", running, want)
		}
	}

	// Prove a real UI-mediated authenticated Valkey read through the UI backend
	// path. The cache UI's redis-commander backend connects to the native Valkey
	// member through its valkey-access network alias over native TLS (CA and
	// server-name verification). Writing a key directly into the member and then
	// reading it back through the redis-commander API exercises that exact
	// backend connection end to end: the read only succeeds when the alias
	// resolves, the certificate carries the alias as a DNS subject alternative
	// name, and the native ACL password authenticates the backend session.
	verifyDurableValkeyUIBackedRead(t, ctx, runtime, m, files)
}

// verifyDurableValkeyUIBackedRead writes a key into the native Valkey member
// with an authenticated native TLS client, then reads it back through the
// cache UI's redis-commander API over its verified TLS connection to the
// valkey-access alias. A mismatch or any transport failure fails the test.
func verifyDurableValkeyUIBackedRead(t *testing.T, ctx context.Context, runtime contract.RuntimeProvider, m Manifest, files RuntimeFiles) {
	t.Helper()
	values, err := readRuntimeEnv(files.Env)
	if err != nil {
		t.Fatalf("read cache UI runtime env: %v", err)
	}
	instance := ValkeyInstanceNames(m)[0]
	valkeyService := runtimeServiceName("valkey", instance)
	key := fmt.Sprintf("ui-backed-read-%d", time.Now().UnixNano())
	value := fmt.Sprintf("ui-backed-value-%d", time.Now().UnixNano())

	// Authenticated native TLS write directly into the member, mirroring the
	// durable Valkey runtime acceptance path.
	if _, err := runtime.ExecProject(ctx, files.Project, files.Compose, files.Env, valkeyService, "sh", "-ec", fmt.Sprintf(
		"VALKEYCLI_AUTH=\"$VALKEY_PASSWORD\" valkey-cli --tls --cacert /run/baseharbor/tls/ca.pem -h localhost -p 6379 set %q %q", key, value,
	)); err != nil {
		t.Fatalf("authenticated native TLS write into Valkey member failed: %v", err)
	}

	policy, err := serviceaccess.Resolve(m.Environment, "redis-commander", serviceaccess.AuthenticationNative)
	if err != nil {
		t.Fatalf("resolve cache UI access policy: %v", err)
	}
	material, err := serviceaccess.ExistingTLSMaterial(policy, filepath.Join(files.Dir, "providers", "management-ui", "cache", "pki"))
	if err != nil {
		t.Fatalf("load cache UI TLS material: %v", err)
	}
	client, err := serviceaccess.NewHTTPClient(material, false)
	if err != nil {
		t.Fatalf("build cache UI TLS client: %v", err)
	}
	port, err := atoiPort(values[CacheUIHostPortEnv])
	if err != nil {
		t.Fatalf("parse cache UI host port: %v", err)
	}
	base, err := serviceaccess.LoopbackHTTPSURL(port)
	if err != nil {
		t.Fatalf("build cache UI loopback URL: %v", err)
	}

	// Sign in to redis-commander to obtain a bearer token. The sign-in uses the
	// UI's own HTTP basic credentials over the verified TLS connection.
	signInBody := fmt.Sprintf(`{"username":%q,"password":%q}`, values[CacheUIUserEnv], values[CacheUIPasswordEnv])
	signInReq, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/signin", strings.NewReader(signInBody))
	if err != nil {
		t.Fatalf("build cache UI sign-in request: %v", err)
	}
	signInReq.Header.Set("Content-Type", "application/json")
	signInResp, err := client.Do(signInReq)
	if err != nil {
		t.Fatalf("cache UI sign-in request failed: %v", err)
	}
	signInData, err := io.ReadAll(io.LimitReader(signInResp.Body, 1<<20))
	closeQuietly(signInResp.Body)
	if err != nil {
		t.Fatalf("read cache UI sign-in response: %v", err)
	}
	if signInResp.StatusCode != http.StatusOK {
		t.Fatalf("cache UI sign-in returned %d: %s", signInResp.StatusCode, strings.TrimSpace(string(signInData)))
	}
	var signIn struct {
		OK          bool   `json:"ok"`
		BearerToken string `json:"bearerToken"`
	}
	if err := json.Unmarshal(signInData, &signIn); err != nil {
		t.Fatalf("decode cache UI sign-in response: %v", err)
	}
	if !signIn.OK || signIn.BearerToken == "" {
		t.Fatalf("cache UI sign-in did not return a bearer token: %s", strings.TrimSpace(string(signInData)))
	}

	// Read the key back through the redis-commander API. The redis-commander
	// backend connection is addressed by its standalone connection id
	// R:<host>:<port>:<db>, where host is the valkey-access alias. This read
	// traverses the verified TLS backend connection to the native member.
	connectionID := "R:" + valkeyAccessService(instance) + ":6379:0"
	readReq, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/apiv1/key/"+connectionID+"/"+key, nil)
	if err != nil {
		t.Fatalf("build cache UI key read request: %v", err)
	}
	readReq.Header.Set("Authorization", "Bearer "+signIn.BearerToken)
	readResp, err := client.Do(readReq)
	if err != nil {
		t.Fatalf("cache UI key read request failed: %v", err)
	}
	readData, err := io.ReadAll(io.LimitReader(readResp.Body, 1<<20))
	closeQuietly(readResp.Body)
	if err != nil {
		t.Fatalf("read cache UI key read response: %v", err)
	}
	if readResp.StatusCode != http.StatusOK {
		t.Fatalf("cache UI key read returned %d: %s", readResp.StatusCode, strings.TrimSpace(string(readData)))
	}
	var readResult struct {
		Key   string `json:"key"`
		Type  string `json:"type"`
		Value string `json:"value"`
	}
	if err := json.Unmarshal(readData, &readResult); err != nil {
		t.Fatalf("decode cache UI key read response: %v", err)
	}
	if readResult.Key != key || readResult.Type != "string" || readResult.Value != value {
		t.Fatalf("UI-backed Valkey read mismatch: got key=%q type=%q value=%q want key=%q type=string value=%q",
			readResult.Key, readResult.Type, readResult.Value, key, value)
	}
}

func atoiPort(value string) (int, error) {
	var port int
	if _, err := fmt.Sscanf(value, "%d", &port); err != nil {
		return 0, err
	}
	return port, nil
}

func closeQuietly(body io.Closer) {
	if body != nil {
		_ = body.Close()
	}
}
