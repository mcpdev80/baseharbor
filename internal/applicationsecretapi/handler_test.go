package applicationsecretapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/applicationsecret"
	"github.com/mcpdev80/baseharbor/internal/authorization"
	"github.com/mcpdev80/baseharbor/internal/identity"
	"github.com/mcpdev80/baseharbor/internal/tenancy"
)

type fakeSecrets struct {
	items      []applicationsecret.Metadata
	setApp     string
	setName    string
	setValue   []byte
	deleteApp  string
	deleteName string
}

func (f *fakeSecrets) List(context.Context, string) ([]applicationsecret.Metadata, error) {
	return append([]applicationsecret.Metadata(nil), f.items...), nil
}

func (f *fakeSecrets) Set(_ context.Context, app, name string, value []byte) error {
	f.setApp = app
	f.setName = name
	f.setValue = append([]byte(nil), value...)
	return nil
}

func (f *fakeSecrets) Delete(_ context.Context, app, name string) error {
	f.deleteApp = app
	f.deleteName = name
	return nil
}

type fakeOwnership struct {
	owned bool
	err   error
}

func (f fakeOwnership) OwnedByTenant(context.Context, string, string) (bool, error) {
	return f.owned, f.err
}

func TestHandlerRequiresAuthentication(t *testing.T) {
	h := mustHandler(t, &fakeSecrets{}, fakeOwnership{owned: true})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/apps/demo/secrets", nil)
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", res.Code, http.StatusUnauthorized)
	}
}

func TestHandlerRequiresTenantContext(t *testing.T) {
	h := mustHandler(t, &fakeSecrets{}, fakeOwnership{owned: true})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/apps/demo/secrets", nil)
	req = req.WithContext(identity.WithPrincipal(req.Context(), &identity.Principal{Issuer: "issuer", Subject: "subject"}))
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", res.Code, http.StatusForbidden)
	}
}

func TestViewerCannotSetSecret(t *testing.T) {
	secrets := &fakeSecrets{}
	h := mustHandler(t, secrets, fakeOwnership{owned: true})
	req := authenticatedRequest(http.MethodPut, "/api/v1/apps/demo/secrets/API_TOKEN", `{"value":"should-not-be-written"}`, authorization.RoleViewer)
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", res.Code, http.StatusForbidden)
	}
	if len(secrets.setValue) != 0 {
		t.Fatal("secret service was called after authorization denial")
	}
}

func TestCrossTenantOwnershipDeniesAccess(t *testing.T) {
	secrets := &fakeSecrets{}
	h := mustHandler(t, secrets, fakeOwnership{owned: false})
	req := authenticatedRequest(http.MethodGet, "/api/v1/apps/demo/secrets", "", authorization.RoleViewer)
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", res.Code, http.StatusForbidden)
	}
}

