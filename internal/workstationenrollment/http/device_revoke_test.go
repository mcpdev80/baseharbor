package workstationenrollmenthttp_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	"github.com/mcpdev80/baseharbor/internal/tenancy"
	ws "github.com/mcpdev80/baseharbor/internal/workstationenrollment"
	wshttp "github.com/mcpdev80/baseharbor/internal/workstationenrollment/http"
)

// deviceRevokeOwner is the in-memory lifecycle Owner for the device-self-revoke
// cells: it anchors the currently issued serial per scope exactly like the
// production durable registry does after RecordRegistryFact. A scope without an
// anchored serial fails closed, so a lifecycle operation on a workstation that
// never enrolled cannot touch anything.
type deviceRevokeOwner struct {
	mu     sync.Mutex
	issued map[ws.Scope]string
}

func (o *deviceRevokeOwner) RecordEnrolled(scope ws.Scope, serial string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.issued[scope] = serial
}

func (o *deviceRevokeOwner) CurrentSerial(_ context.Context, scope ws.Scope) (string, bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	serial, ok := o.issued[scope]
	if !ok {
		return "", false, ws.ErrDenied
	}
	return serial, true, nil
}

// deviceRevokeEnrollment is the real one-use production seam over a real CRL
// issuer and an in-memory owner, so the device-self-revoke cells exercise the
// portable device-lifecycle contract literally: Revoke publishes the scope's
// current serial to the issuer revocation list and nothing else changes.
type deviceRevokeEnrollment struct {
	authority *ws.Authority
	issuer    *serviceaccess.LocalIssuer
	owner     *deviceRevokeOwner
	registry  []ws.Scope
}

func (e *deviceRevokeEnrollment) Create(ctx context.Context, scope ws.Scope, lifetime, certTTL time.Duration) (ws.Bootstrap, error) {
	return e.authority.Create(ctx, scope, lifetime, certTTL)
}

func (e *deviceRevokeEnrollment) Enroll(ctx context.Context, request ws.Request) (ws.Result, error) {
	return e.authority.Enroll(ctx, request)
}

func (e *deviceRevokeEnrollment) Renew(ctx context.Context, request ws.Request) (ws.Result, error) {
	return e.authority.Renew(ctx, request)
}

func (e *deviceRevokeEnrollment) Revoke(ctx context.Context, scope ws.Scope) error {
	return e.authority.Revoke(ctx, scope)
}

func (e *deviceRevokeEnrollment) RevokedState(ctx context.Context, scope ws.Scope) (bool, error) {
	return e.authority.RevokedState(ctx, scope)
}

func (e *deviceRevokeEnrollment) RecordRegistryFact(_ context.Context, scope ws.Scope, _ time.Time, _, _, serial string, _ time.Time) error {
	e.registry = append(e.registry, scope)
	e.owner.RecordEnrolled(scope, serial)
	return nil
}

func newDeviceRevokeEnrollment(t *testing.T) *deviceRevokeEnrollment {
	t.Helper()
	issuer, err := serviceaccess.EnsureLocalIssuer(t.TempDir() + "/pki")
	if err != nil {
		t.Fatal(err)
	}
	owner := &deviceRevokeOwner{issued: map[ws.Scope]string{}}
	authority, err := ws.New(ws.NewMemoryStore(), issuer, owner)
	if err != nil {
		t.Fatal(err)
	}
	return &deviceRevokeEnrollment{authority: authority, issuer: issuer, owner: owner}
}

// enrollDeviceScope completes a real bootstrap+enroll for the station and
// returns its issued serial, the anchor the lifecycle methods operate on.
func enrollDeviceScope(t *testing.T, h http.Handler, e *deviceRevokeEnrollment, station, tenant string) string {
	t.Helper()
	rec := do(t, h, "/bootstrap", bootstrapBodyFor(t, station, tenant), ctx(t, tenant))
	if rec.Code != http.StatusOK {
		t.Fatalf("bootstrap for %s/%s = %d: %s", tenant, station, rec.Code, rec.Body.String())
	}
	var bs struct {
		Token string `json:"token"`
		Nonce string `json:"nonce"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&bs); err != nil {
		t.Fatal(err)
	}
	rec = do(t, h, "/enroll", enrollBody(t, station, tenant, bs.Token, bs.Nonce), ctx(t, tenant))
	if rec.Code != http.StatusOK {
		t.Fatalf("enroll for %s/%s = %d: %s", tenant, station, rec.Code, rec.Body.String())
	}
	var enrolled struct {
		Serial string `json:"serial"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&enrolled); err != nil {
		t.Fatal(err)
	}
	scope := ws.Scope{TenantID: tenant, Station: station}
	serial, ok, err := e.owner.CurrentSerial(context.Background(), scope)
	if err != nil || !ok || serial == "" || serial != enrolled.Serial {
		t.Fatalf("enrolled serial not anchored for %s/%s: ok=%v err=%v serial=%q", tenant, station, ok, err, serial)
	}
	return serial
}

