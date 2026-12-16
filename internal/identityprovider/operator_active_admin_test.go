package identityprovider

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
)

func TestFinalizeManagedOperatorUsesExistingTrust(t *testing.T) {
	const realmPath = "/admin/realms/bh-operators-dev"
	ctx := context.Background()
	root := t.TempDir()
	app := application.Manifest{
		Version: application.CurrentVersion, Name: "operator-access", Environment: "dev",
		Services: application.Services{Identity: true},
	}
	files, err := EnsureKeycloakFilesAt(ctx, app, newCoreSQLTestIssuer(t, root, false), root, "local")
	if err != nil {
		t.Fatal(err)
	}
	cert, err := tls.LoadX509KeyPair(files.AdminAccess.Material.ServerCertificate, files.AdminAccess.Material.ServerKey)
	if err != nil {
		t.Fatal(err)
	}
	for _, owner := range []string{"local", "foreign"} {
		t.Run(owner, func(t *testing.T) {
			var registrationUpdates atomic.Int32
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/realms/master/.well-known/openid-configuration":
					w.Write([]byte(`{}`))
				case r.URL.Path == "/realms/master/protocol/openid-connect/token":
					w.Write([]byte(`{"access_token":"test-token"}`))
				case r.URL.Path == realmPath && r.Method == http.MethodGet && r.Header.Get("Authorization") == "Bearer test-token":
					json.NewEncoder(w).Encode(keycloakRealm{RegistrationAllowed: true, Attributes: map[string]string{
						"baseharbor.owner": "baseharbor", "baseharbor.scope": "operator",
						"baseharbor.target": owner, "baseharbor.environment": "dev",
					}})
				case r.URL.Path == realmPath && r.Method == http.MethodPut && r.Header.Get("Authorization") == "Bearer test-token":
					var realm keycloakRealm
					if err := json.NewDecoder(r.Body).Decode(&realm); err != nil || realm.RegistrationAllowed {
						t.Error("realm update must close registration")
					}
					registrationUpdates.Add(1)
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected Keycloak request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
			server.StartTLS()
			defer server.Close()
			port := server.Listener.Addr().(*net.TCPAddr).Port
			values, err := readProtectedEnv(files.Env)
			if err != nil {
				t.Fatal(err)
			}
			values["BASEHARBOR_KEYCLOAK_PUBLIC_PORT"] = strconv.Itoa(port)
			if err := writeProtectedEnv(files.Env, values); err != nil {
				t.Fatal(err)
			}

			// Finalization only gets the protected Keycloak state. No issuer is available.
			err = FinalizeManagedOperatorOIDC(ctx, root, "local", "dev")
			if owner == "local" {
				if err != nil || registrationUpdates.Load() != 1 {
					t.Fatalf("owned realm registration was not closed: %v", err)
				}
			} else if err == nil || registrationUpdates.Load() != 0 {
				t.Fatalf("foreign realm must fail verification without mutation: %v", err)
			}
		})
	}
}

func TestOperatorBootstrapUsesRotatedAdmin(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/realms/master/.well-known/openid-configuration" {
			w.Write([]byte(`{}`))
			return
		}
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		if r.Form.Get("username") != "rotated-admin" || r.Form.Get("password") != "rotated-password" {
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		w.Write([]byte(`{"access_token":"test-token"}`))
	}))
	defer server.Close()
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	files := KeycloakFiles{Dir: dir, Env: filepath.Join(dir, "runtime.env"), AdminURL: server.URL}
	files.AdminAccess.Material = serviceaccess.TLSMaterial{CA: ca}
	if err := writeProtectedEnv(files.Env, map[string]string{"BASEHARBOR_KEYCLOAK_ADMIN_USER": "retired-admin", "BASEHARBOR_KEYCLOAK_ADMIN_PASSWORD": "retired-password"}); err != nil {
		t.Fatal(err)
	}
	if err := replaceKeycloakAdminState(dir, "rotated-admin", "rotated-password"); err != nil {
		t.Fatal(err)
	}
	admin, err := operatorKeycloakAdmin(context.Background(), files)
	if err != nil {
		t.Fatal(err)
	}
	if admin.user != "rotated-admin" || admin.token != "test-token" {
		t.Fatal("bootstrap did not use active admin")
	}
}
