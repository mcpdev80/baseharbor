package identityprovider

import (
	"context"
	"encoding/base64"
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
	// Login abuse recovery sequence on the real managed realm fixture: a bounded
	// failed-login burst fails closed, and a legitimate authentication after
	// transient failures recovers through the production admin-client convergence
	// loop. The recovered token keeps working for the protected realm read.
	assertKeycloakLoginAbuseRecoverySequence(t, ctx, driver)
	// Foreign-tenant boundary on the real fixture: a realm owned by a foreign
	// tenant is never modified by BaseHarbor reconciliation, so managed realm
	// work cannot lock a foreign tenant out.
	assertKeycloakForeignTenantBoundary(t, ctx, driver)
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

// keycloakPasswordGrant performs one password-grant authentication against the
// given realm token endpoint and reports only the HTTP status and the response
// body. It never logs credentials or tokens.
func keycloakPasswordGrant(ctx context.Context, driver *KeycloakDriver, tokenEndpoint, clientID, clientSecret, username, password string) (int, string, error) {
	form := url.Values{}
	form.Set("grant_type", "password")
	form.Set("client_id", clientID)
	form.Set("client_secret", clientSecret)
	form.Set("username", username)
	form.Set("password", password)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := driver.instance.AdminHTTPClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	return resp.StatusCode, readLimitedBody(resp.Body), nil
}

// readLimitedBody reads a bounded response body without interpreting it.
func readLimitedBody(body io.Reader) string {
	data, err := io.ReadAll(io.LimitReader(body, 1<<20))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// keycloakOAuthErrorCategory reports only the machine-readable OAuth error code
// of a token endpoint response. Descriptions and any other response content are
// deliberately not surfaced, so failure diagnostics cannot carry credentials or
// token material.
func keycloakOAuthErrorCategory(body string) string {
	var problem struct {
		Error string `json:"error"`
	}
	if json.Unmarshal([]byte(body), &problem) != nil {
		return "invalid_response"
	}
	// Only allow known-safe OAuth error codes; reject anything else.
	if problem.Error != "invalid_grant" && problem.Error != "invalid_client" &&
		problem.Error != "invalid_request" && problem.Error != "unauthorized_client" &&
		problem.Error != "unsupported_grant_type" && problem.Error != "invalid_scope" {
		return "unexpected_error"
	}
	return problem.Error
}

// getAdminClient is a test helper that safely retrieves the admin client.
func getAdminClient(t *testing.T, ctx context.Context, driver *KeycloakDriver) *keycloakAdmin {
	t.Helper()
	admin, err := driver.adminClient(ctx)
	if err != nil {
		t.Fatalf("failed to get admin client: %v", err)
	}
	return admin
}

// assertKeycloakLoginAbuseRecoverySequence proves the coherent sequence on the
// real managed app realm fixture with the realm protection left exactly as the
// production code realizes it:
//
//  1. The disposable fixture account authenticates legitimately before any
//     negative probe, so a later failure cannot be attributed to the fixture
//     itself.
//  2. A bounded failed-login burst against a subject that does not exist in the
//     realm fails closed with HTTP 400 and the OAuth error invalid_grant. The
//     burst deliberately never targets the fixture account: with
//     BruteForceProtected=true a wrong-password burst against a real account is
//     answered by the enabled protection, which would lock that account out and
//     prove nothing about recovery.
//  3. The fixture account still authenticates legitimately afterwards under
//     unchanged protection settings, and its token carries the app-realm issuer.
//
// A disposable client and user are created only in that realm and removed
// afterwards. No credentials, tokens or client secrets are logged.
func assertKeycloakLoginAbuseRecoverySequence(t *testing.T, ctx context.Context, driver *KeycloakDriver) {
	t.Helper()

	realmName := strings.TrimSpace(driver.realm)
	if realmName == "" || realmName == "master" {
		t.Fatal("login abuse recovery proof: managed application realm is unavailable")
	}
	expectedIssuer := strings.TrimRight(strings.TrimSpace(driver.instance.PublicBaseURL), "/") + "/realms/" + url.PathEscape(realmName)
	if expectedIssuer == "/realms/"+url.PathEscape(realmName) {
		t.Fatal("login abuse recovery proof: realized application public issuer is unavailable")
	}

	admin := getAdminClient(t, ctx, driver)

	// Step 1: Create a disposable test client with direct access grants enabled.
	testClientID := "baseharbor-login-abuse-recovery"
	testClientSecret := "LoginAbuseFixture!" + t.Name()

	testClient := keycloakClient{
		ClientID:                  testClientID,
		Name:                      "Test Abuse Recovery Client",
		Enabled:                   true,
		Protocol:                  "openid-connect",
		PublicClient:              false,
		StandardFlowEnabled:       false,
		DirectAccessGrantsEnabled: true,
		ServiceAccountsEnabled:    false,
		Secret:                    testClientSecret,
	}

	// Cleanup: delete the client after the test.
	cleanupClient := func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		query := url.Values{}
		query.Set("clientId", testClientID)
		status, body, err := admin.do(cleanupCtx, http.MethodGet, "/admin/realms/"+url.PathEscape(realmName)+"/clients?"+query.Encode(), nil)
		if err != nil || status != http.StatusOK {
			return
		}
		var clients []keycloakClient
		if json.Unmarshal([]byte(body), &clients) != nil || len(clients) == 0 {
			return
		}
		_, _, _ = admin.do(cleanupCtx, http.MethodDelete, "/admin/realms/"+url.PathEscape(realmName)+"/clients/"+url.PathEscape(clients[0].ID), nil)
	}
	t.Cleanup(cleanupClient)

	status, body, err := admin.do(ctx, http.MethodPost, "/admin/realms/"+url.PathEscape(realmName)+"/clients", testClient)
	if err != nil {
		t.Fatalf("login abuse recovery proof: failed to create test client: %v", err)
	}
	if status != http.StatusCreated {
		t.Fatalf("login abuse recovery proof: client creation in realm %q returned HTTP %d; expected 201", realmName, status)
	}

	// Step 2: Create a disposable test user in the realized app realm.
	testUsername := "login-abuse-recovery-user"
	testPassword := "LoginAbuseUser!" + t.Name()

	// Cleanup: delete the user after the test.
	cleanupUser := func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		// First find the user ID
		status, body, err := admin.do(cleanupCtx, http.MethodGet, "/admin/realms/"+url.PathEscape(realmName)+"/users?username="+url.QueryEscape(testUsername)+"&exact=true", nil)
		if err != nil || status != http.StatusOK {
			return
		}
		var users []keycloakUser
		if json.Unmarshal([]byte(body), &users) != nil || len(users) == 0 {
			return
		}
		_, _, _ = admin.do(cleanupCtx, http.MethodDelete, "/admin/realms/"+url.PathEscape(realmName)+"/users/"+url.PathEscape(users[0].ID), nil)
	}
	t.Cleanup(cleanupUser)

	user := keycloakUser{
		Username:      testUsername,
		Enabled:       true,
		FirstName:     "Test",
		LastName:      "User",
		Email:         testUsername + "@example.test",
		EmailVerified: true,
		Credentials: []keycloakUserCredential{
			{
				Type:      "password",
				Value:     testPassword,
				Temporary: false,
			},
		},
	}

	status, body, err = admin.do(ctx, http.MethodPost, "/admin/realms/"+url.PathEscape(realmName)+"/users", user)
	if err != nil {
		t.Fatalf("login abuse recovery proof: failed to create test user: %v", err)
	}
	if status != http.StatusCreated {
		t.Fatalf("login abuse recovery proof: user creation in realm %q returned HTTP %d; expected 201", realmName, status)
	}

	// Verify the user was created and retrieve the user ID.
	status, body, err = admin.do(ctx, http.MethodGet, "/admin/realms/"+url.PathEscape(realmName)+"/users?username="+url.QueryEscape(testUsername)+"&exact=true", nil)
	if err != nil || status != http.StatusOK {
		t.Fatalf("login abuse recovery proof: failed to retrieve created user: status=%d err=%v", status, err)
	}
	var users []keycloakUser
	if err := json.Unmarshal([]byte(body), &users); err != nil {
		t.Fatalf("login abuse recovery proof: failed to decode user list: %v", err)
	}
	if len(users) != 1 {
		t.Fatalf("login abuse recovery proof: expected 1 user, got %d", len(users))
	}
	userID := strings.TrimSpace(users[0].ID)
	if userID == "" {
		t.Fatal("login abuse recovery proof: created user has no ID")
	}

	// Explicitly set the password using reset-password endpoint.
	credential := keycloakUserCredential{Type: "password", Value: testPassword, Temporary: false}
	status, body, err = admin.do(ctx, http.MethodPut, "/admin/realms/"+url.PathEscape(realmName)+"/users/"+url.PathEscape(userID)+"/reset-password", credential)
	if err != nil {
		t.Fatalf("login abuse recovery proof: failed to set user password: %v", err)
	}
	if status != http.StatusNoContent {
		t.Fatalf("login abuse recovery proof: password reset in realm %q returned HTTP %d; expected 204", realmName, status)
	}

	// Verify the exact realm created and reconciled by KeycloakDriver.Provision.
	status, body, err = admin.do(ctx, http.MethodGet, "/admin/realms/"+url.PathEscape(realmName), nil)
	if err != nil || status != http.StatusOK {
		t.Fatalf("login abuse recovery proof: failed to read realm: status=%d err=%v", status, err)
	}
	var realm keycloakRealm
	if err := json.Unmarshal([]byte(body), &realm); err != nil {
		t.Fatalf("login abuse recovery proof: failed to decode realm: %v", err)
	}
	if realm.Realm != realmName {
		t.Fatalf("login abuse recovery proof: read realm %q, want managed realm %q", realm.Realm, realmName)
	}
	if !realm.BruteForceProtected {
		t.Fatalf("login abuse recovery proof: managed realm %q has BruteForceProtected=false", realmName)
	}

	// Step 3: A valid authentication of the same disposable client and user
	// immediately before the negative probe. Without this positive control a
	// later failure could not be told apart from a fixture that never could
	// authenticate at all.
	tokenEndpoint := strings.TrimRight(driver.instance.AdminBaseURL, "/") + "/realms/" + url.PathEscape(realmName) + "/protocol/openid-connect/token"
	if status, body, err := keycloakPasswordGrant(ctx, driver, tokenEndpoint, testClientID, testClientSecret, testUsername, testPassword); err != nil {
		t.Fatalf("login abuse recovery proof: pre-burst authentication could not be performed: %v", err)
	} else if status != http.StatusOK {
		t.Fatalf("login abuse recovery proof: pre-burst authentication in realm %q returned HTTP %d (error=%s); the fixture account cannot authenticate before any negative probe",
			realmName, status, keycloakOAuthErrorCategory(body))
	}

	// Step 4: A bounded failed-login burst against the managed app realm fails
	// closed. The burst targets a subject that does not exist in the realm, so
	// the enabled brute-force protection cannot lock out the fixture account
	// that the recovery proof depends on. The production code must not retry,
	// so the burst stays bounded at two attempts.
	unknownUsername := "login-abuse-recovery-absent-user"
	for i := 0; i < 2; i++ {
		status, body, err := keycloakPasswordGrant(ctx, driver, tokenEndpoint, testClientID, testClientSecret, unknownUsername, "wrong-password-attempt-"+string(rune('0'+i)))
		if err != nil {
			t.Fatalf("login abuse recovery proof: failed-login burst request %d failed: %v", i+1, err)
		}
		if status != http.StatusBadRequest {
			t.Fatalf("login abuse recovery proof: failed-login burst %d returned HTTP %d (error=%s); expected 400", i+1, status, keycloakOAuthErrorCategory(body))
		}
		if category := keycloakOAuthErrorCategory(body); category != "invalid_grant" {
			t.Fatalf("login abuse recovery proof: expected OAuth error invalid_grant for attempt %d, got %q", i+1, category)
		}
	}

	// Step 5: The realm protection is unchanged by the burst and by the proof.
	status, body, err = admin.do(ctx, http.MethodGet, "/admin/realms/"+url.PathEscape(realmName), nil)
	if err != nil || status != http.StatusOK {
		t.Fatalf("login abuse recovery proof: failed to re-read realm after burst: status=%d err=%v", status, err)
	}
	var protectedRealm keycloakRealm
	if err := json.Unmarshal([]byte(body), &protectedRealm); err != nil {
		t.Fatalf("login abuse recovery proof: failed to decode realm after burst: %v", err)
	}
	if protectedRealm.Realm != realmName {
		t.Fatalf("login abuse recovery proof: realm %q changed to %q during the proof", realmName, protectedRealm.Realm)
	}
	if !protectedRealm.BruteForceProtected {
		t.Fatalf("login abuse recovery proof: realm %q lost BruteForceProtected=true during the proof", realmName)
	}

	// Step 6: Regular recovery under those unchanged protection settings. The
	// fixture account authenticates legitimately after the burst with its real
	// credentials, and the recovered token carries the app-realm issuer.
	form2 := url.Values{}
	form2.Set("grant_type", "password")
	form2.Set("client_id", testClientID)
	form2.Set("client_secret", testClientSecret)
	form2.Set("username", testUsername)
	form2.Set("password", testPassword)

	req2, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenEndpoint, strings.NewReader(form2.Encode()))
	if err != nil {
		t.Fatalf("login abuse recovery proof: failed to create recovery request: %v", err)
	}
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp2, err := driver.instance.AdminHTTPClient.Do(req2)
	if err != nil {
		t.Fatalf("login abuse recovery proof: recovery request failed: %v", err)
	}
	defer resp2.Body.Close()

	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("login abuse recovery proof: legitimate authentication in realm %q returned HTTP %d (error=%s); expected 200",
			realmName, resp2.StatusCode, keycloakOAuthErrorCategory(readLimitedBody(resp2.Body)))
	}

	var tokenResp struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp2.Body, 1<<20)).Decode(&tokenResp); err != nil {
		t.Fatalf("login abuse recovery proof: failed to decode token response: %v", err)
	}
	if tokenResp.AccessToken == "" {
		t.Fatal("login abuse recovery proof: token response contained no access_token")
	}

	// Step 5: Verify the issuer in the recovered token matches the app realm.
	var claims struct {
		Issuer string `json:"iss"`
	}
	segments := strings.Split(tokenResp.AccessToken, ".")
	if len(segments) != 3 {
		t.Fatalf("login abuse recovery proof: token has %d segments; expected 3", len(segments))
	}
	payload := segments[1]
	for len(payload)%4 != 0 {
		payload += "="
	}
	decoded, err := base64.URLEncoding.DecodeString(payload)
	if err != nil {
		t.Fatalf("login abuse recovery proof: failed to decode token payload: %v", err)
	}
	if err := json.Unmarshal(decoded, &claims); err != nil {
		t.Fatalf("login abuse recovery proof: failed to parse token claims: %v", err)
	}

	if claims.Issuer != expectedIssuer {
		t.Fatalf("login abuse recovery proof: token issuer mismatch: got %q, want %q", claims.Issuer, expectedIssuer)
	}

	// Decode only non-sensitive identity claims. A decoded token proves that
	// authentication returned an app-realm token; it does not prove authorized
	// access to an application resource.
	var tokenClaims struct {
		Sub               string `json:"sub"`
		Iss               string `json:"iss"`
		PreferredUsername string `json:"preferred_username"`
	}
	tokenSegments := strings.Split(tokenResp.AccessToken, ".")
	if len(tokenSegments) != 3 {
		t.Fatalf("login abuse recovery proof: token has %d segments; expected 3", len(tokenSegments))
	}
	tokenPayload := tokenSegments[1]
	for len(tokenPayload)%4 != 0 {
		tokenPayload += "="
	}
	tokenDecoded, tokenErr := base64.URLEncoding.DecodeString(tokenPayload)
	if tokenErr != nil {
		t.Fatalf("login abuse recovery proof: failed to decode token payload: %v", tokenErr)
	}
	if jsonErr := json.Unmarshal(tokenDecoded, &tokenClaims); jsonErr != nil {
		t.Fatalf("login abuse recovery proof: failed to parse token claims: %v", jsonErr)
	}
	if tokenClaims.Sub == "" {
		t.Fatal("login abuse recovery proof: token missing sub claim")
	}
	if tokenClaims.PreferredUsername != testUsername {
		t.Fatalf("login abuse recovery proof: token preferred_username mismatch: got %q, want %q", tokenClaims.PreferredUsername, testUsername)
	}
	t.Logf("login abuse recovery proof verified: realm=%s rejected_attempts=2 legitimate_auth=ok issuer=%s; token claims verified without claiming authorized resource access", realmName, expectedIssuer)
}
func assertKeycloakForeignTenantBoundary(t *testing.T, ctx context.Context, driver *KeycloakDriver) {
	t.Helper()

	// Step 1: Obtain an admin token.
	adminUsername := driver.instance.AdminUsername
	adminPassword := driver.instance.AdminPassword
	if strings.TrimSpace(adminUsername) == "" || strings.TrimSpace(adminPassword) == "" {
		t.Fatal("foreign tenant boundary proof: fixture admin credential is unavailable")
	}

	adminTokenEndpoint := strings.TrimRight(driver.instance.AdminBaseURL, "/") + "/realms/master/protocol/openid-connect/token"
	adminForm := url.Values{}
	adminForm.Set("grant_type", "password")
	adminForm.Set("client_id", "admin-cli")
	adminForm.Set("username", adminUsername)
	adminForm.Set("password", adminPassword)

	adminReq, err := http.NewRequestWithContext(ctx, http.MethodPost, adminTokenEndpoint, strings.NewReader(adminForm.Encode()))
	if err != nil {
		t.Fatalf("foreign tenant boundary proof: failed to create admin token request: %v", err)
	}
	adminReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	adminResp, err := driver.instance.AdminHTTPClient.Do(adminReq)
	if err != nil {
		t.Fatalf("foreign tenant boundary proof: admin token request failed: %v", err)
	}
	defer adminResp.Body.Close()

	if adminResp.StatusCode != http.StatusOK {
		t.Fatalf("foreign tenant boundary proof: admin token request returned HTTP %d", adminResp.StatusCode)
	}

	var adminTokenResp struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(adminResp.Body, 1<<20)).Decode(&adminTokenResp); err != nil {
		t.Fatalf("foreign tenant boundary proof: failed to decode admin token response: %v", err)
	}
	if adminTokenResp.AccessToken == "" {
		t.Fatal("foreign tenant boundary proof: admin token response contained no access_token")
	}

	// Step 2: Create a foreign-owned realm with a fixture user.
	foreignRealmName := "foreign-tenant-boundary-" + t.Name()
	foreignUserUsername := "foreign-user-" + t.Name()
	foreignUserPassword := "Foreign1Test!"

	// Cleanup: delete the foreign realm after the test.
	cleanup := func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		// Delete realm (cascades users).
		cleanupAdmin, err := driver.adminClient(cleanupCtx)
		if err != nil {
			t.Logf("cleanup: failed to get admin client: %v", err)
			return
		}
		_, _, err = cleanupAdmin.do(cleanupCtx, http.MethodDelete, "/admin/realms/"+url.PathEscape(foreignRealmName), nil)
		if err != nil {
			t.Logf("cleanup: failed to delete foreign realm: %v", err)
		}
	}
	t.Cleanup(cleanup)

	// Create the foreign realm directly via admin API.
	foreignRealm := keycloakRealm{
		Realm:               foreignRealmName,
		Enabled:             true,
		DisplayName:         "Foreign Tenant",
		BruteForceProtected: true,
		Attributes: map[string]string{
			"baseharbor.owner": "someone-else",
			"baseharbor.scope": "foreign",
		},
	}

	admin := getAdminClient(t, ctx, driver)
	status, body, err := admin.do(ctx, http.MethodPost, "/admin/realms", foreignRealm)
	if err != nil {
		t.Fatalf("foreign tenant boundary proof: failed to create foreign realm: %v", err)
	}
	if status != http.StatusCreated {
		t.Fatalf("foreign tenant boundary proof: foreign realm creation returned HTTP %d; expected 201", status)
	}

	// Create a fixture user in the foreign realm.
	foreignUser := keycloakUser{
		Username:  foreignUserUsername,
		Enabled:   true,
		FirstName: "Foreign",
		LastName:  "User",
		Email:     foreignUserUsername + "@example.test",
		Credentials: []keycloakUserCredential{
			{
				Type:      "password",
				Value:     foreignUserPassword,
				Temporary: false,
			},
		},
	}

	status, body, err = admin.do(ctx, http.MethodPost, "/admin/realms/"+url.PathEscape(foreignRealmName)+"/users", foreignUser)
	if err != nil {
		t.Fatalf("foreign tenant boundary proof: failed to create foreign user: %v", err)
	}
	if status != http.StatusCreated {
		t.Fatalf("foreign tenant boundary proof: foreign user creation returned HTTP %d; expected 201", status)
	}

	// Step 3: Capture the foreign realm state before reconciliation attempt.
	status, body, err = admin.do(ctx, http.MethodGet, "/admin/realms/"+url.PathEscape(foreignRealmName), nil)
	if err != nil || status != http.StatusOK {
		t.Fatalf("foreign tenant boundary proof: failed to read foreign realm before reconciliation: status=%d err=%v", status, err)
	}
	var beforeRealm keycloakRealm
	if err := json.Unmarshal([]byte(body), &beforeRealm); err != nil {
		t.Fatalf("foreign tenant boundary proof: failed to decode foreign realm before reconciliation: %v", err)
	}

	// Step 4: Call reconcileRealm with contradicting BaseHarbor ownership.
	// This should trigger the ownership check and reject the write.
	baseharborOwnership := keycloakOwnership(driver.app)
	desiredRealm := keycloakRealm{
		Realm:               foreignRealmName,
		Enabled:             true,
		DisplayName:         "Hijacked by BaseHarbor",
		BruteForceProtected: false, // Attempt to weaken security.
		Attributes:          baseharborOwnership,
	}

	err = admin.reconcileRealm(ctx, desiredRealm, baseharborOwnership)
	if err == nil {
		t.Fatal("foreign tenant boundary proof: reconcileRealm succeeded on foreign-owned realm; ownership check must reject")
	}

	// Verify the error message indicates ownership rejection.
	errStr := err.Error()
	if !strings.Contains(errStr, "not owned by this BaseHarbor") && !strings.Contains(errStr, "ownership") {
		t.Fatalf("foreign tenant boundary proof: unexpected reconciliation error: %v", err)
	}

	// Step 5: Verify the foreign realm is unchanged.
	status, body, err = admin.do(ctx, http.MethodGet, "/admin/realms/"+url.PathEscape(foreignRealmName), nil)
	if err != nil || status != http.StatusOK {
		t.Fatalf("foreign tenant boundary proof: failed to read foreign realm after reconciliation: status=%d err=%v", status, err)
	}
	var afterRealm keycloakRealm
	if err := json.Unmarshal([]byte(body), &afterRealm); err != nil {
		t.Fatalf("foreign tenant boundary proof: failed to decode foreign realm after reconciliation: %v", err)
	}

	// Realm identity must be unchanged.
	if afterRealm.Realm != beforeRealm.Realm {
		t.Fatalf("foreign tenant boundary proof: realm name changed from %q to %q", beforeRealm.Realm, afterRealm.Realm)
	}
	if afterRealm.ID != beforeRealm.ID {
		t.Fatalf("foreign tenant boundary proof: realm ID changed")
	}

	// Ownership attributes must remain foreign.
	if afterRealm.Attributes["baseharbor.owner"] != "someone-else" {
		t.Fatalf("foreign tenant boundary proof: ownership attribute changed: got %q, want %q",
			afterRealm.Attributes["baseharbor.owner"], "someone-else")
	}

	// Lockout settings must remain unchanged.
	if afterRealm.BruteForceProtected != beforeRealm.BruteForceProtected {
		t.Fatalf("foreign tenant boundary proof: BruteForceProtected changed from %v to %v",
			beforeRealm.BruteForceProtected, afterRealm.BruteForceProtected)
	}

	// DisplayName must not be changed.
	if afterRealm.DisplayName != beforeRealm.DisplayName {
		t.Fatalf("foreign tenant boundary proof: DisplayName changed from %q to %q",
			beforeRealm.DisplayName, afterRealm.DisplayName)
	}

	// Step 6: Verify the foreign fixture user can still authenticate legitimately.
	appTokenEndpoint := strings.TrimRight(driver.instance.AdminBaseURL, "/") + "/realms/" + url.PathEscape(foreignRealmName) + "/protocol/openid-connect/token"
	userForm := url.Values{}
	userForm.Set("grant_type", "password")
	userForm.Set("client_id", "admin-cli")
	userForm.Set("username", foreignUserUsername)
	userForm.Set("password", foreignUserPassword)

	userReq, err := http.NewRequestWithContext(ctx, http.MethodPost, appTokenEndpoint, strings.NewReader(userForm.Encode()))
	if err != nil {
		t.Fatalf("foreign tenant boundary proof: failed to create user token request: %v", err)
	}
	userReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	userResp, err := driver.instance.AdminHTTPClient.Do(userReq)
	if err != nil {
		t.Fatalf("foreign tenant boundary proof: user token request failed: %v", err)
	}
	defer userResp.Body.Close()

	if userResp.StatusCode != http.StatusOK {
		t.Fatalf("foreign tenant boundary proof: legitimate user authentication returned HTTP %d; expected 200", userResp.StatusCode)
	}

	var userTokenResp struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(userResp.Body, 1<<20)).Decode(&userTokenResp); err != nil {
		t.Fatalf("foreign tenant boundary proof: failed to decode user token response: %v", err)
	}
	if userTokenResp.AccessToken == "" {
		t.Fatal("foreign tenant boundary proof: user token response contained no access_token")
	}

	t.Logf("foreign tenant boundary verified: realm=%s ownership=%s bruteforce=%v user_auth=OK",
		afterRealm.Realm, afterRealm.Attributes["baseharbor.owner"], afterRealm.BruteForceProtected)
}
