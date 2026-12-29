package identityprovider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// assertKeycloakAdminBoundaryRejected proves the actual admin boundary of the
// disposable fixture on the same master-realm token endpoint that the valid
// fixture admin login uses successfully. It verifies that:
//
//  1. The real fixture admin username with a wrong password is rejected with
//     the concrete OAuth error invalid_grant (not merely a generic HTTP error).
//  2. An unauthenticated read of the protected admin API is rejected with HTTP
//     401 or 403 (the expected admin boundary enforcement).
//
// Both assertions run on the real fixture's master-realm token endpoint and
// admin API endpoint, exactly where the valid fixture admin login succeeds.
// The function does not log credentials, tokens, raw admin responses or entire
// client objects.
func assertKeycloakAdminBoundaryRejected(t *testing.T, ctx context.Context, driver *KeycloakDriver) {
	t.Helper()

	// 1. Prove the real fixture admin username with a wrong password is rejected.
	// The username must be the actual fixture admin username (not an invented one).
	admin := driver.instance.AdminUsername
	if strings.TrimSpace(admin) == "" {
		t.Fatal("Keycloak fixture admin username is unavailable for admin boundary proof")
	}

	// Use the master-realm token endpoint (the same endpoint the valid admin login uses).
	tokenEndpoint := strings.TrimRight(driver.instance.AdminBaseURL, "/") + "/realms/master/protocol/openid-connect/token"

	form := url.Values{}
	form.Set("grant_type", "password")
	form.Set("client_id", "admin-cli")
	form.Set("username", admin)
	// Use a deliberately wrong password (random, not the real fixture password).
	wrongPassword, err := randomIdentitySecret(32)
	if err != nil {
		t.Fatal(err)
	}
	form.Set("password", wrongPassword)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := driver.instance.AdminHTTPClient.Do(req)
	if err != nil {
		t.Fatalf("admin boundary wrong-password probe failed at transport layer: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK {
		t.Fatal("admin boundary: real fixture admin username with wrong password unexpectedly obtained a token")
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("admin boundary wrong-password probe: expected HTTP 400, got HTTP %d", resp.StatusCode)
	}

	var problem struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&problem); decodeErr != nil {
		t.Fatalf("admin boundary wrong-password probe returned HTTP %d with a non-OAuth error body", resp.StatusCode)
	}
	if problem.Error != "invalid_grant" {
		t.Fatalf("admin boundary wrong-password probe: expected OAuth error invalid_grant, got %q", problem.Error)
	}
	t.Logf("admin boundary: real fixture admin username with wrong password correctly rejected with invalid_grant")

	// 2. Prove an unauthenticated read of the protected admin API is rejected.
	// Use a fresh HTTP client without an admin token (no Authorization header).
	adminAPIEndpoint := strings.TrimRight(driver.instance.AdminBaseURL, "/") + "/admin/realms/" + url.PathEscape(driver.realm)

	unauthClient := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: driver.instance.AdminHTTPClient.Transport.(*http.Transport).TLSClientConfig,
		},
	}

	req, err = http.NewRequestWithContext(ctx, http.MethodGet, adminAPIEndpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Deliberately do not set an Authorization header.

	resp, err = unauthClient.Do(req)
	if err != nil {
		t.Fatalf("admin boundary unauthenticated read probe failed at transport layer: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK {
		t.Fatal("admin boundary: unauthenticated read of the protected admin API unexpectedly succeeded")
	}
	if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
		t.Fatalf("admin boundary unauthenticated read: expected HTTP 401 or 403, got HTTP %d", resp.StatusCode)
	}
	t.Logf("admin boundary: unauthenticated read of the protected admin API correctly rejected with HTTP %d", resp.StatusCode)
}

