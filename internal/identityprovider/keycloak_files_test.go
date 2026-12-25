package identityprovider

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	"go.yaml.in/yaml/v3"
)

func TestKeycloakComposeInheritsManagementHTTPS(t *testing.T) {
	app := application.WithHA(application.New("demo", "dev", false, false, false), true)
	files := KeycloakFiles{
		Project:         "baseharbor-demo",
		ConsumerNetwork: "baseharbor-demo-identity",
		InternalNetwork: "baseharbor-demo-identity-internal",
	}

	got := keycloakCompose(app, files)

	if strings.Contains(got, "KC_HTTP_MANAGEMENT_SCHEME: https") {
		t.Fatalf("Keycloak compose contains invalid management scheme override:\n%s", got)
	}
	if !strings.Contains(got, "KC_HOSTNAME: ${BASEHARBOR_KEYCLOAK_CANONICAL_URL}") {
		t.Fatalf("Keycloak compose lost canonical hostname configuration:\n%s", got)
	}
	if strings.Contains(got, "KC_HOSTNAME_ADMIN:") {
		t.Fatalf("Keycloak compose must not force a separate admin hostname; the admin surface may redirect to the canonical public identity authority:\n%s", got)
	}
	if !strings.Contains(got, "--https-port=8443") {
		t.Fatalf("Keycloak compose missing native HTTPS port:\n%s", got)
	}
	if !strings.Contains(got, "keycloak-db-init:") || !strings.Contains(got, "condition: service_completed_successfully") {
		t.Fatalf("Keycloak compose must wait for the verified HA database bootstrap:\n%s", got)
	}
	if !strings.Contains(got, "keycloak-db-member-1") || !strings.Contains(got, "keycloak-db-member-2") || !strings.Contains(got, "keycloak-db-member-3") {
		t.Fatalf("Keycloak compose must include the three Patroni database members:\n%s", got)
	}
	if !strings.Contains(got, "until psql -h keycloak-db -p 5432 -U postgres -d postgres -v ON_ERROR_STOP=1 -c 'SELECT 1' >/dev/null;") {
		t.Fatalf("Keycloak compose missing authenticated PostgreSQL TLS readiness probe:\n%s", got)
	}
	if !strings.Contains(got, "/dev/tcp/127.0.0.1/8443") {
		t.Fatalf("Keycloak compose missing native HTTPS listener health probe:\n%s", got)
	}
	for _, want := range []string{
		"PGROOT: /home/postgres/pgdata/pgroot",
		"PGDATA: /home/postgres/pgdata/pgroot/data",
		"keycloak-db-data-1:/home/postgres/pgdata/pgroot",
		"./db-ha/runtime/server-key.pem:/run/baseharbor/db-tls-source/server-key.pem:ro",
		"cp /run/baseharbor/db-tls-source/server-key.pem /run/baseharbor/etcd-runtime/server-key.pem",
		"chmod 0600 /run/baseharbor/etcd-runtime/client-key.pem /run/baseharbor/etcd-runtime/server-key.pem",
		"-v app_user=\"$$BASEHARBOR_KEYCLOAK_DB_USER\"",
		"attempts=$$((attempts+1))",
		"if [ \"$$attempts\" -ge 90 ]",
		"exists=$$(printf",
		"if [ \"$$exists\" != \"1\" ]",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("Keycloak HA compose missing protected TLS/bootstrap expression %q:\n%s", want, got)
		}
	}
	for _, forbidden := range []string{
		"-v app_user=\"$BASEHARBOR_KEYCLOAK_DB_USER\"",
		"attempts=$((attempts+1))",
		"if [ \"$attempts\" -ge 90 ]",
		"exists=$(psql",
		"if [ \"$exists\" != \"1\" ]",
	} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("Keycloak HA compose contains unescaped shell interpolation %q:\n%s", forbidden, got)
		}
	}
}