func TestSetSecretDoesNotEchoValue(t *testing.T) {
	secrets := &fakeSecrets{}
	h := mustHandler(t, secrets, fakeOwnership{owned: true})
	const value = "super-secret-value"
	req := authenticatedRequest(http.MethodPut, "/api/v1/apps/demo/secrets/API_TOKEN", `{"value":"`+value+`"}`, authorization.RoleEditor)
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", res.Code, res.Body.String())
	}
	if string(secrets.setValue) != value {
		t.Fatal("secret value was not passed to the service unchanged")
	}
	if strings.Contains(res.Body.String(), value) {
		t.Fatal("secret value leaked into API response")
	}
	var response struct {
		Name       string `json:"name"`
		Configured bool   `json:"configured"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Name != "API_TOKEN" || !response.Configured {
		t.Fatalf("unexpected response: %#v", response)
	}
}

func TestListReturnsMetadataOnly(t *testing.T) {
	secrets := &fakeSecrets{items: []applicationsecret.Metadata{{Name: "API_TOKEN", Required: true, Present: true, Usable: true}}}
	h := mustHandler(t, secrets, fakeOwnership{owned: true})
	req := authenticatedRequest(http.MethodGet, "/api/v1/apps/demo/secrets", "", authorization.RoleViewer)
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", res.Code, res.Body.String())
	}
	body := res.Body.String()
	for _, want := range []string{"API_TOKEN", `"required":true`, `"present":true`, `"usable":true`} {
		if !strings.Contains(body, want) {
			t.Fatalf("response %q missing %q", body, want)
		}
	}
	if strings.Contains(body, "value") {
		t.Fatal("list response contains a value field")
	}
}

func TestDeleteRequiresOwnershipAndReturnsNoContent(t *testing.T) {
	secrets := &fakeSecrets{}
	h := mustHandler(t, secrets, fakeOwnership{owned: true})
	req := authenticatedRequest(http.MethodDelete, "/api/v1/apps/demo/secrets/API_TOKEN", "", authorization.RoleEditor)
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code != http.StatusNoContent {
		t.Fatalf("status = %d body=%s", res.Code, res.Body.String())
	}
	if secrets.deleteApp != "demo" || secrets.deleteName != "API_TOKEN" {
		t.Fatalf("unexpected delete call: app=%q name=%q", secrets.deleteApp, secrets.deleteName)
	}
}

func mustHandler(t *testing.T, secrets SecretService, ownership OwnershipResolver) *Handler {
	t.Helper()
	h, err := New(secrets, ownership, authorization.NewService())
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func authenticatedRequest(method, target, body, role string) *http.Request {
	var reader *bytes.Reader
	if body == "" {
		reader = bytes.NewReader(nil)
	} else {
		reader = bytes.NewReader([]byte(body))
	}
	req := httptest.NewRequest(method, target, reader)
	ctx := identity.WithPrincipal(req.Context(), &identity.Principal{Issuer: "issuer", Subject: "subject"})
	ctx = tenancy.WithContext(ctx, &tenancy.Context{TenantID: "tenant-a", ExternalIdentityID: "identity-a", Roles: []string{role}})
	return req.WithContext(ctx)
}

// TestBodyLimitEnforcement proves the endpoint-level MaxBytesReader works correctly
// on an authenticated write path without weakening authentication or authorization.
func TestBodyLimitEnforcement(t *testing.T) {
	secrets := &fakeSecrets{}
	h := mustHandler(t, secrets, fakeOwnership{owned: true})

	// The handler uses MaxBytesReader at (1<<20)+(64<<10) = 1048576+65536 = 1114112 bytes.
	// We test:
	// 1. A small valid request succeeds
	// 2. A request padded with whitespace to exceed the body limit is rejected
	// 3. A subsequent small valid request still succeeds (server not corrupted)

	// Phase 1: Small valid request succeeds
	const validBody = `{"value":"test-secret"}`
	req1 := authenticatedRequest(http.MethodPut, "/api/v1/apps/demo/secrets/API_TOKEN", validBody, authorization.RoleEditor)
	res1 := httptest.NewRecorder()
	h.ServeHTTP(res1, req1)
	if res1.Code != http.StatusOK {
		t.Fatalf("phase 1 (small valid): status = %d, want %d", res1.Code, http.StatusOK)
	}
	if string(secrets.setValue) != "test-secret" {
		t.Fatalf("phase 1 (small valid): secret value = %q, want %q", string(secrets.setValue), "test-secret")
	}

	// Phase 2: Oversized request (padded with whitespace) is rejected
	// The MaxBytesReader limit is (1<<20)+(64<<10) = 1114112 bytes
	// We create a request that exceeds this limit but has a small actual value
	const smallValue = "x"
	baseBody := `{"value":"` + smallValue + `"}`
	paddingSize := (1 << 20) + (64 << 10) + 1000 // Exceed limit by 1000 bytes
	if len(baseBody) >= paddingSize {
		t.Fatal("test setup error: base body already exceeds padding size")
	}
	padding := strings.Repeat(" ", paddingSize-len(baseBody))
	oversizedBody := baseBody + padding

	secrets.setValue = nil // Clear previous value
	req2 := authenticatedRequest(http.MethodPut, "/api/v1/apps/demo/secrets/API_TOKEN", oversizedBody, authorization.RoleEditor)
	res2 := httptest.NewRecorder()
	h.ServeHTTP(res2, req2)

	// The handler should reject with 400 (bad request) due to MaxBytesReader
	// When MaxBytesReader triggers, it causes a JSON decode error which the handler
	// converts to a 400 response
	if res2.Code != http.StatusBadRequest {
		t.Fatalf("phase 2 (oversized): status = %d, want %d", res2.Code, http.StatusBadRequest)
	}

	// Verify no write side-effect from the oversized request
	if secrets.setValue != nil {
		t.Fatal("phase 2 (oversized): secret was written despite rejection")
	}

	// Phase 3: Subsequent small valid request still succeeds
	secrets.setValue = nil // Clear to verify phase 3 writes correctly
	const validBody2 = `{"value":"after-rejection"}`
	req3 := authenticatedRequest(http.MethodPut, "/api/v1/apps/demo/secrets/API_TOKEN", validBody2, authorization.RoleEditor)
	res3 := httptest.NewRecorder()
	h.ServeHTTP(res3, req3)
	if res3.Code != http.StatusOK {
		t.Fatalf("phase 3 (recovery): status = %d, want %d", res3.Code, http.StatusOK)
	}
	if string(secrets.setValue) != "after-rejection" {
		t.Fatalf("phase 3 (recovery): secret value = %q, want %q", string(secrets.setValue), "after-rejection")
	}
}