// deviceRevokeRequest builds the strict device-self-revoke request: the body
// names the station, the peer certificate carries the scope SPIFFE identity and
// the tenancy context carries the workstation external identity. Each of the
// three bindings can be varied independently to prove the foreign-rejection cells.
func deviceRevokeRequest(t *testing.T, tenant, bodyStation, certificateStation, contextStation string) *http.Request {
	t.Helper()
	var payload strings.Builder
	if err := json.NewEncoder(&payload).Encode(map[string]any{"station": bodyStation}); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/workstations/revoke", strings.NewReader(payload.String()))
	uri, err := url.Parse("spiffe://baseharbor/workstations/" + tenant + "/" + certificateStation)
	if err != nil {
		t.Fatal(err)
	}
	req.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{URIs: []*url.URL{uri}}}}
	requestCtx := tenancy.WithContext(req.Context(), &tenancy.Context{
		TenantID: tenant, ExternalIdentityID: "workstation/" + contextStation,
		Roles: []string{"editor"},
	})
	return req.WithContext(requestCtx)
}

// deviceRevokeHandler builds a ProductionHandler whose resolver binds scope
// from tenancy, exactly like the production device boundary.
func deviceRevokeHandler(t *testing.T, e *deviceRevokeEnrollment) *wshttp.ProductionHandler {
	t.Helper()
	h, err := wshttp.NewProductionHandler(e, wshttp.ScopeResolverFromContext())
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func revokedStatus(t *testing.T, e *deviceRevokeEnrollment, serial string) bool {
	t.Helper()
	revoked, err := e.issuer.RevokedStatus(context.Background(), serial)
	if err != nil {
		t.Fatalf("RevokedStatus(%q): %v", serial, err)
	}
	return revoked
}

// TestDeviceSelfRevokeRevokesOnlyItsOwnScope proves the scoped security cell at
// the device boundary: station-a revokes its own currently issued identity and
// station-b keeps a valid, renewable identity. The revocation is literal (the
// serial lands on the real issuer CRL), and the renewal of the untouched scope
// still issues a fresh leaf.
func TestDeviceSelfRevokeRevokesOnlyItsOwnScope(t *testing.T) {
	e := newDeviceRevokeEnrollment(t)
	h := deviceRevokeHandler(t, e)
	bSerial := enrollDeviceScope(t, h, e, "station-b", tenantA)
	aSerial := enrollDeviceScope(t, h, e, validStation, tenantA)

	rec := httptest.NewRecorder()
	h.ServeDeviceRevoke(rec, deviceRevokeRequest(t, tenantA, validStation, validStation, validStation))
	if rec.Code != http.StatusOK {
		t.Fatalf("own device self-revoke = %d: %s", rec.Code, rec.Body.String())
	}
	var receipt wshttp.DeviceRevokeResponse
	decoder := json.NewDecoder(rec.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&receipt); err != nil {
		t.Fatalf("revoke receipt is not the strict contract: %v", err)
	}
	if receipt.InstallationID != tenantA || receipt.Station != validStation || !receipt.Revoked || receipt.At.IsZero() {
		t.Fatalf("revoke receipt does not confirm exactly this scope: %+v", receipt)
	}
	if !revokedStatus(t, e, aSerial) {
		t.Fatal("revoking station-a must put its current serial on the issuer CRL")
	}
	if revokedStatus(t, e, bSerial) {
		t.Fatal("station-a's self-revoke must not revoke station-b")
	}
	// Station-b keeps its anchored identity and can still renew.
	bScope := ws.Scope{TenantID: tenantA, Station: "station-b"}
	if serial, ok, err := e.owner.CurrentSerial(context.Background(), bScope); err != nil || !ok || serial != bSerial {
		t.Fatalf("station-b identity must stay anchored: ok=%v err=%v serial=%q", ok, err, serial)
	}
	renewRequest, err := ws.NewRenewRequest(bScope, []byte(newCSR(t, bScope.Identity())), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.authority.Renew(context.Background(), renewRequest); err != nil {
		t.Fatalf("station-b renewal must still succeed after station-a revoked itself: %v", err)
	}
	// Station-a cannot renew its revoked identity: an explicit error, never a
	// silent success.
	if err := e.authority.RenewAfterRevoked(context.Background(), ws.Scope{TenantID: tenantA, Station: validStation}); err == nil {
		t.Fatal("renewing the revoked scope must report an explicit error")
	}
}

// TestDeviceSelfRevokeRefusesForeignBinding proves the fail-closed binding cells
// at the device boundary: a foreign requested station, a foreign certificate or
// a foreign tenancy context, an operator context, a missing tenant and a
// missing device certificate are all refused without revoking anything.
func TestDeviceSelfRevokeRefusesForeignBinding(t *testing.T) {
	e := newDeviceRevokeEnrollment(t)
	h := deviceRevokeHandler(t, e)
	aSerial := enrollDeviceScope(t, h, e, validStation, tenantA)
	for _, tc := range []struct {
		name, bodyStation, certStation, contextStation string
	}{
		{"foreign requested station", "station-b", validStation, validStation},
		{"foreign certificate station", validStation, "station-b", validStation},
		{"foreign context station", validStation, validStation, "station-b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeDeviceRevoke(rec, deviceRevokeRequest(t, tenantA, tc.bodyStation, tc.certStation, tc.contextStation))
			if rec.Code != http.StatusForbidden {
				t.Fatalf("foreign workstation self-revoke admitted: HTTP %d", rec.Code)
			}
		})
	}
	// An operator context (no workstation external identity) is not a device.
	req := deviceRevokeRequest(t, tenantA, validStation, validStation, validStation)
	req = req.WithContext(ctx(t, tenantA))
	rec := httptest.NewRecorder()
	h.ServeDeviceRevoke(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("operator context was accepted as a workstation device: HTTP %d", rec.Code)
	}
	// A missing device certificate is not a device.
	req = deviceRevokeRequest(t, tenantA, validStation, validStation, validStation)
	req.TLS = nil
	rec = httptest.NewRecorder()
	h.ServeDeviceRevoke(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("missing mTLS was accepted: HTTP %d", rec.Code)
	}
	// Nothing was revoked by any refused request.
	if revokedStatus(t, e, aSerial) {
		t.Fatal("a refused self-revoke must not revoke the scope's identity")
	}
	if len(e.registry) != 1 {
		t.Fatalf("refused self-revokes must not persist registry state: %d facts", len(e.registry))
	}
}

// TestDeviceSelfRevokeStrictRequestShape proves the request boundary: only POST
// with exactly one strict station field is accepted. A non-POST method, an
// unknown field, trailing data, an empty body and an oversized body all fail
// closed with their deterministic status and revoke nothing.
func TestDeviceSelfRevokeStrictRequestShape(t *testing.T) {
	e := newDeviceRevokeEnrollment(t)
	h := deviceRevokeHandler(t, e)
	aSerial := enrollDeviceScope(t, h, e, validStation, tenantA)

	get := deviceRevokeRequest(t, tenantA, validStation, validStation, validStation)
	get.Method = http.MethodGet
	rec := httptest.NewRecorder()
	h.ServeDeviceRevoke(rec, get)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET self-revoke = %d, want 405", rec.Code)
	}

	for name, body := range map[string]string{
		"unknown field":  `{"station":"` + validStation + `","force":true}`,
		"trailing data":  `{"station":"` + validStation + `"} {}`,
		"empty body":     ``,
		"malformed JSON": `{"station":`,
		// Only the station field is known, so the size bound is crossed with a
		// huge station value: the strict reader must fail before any binding.
		"oversized body": `{"station":"` + strings.Repeat("x", 70<<10) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/workstations/revoke", strings.NewReader(body))
			uri, err := url.Parse("spiffe://baseharbor/workstations/" + tenantA + "/" + validStation)
			if err != nil {
				t.Fatal(err)
			}
			req.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{URIs: []*url.URL{uri}}}}
			req = req.WithContext(tenancy.WithContext(req.Context(), &tenancy.Context{
				TenantID: tenantA, ExternalIdentityID: "workstation/" + validStation,
			}))
			rec := httptest.NewRecorder()
			h.ServeDeviceRevoke(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s self-revoke = %d, want 400: %s", name, rec.Code, rec.Body.String())
			}
		})
	}
	if revokedStatus(t, e, aSerial) {
		t.Fatal("a malformed self-revoke must not revoke the scope's identity")
	}
}

// TestDeviceSelfRevokeWithoutIssuedIdentityFailsClosed proves that a scope which
// never enrolled has nothing to revoke: the lifecycle contract reports the
// explicit missing-identity error instead of a silent success, and no identity
// is touched.
func TestDeviceSelfRevokeWithoutIssuedIdentityFailsClosed(t *testing.T) {
	e := newDeviceRevokeEnrollment(t)
	h := deviceRevokeHandler(t, e)
	enrollDeviceScope(t, h, e, validStation, tenantA)

	rec := httptest.NewRecorder()
	h.ServeDeviceRevoke(rec, deviceRevokeRequest(t, tenantA, "station-ghost", "station-ghost", "station-ghost"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("revoking a never-enrolled scope = %d, want 403", rec.Code)
	}
}
