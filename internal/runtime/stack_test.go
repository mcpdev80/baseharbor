package runtime

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

func TestEnsureFilesCreatesProtectedRuntimeState(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "runtime")
	files, err := EnsureFiles(dir)
	if err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{files.Compose, files.Env} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s permissions = %o, want 600", path, info.Mode().Perm())
		}
	}

	env, err := os.ReadFile(files.Env)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(env), "BASEHARBOR_POSTGRES_PASSWORD=") {
		t.Fatal("runtime environment does not contain postgres password")
	}
	if strings.Contains(string(env), "BASEHARBOR_POSTGRES_PASSWORD=postgres\n") {
		t.Fatal("runtime environment uses an insecure default password")
	}
}

func TestEnsureFilesPreservesExistingSecret(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "runtime")
	files, err := EnsureFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(files.Env)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := EnsureFiles(dir); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(files.Env)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("existing runtime environment was overwritten")
	}
}

func TestEnsureFilesPreparesPostgreSQLBackedOpenBao27(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "runtime")
	files, err := EnsureFilesWithPorts(dir, Ports{Postgres: 15432, OpenBao: 18200})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(files.Env)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OpenBaoDBPassword == "" || cfg.OpenBaoDBPassword == cfg.PostgresPassword {
		t.Fatal("OpenBao storage must use a dedicated PostgreSQL credential")
	}
	config, err := os.ReadFile(filepath.Join(dir, "providers", "openbao", "runtime", "openbao.hcl"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(config)
	for _, want := range []string{
		`storage "postgresql"`,
		"sslmode=verify-ca",
		"tls_auto_reload          = true",
		"X25519MLKEM768",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("OpenBao 2.7 runtime config missing %q:\n%s", want, text)
		}
	}
	for _, forbidden := range []string{`storage "file"`, `storage "raft"`} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("OpenBao runtime contains obsolete storage backend %q", forbidden)
		}
	}
	for _, path := range []string{
		filepath.Join(dir, "providers", "postgresql", "runtime", "openbao-init.sh"),
		filepath.Join(dir, "providers", "postgresql", "runtime", "ca.pem"),
		filepath.Join(dir, "providers", "openbao", "runtime", "ca.pem"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("OpenBao bootstrap prerequisite %s: %v", path, err)
		}
	}
	initScript, err := os.ReadFile(filepath.Join(dir, "providers", "postgresql", "runtime", "openbao-init.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`PGPASSWORD="$BASEHARBOR_POSTGRES_PASSWORD" PGSSLMODE=verify-ca PGSSLROOTCERT=/run/baseharbor/postgres-ca/ca.pem psql`,
		`--username "$BASEHARBOR_POSTGRES_USER" --dbname "$BASEHARBOR_POSTGRES_DB"`,
		`PGPASSWORD="$BASEHARBOR_OPENBAO_DB_PASSWORD" PGSSLMODE=verify-ca PGSSLROOTCERT=/run/baseharbor/postgres-ca/ca.pem psql`,
		`--username "$BASEHARBOR_OPENBAO_DB_USER" --dbname openbao`,
	} {
		if !strings.Contains(string(initScript), want) {
			t.Fatalf("OpenBao PostgreSQL init script missing credential verification %q", want)
		}
	}
	for _, path := range []string{
		filepath.Join(dir, "providers", "postgresql", "runtime", "openbao-init.sh"),
		filepath.Join(dir, "providers", "openbao", "runtime", "openbao.hcl"),
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o044 == 0 {
			t.Fatalf("bind-mounted runtime file %s is not readable by the non-root container", path)
		}
	}
}

func TestEnsureFilesWithPortsWritesSelectedPorts(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "runtime")
	files, err := EnsureFilesWithPorts(dir, Ports{Postgres: 15432, OpenBao: 18200})
	if err != nil {
		t.Fatal(err)
	}
	env, err := os.ReadFile(files.Env)
	if err != nil {
		t.Fatal(err)
	}
	text := string(env)
	if !strings.Contains(text, "BASEHARBOR_POSTGRES_PORT=15432\n") {
		t.Fatal("selected PostgreSQL port was not persisted")
	}
	if !strings.Contains(text, "BASEHARBOR_OPENBAO_PORT=18200\n") {
		t.Fatal("selected OpenBao port was not persisted")
	}
}

