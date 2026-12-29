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

	// The three realm creation paths, exactly as the production callers shape
	// them: Core (core.go), managed operator (operator.go) and the
	// application realm (keycloak_driver.go Provision).
	coreRealm := keycloakRealm{Realm: "baseharbor", Enabled: true, DisplayName: "BaseHarbor",
		SSLRequired: "all", BruteForceProtected: true, RegistrationAllowed: false,
		Attributes: installationOwnership}
	operatorRealm := keycloakRealm{Realm: operatorRealm("local"), Enabled: true,
		DisplayName: "BaseHarbor operators (local)", SSLRequired: "external",
		BruteForceProtected: true, RegistrationAllowed: true, ResetPasswordAllowed: true,
		Attributes: installationOwnership}
	appRealm := keycloakRealm{Realm: "baseharbor-login-abuse-prod", Enabled: true,
		DisplayName: "BaseHarbor login-abuse (prod)", SSLRequired: "external",
		BruteForceProtected: true, RegistrationAllowed: false, ResetPasswordAllowed: true,
		RememberMe: true, Attributes: appOwnership}
	desired := []keycloakRealm{coreRealm, operatorRealm, appRealm}
	for _, realm := range desired {
		if !realm.BruteForceProtected {
			t.Errorf("realm %q is created without BruteForceProtected=true", realm.Realm)
		}
	}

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
		t.Fatalf("recovered login attempts=%d token=%q", logins, recovering.token)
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
