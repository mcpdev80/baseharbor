package workstationenrollmenthttp

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	workstationlifecycle "github.com/mcpdev80/baseharbor/contracts/workstationlifecycle/v1"
	"github.com/mcpdev80/baseharbor/internal/tenancy"
	ws "github.com/mcpdev80/baseharbor/internal/workstationenrollment"
)

// DeviceRevokeResponse is the strict device-self-revocation receipt. The
// workstation confirms which installation and station lost their issued
// identity; no key material, serial or trust material is returned.
type DeviceRevokeResponse struct {
	InstallationID string    `json:"installation_id"`
	Station        string    `json:"station"`
	Revoked        bool      `json:"revoked"`
	At             time.Time `json:"at"`
}

// ServeDeviceRevoke handles POST /api/v1/workstations/revoke for an already
// enrolled device: it is the device half of the bounded lifecycle. The binding
// is exactly the device renewal's: the installation tenant comes from the
// authenticated device tenancy context, the station label from that same
// context, and the presented leaf must carry precisely that scope's SPIFFE
// identity. The portable device-lifecycle contract then revokes only this
// scope's currently issued serial, so one workstation can never revoke another
// workstation's access, a foreign station, or an operator-selected scope.
//
// A foreign station, a foreign certificate, an operator context, a missing
// device identity or a malformed body fails closed without touching any
// identity. Repeated revocation of a scope with no current identity is the
// explicit lifecycle error, never a silent success.
func (h *ProductionHandler) ServeDeviceRevoke(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, ErrBadRequest)
		return
	}
	tenant, ok := tenancy.FromContext(r.Context())
	if !ok || tenant.TenantID == "" || !strings.HasPrefix(tenant.ExternalIdentityID, "workstation/") ||
		r.TLS == nil || len(r.TLS.PeerCertificates) == 0 || h == nil || h.Enrollment == nil {
		writeError(w, http.StatusForbidden, ws.ErrDenied)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var req RevokeRequest
	if err := decoder.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, ErrBadRequest)
		return
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, ErrBadRequest)
		return
	}
	station := strings.TrimPrefix(tenant.ExternalIdentityID, "workstation/")
	scope := ws.Scope{TenantID: tenant.TenantID, Station: station}
	if req.Station != station || scope.Validate() != nil ||
		len(r.TLS.PeerCertificates[0].URIs) != 1 ||
		r.TLS.PeerCertificates[0].URIs[0] == nil ||
		r.TLS.PeerCertificates[0].URIs[0].String() != scope.Identity() {
		writeError(w, http.StatusForbidden, ws.ErrDenied)
		return
	}
	record := workstationlifecycle.Record{
		Kind:           workstationlifecycle.RecordKindWorkstationLifecycle,
		Version:        workstationlifecycle.Version,
		InstallationID: scope.TenantID,
		Recipient:      scope.Identity(),
		Scope:          scope.Station,
	}
	if err := workstationlifecycle.RevokeDevice(r.Context(), &authorityLifecycle{h.Enrollment}, record); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}
	writeJSON(w, http.StatusOK, DeviceRevokeResponse{
		InstallationID: scope.TenantID,
		Station:        scope.Station,
		Revoked:        true,
		At:             time.Now().UTC(),
	})
}