func TestEnsureFilesDoesNotMaterializeServiceAccessBeforeIssuerIsReady(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "runtime")
	files, err := EnsureFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	compose, err := os.ReadFile(files.Compose)
	if err != nil {
		t.Fatal(err)
	}
	text := string(compose)
	for _, forbidden := range []string{"openbao-access:", "postgres-access:"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("bootstrap runtime unexpectedly contains %s before issuer readiness", forbidden)
		}
	}
}

func TestEnsureServiceAccessMaterializesNativeTLSForPostgresAndOpenBao(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "runtime")
	files, err := EnsureFilesForProjectAndResources(dir, "baseharbor", "baseharbor", Ports{Postgres: 15432, OpenBao: 18200}, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := EnsureServiceAccess(context.Background(), serviceissuer.New(t), files); err != nil {
		t.Fatal(err)
	}
	compose, err := os.ReadFile(files.Compose)
	if err != nil {
		t.Fatal(err)
	}
	text := string(compose)
	for _, wanted := range []string{
		"127.0.0.1:${BASEHARBOR_OPENBAO_PORT}:8200",
		"BAO_ADDR: https://127.0.0.1:8200",
		"command: [\"server\", \"-config=/run/baseharbor/openbao/openbao.hcl\"]",
		"./providers/openbao/runtime/server-cert.pem:/run/baseharbor/openbao/server-cert.pem:ro",
		"127.0.0.1:${BASEHARBOR_POSTGRES_PORT}:5432",
		"ghcr.io/zalando/spilo-18:4.1-p2",
		"postgres-member-1",
		"ETCD3_HOSTS: \"'postgres-etcd-1:2379','postgres-etcd-2:2379','postgres-etcd-3:2379'\"",
		"SSL_CERTIFICATE_FILE: /run/baseharbor/tls/server-cert.pem",
		"./providers/postgresql/runtime/server-cert.pem:/run/baseharbor/tls/server-cert.pem:ro",
		"./providers/postgresql/runtime/haproxy.cfg:/usr/local/etc/haproxy/haproxy.cfg:ro",
		"postgres-member-1:\n        condition: service_started",
		"postgres-member-2:\n        condition: service_started",
		"postgres-member-3:\n        condition: service_started",
		"postgres-init:\n    image: docker.io/library/postgres:18-alpine\n    restart: \"no\"\n    depends_on:\n      postgres:\n        condition: service_started",
	} {
		if !strings.Contains(text, wanted) {
			t.Fatalf("reconciled runtime is missing %q", wanted)
		}
	}
	if strings.Contains(text, "postgres-access:") {
		t.Fatal("control-plane PostgreSQL stable endpoint must remain named postgres")
	}
	hba, err := os.ReadFile(filepath.Join(dir, "providers", "postgresql", "runtime", "pg_hba.conf"))
	if err != nil {
		t.Fatal(err)
	}
	for _, wanted := range []string{"hostssl all all 0.0.0.0/0 scram-sha-256", "hostnossl all all 0.0.0.0/0 reject"} {
		if !strings.Contains(string(hba), wanted) {
			t.Fatalf("pg_hba.conf missing %q", wanted)
		}
	}
	config, err := os.ReadFile(filepath.Join(dir, "providers", "openbao", "runtime", "openbao.hcl"))
	if err != nil {
		t.Fatal(err)
	}
	configText := string(config)
	for _, wanted := range []string{
		`storage "postgresql"`,
		"sslmode=verify-ca",
		"tls_auto_reload          = true",
		"X25519MLKEM768",
	} {
		if !strings.Contains(configText, wanted) {
			t.Fatalf("OpenBao 2.7 runtime config missing %q", wanted)
		}
	}
}