func TestKeycloakManagementNetworkIsPrivate(t *testing.T) {
	app := application.WithHA(application.New("demo", "dev", false, false, false), true)
	graph := keycloakCompose(app, KeycloakFiles{
		Project: "owned", ConsumerNetwork: "owned-consumer", InternalNetwork: "owned-internal",
	})
	var doc struct {
		Services map[string]struct {
			Networks map[string]struct{ Aliases []string }
			Ports    []string
		}
		Networks map[string]struct {
			Name     string
			Internal bool
		}
	}
	if err := yaml.Unmarshal([]byte(graph), &doc); err != nil {
		t.Fatal(err)
	}
	if network := doc.Networks["identity-metrics"]; !network.Internal || network.Name != "owned-consumer-metrics" {
		t.Fatalf("unexpected management network: %#v", network)
	}
	for _, name := range []string{"keycloak-1", "keycloak-2", "keycloak-3"} {
		member := doc.Services[name]
		aliases := member.Networks["identity-metrics"].Aliases
		if len(aliases) != 1 || aliases[0] != "bh-dev-owned-identity-metrics" || len(member.Ports) != 0 {
			t.Fatalf("Keycloak member %s does not provide the private management route", name)
		}
	}
	if _, ok := doc.Services["keycloak-access"].Networks["identity-metrics"]; ok {
		t.Fatal("public identity gateway joins the private management network")
	}
}

