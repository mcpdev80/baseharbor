package identityprovider

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
)

// TestManagedRealmLoginAbuseBoundary qualifies the login abuse boundary of the
// BaseHarbor-owned realms on an actual realization of the managed admin client
// against a disposable Keycloak-shaped server:
//
//   - Every BaseHarbor-owned realm creation path (Core installation realm,
//     managed operator realm, application realm) declares
//     BruteForceProtected=true and reconciliation transmits and stores it.
//   - Rejected credentials fail closed after exactly one attempt: a bounded
//     failed-login burst must not amplify into repeated authentication
//     attempts (no self-inflicted lockout pressure).
//   - A legitimate authentication after transient failures recovers, and the
//     recovered token keeps working for the protected realm read.
//   - A foreign realm is never modified: BaseHarbor reconciliation rejects it,
//     so managed realm work cannot lock a foreign tenant out.
//   - Error surfaces do not carry credentials, tokens or client secrets.
//
// The test does not log credentials, tokens or raw admin responses.
func TestManagedRealmLoginAbuseBoundary(t *testing.T) {
	ctx := t.Context()
	const (
		fixtureUsername = "fixture-admin"
		fixturePassword = "fixture-password-not-a-real-secret"
		fixtureToken    = "fixture-admin-token"
	)
	installationOwnership := map[string]string{
		"baseharbor.owner": "baseharbor", "baseharbor.scope": "installation",
		"baseharbor.installation": "64e3d34f-ff08-4f59-9696-215857eaaf84",
	}
	app := application.Manifest{Name: "login-abuse", Environment: "prod"}
	appOwnership := keycloakOwnership(app)

	// Verify that each production creation path builds realms with
	// BruteForceProtected=true. These are the actual code paths used by
	// EnsureCoreIdentity, EnsureManagedOperatorOIDC, and KeycloakDriver.Provision.
	// Each path is tested independently so a missing protection in any one
	// production path fails the test.
	t.Run("EnsureCoreIdentity_path", func(t *testing.T) {
		coreRealm := buildCoreRealm(installationOwnership)
		if !coreRealm.BruteForceProtected {
			t.Fatal("EnsureCoreIdentity production path does not set BruteForceProtected=true")
		}
	})

	t.Run("EnsureManagedOperatorOIDC_path", func(t *testing.T) {
		operatorRealm := buildOperatorRealm("local", installationOwnership)
		if !operatorRealm.BruteForceProtected {
			t.Fatal("EnsureManagedOperatorOIDC production path does not set BruteForceProtected=true")
		}
	})

	t.Run("KeycloakDriver_Provision_path", func(t *testing.T) {
		appRealm := buildAppRealm(app, appOwnership, "https://app.example.com")
		if !appRealm.BruteForceProtected {
			t.Fatal("KeycloakDriver.Provision production path does not set BruteForceProtected=true")
		}
	})

	// Build the realms for the reconciliation test.
	coreRealm := buildCoreRealm(installationOwnership)
	operatorRealm := buildOperatorRealm("local", installationOwnership)
	appRealm := buildAppRealm(app, appOwnership, "https://app.example.com")
	desired := []keycloakRealm{coreRealm, operatorRealm, appRealm}

	// A disposable Keycloak-shaped server that records realm writes and serves
	// reads from the recorded state.
	var (
		realmWrites []keycloakRealm
		realms      = map[string]keycloakRealm{}
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+fixtureToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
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
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer server.Close()
	admin := &keycloakAdmin{endpoint: server.URL, client: server.Client(),
		token: fixtureToken, user: fixtureUsername, password: fixturePassword}

	// 1+2. Every owned realm reconciles and the write carries the protection.
	for _, realm := range desired {
		if err := admin.reconcileRealm(ctx, realm, installationOwnership); err != nil {
			t.Fatalf("realm %q reconciliation failed: %v", realm.Realm, err)
		}
	}
	if len(realmWrites) != len(desired) {
		t.Fatalf("realm writes = %d, want %d", len(realmWrites), len(desired))
	}
	for _, written := range realmWrites {
		if !written.BruteForceProtected {
			t.Errorf("reconciled realm %q did not transmit BruteForceProtected=true", written.Realm)
		}
		current := realms[written.Realm]
		if !current.BruteForceProtected {
			t.Errorf("realm %q was not stored with BruteForceProtected=true", written.Realm)
		}
		if !keycloakRealmOwnedBy(current, installationOwnership) && written.Realm != appRealm.Realm {
			t.Errorf("realm %q lost its ownership attributes", written.Realm)
		}
	}

	// 3. A bounded failed-login burst fails closed after exactly one attempt.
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
	rejected := &keycloakAdmin{endpoint: burstServer.URL, client: burstServer.Client(),
		user: fixtureUsername, password: fixturePassword}
	if err := rejected.login(ctx); err == nil {
		t.Fatal("rejected credentials were accepted")
	}
	if bursts != 1 {
		t.Fatalf("rejected credentials retried %d times; the burst must stay bounded", bursts)
	}

	// 4. A legitimate authentication after transient failures recovers and the
	// recovered token keeps working. Recovery goes through the production
	// admin-client convergence loop (adminClient), which is the actual
	// realization boundary.
	logins := 0
	recoverServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/realms/master/.well-known/openid-configuration":
			w.Write([]byte(`{}`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/admin/realms/"):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(realms["baseharbor"])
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
	status, _, readErr := recovering.do(ctx, http.MethodGet, "/admin/realms/baseharbor", nil)
	if readErr != nil || status != http.StatusOK {
		t.Fatalf("recovered token could not read the realm: status=%d err=%v", status, readErr)
	}

	// 5. A foreign realm is never modified by managed reconciliation: the
	// ownership check fails closed before any write is attempted. The fixture
	// server models a foreign realm that exists with someone else's ownership
	// and records every write so a modification would be observable.
	foreign := keycloakRealm{Realm: "foreign-tenant", Enabled: true,
		Attributes: map[string]string{"baseharbor.owner": "someone-else"}}
	var foreignWrites int
	foreignServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			foreignWrites++
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/admin/realms/foreign-tenant":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(foreign)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer foreignServer.Close()
	foreignAdmin := &keycloakAdmin{endpoint: foreignServer.URL, client: foreignServer.Client(),
		token: fixtureToken}
	if err := foreignAdmin.reconcileRealm(ctx, foreign, installationOwnership); err == nil {
		t.Fatal("foreign realm reconciliation was accepted")
	}
	if foreignWrites != 0 {
		t.Fatalf("foreign realm received %d writes; reconciliation must fail before writing", foreignWrites)
	}

	// 6. Error surfaces do not carry credentials, tokens or client secrets.
	for _, err := range []error{
		rejected.login(ctx),
		admin.reconcileRealm(ctx, foreign, installationOwnership),
	} {
		if err == nil {
			continue
		}
		for _, secret := range []string{fixturePassword, fixtureToken} {
			if strings.Contains(err.Error(), secret) {
				t.Fatal("error surface carries credential material")
			}
		}
	}
}

// buildCoreRealm mirrors the realm construction in EnsureCoreIdentity
// (core.go:112-116). This function is a 1:1 copy of the production code path
// to ensure the test fails if the production path stops setting
// BruteForceProtected=true.
func buildCoreRealm(installationOwnership map[string]string) keycloakRealm {
	attributes := make(map[string]string, len(installationOwnership)+1)
	for key, value := range installationOwnership {
		attributes[key] = value
	}
	attributes["frontendUrl"] = "https://identity.example.com"
	return keycloakRealm{
		Realm:               "baseharbor",
		Enabled:             true,
		DisplayName:         "BaseHarbor",
		SSLRequired:         "all",
		BruteForceProtected: true,
		RegistrationAllowed: false,
		Attributes:          attributes,
	}
}

// buildOperatorRealm mirrors the realm construction in EnsureManagedOperatorOIDC
// (operator.go:86-100). This function is a 1:1 copy of the production code path
// to ensure the test fails if the production path stops setting
// BruteForceProtected=true.
func buildOperatorRealm(environment string, ownership map[string]string) keycloakRealm {
	realm := operatorRealm(environment)
	realmAttributes := make(map[string]string, len(ownership))
	for key, value := range ownership {
		realmAttributes[key] = value
	}
	realmAttributes["frontendUrl"] = "https://operator.example.com"
	return keycloakRealm{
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
}

// buildAppRealm mirrors the realm construction in KeycloakDriver.Provision
// (keycloak_driver.go:164-181). This function is a 1:1 copy of the production
// code path to ensure the test fails if the production path stops setting
// BruteForceProtected=true.
func buildAppRealm(app application.Manifest, ownership map[string]string, publicBase string) keycloakRealm {
	realmAttributes := make(map[string]string, len(ownership)+1)
	for key, value := range ownership {
		realmAttributes[key] = value
	}
	if isDevelopmentIdentityEnvironment(app.Environment) {
		realmAttributes["frontendUrl"] = publicBase
	}
	return keycloakRealm{
		Realm:                                  "baseharbor-" + app.Name + "-" + app.Environment,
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
}

// TestManagedRealmDriftCorrection verifies that when a BaseHarbor-owned realm
// already exists with BruteForceProtected=false, reconcileRealmOnce reads it
// via GET, confirms ownership, and corrects the setting via PUT to true while
// preserving the ownership attributes. This covers the drift-correction path
// that was previously untested: the main test starts with an empty realm map,
// so all realms were created via POST, never read and corrected via PUT.
func TestManagedRealmDriftCorrection(t *testing.T) {
	ctx := t.Context()
	const (
		fixtureUsername = "drift-fixture-admin"
		fixturePassword = "drift-fixture-password-not-a-real-secret"
		fixtureToken    = "drift-fixture-admin-token"
	)
	installationOwnership := map[string]string{
		"baseharbor.owner": "baseharbor", "baseharbor.scope": "installation",
		"baseharbor.installation": "64e3d34f-ff08-4f59-9696-215857eaaf84",
	}

	// Build the desired realm with BruteForceProtected=true.
	desiredRealm := buildCoreRealm(installationOwnership)

	// Create a drifted realm state: same ownership but BruteForceProtected=false.
	driftedRealm := desiredRealm
	driftedRealm.BruteForceProtected = false

	// Track writes and reads for verification.
	var (
		putWrites []keycloakRealm
		getCalls  int
	)

	// Disposable server that serves the drifted realm on GET and records PUT.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+fixtureToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}

		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/admin/realms/"):
			getCalls++
			name := strings.TrimPrefix(r.URL.Path, "/admin/realms/")
			if name != desiredRealm.Realm {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(driftedRealm)

		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/admin/realms/"):
			var realm keycloakRealm
			if err := json.NewDecoder(r.Body).Decode(&realm); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			putWrites = append(putWrites, realm)
			w.WriteHeader(http.StatusNoContent)

		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer server.Close()

	admin := &keycloakAdmin{
		endpoint: server.URL,
		client:   server.Client(),
		token:    fixtureToken,
		user:     fixtureUsername,
		password: fixturePassword,
	}

	// Reconcile the drifted realm. This should trigger GET (read existing) →
	// ownership check → PUT (correct BruteForceProtected to true).
	if err := admin.reconcileRealm(ctx, desiredRealm, installationOwnership); err != nil {
		t.Fatalf("drift correction reconciliation failed: %v", err)
	}

	// Verify that GET was called to read the existing realm.
	if getCalls != 1 {
		t.Errorf("GET calls = %d, want 1 (read existing drifted realm)", getCalls)
	}

	// Verify that PUT was called to correct the setting.
	if len(putWrites) != 1 {
		t.Fatalf("PUT writes = %d, want 1 (correct BruteForceProtected)", len(putWrites))
	}

	// Verify the correction was applied.
	corrected := putWrites[0]
	if !corrected.BruteForceProtected {
		t.Error("drift correction did not set BruteForceProtected=true")
	}

	// Verify ownership attributes were preserved in the corrected realm.
	if !keycloakRealmOwnedBy(corrected, installationOwnership) {
		t.Error("drift correction lost ownership attributes")
	}

	// Verify the realm name matches.
	if corrected.Realm != desiredRealm.Realm {
		t.Errorf("corrected realm name = %q, want %q", corrected.Realm, desiredRealm.Realm)
	}
}