func TestEnsureFilesWithPortsRejectsDuplicatePort(t *testing.T) {
	if _, err := EnsureFilesWithPorts(filepath.Join(t.TempDir(), "runtime"), Ports{Postgres: 15432, OpenBao: 15432}); err == nil {
		t.Fatal("expected duplicate host port rejection")
	}
}

func TestDefaultStateDirUsesUserDataDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("BASEHARBOR_STATE_DIR", "")
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	if err := os.Chdir(work); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)

	dir, err := resolveStateDir("")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, ".local", "share", "baseharbor", "runtime")
	if dir != want {
		t.Fatalf("state dir = %q, want %q", dir, want)
	}
}

func TestDefaultStateDirUsesXDGDataHome(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_DATA_HOME", xdg)
	t.Setenv("BASEHARBOR_STATE_DIR", "")
	old, _ := os.Getwd()
	work := t.TempDir()
	if err := os.Chdir(work); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)

	dir, err := resolveStateDir("")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(xdg, "baseharbor", "runtime")
	if dir != want {
		t.Fatalf("state dir = %q, want %q", dir, want)
	}
}

func TestStateDirOverrideWins(t *testing.T) {
	override := filepath.Join(t.TempDir(), "runtime")
	t.Setenv("BASEHARBOR_STATE_DIR", override)
	dir, err := resolveStateDir("")
	if err != nil {
		t.Fatal(err)
	}
	if dir != override {
		t.Fatalf("state dir = %q, want override %q", dir, override)
	}
}

func TestLegacyStateIsReusedWhenGlobalStateIsAbsent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("BASEHARBOR_STATE_DIR", "")
	old, _ := os.Getwd()
	work := t.TempDir()
	if err := os.Chdir(work); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)

	legacy := filepath.Join(work, legacyStateDir)
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, envName), []byte("legacy\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	dir, err := resolveStateDir("")
	if err != nil {
		t.Fatal(err)
	}
	if dir != legacyStateDir {
		t.Fatalf("state dir = %q, want legacy %q", dir, legacyStateDir)
	}
}

func TestEmbeddedComposeUsesOneSharedSpiloDCS(t *testing.T) {
	text := string(composeYAML)
	// Spilo builds Patroni's DCS configuration from ETCD3_ placeholders.
	// PATRONI_ETCD3_ alone leaves the generated client on plaintext HTTP.
	for key, value := range map[string]string{
		"PROTOCOL": "https",
		"CACERT":   "/run/baseharbor/tls-runtime/etcd-ca.pem",
		"CERT":     "/run/baseharbor/tls-runtime/etcd-client.pem",
		"KEY":      "/run/baseharbor/tls-runtime/etcd-client-key.pem",
	} {
		for _, prefix := range []string{"ETCD3_", "PATRONI_ETCD3_"} {
			if got := strings.Count(text, "\n      "+prefix+key+": "+value+"\n"); got != 3 {
				t.Fatalf("Spilo %s%s appears %d times, want 3", prefix, key, got)
			}
		}
	}
	const hosts = `      ETCD3_HOSTS: "'postgres-etcd-1:2379','postgres-etcd-2:2379','postgres-etcd-3:2379'"`
	if got := strings.Count(text, hosts); got != 3 {
		t.Fatalf("Spilo ETCD3_HOSTS appears %d times, want exactly 3", got)
	}
	const scope = "      SCOPE: baseharbor-control-postgres\n"
	if got := strings.Count(text, scope); got != 3 {
		t.Fatalf("SCOPE appears %d times, want exactly 3", got)
	}
	if got := strings.Count(text, "\n      ETCD3_HOSTS:"); got != 3 {
		t.Fatalf("Spilo runtime must configure ETCD3_HOSTS exactly three times, got %d", got)
	}
	const pgroot = "      PGROOT: /home/postgres/pgdata/pgroot\n"
	if got := strings.Count(text, pgroot); got != 3 {
		t.Fatalf("Spilo PGROOT appears %d times, want exactly 3", got)
	}
	if got := strings.Count(text, ":/home/postgres/pgdata/pgroot"); got != 3 {
		t.Fatalf("Spilo persistent PGROOT mount appears %d times, want exactly 3", got)
	}
}