func TestKeycloakHAPostgresHAProxyUsesRuntimeDNS(t *testing.T) {
	dir := t.TempDir()
	if err := ensureKeycloakPostgresHA(dir); err != nil {
		t.Fatal(err)
	}
	config, err := os.ReadFile(filepath.Join(dir, "db-ha", "haproxy.cfg"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(config)
	for _, required := range []string{"resolvers container_dns", "parse-resolv-conf", "resolvers container_dns resolve-prefer ipv4 init-addr last,none"} {
		if !strings.Contains(got, required) {
			t.Fatalf("HAProxy must refresh DNS after runtime recovery: missing %q", required)
		}
	}
}

func TestKeycloakPostgresHAClusterRequiresOnePrimaryAndTwoReadyReplicas(t *testing.T) {
	tests := []struct {
		name  string
		roles []string
		want  bool
	}{
		{name: "healthy cluster", roles: []string{"replica", "primary", "replica"}, want: true},
		{name: "primary not recovered", roles: []string{"primary", "unknown", "replica"}},
		{name: "two primaries", roles: []string{"primary", "primary", "replica"}},
		{name: "missing member", roles: []string{"primary", "replica"}},
		{name: "unknown role", roles: []string{"primary", "replica", "starting"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := keycloakPostgresHAClusterRolesReady(tt.roles); got != tt.want {
				t.Fatalf("cluster roles %v ready = %t, want %t", tt.roles, got, tt.want)
			}
		})
	}
}

func TestKeycloakSingleComposeHasNoHAResources(t *testing.T) {
	app := application.New("demo", "prod", false, false, false)
	files := KeycloakFiles{Project: "test", ConsumerNetwork: "test-identity", InternalNetwork: "test-identity-internal"}
	got := keycloakCompose(app, files)
	for _, want := range []string{"  keycloak-1:", "  keycloak-db:", "  keycloak-db-init:", "  keycloak-db-data:"} {
		if !strings.Contains(got, want) {
			t.Errorf("single mode missing %q", want)
		}
	}
	for _, unwanted := range []string{"  keycloak-2:", "  keycloak-3:", "keycloak-db-member-1:", "keycloak-db-etcd-1:", "keycloak-db-tls-init:", "install -o"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("non-HA contains %q", unwanted)
		}
	}
	// The shared HTTP gateway renderer (HTTPGatewayComposeService) now emits
	// user: "65534:65534" for nonroot execution (card 0429-066). Accept that
	// specific nonroot user but reject root or arbitrary user configurations.
	if strings.Contains(got, "user: \"0\"") || strings.Contains(got, "user: \"0:0\"") || strings.Contains(got, "user: \"root\"") {
		t.Error("non-HA contains root user configuration")
	}
	if strings.Contains(got, "user:") && !strings.Contains(got, "user: \"65534:65534\"") {
		t.Error("non-HA contains unexpected user configuration (only 65534:65534 is allowed)")
	}
	if strings.Count(got, "  keycloak-1:") != 1 {
		t.Error("single mode has duplicate member")
	}
}

func TestKeycloakTopologyComposeYAMLValid(t *testing.T) {
	for _, ha := range []bool{false, true} {
		app := application.WithHA(application.New("demo", "prod", false, false, false), ha)
		files := KeycloakFiles{Project: "owned", ConsumerNetwork: "owned-consumer", InternalNetwork: "owned-internal"}
		var document struct {
			Services map[string]yaml.Node `yaml:"services"`
			Volumes  map[string]yaml.Node `yaml:"volumes"`
		}
		if err := yaml.Unmarshal([]byte(keycloakCompose(app, files)), &document); err != nil {
			t.Fatalf("HA=%v invalid compose: %v", ha, err)
		}
		count := 1
		if ha {
			count = 3
		}
		for n := 1; n <= 3; n++ {
			name := fmt.Sprintf("keycloak-%d", n)
			_, ok := document.Services[name]
			if ok != (n <= count) {
				t.Errorf("HA=%v service %s present=%v", ha, name, ok)
			}
		}
		_, etcd := document.Services["keycloak-db-etcd-1"]
		_, single := document.Volumes["keycloak-db-data"]
		if etcd != ha || single == ha {
			t.Errorf("HA=%v unexpected SQL realization etcd=%v singleVolume=%v", ha, etcd, single)
		}
	}
}

func TestKeycloakSingleGatewayOmitsAbsentHAMembers(t *testing.T) {
	app := application.New("demo", "prod", false, false, false)
	files := KeycloakFiles{Project: "owned", ConsumerNetwork: "owned-consumer", InternalNetwork: "owned-internal"}
	single := keycloakCompose(app, files)
	if strings.Contains(single, "https://keycloak-2:8443") || strings.Contains(single, "https://keycloak-3:8443") {
		t.Fatal("single Keycloak gateway references nonexistent HA peers")
	}
	ha := keycloakCompose(application.WithHA(app, true), files)
	for _, peer := range []string{"  keycloak-2:", "  keycloak-3:"} {
		if !strings.Contains(ha, peer) {
			t.Fatalf("HA gateway missing %s", peer)
		}
	}
}

func TestKeycloakNativeTLSReloadMeetsProviderMinimum(t *testing.T) {
	for _, ha := range []bool{false, true} {
		app := application.New("reload-contract", "prod", false, false, false)
		app.HA = ha
		source := keycloakCompose(app, KeycloakFiles{Project: "owned", ConsumerNetwork: "owned-consumer", InternalNetwork: "owned-internal"})
		var doc struct {
			Services map[string]struct {
				Command []string `yaml:"command"`
			} `yaml:"services"`
		}
		if err := yaml.Unmarshal([]byte(source), &doc); err != nil {
			t.Fatal(err)
		}
		for service, entry := range doc.Services {
			if service != "keycloak-1" && service != "keycloak-2" && service != "keycloak-3" {
				continue
			}
			found := false
			for _, arg := range entry.Command {
				if value, ok := strings.CutPrefix(arg, "--https-certificates-reload-period="); ok {
					interval, err := time.ParseDuration(value)
					if err != nil || interval <= 30*time.Second {
						t.Fatalf("%s cannot start with TLS reload %q: %v", service, value, err)
					}
					found = true
				}
			}
			if !found {
				t.Fatalf("%s missing native certificate reload contract", service)
			}
		}
	}
}

func TestKeycloakNativeTLSProjectionRepairsRuntimePermissions(t *testing.T) {
	root := t.TempDir()
	runtime := filepath.Join(root, "runtime")
	if err := os.Mkdir(runtime, 0o700); err != nil {
		t.Fatal(err)
	}
	names := []string{"ca.pem", "server.pem", "server-key.pem"}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(root, name), []byte("protected source "+name), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(runtime, name), []byte("stale projection"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	material := serviceaccess.TLSMaterial{
		CA: filepath.Join(root, names[0]), ServerCertificate: filepath.Join(root, names[1]),
		ServerKey: filepath.Join(root, names[2]),
	}
	if _, err := projectKeycloakTLSMaterial(runtime, material); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		projected, err := os.Stat(filepath.Join(runtime, name))
		if err != nil || projected.Mode().Perm() != 0o644 {
			t.Fatalf("runtime projection %s: %v, %v", name, projected, err)
		}
		source, err := os.Stat(filepath.Join(root, name))
		if err != nil || source.Mode().Perm() != 0o600 {
			t.Fatalf("protected source %s: %v, %v", name, source, err)
		}
		data, err := os.ReadFile(filepath.Join(runtime, name))
		if err != nil || string(data) != "protected source "+name {
			t.Fatalf("runtime projection %s has stale material: %v", name, err)
		}
	}
}
