package identityprovider

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestManagedOperatorGroupMapperRequiresOwnedClient(t *testing.T) {
	for _, owned := range []bool{false, true} {
		name := "foreign-client"
		if owned {
			name = "owned-client"
		}
		t.Run(name, func(t *testing.T) {
			created := make(chan keycloakProtocolMapper, 1)
			const realm = "/admin/realms/bh-operators-dev"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET " + realm + "/clients":
					target := "foreign"
					if owned {
						target = "local"
					}
					_ = json.NewEncoder(w).Encode([]keycloakClient{{
						ID: "cli-id", ClientID: "baseharbor-cli-dev",
						Attributes: map[string]string{
							"baseharbor.scope": "operator", "baseharbor.target": target, "baseharbor.environment": "dev",
						},
					}})
				case "GET " + realm + "/clients/cli-id/protocol-mappers/models":
					_, _ = w.Write([]byte("[]"))
				case "POST " + realm + "/clients/cli-id/protocol-mappers/models":
					var mapper keycloakProtocolMapper
					if err := json.NewDecoder(r.Body).Decode(&mapper); err != nil {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					created <- mapper
					w.WriteHeader(http.StatusCreated)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			admin := &keycloakAdmin{endpoint: server.URL, client: server.Client()}
			err := ensureInitialOperatorGroupMapper(t.Context(), admin, realm, "local", "dev")
			if (err == nil) != owned {
				t.Fatalf("owned=%t: %v", owned, err)
			}
			select {
			case mapper := <-created:
				if !owned || mapper.ProtocolMapper != "oidc-group-membership-mapper" || mapper.Config["claim.name"] != "groups" ||
					mapper.Config["id.token.claim"] != "true" || mapper.Config["full.path"] != "false" {
					t.Fatalf("unexpected operator mapper %+v", mapper)
				}
			default:
				if owned {
					t.Fatal("managed operator mapper was not created")
				}
			}
		})
	}
}