func TestEmbeddedComposeUsesNativeTLSFromFirstStart(t *testing.T) {
	text := string(composeYAML)
	for _, want := range []string{
		"ghcr.io/zalando/spilo-18:4.1-p2",
		"gcr.io/etcd-development/etcd:v3.7.2",
		`"create_replica_methods":["basebackup"]`,
		`"basebackup":{"checkpoint":"fast"}`,
		"SSL_CERTIFICATE_FILE: /run/baseharbor/tls/server-cert.pem",
		"SSL_PRIVATE_KEY_FILE: /run/baseharbor/tls-runtime/server-key.pem",
		"mkdir -p /run/baseharbor/tls-runtime",
		"chmod 0600 /run/baseharbor/tls-runtime/server-key.pem /run/baseharbor/tls-runtime/etcd-client-key.pem",
		"if [ \"$$(id -u)\" = 0 ]; then chown postgres:postgres /run/baseharbor/tls-runtime/server-key.pem /run/baseharbor/tls-runtime/etcd-client-key.pem; fi",
		`until /bin/sh /run/baseharbor/openbao-init.sh; do`,
		`attempts=$$((attempts+1))`,
		`if [ "$${attempts}" -ge 90 ]; then`,
		"BAO_ADDR: https://127.0.0.1:8200",
		"openbao-member-1",
		"command: [\"server\", \"-config=/run/baseharbor/openbao/openbao.hcl\"]",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("embedded runtime missing native-TLS bootstrap %q", want)
		}
	}
	for _, forbidden := range []string{
		"command: [\"server\", \"-dev",
		"openbao server -dev",
		"bao server -dev",
	} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("openbao must not run in dev mode: found %q", forbidden)
		}
	}
}

func TestEmbeddedComposeOrdersOpenBaoGatewayAfterHAMembers(t *testing.T) {
	text := string(composeYAML)
	for _, want := range []string{
		"  openbao:\n",
		"      openbao-member-1:\n        condition: service_started",
		"      openbao-member-2:\n        condition: service_started",
		"      openbao-member-3:\n        condition: service_started",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("embedded OpenBao gateway dependency missing %q", want)
		}
	}
}

func TestRenderComposeForProfileDefaultsSingleAndHAAboveOptIn(t *testing.T) {
	// The shipped DEFAULT renders single control-plane instances without any
	// profile file: one OpenBao member, one PostgreSQL member, no HA members,
	// no etcd, no mandatory cluster quorum.
	single := renderComposeForProfile("baseharbor", false)
	for _, forbidden := range []string{"openbao-member-2", "openbao-member-3", "postgres-member-2", "postgres-member-3", "postgres-etcd", "spilo", "member-2", "member-3"} {
		if strings.Contains(single, forbidden) {
			t.Fatalf("default (ha=false) compose must not contain HA element %q", forbidden)
		}
	}
	for _, required := range []string{"openbao-member-1:", "postgres-member-1:", "docker.io/library/postgres:18-alpine", "docker.io/openbao/openbao:2.7.1"} {
		if !strings.Contains(single, required) {
			t.Fatalf("default (ha=false) compose must contain single element %q", required)
		}
	}

	// HA renders the full ensemble only on explicit opt-in (ha=true).
	ha := renderComposeForProfile("baseharbor", true)
	for _, required := range []string{"openbao-member-1:", "openbao-member-2:", "openbao-member-3:", "postgres-member-1:", "postgres-member-2:", "postgres-member-3:", "postgres-etcd-1:"} {
		if !strings.Contains(ha, required) {
			t.Fatalf("opt-in HA (ha=true) compose must contain %q", required)
		}
	}
}

