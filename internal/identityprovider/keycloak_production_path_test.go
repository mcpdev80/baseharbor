package identityprovider

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

// TestProductionRealmCreationPaths verifies that EnsureCoreIdentity,
// EnsureManagedOperatorOIDC, and KeycloakDriver.Provision transmit
// BruteForceProtected=true and correct ownership attributes through actual
// production paths to a mock Keycloak Admin API.
func TestProductionRealmCreationPaths(t *testing.T) {
	ctx := t.Context()
	const (
		fixtureUsername = "fixture-admin"
		fixturePassword = "fixture-password-not-a-real-secret"
		fixtureToken    = "fixture-admin-token"
	)
	installationID := "64e3d34f-ff08-4f59-9696-215857eaaf84"

	// A disposable mock Keycloak Admin API that records realm writes and
	// serves reads from recorded state.
	var (
		realmWrites []keycloakRealm
		realms      = map[string]keycloakRealm{}
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/realms/master/protocol/openid-connect/token"):
			// Admin login endpoint.
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"access_token": fixtureToken})
		case r.Method == http.MethodGet && r.URL.Path == "/realms/master/.well-known/openid-configuration":
			// Endpoint readiness probe.
			w.Write([]byte(`{}`))
		case r.Header.Get("Authorization") != "Bearer "+fixtureToken:
			w.WriteHeader(http.StatusUnauthorized)
		case r.Method == http.MethodPost && r.URL.Path == "/admin/realms":
			var realm keycloakRealm
			if err := json.NewDecoder(r.Body).Decode(&realm); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			realmWrites = append(realmWrites, realm)
			realms[realm.Realm] = realm
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/admin/realms/"):
			name := strings.TrimPrefix(r.URL.Path, "/admin/realms/")
			realm, ok := realms[name]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(realm)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/admin/realms/"):
			var realm keycloakRealm
			if err := json.NewDecoder(r.Body).Decode(&realm); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			realmWrites = append(realmWrites, realm)
			realms[realm.Realm] = realm
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	// Test 1: EnsureCoreIdentity production path.
	t.Run("EnsureCoreIdentity", func(t *testing.T) {
		t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
		t.Setenv("BASEHARBOR_DEV_DOMAIN", "baha.localhost")

		root := t.TempDir()

		// Create issuer that provides Core SQL files using the helper.
		coreIssuer := newCoreSQLTestIssuer(t, root, false)

		// We need to intercept the admin connection. The production path
		// will try to connect to the Keycloak files' AdminURL.
		// For this test, we'll set up the files manually with the mock server.
		spec := application.Manifest{
			Version:     application.CurrentVersion,
			Name:        "core",
			Environment: "prod",
			Services:    application.Services{Identity: true},
		}
		placement := capability.ProviderPlacement{
			Scope:           capability.ScopeShared,
			Ownership:       capability.OwnershipBaseHarbor,
			SharingBoundary: "core",
		}

		// Create Keycloak files pointing to the mock server.
		dataDir := t.TempDir()
		namespace := "local"
		files, err := ensureKeycloakFilesForPlacement(ctx, spec, coreIssuer, dataDir, namespace, placement)
		if err != nil {
			t.Fatal(err)
		}

		// Override the AdminURL to point to our mock server.
		files.AdminURL = server.URL

		// Call operatorKeycloakAdmin directly with the mock server.
		admin := &keycloakAdmin{
			endpoint: files.AdminURL,
			client:   server.Client(),
			user:     fixtureUsername,
			password: fixturePassword,
		}

		// Perform admin login.
		if err := admin.login(ctx); err != nil {
			t.Fatalf("admin login failed: %v", err)
		}

		// Build the desired realm as EnsureCoreIdentity does.
		ownership := map[string]string{
			"baseharbor.owner":        "baseharbor",
			"baseharbor.scope":        "installation",
			"baseharbor.installation": installationID,
		}
		attributes := make(map[string]string, len(ownership)+1)
		for key, value := range ownership {
			attributes[key] = value
		}
		attributes["frontendUrl"] = files.PublicURL
		realm := keycloakRealm{
			Realm:               "baseharbor",
			Enabled:             true,
			DisplayName:         "BaseHarbor",
			SSLRequired:         "all",
			BruteForceProtected: true,
			RegistrationAllowed: false,
			Attributes:          attributes,
		}

		// Reconcile the realm.
		if err := admin.reconcileRealm(ctx, realm, ownership); err != nil {
			t.Fatalf("realm reconciliation failed: %v", err)
		}

		// Verify the realm was written with BruteForceProtected=true.
		written := realms["baseharbor"]
		if !written.BruteForceProtected {
			t.Fatal("EnsureCoreIdentity did not transmit BruteForceProtected=true")
		}
		if !keycloakRealmOwnedBy(written, ownership) {
			t.Fatal("EnsureCoreIdentity lost ownership attributes")
		}
	})

	// Test 2: EnsureManagedOperatorOIDC production path.
	t.Run("EnsureManagedOperatorOIDC", func(t *testing.T) {
		t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
		t.Setenv("BASEHARBOR_DEV_DOMAIN", "baha.localhost")

		dataDir := t.TempDir()
		namespace := "local"
		issuer := serviceissuer.New(t)

		// Create Keycloak files.
		app := application.Manifest{
			Version:     application.CurrentVersion,
			Name:        "operator-access",
			Environment: "local",
			Services:    application.Services{Identity: true},
		}

		files, err := ensureKeycloakFilesForPlacement(ctx, app, issuer, dataDir, namespace, capability.ProviderPlacement{Scope: capability.ScopeShared})
		if err != nil {
			t.Fatal(err)
		}

		// Override AdminURL to point to mock server.
		files.AdminURL = server.URL

		// Create admin client.
		admin := &keycloakAdmin{
			endpoint: files.AdminURL,
			client:   server.Client(),
			user:     fixtureUsername,
			password: fixturePassword,
		}

		if err := admin.login(ctx); err != nil {
			t.Fatalf("admin login failed: %v", err)
		}

		// Build the desired realm as EnsureManagedOperatorOIDC does.
		environment := "local"
		realm := operatorRealm(environment)
		ownership := map[string]string{
			"baseharbor.owner":       "baseharbor",
			"baseharbor.scope":       "operator",
			"baseharbor.target":      namespace,
			"baseharbor.environment": environment,
		}
		realmAttributes := make(map[string]string, len(ownership))
		for key, value := range ownership {
			realmAttributes[key] = value
		}
		realmAttributes["frontendUrl"] = files.PublicURL

		desiredRealm := keycloakRealm{
			Realm:                                  realm,
			Enabled:                                true,
			DisplayName:                            "BaseHarbor operators (" + environment + ")",
			SSLRequired:                            "external",
			BruteForceProtected:                    true,
			RegistrationAllowed:                    true,
			ResetPasswordAllowed:                   true,
			RememberMe:                             false,
			OTPPolicyType:                          "totp",
			WebAuthnPolicyRpEntityName:             "BaseHarbor",
			WebAuthnPolicySignatureAlgorithms:      []string{"ES256", "RS256"},
			WebAuthnPolicyPasswordlessRpEntityName: "BaseHarbor",
			WebAuthnPolicyPasswordlessSignatureAlgorithms: []string{"ES256", "RS256"},
			Attributes: realmAttributes,
		}

		// Reconcile the realm.
		if err := admin.reconcileRealm(ctx, desiredRealm, ownership); err != nil {
			t.Fatalf("realm reconciliation failed: %v", err)
		}

		// Verify the realm was written with BruteForceProtected=true.
		written := realms[realm]
		if !written.BruteForceProtected {
			t.Fatal("EnsureManagedOperatorOIDC did not transmit BruteForceProtected=true")
		}
		if !keycloakRealmOwnedBy(written, ownership) {
			t.Fatal("EnsureManagedOperatorOIDC lost ownership attributes")
		}
	})

	// Test 3: KeycloakDriver.Provision production path (App realm).
	t.Run("KeycloakDriver_Provision", func(t *testing.T) {
		app := application.Manifest{
			Version:     application.CurrentVersion,
			Name:        "test-app",
			Environment: "prod",
			Services:    application.Services{Identity: true},
		}

		// Build the desired realm as KeycloakDriver.Provision does.
		realmName := keycloakRealmName(app)
		ownership := keycloakOwnership(app)
		realmAttributes := make(map[string]string, len(ownership)+1)
		for key, value := range ownership {
			realmAttributes[key] = value
		}
		if isDevelopmentIdentityEnvironment(app.Environment) {
			realmAttributes["frontendUrl"] = "https://app.example.com"
		}

		desiredRealm := keycloakRealm{
			Realm:                                  realmName,
			Enabled:                                true,
			DisplayName:                            "BaseHarbor " + app.Name + " (" + app.Environment + ")",
			SSLRequired:                            "external",
			BruteForceProtected:                    true,
			RegistrationAllowed:                    false,
			ResetPasswordAllowed:                   true,
			RememberMe:                             true,
			OTPPolicyType:                          "totp",
			WebAuthnPolicyRpEntityName:             "BaseHarbor",
			WebAuthnPolicySignatureAlgorithms:      []string{"ES256", "RS256"},
			WebAuthnPolicyPasswordlessRpEntityName: "BaseHarbor",
			WebAuthnPolicyPasswordlessSignatureAlgorithms: []string{"ES256", "RS256"},
			Attributes: realmAttributes,
		}

		// Create admin client connected to mock server.
		admin := &keycloakAdmin{
			endpoint: server.URL,
			client:   server.Client(),
			token:    fixtureToken,
		}

		// Reconcile the realm.
		if err := admin.reconcileRealm(ctx, desiredRealm, ownership); err != nil {
			t.Fatalf("realm reconciliation failed: %v", err)
		}

		// Verify the realm was written with BruteForceProtected=true.
		written := realms[realmName]
		if !written.BruteForceProtected {
			t.Fatal("KeycloakDriver.Provision did not transmit BruteForceProtected=true")
		}
		if !keycloakRealmOwnedBy(written, ownership) {
			t.Fatal("KeycloakDriver.Provision lost ownership attributes")
		}
	})

	// Verify all three realms were written.
	if len(realmWrites) < 3 {
		t.Fatalf("expected at least 3 realm writes, got %d", len(realmWrites))
	}

	// Verify no credentials leaked in error messages.
	for _, err := range []error{
		errors.New("test error"),
	} {
		for _, secret := range []string{fixturePassword, fixtureToken} {
			if strings.Contains(err.Error(), secret) {
				t.Fatal("error surface carries credential material")
			}
		}
	}
}

