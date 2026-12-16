package identityprovider

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestKeycloakClientPolicyReadsBackAfterInternalServerError(t *testing.T) {
	const profile = "baseharbor"
	desired := map[string]any{"name": profile, "description": "managed"}
	ownership := map[string]string{"baseharbor.application": "test"}
	for _, tt := range []struct {
		name        string
		applied     bool
		replaced    bool
		firstStatus int
		retryStatus int
		realmReads  int
		policyReads int
		writes      int
		wantError   bool
	}{
		{name: "not-applied", firstStatus: 500, retryStatus: 204, realmReads: 2, policyReads: 2, writes: 2},
		{name: "already-applied", applied: true, firstStatus: 500, realmReads: 2, policyReads: 2, writes: 1},
		{name: "replacement-realm", replaced: true, firstStatus: 500, realmReads: 2, policyReads: 1, writes: 1, wantError: true},
		{name: "access-denied", firstStatus: 403, realmReads: 1, policyReads: 1, writes: 1, wantError: true},
		{name: "persistent-failure", firstStatus: 500, retryStatus: 500, realmReads: 2, policyReads: 2, writes: 2, wantError: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var mutex sync.Mutex
			reads, writes, realmReads := 0, 0, 0
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mutex.Lock()
				defer mutex.Unlock()
				if r.Method == http.MethodGet && r.URL.Path == "/admin/realms/owned" {
					realmReads++
					current := keycloakRealm{Realm: "owned", Enabled: true, Attributes: ownership}
					if tt.replaced && realmReads > 1 {
						current.Attributes = map[string]string{"baseharbor.application": "unrelated"}
					}
					json.NewEncoder(w).Encode(current)
					return
				}
				if r.URL.Path != "/admin/realms/owned/client-policies/profiles" {
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				switch r.Method {
				case http.MethodGet:
					reads++
					existing := []map[string]any{{"name": "other", "description": "original"}}
					if reads > 1 {
						existing[0]["description"] = "concurrent update"
						if tt.applied {
							existing = append(existing, desired)
						}
					}
					json.NewEncoder(w).Encode(map[string]any{"profiles": existing})
				case http.MethodPut:
					writes++
					var body struct{ Profiles []map[string]any }
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Profiles) != 2 {
						t.Error("expected the managed profile and the existing profile")
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if writes == 1 {
						w.WriteHeader(tt.firstStatus)
						return
					}
					if body.Profiles[0]["description"] != "concurrent update" || body.Profiles[1]["description"] != "managed" {
						t.Error("retry overwrote a profile from the latest read")
					}
					w.WriteHeader(tt.retryStatus)
				default:
					t.Errorf("unexpected request method %s", r.Method)
				}
			}))
			defer server.Close()
			admin := keycloakAdmin{endpoint: server.URL, client: server.Client()}
			if err := admin.upsertClientPolicyObject(t.Context(), "owned", ownership, "profiles", profile, desired); (err != nil) != tt.wantError {
				t.Fatalf("unexpected result: %v", err)
			}
			mutex.Lock()
			defer mutex.Unlock()
			if realmReads != tt.realmReads || reads != tt.policyReads || writes != tt.writes {
				t.Fatalf("realm reads = %d, policy reads = %d, writes = %d; want %d, %d and %d",
					realmReads, reads, writes, tt.realmReads, tt.policyReads, tt.writes)
			}
		})
	}
}