func TestEmbeddedComposeUsesOpenBaoPostgreSQLStorage(t *testing.T) {
	text := string(composeYAML)
	for _, wanted := range []string{
		"docker.io/openbao/openbao:2.7.1",
		"command: [\"server\", \"-config=/run/baseharbor/openbao/openbao.hcl\"]",
		"BASEHARBOR_OPENBAO_DB_PASSWORD",
		"./providers/postgresql/runtime/openbao-init.sh:/run/baseharbor/openbao-init.sh:ro",
		"./providers/postgresql/runtime/ca.pem:/run/baseharbor/postgres-ca/ca.pem:ro",
	} {
		if !strings.Contains(text, wanted) {
			t.Fatalf("managed OpenBao/PostgreSQL runtime missing %q", wanted)
		}
	}
	for _, forbidden := range []string{"openbao-data:", "/openbao/raft", "/openbao/file"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("obsolete OpenBao storage remains in current runtime: %q", forbidden)
		}
	}
}

func TestDataDirDoesNotSwitchLegacyRuntimeSelection(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("BASEHARBOR_STATE_DIR", "")

	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	if err := os.Chdir(work); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)

	legacy := filepath.Join(work, legacyStateDir)
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, envName), []byte("legacy\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	dataDir, err := DataDir("")
	if err != nil {
		t.Fatal(err)
	}
	if dataDir != ".baseharbor" {
		t.Fatalf("data dir = %q, want .baseharbor", dataDir)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "provider-registry.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	runtimeDir, err := StateDir("")
	if err != nil {
		t.Fatal(err)
	}
	if runtimeDir != legacyStateDir {
		t.Fatalf("runtime dir switched to %q, want legacy %q", runtimeDir, legacyStateDir)
	}

	global, err := globalStateDir()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(global); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("global runtime directory unexpectedly materialized: %v", err)
	}
}

func TestDataDirKeepsExplicitOverrideSelfContained(t *testing.T) {
	override := filepath.Join(t.TempDir(), "baseharbor-runtime")
	t.Setenv("BASEHARBOR_STATE_DIR", override)

	dataDir, err := DataDir("")
	if err != nil {
		t.Fatal(err)
	}
	if dataDir != override {
		t.Fatalf("data dir = %q, want override %q", dataDir, override)
	}
}

func TestEmbeddedComposeRunsControlPlaneServicesUnprivileged(t *testing.T) {
	text := string(composeYAML)
	for _, want := range []string{
		"SKIP_CHOWN: \"1\"",
		"/openbao/config:rw,noexec,nosuid,nodev,mode=1777",
		"read_only: true",
		"cap_drop: [\"ALL\"]",
		"no-new-privileges:true",
		"/var/run/postgresql:rw,noexec,nosuid,nodev",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("embedded runtime compose missing %q:\n%s", want, text)
		}
	}
}

func TestSinglePostgresInitializesFreshVolumesWithEntrypointCapabilities(t *testing.T) {
	text := string(composeSingleYAML)
	start := strings.Index(text, "  postgres-member-1:\n")
	if start < 0 {
		t.Fatal("single-instance PostgreSQL service missing")
	}
	var lines []string
	for i, line := range strings.Split(text[start:], "\n") {
		if i > 0 && strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "    ") {
			break
		}
		lines = append(lines, line)
	}
	block := strings.Join(lines, "\n")
	for _, want := range []string{
		"    cap_drop:\n    - ALL\n    cap_add:\n    - CHOWN\n    - DAC_READ_SEARCH\n    - FOWNER\n    - SETGID\n    - SETUID\n",
		"    security_opt:\n    - no-new-privileges:true",
	} {
		if !strings.Contains(block, want) {
			t.Fatalf("single PostgreSQL service must grant only the entrypoint capabilities %q:\n%s", want, block)
		}
	}
	if strings.Contains(block, "    user:") {
		t.Fatal("single PostgreSQL service must leave effective UID to the image/runtime")
	}
}

func TestEmbeddedComposeUsesStablePatroniMemberIdentitiesAcrossRecreate(t *testing.T) {
	text := string(composeYAML)
	for ordinal := 1; ordinal <= 3; ordinal++ {
		member := fmt.Sprintf("postgres-member-%d", ordinal)
		for _, want := range []string{
			"  " + member + ":\n",
			"    hostname: " + member + "\n",
		} {
			if !strings.Contains(text, want) {
				t.Fatalf("embedded runtime missing stable Patroni identity %q", want)
			}
		}
	}
}