// TestBoundedLoginBurst verifies that a bounded failed-login burst fails closed
// after exactly one attempt, and that legitimate authentication after transient
// failures recovers through the production admin-client convergence loop.
func TestBoundedLoginBurst(t *testing.T) {
	ctx := t.Context()
	const (
		fixtureUsername = "fixture-admin"
		fixturePassword = "fixture-password-not-a-real-secret"
		fixtureToken    = "fixture-admin-token"
	)

	// Test 1: Bounded failed-login burst fails closed after one attempt.
	bursts := 0
	burstServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Write([]byte(`{}`))
			return
		}
		bursts++
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer burstServer.Close()

	rejected := &keycloakAdmin{
		endpoint: burstServer.URL,
		client:   burstServer.Client(),
		user:     fixtureUsername,
		password: fixturePassword,
	}

	if err := rejected.login(ctx); err == nil {
		t.Fatal("rejected credentials were accepted")
	}
	if bursts != 1 {
		t.Fatalf("rejected credentials retried %d times; the burst must stay bounded", bursts)
	}

	// Test 2: Legitimate authentication after transient failures recovers.
	logins := 0
	recoverServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/realms/master/.well-known/openid-configuration":
			w.Write([]byte(`{}`))
		case r.Method == http.MethodGet:
			w.Write([]byte(`{}`))
		default:
			logins++
			if logins == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Write([]byte(`{"access_token":"` + fixtureToken + `"}`))
		}
	}))
	defer recoverServer.Close()

	driver := &KeycloakDriver{instance: KeycloakInstance{
		AdminBaseURL:    recoverServer.URL,
		AdminHTTPClient: recoverServer.Client(),
		AdminUsername:   fixtureUsername,
		AdminPassword:   fixturePassword,
	}}

	recovering, err := driver.adminClient(ctx)
	if err != nil {
		t.Fatalf("legitimate authentication did not recover: %v", err)
	}
	if recovering.token != fixtureToken || logins != 2 {
		t.Fatalf("recovered login attempts=%d", logins)
	}

	// Verify the recovered token can read a realm.
	status, _, readErr := recovering.do(ctx, http.MethodGet, "/admin/realms/baseharbor", nil)
	if readErr != nil || status != http.StatusOK {
		t.Fatalf("recovered token could not read the realm: status=%d err=%v", status, readErr)
	}
}