// assertKeycloakAdminBoundaryPositive proves that the real fixture admin
// credential can successfully authenticate on the master-realm token endpoint
// (the same endpoint used for the negative admin boundary proof). This is the
// positive control that proves the admin boundary test is not trivially passing
// due to a broken endpoint.
func assertKeycloakAdminBoundaryPositive(t *testing.T, ctx context.Context, driver *KeycloakDriver) {
	t.Helper()

	admin := driver.instance.AdminUsername
	password := driver.instance.AdminPassword
	if strings.TrimSpace(admin) == "" || strings.TrimSpace(password) == "" {
		t.Fatal("Keycloak fixture admin credential is unavailable for admin boundary positive control")
	}

	tokenEndpoint := strings.TrimRight(driver.instance.AdminBaseURL, "/") + "/realms/master/protocol/openid-connect/token"

	form := url.Values{}
	form.Set("grant_type", "password")
	form.Set("client_id", "admin-cli")
	form.Set("username", admin)
	form.Set("password", password)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := driver.instance.AdminHTTPClient.Do(req)
	if err != nil {
		t.Fatalf("admin boundary positive control failed at transport layer: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin boundary positive control: expected HTTP 200, got HTTP %d (the fixture admin credential is broken)", resp.StatusCode)
	}

	var payload struct {
		AccessToken string `json:"access_token"`
	}
	if decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); decodeErr != nil {
		t.Fatalf("admin boundary positive control returned HTTP 200 with an invalid response body")
	}
	if strings.TrimSpace(payload.AccessToken) == "" {
		t.Fatal("admin boundary positive control returned an empty access token")
	}
	t.Logf("admin boundary positive control: real fixture admin credential correctly authenticated on the master-realm token endpoint")
}

// assertKeycloakRegistrationIdentityPreserved proves that the realm ID and
// client UUID are preserved across the fixture lifecycle (failover, rotations).
// It captures the realm ID and client UUID before failover and returns them for
// later comparison after all rotations. The comparison detects a same-name
// recreation that would pass a name/property-only check.
func assertKeycloakRegistrationIdentityPreserved(t *testing.T, ctx context.Context, driver *KeycloakDriver) (capturedRealmID string, capturedClientUUID string) {
	t.Helper()

	admin, err := driver.adminClient(ctx)
	if err != nil {
		t.Fatalf("authenticate Keycloak admin for registration identity proof: %v", err)
	}

	// Capture the realm ID before failover.
	realm, err := admin.realmRepresentation(ctx, driver.realm)
	if err != nil {
		t.Fatalf("read Keycloak realm representation for registration identity proof: %v", err)
	}
	realmID := strings.TrimSpace(realm.ID)
	if realmID == "" {
		t.Fatal("Keycloak realm ID is empty for registration identity proof")
	}

	// Capture the client UUID before failover.
	clientUUID, err := admin.resolveClientUUID(ctx, driver.realm, driver.clientID)
	if err != nil {
		t.Fatalf("resolve Keycloak client UUID for registration identity proof: %v", err)
	}
	if strings.TrimSpace(clientUUID) == "" {
		t.Fatal("Keycloak client UUID is empty for registration identity proof")
	}

	t.Logf("registration identity captured: realm_id=%s client_uuid=%s", realmID, clientUUID)
	return realmID, clientUUID
}

// assertKeycloakRegistrationIdentityAfterRotation is the second half of the
// registration identity proof: it compares the realm ID and client UUID
// captured before failover against the values after all rotations.
func assertKeycloakRegistrationIdentityAfterRotation(t *testing.T, ctx context.Context, driver *KeycloakDriver, capturedRealmID, capturedClientUUID string) {
	t.Helper()

	admin, err := driver.adminClient(ctx)
	if err != nil {
		t.Fatalf("authenticate Keycloak admin for post-rotation registration identity proof: %v", err)
	}

	// Verify the realm ID is preserved.
	realm, err := admin.realmRepresentation(ctx, driver.realm)
	if err != nil {
		t.Fatalf("read Keycloak realm representation after rotations: %v", err)
	}
	currentRealmID := strings.TrimSpace(realm.ID)
	if currentRealmID != capturedRealmID {
		t.Fatalf("Keycloak realm ID changed after rotations: got %q want %q (same-name recreation detected)", currentRealmID, capturedRealmID)
	}

	// Verify the client UUID is preserved.
	currentClientUUID, err := admin.resolveClientUUID(ctx, driver.realm, driver.clientID)
	if err != nil {
		t.Fatalf("resolve Keycloak client UUID after rotations: %v", err)
	}
	if currentClientUUID != capturedClientUUID {
		t.Fatalf("Keycloak client UUID changed after rotations: got %q want %q (same-name recreation detected)", currentClientUUID, capturedClientUUID)
	}

	t.Logf("registration identity preserved after rotations: realm_id=%s client_uuid=%s", currentRealmID, currentClientUUID)
}

// redactClientForLogging returns a redacted representation of a keycloakClient
// for safe logging. It includes only non-secret identity fields and excludes
// the secret, token and raw client object.
func redactClientForLogging(client keycloakClient) string {
	return fmt.Sprintf("id=%s client_id=%s enabled=%t public_client=%t protocol=%s",
		strings.TrimSpace(client.ID),
		strings.TrimSpace(client.ClientID),
		client.Enabled,
		client.PublicClient,
		strings.TrimSpace(client.Protocol))
}
