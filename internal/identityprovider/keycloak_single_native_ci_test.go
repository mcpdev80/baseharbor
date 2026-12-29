package identityprovider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/testsupport/runtimeprovider"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

// TestKeycloakSingleNativeSQLInCI verifies the smallest real Identity graph:
// one selected Keycloak member and its dedicated PostgreSQL dependency.
// Shared Core SQL is covered by the separate managed-Identity/Core journeys.
func TestKeycloakSingleNativeSQLInCI(t *testing.T) {
	if os.Getenv("BASEHARBOR_KEYCLOAK_SINGLE_NATIVE_ACCEPTANCE") != "1" {
		t.Skip("real Keycloak/SQL belongs to selected Docker/Podman acceptance")
	}
	kind := strings.TrimSpace(os.Getenv("BASEHARBOR_TEST_RUNTIME"))
	if kind != "docker" && kind != "podman" {
		t.Fatalf("select docker or podman for native Identity acceptance, got %q", kind)
	}
	t.Setenv(application.ProviderScopeEnv(capability.ProviderKeycloak), string(capability.ScopeApplication))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	provider, err := runtimeprovider.Resolve(ctx)
	if err != nil {
		t.Fatal(err)
	}
	issuer := serviceissuer.New(t)
	root := t.TempDir()
	namespace := "keycloak-single-native-ci"
	app := application.WithIdentity(application.New("keycloak-single-native-ci", "test", false, false, false))
	store := application.Store{Root: filepath.Join(root, "application"), Namespace: namespace}
	appFiles := application.RuntimeFilesFor(store, app)
	if err := os.MkdirAll(appFiles.Bindings, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(appFiles.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{appFiles.Env, appFiles.ApplicationEnv} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	driver := NewKeycloakDriver(provider, app, appFiles, issuer, root, namespace)
	resource := capability.Resource{
		Application: app.Name, Kind: capability.Identity,
		Name: "default", Provider: capability.ProviderKeycloak,
	}
	binding := capability.Binding{
		Resource: resource,
		Identity: &capability.IdentityBinding{Scopes: []string{"openid", "profile", "email"}},
	}
	if err := driver.Preflight(ctx, resource, binding); err != nil {
		t.Fatal(err)
	}
	if err := driver.Provision(ctx, resource, binding); err != nil {
		t.Fatal(err)
	}
	files, err := ExistingKeycloakFilesAt(app, root, namespace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 90*time.Second)
		defer stop()
		if err := provider.DestroyProject(cleanup, files.Project, files.Compose, files.Env); err != nil {
			t.Errorf("clean up native Keycloak/SQL fixture: %v", err)
		}
	})
	if err := driver.Bind(ctx, resource, binding); err != nil {
		t.Fatal(err)
	}
	if err := driver.Verify(ctx, resource, binding); err != nil {
		t.Fatal(err)
	}
	// Prove the public identity surface directly: the JWKS endpoint answers
	// with at least one signing key, and the realm client/admin contracts are
	// unchanged on the real fixture.
	assertKeycloakJWKSPresent(t, ctx, driver)
	assertKeycloakManagedRegistrationUnchanged(t, ctx, driver)
	assertKeycloakTokenIssuerMatchesLogin(t, ctx, driver)

	// Capture registration identity after first Bind/Verify, then repeat the
	// Bind/Verify cycle with the same binding and prove identity and ownership
	// are preserved. This detects any same-name recreation or ownership drift.
	capturedRealmID, capturedClientUUID := assertKeycloakRegistrationIdentityPreserved(t, ctx, driver)
	if err := driver.Bind(ctx, resource, binding); err != nil {
		t.Fatalf("repeat Bind with same binding: %v", err)
	}
	if err := driver.Verify(ctx, resource, binding); err != nil {
		t.Fatalf("repeat Verify with same binding: %v", err)
	}
	assertKeycloakRegistrationIdentityAfterRotation(t, ctx, driver, capturedRealmID, capturedClientUUID)
	// Negative TLS/auth proof on the real fixture: the published endpoint is
	// TLS-only, rejects a client that does not trust the projected gateway CA,
	// and rejects wrong admin credentials with a real OAuth error.
	assertKeycloakNativeTLSDownshiftRejected(t, ctx, files.PublicPort)
	assertKeycloakWrongTrustRejected(t, ctx, files.PublicPort)
	// Admin boundary proof on the real fixture: the real fixture admin username
	// with a wrong password is rejected on the master-realm token endpoint, and
	// an unauthenticated read of the protected admin API is rejected.
	assertKeycloakAdminBoundaryPositive(t, ctx, driver)
	assertKeycloakAdminBoundaryRejected(t, ctx, driver)
	// Login abuse boundary proof on the real fixture: the realm is created with
	// BruteForceProtected=true to prevent credential stuffing attacks.
	assertKeycloakRealmBruteForceProtected(t, ctx, driver)
	if files.SharedSQL != nil {
		t.Fatal("dedicated Identity fixture silently reused shared Core SQL")
	}
	containers, err := provider.ListRuntimeContainers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	count := map[string]int{}
	for _, container := range containers {
		if container.Project != files.Project {
			continue
		}
		service := strings.TrimSpace(container.Service)
		name := strings.TrimSpace(container.Name)
		for _, candidate := range []string{
			"keycloak-1", "keycloak-2", "keycloak-3",
			"keycloak-db", "keycloak-db-member-1", "keycloak-db-member-2",
			"keycloak-db-member-3", "keycloak-db-etcd-1",
			"keycloak-db-etcd-2", "keycloak-db-etcd-3",
		} {
			matches := service == candidate || service == "" && (name == candidate || strings.Contains(name, "-"+candidate+"-") ||
				strings.HasSuffix(name, "-"+candidate) ||
				strings.HasPrefix(name, candidate+"-"))
			if !matches {
				continue
			}
			// HA members may not even exist as stopped containers; count all.
			if candidate == "keycloak-1" || candidate == "keycloak-db" {
				if container.Running {
					count[candidate]++
				}
			} else {
				count[candidate]++
			}
		}
	}
	for _, required := range []string{"keycloak-1", "keycloak-db"} {
		if count[required] != 1 {
			t.Fatalf("%s requires one running %s, found %d; inventory=%+v", kind, required, count[required], containers)
		}
	}
	for _, forbidden := range []string{
		"keycloak-2", "keycloak-3", "keycloak-db-member-1",
		"keycloak-db-member-2", "keycloak-db-member-3",
		"keycloak-db-etcd-1", "keycloak-db-etcd-2", "keycloak-db-etcd-3",
	} {
		if count[forbidden] != 0 {
			t.Fatalf("%s default unexpectedly created %s (%d)", kind, forbidden, count[forbidden])
		}
	}
}