// serviceBlock extracts one top-level service block from the embedded compose
// text. A service block starts at a two-space indented "<name>:" line and ends
// at the next two-space indented key (or end of text).
func serviceBlock(text, name string) (string, bool) {
	start := strings.Index(text, "  "+name+":\n")
	if start < 0 {
		return "", false
	}
	var lines []string
	for i, line := range strings.Split(text[start:], "\n") {
		if i > 0 && strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "    ") {
			break
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n"), true
}

// TestSinglePostgresInitUsesRetainedCanonicalProxyRouteWithTLS is the renderer
// contract for the management PostgreSQL single realization. Card 0430-011
// keeps the canonical single route for postgres-init through the postgres
// HAProxy gateway rather than switching it to a direct postgres-member-1
// endpoint. The gateway is not redundant here: it owns the only published
// loopback SQL bind (127.0.0.1:${BASEHARBOR_POSTGRES_PORT}:5432) that every
// management DSN consumer anchors on, and it fronts the member with health
// checking plus session continuity. Keeping the route also keeps the rendered
// owner shape stable: stop/retirement compare the on-disk document against the
// canonical form rendered from the embedded asset, so a candidate that rendered
// a different route would refuse to stop an already installed single-Core
// instance through the regular plan/consent/apply path.
//
// The contract asserts the retained route, strict TLS verification with the
// bootstrap CA, the loopback-only published bind, and the concrete function of
// the retained gateway. Connection rejections (invalid CA, SAN mismatch, wrong
// password) are proven by real psql executions in the native acceptance
// (TestSinglePostgresNativeTLSSQLAcceptance); TestSinglePostgresRejects* only
// checks certificate/SAN shape statically and is not the rejection proof.
func TestSinglePostgresInitUsesRetainedCanonicalProxyRouteWithTLS(t *testing.T) {
	text := string(composeSingleYAML)

	initBlock, ok := serviceBlock(text, "postgres-init")
	if !ok {
		t.Fatal("postgres-init service missing from single-node compose")
	}

	// The retained canonical route: postgres-init depends on the postgres
	// HAProxy gateway, not directly on a PostgreSQL member.
	if !strings.Contains(initBlock, "depends_on:\n      postgres:\n        condition: service_started") {
		t.Fatal("postgres-init must depend on the canonical postgres/HAProxy route, not a direct member")
	}
	if strings.Contains(initBlock, "depends_on:\n      postgres-member-1:") {
		t.Fatal("postgres-init must not depend directly on postgres-member-1; the canonical proxy route is retained")
	}

	// PGHOST resolves through the stable gateway hostname.
	if !strings.Contains(initBlock, "PGHOST: postgres\n") {
		t.Fatal("postgres-init must use PGHOST: postgres (the canonical proxy route)")
	}
	if strings.Contains(initBlock, "PGHOST: postgres-member-1") {
		t.Fatal("postgres-init must not point PGHOST at a direct member; the proxy route is retained")
	}

	// Strict TLS verification against the bootstrap CA.
	if !strings.Contains(initBlock, "PGSSLMODE: verify-full") {
		t.Fatal("postgres-init must use PGSSLMODE verify-full for strict TLS verification")
	}
	if !strings.Contains(initBlock, "PGSSLROOTCERT: /run/baseharbor/postgres-ca/ca.pem") {
		t.Fatal("postgres-init must bind the bootstrap CA certificate via PGSSLROOTCERT")
	}
	if !strings.Contains(initBlock, "./providers/postgresql/runtime/ca.pem:/run/baseharbor/postgres-ca/ca.pem:ro") {
		t.Fatal("postgres-init must mount the bootstrap CA certificate volume read-only")
	}
	if !strings.Contains(initBlock, "PGCONNECT_TIMEOUT: '1'") {
		t.Fatal("postgres-init must set a bounded connection timeout")
	}
	if !strings.Contains(initBlock, "PGPORT: '5432'") {
		t.Fatal("postgres-init must set the PostgreSQL port")
	}

	// The retained gateway is HAProxy and fronts the single PostgreSQL member.
	// In the single profile there is no second member to fail over to, so the
	// gateway's justified function here is the stable published endpoint plus
	// health-checked member targeting and session continuity; this test asserts
	// the rendered single-profile proxy config for exactly that, and not for
	// multi-member load balancing.
	gatewayBlock, ok := serviceBlock(text, "postgres")
	if !ok {
		t.Fatal("postgres HAProxy gateway service missing from single-node compose")
	}
	if !strings.Contains(gatewayBlock, "docker.io/library/haproxy:") {
		t.Fatal("the postgres gateway must be HAProxy")
	}
	if !strings.Contains(gatewayBlock, "depends_on:\n      postgres-member-1:\n        condition: service_started") {
		t.Fatal("the postgres gateway must front postgres-member-1")
	}
	// Loopback-only published bind: the gateway is reachable only on 127.0.0.1.
	if !strings.Contains(gatewayBlock, "127.0.0.1:${BASEHARBOR_POSTGRES_PORT}:5432") {
		t.Fatal("the postgres gateway must publish only on the 127.0.0.1 loopback bind")
	}

	// Prove the retained gateway's concrete function in the single profile:
	// health-checked targeting of the single member, runtime-dns resolution and
	// session continuity on member demotion, with no plaintext path. This is the
	// justified-proxy evidence Card 0430-011 requires for the retained route.
	proxyDir := t.TempDir()
	if err := writeControlPlanePostgresProxyConfig(proxyDir, false); err != nil {
		t.Fatalf("render single-profile postgres proxy config: %v", err)
	}
	proxyData, err := os.ReadFile(filepath.Join(proxyDir, "haproxy.cfg"))
	if err != nil {
		t.Fatalf("read single-profile postgres proxy config: %v", err)
	}
	proxyConfig := string(proxyData)
	for _, required := range []string{
		"frontend postgres",
		"bind :5432",
		"default_backend primary",
		"server postgres-1 postgres-member-1:5432 check",
		"on-marked-down shutdown-sessions",
		"resolvers runtime-dns",
	} {
		if !strings.Contains(proxyConfig, required) {
			t.Fatalf("single-profile postgres proxy config must retain %q; got:\n%s", required, proxyConfig)
		}
	}
	// Explicit limit: the single profile fronts exactly one member, so it must
	// not claim multi-member backends that do not exist in this realization.
	if strings.Contains(proxyConfig, "postgres-member-2") || strings.Contains(proxyConfig, "postgres-member-3") {
		t.Fatal("single-profile postgres proxy config must not reference members that are not deployed")
	}

	// The bootstrap certificate must cover both the gateway hostname and the
	// member hostname so verify-full succeeds on the retained route and on a
	// direct member read-back. This makes the CA/SAN property of the retained
	// route explicit at the renderer boundary.
	stateDir := t.TempDir()
	if err := ensureBootstrapPostgresTLS(stateDir); err != nil {
		t.Fatal(err)
	}
	certPEM, err := os.ReadFile(filepath.Join(stateDir, "providers", "postgresql", "runtime", "server-cert.pem"))
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(certPEM)
	if block == nil {
		t.Fatal("failed to decode bootstrap server certificate PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	san := map[string]bool{}
	for _, name := range cert.DNSNames {
		san[name] = true
	}
	for _, want := range []string{"postgres", "postgres-member-1"} {
		if !san[want] {
			t.Fatalf("bootstrap server certificate SAN must cover %q for the retained route", want)
		}
	}
	hasLoopback := false
	for _, ip := range cert.IPAddresses {
		if ip.Equal(net.ParseIP("127.0.0.1")) {
			hasLoopback = true
			break
		}
	}
	if !hasLoopback {
		t.Fatal("bootstrap server certificate must cover the 127.0.0.1 loopback bind")
	}
}
