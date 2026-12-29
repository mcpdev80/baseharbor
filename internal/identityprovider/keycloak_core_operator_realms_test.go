package identityprovider

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/devgateway"
	"github.com/mcpdev80/baseharbor/internal/testsupport/runtimeprovider"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

// TestCoreOperatorRealmsBruteForceProtected verifies that both the Core realm and
// the managed Operator realm are created with BruteForceProtected=true on the
// actual production realization path. This test exercises EnsureCoreIdentity and
// EnsureManagedOperatorOIDC against a real runtime, then reads back both stored
// realms through the admin API to verify brute force protection and ownership.
func TestCoreOperatorRealmsBruteForceProtected(t *testing.T) {
	if os.Getenv("BASEHARBOR_KEYCLOAK_SINGLE_NATIVE_ACCEPTANCE") != "1" {
		t.Skip("native Keycloak identity realm readback belongs to selected Docker/Podman acceptance")
	}
	kind := strings.TrimSpace(os.Getenv("BASEHARBOR_TEST_RUNTIME"))
	if kind != "docker" && kind != "podman" {
		t.Fatalf("select docker or podman for native Identity acceptance, got %q", kind)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	runtime, err := runtimeprovider.Resolve(ctx)
	if err != nil {
		t.Fatal(err)
	}
	issuer := serviceissuer.New(t)
	root := t.TempDir()
	namespace := "core-operator-realms-" + kind
	installationID := "a7c9f3e2-1b4d-4e8a-9c6f-5d2e7a1b3c4f"

	// Register cleanup first so failed runs still clean up resources.
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 2*time.Minute)
		defer stop()
		if err := devgateway.DestroyTarget(cleanup, runtime, namespace); err != nil {
			t.Logf("gateway cleanup: %v", err)
		}
		if files, err := ExistingCoreRuntimeFiles(root, namespace); err == nil {
			if err := runtime.DestroyProject(cleanup, files.Project, files.Compose, files.Env); err != nil {
				t.Logf("core project cleanup: %v", err)
			}
		}
	})

	// Step 1: Realize Core Identity through the production path.
	t.Logf("step 1: EnsureCoreIdentity namespace=%s", namespace)
	start := time.Now()
	endpoint, err := EnsureCoreIdentity(ctx, runtime, issuer, root, namespace, installationID)
	if err != nil {
		t.Fatalf("EnsureCoreIdentity failed after %s: %v", time.Since(start), err)
	}
	t.Logf("EnsureCoreIdentity OK after %s; issuer endpoint: %s", time.Since(start), endpoint)

	// Verify the Core realm through the protected admin interface.
	coreFiles, err := ExistingCoreRuntimeFiles(root, namespace)
	if err != nil {
		t.Fatal(err)
	}
	coreAdmin, err := operatorKeycloakAdmin(ctx, coreFiles)
	if err != nil {
		t.Fatal(err)
	}
	status, body, err := coreAdmin.do(ctx, "GET", "/admin/realms/baseharbor", nil)
	if err != nil || status != 200 {
		t.Fatalf("core realm admin read: status=%d err=%v", status, err)
	}
	var coreRealm keycloakRealm
	if err := decodeJSON(body, &coreRealm); err != nil {
		t.Fatal(err)
	}

	// Assert Core realm brute force protection.
	if !coreRealm.BruteForceProtected {
		t.Fatal("core realm was created without BruteForceProtected=true")
	}

	// Assert Core realm ownership attributes. The installation-owned Core realm
	// is stamped by EnsureCoreIdentity in core.go with owner=baseharbor,
	// scope=installation and the concrete baseharbor.installation ID.
	if coreRealm.Attributes == nil {
		t.Fatal("core realm has no ownership attributes")
	}
	if coreRealm.Attributes["baseharbor.owner"] != "baseharbor" {
		t.Fatalf("core realm owner attribute mismatch: got %q, want %q", coreRealm.Attributes["baseharbor.owner"], "baseharbor")
	}
	if coreRealm.Attributes["baseharbor.scope"] != "installation" {
		t.Fatalf("core realm scope attribute mismatch: got %q, want %q", coreRealm.Attributes["baseharbor.scope"], "installation")
	}
	if coreRealm.Attributes["baseharbor.installation"] != installationID {
		t.Fatalf("core realm installation attribute mismatch: got %q, want %q", coreRealm.Attributes["baseharbor.installation"], installationID)
	}

	t.Logf("core realm verified: bruteforce=%v owner=%s scope=%s installation=%s",
		coreRealm.BruteForceProtected,
		coreRealm.Attributes["baseharbor.owner"],
		coreRealm.Attributes["baseharbor.scope"],
		coreRealm.Attributes["baseharbor.installation"])

	// Step 2: Realize managed Operator realm through the production path.
	t.Logf("step 2: EnsureManagedOperatorOIDC namespace=%s target=%s env=dev", namespace, namespace)
	start = time.Now()
	managed, err := EnsureManagedOperatorOIDC(ctx, runtime, issuer, root, namespace, namespace, "dev")
	if err != nil {
		t.Fatalf("EnsureManagedOperatorOIDC failed after %s: %v", time.Since(start), err)
	}
	t.Logf("EnsureManagedOperatorOIDC OK after %s; issuer=%s client=%s callbackPort=%d",
		time.Since(start), managed.Issuer, managed.ClientID, managed.CallbackPort)

	// Verify the Operator realm through the protected admin interface.
	operatorApp := application.Manifest{
		Version:     application.CurrentVersion,
		Name:        "operator-access",
		Environment: "dev",
		Services:    application.Services{Identity: true},
	}
	operatorFiles, err := ExistingKeycloakFilesAt(operatorApp, root, namespace)
	if err != nil {
		t.Fatal(err)
	}
	operatorAdmin, err := operatorKeycloakAdmin(ctx, operatorFiles)
	if err != nil {
		t.Fatal(err)
	}
	realmName := operatorRealm("dev")
	status, body, err = operatorAdmin.do(ctx, "GET", "/admin/realms/"+realmName, nil)
	if err != nil || status != 200 {
		t.Fatalf("operator realm admin read: status=%d err=%v", status, err)
	}
	var operatorRealmState keycloakRealm
	if err := decodeJSON(body, &operatorRealmState); err != nil {
		t.Fatal(err)
	}

	// Assert Operator realm brute force protection.
	if !operatorRealmState.BruteForceProtected {
		t.Fatal("operator realm was created without BruteForceProtected=true")
	}

	// Assert Operator realm ownership attributes.
	if operatorRealmState.Attributes == nil {
		t.Fatal("operator realm has no ownership attributes")
	}
	expectedOwner := "baseharbor"
	expectedScope := "operator"
	expectedTarget := namespace
	expectedEnvironment := "dev"

	if operatorRealmState.Attributes["baseharbor.owner"] != expectedOwner {
		t.Fatalf("operator realm owner attribute mismatch: got %q, want %q",
			operatorRealmState.Attributes["baseharbor.owner"], expectedOwner)
	}
	if operatorRealmState.Attributes["baseharbor.scope"] != expectedScope {
		t.Fatalf("operator realm scope attribute mismatch: got %q, want %q",
			operatorRealmState.Attributes["baseharbor.scope"], expectedScope)
	}
	if operatorRealmState.Attributes["baseharbor.target"] != expectedTarget {
		t.Fatalf("operator realm target attribute mismatch: got %q, want %q",
			operatorRealmState.Attributes["baseharbor.target"], expectedTarget)
	}
	if operatorRealmState.Attributes["baseharbor.environment"] != expectedEnvironment {
		t.Fatalf("operator realm environment attribute mismatch: got %q, want %q",
			operatorRealmState.Attributes["baseharbor.environment"], expectedEnvironment)
	}

	t.Logf("operator realm verified: bruteforce=%v owner=%s scope=%s target=%s environment=%s",
		operatorRealmState.BruteForceProtected,
		operatorRealmState.Attributes["baseharbor.owner"],
		operatorRealmState.Attributes["baseharbor.scope"],
		operatorRealmState.Attributes["baseharbor.target"],
		operatorRealmState.Attributes["baseharbor.environment"])

	// Step 3: Verify both realms coexist and maintain independent ownership.
	t.Logf("step 3: verifying realm independence")
	if coreRealm.Realm != "baseharbor" {
		t.Fatalf("core realm name mismatch: got %q, want %q", coreRealm.Realm, "baseharbor")
	}
	if operatorRealmState.Realm != realmName {
		t.Fatalf("operator realm name mismatch: got %q, want %q", operatorRealmState.Realm, realmName)
	}
	if coreRealm.ID == operatorRealmState.ID {
		t.Fatal("core and operator realms share the same realm ID; realms must be independent")
	}

	t.Logf("realm independence verified: core=%s operator=%s", coreRealm.Realm, operatorRealmState.Realm)
}
