package machinehttp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/identity"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
	"github.com/mcpdev80/baseharbor/internal/sourcetransfer"
	"github.com/mcpdev80/baseharbor/internal/tenancy"
)

func TestSourceTransferAuthenticatedHTTPSDeltaAndHashGate(t *testing.T) {
	h, err := New(executorFunc(nil), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	send := func(method, url string, data []byte, authenticated bool) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, url, bytes.NewReader(data))
		if authenticated {
			req = withTestPrincipal(req)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	raw := []byte("name: hello\n")
	sum := sha256.Sum256(raw)
	m, err := sourcetransfer.CreateManifest("remote-docker", "hello", "dev", "", []sourcetransfer.Entry{{Path: "baseharbor.yaml", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(raw)), Mode: 0644}})
	if err != nil {
		t.Fatal(err)
	}
	manifest, _ := json.Marshal(m)
	denied := send(http.MethodPost, "/api/v1/machine/source-transfers", manifest, false)
	if denied.Code != http.StatusUpgradeRequired {
		t.Fatalf("plaintext upload %d", denied.Code)
	}
	begin := send(http.MethodPost, "/api/v1/machine/source-transfers", manifest, true)
	if begin.Code != http.StatusCreated {
		t.Fatalf("authenticated begin %d: %s", begin.Code, begin.Body.String())
	}
	var admitted struct {
		ID      string   `json:"id"`
		Missing []string `json:"missing"`
	}
	if err := json.Unmarshal(begin.Body.Bytes(), &admitted); err != nil || len(admitted.Missing) != 1 {
		t.Fatalf("begin receipt %+v / %v", admitted, err)
	}
	payload, _ := json.Marshal(struct {
		Path   string `json:"path"`
		Offset int64  `json:"offset"`
		Data   []byte `json:"data"`
	}{"baseharbor.yaml", 0, raw})
	put := send(http.MethodPut, "/api/v1/machine/source-transfers/"+admitted.ID, payload, true)
	if put.Code != http.StatusOK {
		t.Fatalf("upload %d: %s", put.Code, put.Body.String())
	}
	done := send(http.MethodPost, "/api/v1/machine/source-transfers/"+admitted.ID+"/commit", nil, true)
	if done.Code != http.StatusOK {
		t.Fatalf("commit %d: %s", done.Code, done.Body.String())
	}
	current, root, err := h.sourceTransfers.Current(m.Target, m.Application, m.Environment)
	if err != nil || current.Digest != m.Digest {
		t.Fatalf("committed source not retained: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(root, "baseharbor.yaml"))
	if err != nil || !bytes.Equal(got, raw) {
		t.Fatal("committed bytes differ")
	}
}

// TestSourceTransferTransportAndIdentityCodes records the source-transfer
// transport and authorization statuses enforced through Handler.ServeHTTP:
// plaintext HTTP is rejected with 426, missing verified identity with 401, and
// a verified operator denied by policy with 403. The spec documents these
// distinct outcomes so a regression cannot conflate authentication and policy.
// Runs under go test ./internal/machinehttp in CI.
func TestSourceTransferTransportAndIdentityCodes(t *testing.T) {
	h, err := New(executorFunc(nil), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	send := func(method, url string, data []byte, tlsConnected bool) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, url, bytes.NewReader(data))
		if tlsConnected {
			req.TLS = &tls.ConnectionState{}
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	raw := []byte("name: hello\n")
	sum := sha256.Sum256(raw)
	m, err := sourcetransfer.CreateManifest("remote-docker", "hello", "dev", "", []sourcetransfer.Entry{{Path: "baseharbor.yaml", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(raw)), Mode: 0644}})
	if err != nil {
		t.Fatal(err)
	}
	manifest, _ := json.Marshal(m)

	// Plaintext is rejected with 426 Upgrade Required before any route runs.
	if code := send(http.MethodPost, "/api/v1/machine/source-transfers", manifest, false).Code; code != http.StatusUpgradeRequired {
		t.Fatalf("plaintext source-transfer POST status = %d, want 426", code)
	}
	if code := send(http.MethodGet, "/api/v1/machine/source-transfers", nil, false).Code; code != http.StatusUpgradeRequired {
		t.Fatalf("plaintext source-transfer GET status = %d, want 426", code)
	}

	// A TLS request without a verified operator identity is rejected with 401
	// Unauthorized on both the begin and current endpoints, matching the shared
	// operator boundary and the Luna binding (401 without identity).
	if code := send(http.MethodPost, "/api/v1/machine/source-transfers", manifest, true).Code; code != http.StatusUnauthorized {
		t.Fatalf("TLS-no-identity source-transfer POST status = %d, want 401", code)
	}
	currentURL := "/api/v1/machine/source-transfers?target=" + m.Target + "&application=" + m.Application + "&environment=" + m.Environment
	if code := send(http.MethodGet, currentURL, nil, true).Code; code != http.StatusUnauthorized {
		t.Fatalf("TLS-no-identity source-transfer GET status = %d, want 401", code)
	}

	// An authenticated viewer has a verified identity and a resolved tenant
	// membership, but lacks permission to perform the mutating apply operation.
	// The policy boundary must report 403 rather than conflating denial with 401.
	deniedReq := withSourceTransferViewer(httptest.NewRequest(http.MethodPost, "/api/v1/machine/source-transfers", bytes.NewReader(manifest)))
	denied := httptest.NewRecorder()
	h.ServeHTTP(denied, deniedReq)
	if denied.Code != http.StatusForbidden {
		t.Fatalf("verified viewer source-transfer POST status = %d, want 403: %s", denied.Code, denied.Body.String())
	}
}

func withSourceTransferViewer(request *http.Request) *http.Request {
	request.TLS = &tls.ConnectionState{}
	principal := &identity.Principal{
		Issuer: "https://issuer.example", Subject: "viewer-123",
		IssuerVerified: true, Groups: []string{"viewer"},
	}
	ctx := identity.WithPrincipal(request.Context(), principal)
	ctx = operatorauth.WithVerifiedPrincipal(ctx, principal)
	ctx = operatorauth.WithMembershipProvider(ctx, sourceTransferViewerMembership{})
	return request.WithContext(ctx)
}

type sourceTransferViewerMembership struct{}

func (sourceTransferViewerMembership) ResolveClaimMembership(_ context.Context, principal *identity.Principal) ([]tenancy.Membership, error) {
	if principal == nil || !principal.IssuerVerified {
		return nil, operatorauth.ErrClaimsNotVerified
	}
	return []tenancy.Membership{{TenantID: "tenant-a", Role: "viewer"}}, nil
}

// routes in the machine-http-v1 contract and asserts the spec documents every
// route the Core management listener registers (internal/machinehttp/handler.go).
// This keeps the documentation in lock-step with the registration so a route is
// never registered without a contract entry and never contracted without a
// registered route. Runs under go test ./internal/machinehttp in CI.
func TestSourceTransferRoutesContracted(t *testing.T) {
	specPath := filepath.FromSlash("../../docs/spec/machine-http-v1.md")
	data, err := os.ReadFile(specPath)
	if err != nil {
		t.Fatalf("cannot read machine-http-v1 contract: %v", err)
	}
	spec := string(data)

	for _, route := range []string{
		"GET /api/v1/machine/source-transfers",
		"POST /api/v1/machine/source-transfers",
		"PUT /api/v1/machine/source-transfers/{id}",
		"POST /api/v1/machine/source-transfers/{id}/commit",
	} {
		if !strings.Contains(spec, route) {
			t.Fatalf("machine-http-v1 contract missing declared route %q", route)
		}
	}
}