// assertKeycloakRealmBruteForceProtected proves that the realm created by
// KeycloakDriver.Provision has BruteForceProtected=true on the real fixture.
// This is the native proof that the login abuse boundary is enforced by the
// production code path, not just by test fixtures.
func assertKeycloakRealmBruteForceProtected(t *testing.T, ctx context.Context, driver *KeycloakDriver) {
	t.Helper()

	// Read the realm configuration from the real fixture.
	admin := driver.instance.AdminUsername
	password := driver.instance.AdminPassword
	if strings.TrimSpace(admin) == "" || strings.TrimSpace(password) == "" {
		t.Fatal("Keycloak fixture admin credential is unavailable for realm brute force proof")
	}

	// Obtain an admin token from the real fixture.
	tokenEndpoint := strings.TrimRight(driver.instance.AdminBaseURL, "/") + "/realms/master/protocol/openid-connect/token"
	form := url.Values{}
	form.Set("grant_type", "password")
	form.Set("client_id", "admin-cli")
	form.Set("username", admin)
	form.Set("password", password)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("realm brute force proof: failed to create token request: %v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := driver.instance.AdminHTTPClient.Do(req)
	if err != nil {
		t.Fatalf("realm brute force proof: token request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("realm brute force proof: admin token request returned HTTP %d", resp.StatusCode)
	}

	var tokenResp struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tokenResp); err != nil {
		t.Fatalf("realm brute force proof: failed to decode token response: %v", err)
	}
	if tokenResp.AccessToken == "" {
		t.Fatal("realm brute force proof: token response contained no access_token")
	}

	// Read the realm configuration from the real fixture.
	realmName := driver.realm
	if strings.TrimSpace(realmName) == "" {
		t.Fatal("Keycloak fixture realm name is unavailable for brute force proof")
	}

	realmEndpoint := strings.TrimRight(driver.instance.AdminBaseURL, "/") + "/admin/realms/" + realmName
	realmReq, err := http.NewRequestWithContext(ctx, http.MethodGet, realmEndpoint, nil)
	if err != nil {
		t.Fatalf("realm brute force proof: failed to create realm request: %v", err)
	}
	realmReq.Header.Set("Authorization", "Bearer "+tokenResp.AccessToken)

	realmResp, err := driver.instance.AdminHTTPClient.Do(realmReq)
	if err != nil {
		t.Fatalf("realm brute force proof: realm request failed: %v", err)
	}
	defer realmResp.Body.Close()

	if realmResp.StatusCode != http.StatusOK {
		t.Fatalf("realm brute force proof: realm read returned HTTP %d", realmResp.StatusCode)
	}

	var realm keycloakRealm
	if err := json.NewDecoder(io.LimitReader(realmResp.Body, 1<<20)).Decode(&realm); err != nil {
		t.Fatalf("realm brute force proof: failed to decode realm response: %v", err)
	}

	if !realm.BruteForceProtected {
		t.Fatal("realm brute force proof: realm was created without BruteForceProtected=true")
	}
}
