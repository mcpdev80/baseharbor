package main

import (
	"encoding/json"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/devgateway"
)

func TestHumanOpenUsesOwnedDevelopmentGateway(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	port := server.Listener.Addr().(*net.TCPAddr).Port
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	target := deployment.ResolvedTarget{Name: "open-test"}
	files, err := devgateway.FilesFor(target.Name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(files.CA), 0o700); err != nil {
		t.Fatal(err)
	}
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(files.CA, ca, 0o600); err != nil {
		t.Fatal(err)
	}

	const host = "example.com"
	const owner = "app/demo/dev"
	rootRoute := devgateway.Route{Owner: owner, Key: owner + "/exposure/http", Host: host}
	resolved := resolvedApplication{
		Target:              target,
		FromRepository:      true,
		DeploymentStateRoot: t.TempDir(),
		Manifest: application.Manifest{
			Name: "demo", Environment: "dev",
			Exposures: []application.HTTPExposureRequirement{{Name: "http"}},
		},
	}
	if err := writeRepositoryInitStateToStateRoot(resolved.stateRoot(), repositoryInitState{Hostname: host, TLSMode: "local"}); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name  string
		port  int
		route devgateway.Route
		trust bool
		want  string
	}{
		{name: "serving owned port", port: port, route: rootRoute, trust: true, want: "https://" + net.JoinHostPort(host, strconv.Itoa(port)) + "/"},
		{name: "port missing", route: rootRoute, trust: true},
		{name: "foreign route", port: port, route: devgateway.Route{Owner: "app/other/dev", Key: "app/other/dev/exposure/http", Host: host}, trust: true},
		{name: "path-only route", port: port, route: devgateway.Route{Owner: owner, Key: owner + "/runtime-docs", Host: host, PathPrefix: "/swagger"}, trust: true},
		{name: "gateway TLS unavailable", port: port, route: rootRoute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := struct {
				Version int                `json:"version"`
				Port    int                `json:"host_port"`
				Routes  []devgateway.Route `json:"routes"`
			}{Version: 1, Port: tc.port, Routes: []devgateway.Route{tc.route}}
			data, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(files.State, data, 0o600); err != nil {
				t.Fatal(err)
			}
			if !tc.trust {
				if err := os.Remove(files.CA); err != nil {
					t.Fatal(err)
				}
			}
			got, err := verifiedApplicationOpenURL(t.Context(), resolved)
			if got != tc.want || (err == nil) != (tc.want != "") {
				t.Fatalf("app open endpoint = %q, err = %v, want %q", got, err, tc.want)
			}
		})
	}
}
