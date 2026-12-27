package podman

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestRenderComposeProjectQuadletsMapsManagedRuntimeSemantics(t *testing.T) {
	root := t.TempDir()
	compose := filepath.Join(root, "compose.yaml")
	env := filepath.Join(root, "runtime.env")
	if err := os.WriteFile(env, []byte("DB_PORT=15432\nDB_PASSWORD=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	data := `services:
  db:
    image: docker.io/library/postgres:18-alpine
    restart: unless-stopped
    user: "postgres"
    hostname: postgres-member-1
    userns_mode: keep-id
    read_only: true
    cap_drop: ["ALL"]
    cap_add: ["NET_BIND_SERVICE"]
    security_opt: ["no-new-privileges:true"]
    dns_opt: ["ndots:1"]
    dns_search: ["."]
    tmpfs:
      - /tmp:rw,noexec,nosuid,nodev
    environment:
      POSTGRES_PASSWORD: ${DB_PASSWORD}
    ports:
      - "127.0.0.1:${DB_PORT}:5432"
    volumes:
      - db-data:/var/lib/postgresql
      - ./config:/etc/example:ro
    networks:
      - internal
    healthcheck:
      test: ["CMD-SHELL", "echo ok"]
      interval: 2s
      timeout: 3s
      retries: 4
      start_period: 1s
  worker:
    image: docker.io/library/alpine:3.22
    entrypoint: ["/bin/sh", "-ec"]
    command: ["sh", "-c", "sleep 60"]
    depends_on:
      - db
    networks:
      - internal
volumes:
  db-data:
networks:
  internal:
    internal: true
`
	if err := os.Mkdir(filepath.Join(root, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(compose, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := RenderComposeProjectQuadlets(compose, env, "baseharbor-demo")
	if err != nil {
		t.Fatal(err)
	}

	for _, file := range []string{
		"baseharbor-demo-db.container",
		"baseharbor-demo-worker.container",
		"baseharbor-demo-db-data.volume",
		"baseharbor-demo-internal.network",
		"baseharbor-demo-db.env",
	} {
		if _, ok := got.Files[file]; !ok {
			t.Fatalf("missing generated file %s", file)
		}
	}

	db := got.Files["baseharbor-demo-db.container"]
	if !strings.Contains(db, "ContainerName=baseharbor-demo-db\n") || got.Containers["db"] != "baseharbor-demo-db" {
		t.Fatalf("default container identity changed:\n%s", db)
	}
	for _, want := range []string{
		"Image=docker.io/library/postgres:18-alpine",
		"User=postgres",
		"HostName=postgres-member-1",
		"UserNS=keep-id",
		"ReadOnly=true",
		"DropCapability=all",
		"AddCapability=NET_BIND_SERVICE",
		"NoNewPrivileges=true",
		"DNSOption=ndots:1",
		"DNSSearch=.",
		"Tmpfs=/tmp:rw,noexec,nosuid,nodev",
		"PublishPort=127.0.0.1:15432:5432",
		"Volume=baseharbor-demo-db-data.volume:/var/lib/postgresql",
		"Network=baseharbor-demo-internal.network:alias=db",
		"Requires=baseharbor-demo-internal-network.service",
		"After=baseharbor-demo-internal-network.service",
		"HealthInterval=2s",
		"HealthTimeout=3s",
		"HealthRetries=4",
		"HealthStartPeriod=1s",
	} {
		if !strings.Contains(db, want) {
			t.Fatalf("db Quadlet missing %q:\n%s", want, db)
		}
	}
	if !strings.Contains(db, "Notify=healthy") {
		t.Fatalf("healthchecked provider dependency must delay systemd readiness until healthy:\n%s", db)
	}
	if !strings.Contains(got.Files["baseharbor-demo-internal.network"], "Internal=true") {
		t.Fatalf("internal network lost semantics:\n%s", got.Files["baseharbor-demo-internal.network"])
	}
	for name, content := range map[string]string{
		"network": got.Files["baseharbor-demo-internal.network"],
		"volume":  got.Files["baseharbor-demo-db-data.volume"],
	} {
		for _, want := range []string{
			"Label=com.docker.compose.project=baseharbor-demo",
			"Label=io.podman.compose.project=baseharbor-demo",
		} {
			if !strings.Contains(content, want) {
				t.Fatalf("%s Quadlet missing project ownership label %q:\n%s", name, want, content)
			}
		}
	}
	worker := got.Files["baseharbor-demo-worker.container"]
	if strings.Contains(worker, "Requires=baseharbor-demo-db.service") {
		t.Fatalf("Compose depends_on must not create stop propagation between services:\n%s", worker)
	}
	for _, want := range []string{
		"Wants=baseharbor-demo-db.service",
		"After=baseharbor-demo-db.service",
		"Entrypoint=[\"/bin/sh\",\"-ec\"]",
		"Exec=sh -c \"sleep 60\"",
	} {
		if !strings.Contains(worker, want) {
			t.Fatalf("worker Quadlet missing %q:\n%s", want, worker)
		}
	}
}

func TestRenderComposeProjectQuadletsPreservesPinnedContainerName(t *testing.T) {
	compose := filepath.Join(t.TempDir(), "compose.yaml")
	if err := os.WriteFile(compose, []byte(`services:
  web:
    image: docker.io/library/alpine:3.22
    container_name: linkding-pinned-web
`), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := RenderComposeProjectQuadlets(compose, "", "baseharbor-pinned")
	if err != nil {
		t.Fatal(err)
	}
	unit := got.Files["baseharbor-pinned-web.container"]
	if !strings.Contains(unit, "ContainerName=linkding-pinned-web\n") {
		t.Fatalf("Quadlet did not preserve Compose container_name:\n%s", unit)
	}
	if got.Containers["web"] != "linkding-pinned-web" {
		t.Fatalf("rendered container identity = %q, want pinned Compose name", got.Containers["web"])
	}
}

func TestRenderComposeProjectQuadletMapsExactSupplementaryJournalGroup(t *testing.T) {
	root := t.TempDir()
	compose := filepath.Join(root, "compose.yaml")
	data := `services:
  alloy:
    image: grafana/alloy:latest
    user: "473:473"
    group_add: ["470"]
    x-baseharbor-podman-gid-map: "+g470:@999:1"
    read_only: true
    volumes:
      - /var/log/journal:/var/log/journal:ro
`
	if err := os.WriteFile(compose, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := RenderComposeProjectQuadlets(compose, "", "baseharbor-logs")
	if err != nil {
		t.Fatal(err)
	}
	unit := got.Files["baseharbor-logs-alloy.container"]
	for _, want := range []string{
		"User=473",
		"Group=473",
		"GroupAdd=470",
		"GIDMap=+g470:@999:1",
		"ReadOnly=true",
		"Volume=/var/log/journal:/var/log/journal:ro",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("Alloy Quadlet missing %q:\n%s", want, unit)
		}
	}
	if strings.Contains(unit, "User=0") || strings.Contains(unit, "GroupAdd=keep-groups") {
		t.Fatalf("journal access must preserve UID 473 and grant only the journal GID:\n%s", unit)
	}
}

func TestRenderComposeProjectQuadletsPinsLocalBaseHarborImage(t *testing.T) {
	root := t.TempDir()
	compose := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(compose, []byte(`services:
  broker:
    image: baseharbor-runtime:demo-candidate
`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := RenderComposeProjectQuadlets(compose, "", "local-image")
	if err != nil {
		t.Fatal(err)
	}
	unit := got.Files["local-image-broker.container"]
	for _, want := range []string{
		"Image=localhost/baseharbor-runtime:demo-candidate",
		"Pull=never",
	} {
		if !strings.Contains(unit, want) {
			t.Fatalf("local BaseHarbor image Quadlet missing %q:\n%s", want, unit)
		}
	}
}

func TestRenderComposeProjectQuadletsLeavesRegistryImagePullable(t *testing.T) {
	root := t.TempDir()
	compose := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(compose, []byte(`services:
  broker:
    image: ghcr.io/mcpdev80/baseharbor-runtime:edge
`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := RenderComposeProjectQuadlets(compose, "", "registry-image")
	if err != nil {
		t.Fatal(err)
	}
	unit := got.Files["registry-image-broker.container"]
	if !strings.Contains(unit, "Image=ghcr.io/mcpdev80/baseharbor-runtime:edge") {
		t.Fatalf("qualified registry image changed unexpectedly:\n%s", unit)
	}
	if strings.Contains(unit, "Pull=never") {
		t.Fatalf("qualified registry image must retain normal pull semantics:\n%s", unit)
	}
}

func TestRenderComposeProjectQuadletsResolvesDockerfileAgainstBuildContext(t *testing.T) {
	root := t.TempDir()
	compose := filepath.Join(root, "compose.yaml")
	context := filepath.Join(root, "backend")
	absolute := filepath.Join(root, "custom.Containerfile")
	if err := os.WriteFile(compose, []byte(`services:
  default-file:
    build: ./backend
  nested-file:
    build:
      context: ./backend
      dockerfile: definitions/Containerfile
  absolute-file:
    build:
      context: ./backend
      dockerfile: `+absolute+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := RenderComposeProjectQuadlets(compose, "", "build-path")
	if err != nil {
		t.Fatal(err)
	}
	for service, want := range map[string]string{
		"default-file":  filepath.Join(context, "Dockerfile"),
		"nested-file":   filepath.Join(context, "definitions", "Containerfile"),
		"absolute-file": absolute,
	} {
		unit := got.Files["build-path-"+service+".build"]
		if !strings.Contains(unit, "File="+systemdEscapeValue(want)+"\n") {
			t.Errorf("%s did not use its build context for the Dockerfile:\n%s", service, unit)
		}
	}
}

func TestRenderComposeProjectQuadletsPreservesPodmanStorageEnvironment(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/tmp/baseharbor-xdg-config")
	t.Setenv("XDG_DATA_HOME", "/tmp/baseharbor-xdg-data")
	t.Setenv("CONTAINERS_STORAGE_CONF", "/tmp/baseharbor-storage.conf")

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "Dockerfile"), []byte("FROM scratch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	compose := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(compose, []byte(`services:
  api:
    build:
      context: .
    volumes:
      - data:/data
    networks:
      - internal
volumes:
  data: {}
networks:
  internal: {}
`), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := RenderComposeProjectQuadlets(compose, "", "storage-env")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{
		"storage-env-api.container",
		"storage-env-api.build",
		"storage-env-data.volume",
		"storage-env-internal.network",
	} {
		content := got.Files[file]
		if !strings.Contains(content, `Environment="CONTAINERS_STORAGE_CONF=/tmp/baseharbor-storage.conf"`) {
			t.Fatalf("%s missing Podman storage environment:\n%s", file, content)
		}
		for _, forbidden := range []string{
			"XDG_CONFIG_HOME=/tmp/baseharbor-xdg-config",
			"XDG_DATA_HOME=/tmp/baseharbor-xdg-data",
		} {
			if strings.Contains(content, forbidden) {
				t.Fatalf("%s leaked BaseHarbor XDG isolation into Podman storage context %q:\n%s", file, forbidden, content)
			}
		}
	}
}

func TestRenderComposeProjectQuadletsBrokerDoesNotGateSystemdOnCompositeHealth(t *testing.T) {
	root := t.TempDir()
	compose := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(compose, []byte(`services:
  broker:
    image: ghcr.io/example/runtime:test
    healthcheck:
      test: ["CMD", "true"]
      interval: 5s
`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := RenderComposeProjectQuadlets(compose, "", "baseharbor-broker")
	if err != nil {
		t.Fatal(err)
	}
	unit := got.Files["baseharbor-broker-broker.container"]
	if strings.Contains(unit, "Notify=healthy") {
		t.Fatalf("runtime broker must leave composite readiness to BaseHarbor:\n%s", unit)
	}
	if !strings.Contains(unit, `HealthCmd=["true"]`) {
		t.Fatalf("runtime broker must retain its container healthcheck:\n%s", unit)
	}
}

func TestRenderComposeProjectQuadletsSkipsInactiveProfilesUnlessSelected(t *testing.T) {
	root := t.TempDir()
	compose := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(compose, []byte(`services:
  app:
    image: docker.io/library/alpine:3.22
  standalone:
    image: docker.io/library/alpine:3.22
    profiles: ["standalone"]
`), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := RenderComposeProjectQuadlets(compose, "", "profile-default")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Files["profile-default-app.container"]; !ok {
		t.Fatal("default service was not rendered")
	}
	if _, ok := got.Files["profile-default-standalone.container"]; ok {
		t.Fatal("inactive profile service must not be rendered by default")
	}

	selected, err := RenderComposeProjectQuadlets(compose, "", "profile-selected", "standalone")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := selected.Files["profile-selected-standalone.container"]; !ok {
		t.Fatal("explicitly selected profile service was not rendered")
	}
	if _, ok := selected.Files["profile-selected-app.container"]; ok {
		t.Fatal("unselected default service must not be rendered for explicit selection")
	}
}

func TestExpandQuadletComposeStringSupportsComposeDefaultsAndDollarEscape(t *testing.T) {
	env := map[string]string{"SET": "value"}
	got := expandQuadletComposeString("a=${SET} b=${MISSING:-fallback} c=$$TOKEN", env)
	if got != "a=value b=fallback c=$TOKEN" {
		t.Fatalf("expanded = %q", got)
	}
}

// TestRenderComposeProjectQuadletsKeepsAmbientSecretOutOfEnvFile is the card
// 0428-316 (hunt H-V43 FUND-A) regression guard: a service environment entry
// written as ${VAR} whose value comes from the AMBIENT process environment
// must never be materialised in plaintext into the on-disk Quadlet .env file.
// The reference survives to the unit via EnvironmentFile consumption at
// service start instead, and entries backed by the project envFile keep their
// existing resolved behaviour.
func TestRenderComposeProjectQuadletsKeepsAmbientSecretOutOfEnvFile(t *testing.T) {
	root := t.TempDir()
	compose := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(compose, []byte(`services:
  api:
    image: docker.io/library/alpine:3.22
    environment:
      AMBIT: ${W396_AMBIENT_SECRET}
      LITERAL: plain-value
      WITH_DEFAULT: ${W396_MISSING_SECRET:-public-fallback}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("W396_AMBIENT_SECRET", "ambient-super-secret")
	got, err := RenderComposeProjectQuadlets(compose, "", "envleak-guard")
	if err != nil {
		t.Fatal(err)
	}
	env := got.Files["envleak-guard-api.env"]
	if strings.Contains(env, "ambient-super-secret") {
		t.Fatalf("ambient secret materialised into the on-disk env file:\n%s", env)
	}
	for _, want := range []string{
		"LITERAL=plain-value",
		"WITH_DEFAULT=public-fallback",
	} {
		if !strings.Contains(env, want) {
			t.Fatalf("env file missing %q:\n%s", want, env)
		}
	}
	if strings.Contains(env, "AMBIT=") {
		t.Fatalf("ambient entry must not be in the env file at all:\n%s", env)
	}
	container := got.Files["envleak-guard-api.container"]
	// Card 0428-434: the unit header names the referenced ambient VARIABLE,
	// not the service environment key.
	if !strings.Contains(container, `Environment="W396_AMBIENT_SECRET"`) {
		t.Fatalf("ambient entry missing the unit Environment projection for the ambient variable:\n%s", container)
	}
	if err := WriteQuadletProject(context.Background(), root, got); err != nil {
		t.Fatal(err)
	}
	onDisk, err := os.ReadFile(filepath.Join(root, "envleak-guard-api.env"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(onDisk), "ambient-super-secret") {
		t.Fatalf("ambient secret reached the persisted file:\n%s", onDisk)
	}
}

func TestComposeEnvSequenceFormKeepsAmbientReference(t *testing.T) {
	root := t.TempDir()
	compose := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(compose, []byte(`services:
  api:
    image: docker.io/library/alpine:3.22
    environment:
      - SEQ=${W396_SEQ_SECRET}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("W396_SEQ_SECRET", "seq-super-secret")
	got, err := RenderComposeProjectQuadlets(compose, "", "envleak-seq")
	if err != nil {
		t.Fatal(err)
	}
	env := got.Files["envleak-seq-api.env"]
	if strings.Contains(env, "seq-super-secret") {
		t.Fatalf("ambient secret materialised via sequence form:\n%s", env)
	}
	if strings.Contains(env, "SEQ=") {
		t.Fatalf("ambient sequence entry must not be in the env file:\n%s", env)
	}
	// Card 0428-434: the unit header names the referenced ambient VARIABLE,
	// not the service environment key.
	if !strings.Contains(got.Files["envleak-seq-api.container"], `Environment="W396_SEQ_SECRET"`) {
		t.Fatalf("sequence ambient entry missing unit Environment projection for the ambient variable:\n%s", got.Files["envleak-seq-api.container"])
	}
}

// TestRenderComposeProjectQuadletsAmbientCollisionUsesProvenance is the card
// 0428-434 regression guard: when two or more ambient operator environment
// variables share the SAME value, an exact ${NAME} reference in the Compose
// file is still unambiguous (provenance tracking identifies the exact variable).
// The shared value must NOT appear in the .env file; the unit header references
// the exact variable name from the interpolation token.
func TestRenderComposeProjectQuadletsAmbientCollisionUsesProvenance(t *testing.T) {
	root := t.TempDir()
	compose := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(compose, []byte(`services:
  api:
    image: docker.io/library/alpine:3.22
    environment:
      AMBIT: ${W396_COLLIDE_A}
      OTHER: ${W396_COLLIDE_B}
      LITERAL: plain-value
`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("W396_COLLIDE_A", "shared-collision-value")
	t.Setenv("W396_COLLIDE_B", "shared-collision-value")
	got, err := RenderComposeProjectQuadlets(compose, "", "envcollision-guard")
	if err != nil {
		t.Fatalf("exact ambient reference with duplicate values should succeed: %v", err)
	}
	env := got.Files["envcollision-guard-api.env"]
	if strings.Contains(env, "shared-collision-value") {
		t.Fatalf("ambient collision value must not appear in .env file: %q", env)
	}
	if !strings.Contains(env, "LITERAL=plain-value") {
		t.Fatalf("literal value must be preserved in .env file: %q", env)
	}
	container := got.Files["envcollision-guard-api.container"]
	if !strings.Contains(container, `Environment="W396_COLLIDE_A"`) {
		t.Fatalf("unit header must reference the exact ambient variable W396_COLLIDE_A: %s", container)
	}
	if !strings.Contains(container, `Environment="W396_COLLIDE_B"`) {
		t.Fatalf("unit header must reference the exact ambient variable W396_COLLIDE_B: %s", container)
	}
}

// TestRenderComposeProjectQuadletsAmbientUnitHeaderNamesVariable is the card
// 0428-434 regression guard: the generated Quadlet unit header for an
// ambient-resolved service entry must name the referenced ambient VARIABLE
// (the value's source), not the service environment key.
func TestRenderComposeProjectQuadletsAmbientUnitHeaderNamesVariable(t *testing.T) {
	root := t.TempDir()
	compose := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(compose, []byte(`services:
  api:
    image: docker.io/library/alpine:3.22
    environment:
      AMBIT: ${W396_HEADER_VAR}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("W396_HEADER_VAR", "ambient-super-secret")
	got, err := RenderComposeProjectQuadlets(compose, "", "envheader-guard")
	if err != nil {
		t.Fatal(err)
	}
	container := got.Files["envheader-guard-api.container"]
	if !strings.Contains(container, `Environment="W396_HEADER_VAR"`) {
		t.Fatalf("unit header must name the ambient variable, got:\n%s", container)
	}
	if strings.Contains(container, `Environment="AMBIT"`) {
		t.Fatalf("unit header must not use the service key as the ambient reference:\n%s", container)
	}
}

// TestRenderComposeProjectQuadletsLiteralWithAmbientCollisionPreservesLiteral is
// the card 0428-434 regression guard: a LITERAL Compose environment value that
// happens to match an ambient value shared by multiple variables must retain its
// existing plaintext rendering behavior (Option B: literals are not affected by
// ambient collision).
func TestRenderComposeProjectQuadletsLiteralWithAmbientCollisionPreservesLiteral(t *testing.T) {
	root := t.TempDir()
	compose := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(compose, []byte(`services:
  openbao:
    image: docker.io/openbao/openbao:2.7.1
    environment:
      SKIP_CHOWN: "1"
      OTHER: "1"
`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("W396_COLLIDE_X", "1")
	t.Setenv("W396_COLLIDE_Y", "1")
	t.Setenv("W396_COLLIDE_Z", "1")
	got, err := RenderComposeProjectQuadlets(compose, "", "literal-collision")
	if err != nil {
		t.Fatalf("literal values matching colliding ambient values must render: %v", err)
	}
	env := got.Files["literal-collision-openbao.env"]
	if !strings.Contains(env, "SKIP_CHOWN=1") {
		t.Fatalf("literal SKIP_CHOWN=1 must be preserved in .env: %q", env)
	}
	if !strings.Contains(env, "OTHER=1") {
		t.Fatalf("literal OTHER=1 must be preserved in .env: %q", env)
	}
}

func TestRenderComposeProjectFilesQuadletsMergesBaseHarborOverride(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "compose.yaml")
	override := filepath.Join(root, "override.yaml")
	if err := os.WriteFile(base, []byte(`services:
  api:
    image: docker.io/library/alpine:3.22
    ports:
      - "8080:8080"
    environment:
      ORIGINAL: base
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(override, []byte(`services:
  api:
    environment:
      MANAGED: yes
    networks:
      baseharbor-backend:
        aliases:
          - api-metrics
networks:
  baseharbor-backend:
    external: true
    name: baseharbor-demo-backend
`), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := RenderComposeProjectFilesQuadlets([]string{base, override}, "", "baseharbor-workload-demo", "api")
	if err != nil {
		t.Fatal(err)
	}
	api := got.Files["baseharbor-workload-demo-api.container"]
	for _, want := range []string{
		"PublishPort=8080:8080",
		"Network=baseharbor-demo-backend:alias=api,alias=api-metrics",
		"EnvironmentFile=./baseharbor-workload-demo-api.env",
	} {
		if !strings.Contains(api, want) {
			t.Fatalf("merged api Quadlet missing %q:\n%s", want, api)
		}
	}
	env := got.Files["baseharbor-workload-demo-api.env"]
	if !strings.Contains(env, "ORIGINAL=base") || !strings.Contains(env, "MANAGED=yes") {
		t.Fatalf("merged environment incomplete:\n%s", env)
	}
}

func TestRenderComposeProjectQuadletsScopesAliasesToNetworkAttachments(t *testing.T) {
	root := t.TempDir()
	compose := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(compose, []byte(`services:
  api:
    image: docker.io/library/alpine:3.22
    networks:
      managed:
        aliases:
          - api-managed
      external:
        aliases:
          - api-external
networks:
  managed: {}
  external:
    external: true
    name: baseharbor-external
`), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := RenderComposeProjectQuadlets(compose, "", "alias-guard")
	if err != nil {
		t.Fatal(err)
	}

	unit := got.Files["alias-guard-api.container"]
	for _, want := range []string{
		"Network=alias-guard-managed.network:alias=api,alias=api-managed",
		"Network=baseharbor-external:alias=api,alias=api-external",
	} {
		if !strings.Contains(unit, want) {
			t.Fatalf("network-scoped alias Quadlet missing %q:\n%s", want, unit)
		}
	}
	if strings.Contains(unit, "NetworkAlias=") {
		t.Fatalf("multi-network Quadlet must not use global NetworkAlias= entries:\n%s", unit)
	}
}

func TestRenderComposeProjectQuadletsMapsFileSecrets(t *testing.T) {
	root := t.TempDir()
	secret := filepath.Join(root, "broker.key")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	compose := filepath.Join(root, "compose.yaml")
	data := `services:
  broker:
    image: ghcr.io/example/runtime:test
    secrets:
      - broker-key
secrets:
  broker-key:
    file: ./broker.key
`
	if err := os.WriteFile(compose, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := RenderComposeProjectQuadlets(compose, "", "baseharbor-broker")
	if err != nil {
		t.Fatal(err)
	}
	unit := got.Files["baseharbor-broker-broker.container"]
	want := "Volume=" + secret + ":/run/secrets/broker-key:ro"
	if !strings.Contains(unit, want) {
		t.Fatalf("Quadlet secret mapping missing %q:\n%s", want, unit)
	}
}

func TestRenderComposeProjectQuadletsCreatesImplicitDefaultNetwork(t *testing.T) {
	root := t.TempDir()
	compose := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(compose, []byte(`services:
  api:
    image: docker.io/library/alpine:3.22
`), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := RenderComposeProjectQuadlets(compose, "", "implicit-network")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Files["implicit-network-default.network"]; !ok {
		t.Fatalf("implicit default network was not rendered")
	}
	unit := got.Files["implicit-network-api.container"]
	if !strings.Contains(unit, "Network=implicit-network-default.network:alias=api") {
		t.Fatalf("service was not attached to implicit default network with scoped service alias:\n%s", unit)
	}
	if strings.Contains(unit, "NetworkAlias=api") {
		t.Fatalf("implicit default network alias must remain network-scoped:\n%s", unit)
	}
	if !strings.Contains(unit, "Requires=implicit-network-default-network.service") {
		t.Fatalf("service does not depend on implicit default network unit:\n%s", unit)
	}
}

func TestQuadletSystemdJoinPreservesContainerDollarExpansion(t *testing.T) {
	got := quadletSystemdJoin([]string{"sh", "-ec", "echo $VALKEY_PASSWORD && echo ${OTHER}"})
	for _, want := range []string{"$$VALKEY_PASSWORD", "${OTHER}"} {
		if !strings.Contains(got, want) {
			t.Fatalf("systemd command lost escaped dollar %q: %s", want, got)
		}
	}
}

func TestRenderQuadletHealthCommandUsesNativeShellExpression(t *testing.T) {
	got, err := renderQuadletHealthCommand([]string{"CMD-SHELL", "pg_isready -U baseharbor -d app"})
	if err != nil {
		t.Fatal(err)
	}
	if got != "pg_isready -U baseharbor -d app" {
		t.Fatalf("CMD-SHELL health command = %q", got)
	}
}

func TestRenderQuadletHealthCommandEscapesSystemdDollarExpansion(t *testing.T) {
	got, err := renderQuadletHealthCommand([]string{"CMD-SHELL", `VALKEYCLI_AUTH="$VALKEY_PASSWORD" valkey-cli ping | grep -q '^PONG$'`})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"$$VALKEY_PASSWORD", "^PONG$$"} {
		if !strings.Contains(got, want) {
			t.Fatalf("health command missing %q: %s", want, got)
		}
	}
}

func TestRenderComposeProjectQuadletsMapsLongFormSecretTarget(t *testing.T) {
	root := t.TempDir()
	secret := filepath.Join(root, "token")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	compose := filepath.Join(root, "compose.yaml")
	data := `services:
  api:
    image: docker.io/library/alpine:3.22
    secrets:
      - source: service-token
        target: baseharbor-runtime-token
secrets:
  service-token:
    file: ./token
`
	if err := os.WriteFile(compose, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := RenderComposeProjectQuadlets(compose, "", "baseharbor-demo")
	if err != nil {
		t.Fatal(err)
	}
	unit := got.Files["baseharbor-demo-api.container"]
	want := "Volume=" + secret + ":/run/secrets/baseharbor-runtime-token:ro"
	if !strings.Contains(unit, want) {
		t.Fatalf("long-form secret target missing %q:\n%s", want, unit)
	}
}

func TestRenderComposeProjectQuadletsUsesResolvedWorkloadPortEnvironment(t *testing.T) {
	root := t.TempDir()
	compose := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(compose, []byte(`services:
  app:
    image: docker.io/library/alpine:3.22
    ports:
      - "${HTTP_PORT:-8080}:8080"
`), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := RenderComposeProjectFilesQuadletsEnv(
		[]string{compose},
		"",
		map[string]string{"HTTP_PORT": "8082"},
		"workload-port-fallback",
	)
	if err != nil {
		t.Fatal(err)
	}
	unit := got.Files["workload-port-fallback-app.container"]
	if !strings.Contains(unit, "PublishPort=8082:8080") {
		t.Fatalf("resolved workload port fallback was not rendered into Quadlet:\n%s", unit)
	}
	if strings.Contains(unit, "PublishPort=8080:8080") {
		t.Fatalf("Compose default port leaked through despite resolved fallback:\n%s", unit)
	}
}

func TestRenderComposeProjectFilesJSONPreservesWorkloadVolumeAcrossOverlay(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "compose.yaml")
	override := filepath.Join(root, "override.yaml")
	if err := os.WriteFile(base, []byte(`services:
  app:
    image: example/app:latest
    volumes:
      - app-state:/var/lib/app
volumes:
  app-state:
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(override, []byte(`services:
  app:
    volumes:
      - ./bindings:/run/baseharbor/bindings:ro
`), 0o600); err != nil {
		t.Fatal(err)
	}

	rendered, err := RenderComposeProjectFilesJSON([]string{base, override}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"app-state:/var/lib/app"`,
		`"./bindings:/run/baseharbor/bindings:ro"`,
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("merged Compose JSON lost volume %s: %s", want, rendered)
		}
	}
}

func TestRenderComposeProjectFilesJSONReplacesVolumeWithSameTarget(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "compose.yaml")
	override := filepath.Join(root, "override.yaml")
	if err := os.WriteFile(base, []byte(`services:
  app:
    image: example/app:latest
    volumes:
      - app-state:/var/lib/app
volumes:
  app-state:
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(override, []byte(`services:
  app:
    volumes:
      - replacement:/var/lib/app
volumes:
  replacement:
`), 0o600); err != nil {
		t.Fatal(err)
	}

	rendered, err := RenderComposeProjectFilesJSON([]string{base, override}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rendered, `"app-state:/var/lib/app"`) {
		t.Fatalf("same-target override did not replace base volume: %s", rendered)
	}
	if !strings.Contains(rendered, `"replacement:/var/lib/app"`) {
		t.Fatalf("same-target override volume missing: %s", rendered)
	}
}

func TestRenderComposeProjectQuadletsHonorsCompletedDependency(t *testing.T) {
	root := t.TempDir()
	compose := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(compose, []byte(`services:
  init:
    image: docker.io/library/alpine:3.22
    restart: "no"
    command: ["sh", "-ec", "exit 0"]
  api:
    image: docker.io/library/alpine:3.22
    depends_on:
      init:
        condition: service_completed_successfully
`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := RenderComposeProjectQuadlets(compose, "", "dependency-complete")
	if err != nil {
		t.Fatal(err)
	}
	if !got.CompletedServices["init"] {
		t.Fatal("completed dependency must be classified as a one-shot service")
	}
	unit := got.Files["dependency-complete-api.container"]
	for _, want := range []string{
		"Wants=dependency-complete-init.service",
		"After=dependency-complete-init.service",
		"ExecStartPre=/bin/sh -ec",
		"systemctl --user show dependency-complete-init.service",
		"ExecMainExitTimestampMonotonic",
	} {
		if !strings.Contains(unit, want) {
			t.Fatalf("completed dependency Quadlet missing %q:\n%s", want, unit)
		}
	}
	if !strings.Contains(got.Files["dependency-complete-init.container"], "RemainAfterExit=yes") {
		t.Fatal("init exit evidence may disappear before dependent verification")
	}
	if strings.Contains(unit, "Requires=dependency-complete-init.service") {
		t.Fatalf("completed dependency must not use Requires= because successful one-shots become inactive:\n%s", unit)
	}
}

func TestRenderComposeProjectQuadletsRejectsMultilineEnvironmentValue(t *testing.T) {
	root := t.TempDir()
	compose := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(compose, []byte(`services:
  api:
    image: docker.io/library/alpine:3.22
    environment:
      STRUCTURED: |
        first: value
        second: value
`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := RenderComposeProjectQuadlets(compose, "", "multiline-env")
	if err == nil {
		t.Fatal("multiline environment value must fail instead of silently corrupting the env file")
	}
	if !strings.Contains(err.Error(), "multiline value unsupported by Podman env files") {
		t.Fatalf("unexpected multiline environment error: %v", err)
	}
}

func TestRenderQuadletExecHealthPreservesLiteralArguments(t *testing.T) {
	args := []string{"python", "-c", "import urllib.request; urllib.request.urlopen('http://127.0.0.1:8080/')", "$TOKEN", "%percent", "", "quoted \"argument\""}
	got, err := renderQuadletHealthCommand(append([]string{"CMD"}, args...))
	if err != nil {
		t.Fatal(err)
	}
	// The final systemd ExecStart unescapes its literal dollar/specifier escapes.
	native := strings.ReplaceAll(strings.ReplaceAll(got, "$$", "$"), "%%", "%")
	var decoded []string
	if err := json.Unmarshal([]byte(native), &decoded); err != nil {
		t.Fatalf("exec-form healthcheck was converted to a shell expression: %v", err)
	}
	if !reflect.DeepEqual(decoded, args) {
		t.Fatalf("healthcheck argument boundaries changed: %q", decoded)
	}
	if _, err := renderQuadletHealthCommand([]string{"CMD"}); err == nil {
		t.Fatal("empty exec healthcheck accepted")
	}
}

// TestClassifyEnvProvenanceTokenizer covers the card 0428-434 review fix:
// multiple references, fallback syntax and escaped dollars must be tokenized
// correctly, escaped dollars masked before reference identification, and any
// ambient-derived content outside a single exact ${NAME} fails closed.
func TestClassifyEnvProvenanceTokenizer(t *testing.T) {
	ambient := map[string]struct{}{"AMBIENT": {}, "MANAGED": {}}
	cases := []struct {
		name  string
		value string
		want  quadletEnvProvenance
	}{
		{"exact ambient", "${AMBIENT}", quadletEnvProvenance{kind: quadletEnvProvenanceKindExactAmbient, ambientVar: "AMBIENT"}},
		{"two adjacent ambient refs", "${AMBIENT}${MANAGED}", quadletEnvProvenance{kind: quadletEnvProvenanceKindCompositeAmbient}},
		{"two adjacent mixed refs", "${AMBIENT}${OTHER}", quadletEnvProvenance{kind: quadletEnvProvenanceKindCompositeAmbient}},
		{"ambient ref with separator", "${AMBIENT}-${OTHER}", quadletEnvProvenance{kind: quadletEnvProvenanceKindCompositeAmbient}},
		{"surrounding text", "prefix-${AMBIENT}", quadletEnvProvenance{kind: quadletEnvProvenanceKindCompositeAmbient}},
		{"fallback with ambient name", "${AMBIENT:-fallback}", quadletEnvProvenance{kind: quadletEnvProvenanceKindCompositeAmbient}},
		{"dash fallback with ambient name", "${AMBIENT-fallback}", quadletEnvProvenance{kind: quadletEnvProvenanceKindCompositeAmbient}},
		{"required-error with ambient name", "${AMBIENT:?missing}", quadletEnvProvenance{kind: quadletEnvProvenanceKindCompositeAmbient}},
		{"fallback with non-ambient name", "${OTHER:-fallback}", quadletEnvProvenance{kind: quadletEnvProvenanceKindLiteral}},
		{"dash fallback with non-ambient name", "${OTHER-fallback}", quadletEnvProvenance{kind: quadletEnvProvenanceKindLiteral}},
		{"non-ambient exact reference", "${OTHER}", quadletEnvProvenance{kind: quadletEnvProvenanceKindLiteral}},
		{"escaped dollar literal", "$${LITERAL}", quadletEnvProvenance{kind: quadletEnvProvenanceKindLiteral}},
		{"escaped dollar digits", "$$10", quadletEnvProvenance{kind: quadletEnvProvenanceKindLiteral}},
		{"escaped digits with non-ambient ref", "$$10 ${OTHER}", quadletEnvProvenance{kind: quadletEnvProvenanceKindLiteral}},
		{"escaped digits with ambient ref", "$$10 ${MANAGED}", quadletEnvProvenance{kind: quadletEnvProvenanceKindCompositeAmbient}},
		{"escaped literal with ambient ref", "$${LITERAL} ${MANAGED}", quadletEnvProvenance{kind: quadletEnvProvenanceKindCompositeAmbient}},
		{"plain literal", "plain-value", quadletEnvProvenance{kind: quadletEnvProvenanceKindLiteral}},
		{"empty value", "", quadletEnvProvenance{kind: quadletEnvProvenanceKindLiteral}},
		{"unterminated ambient ref fails closed", "${AMBIENT", quadletEnvProvenance{kind: quadletEnvProvenanceKindCompositeAmbient}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := classifyEnvProvenance(testCase.value, ambient); got != testCase.want {
				t.Fatalf("classifyEnvProvenance(%q) = %+v, want %+v", testCase.value, got, testCase.want)
			}
		})
	}
}

// TestRenderComposeProjectQuadletsHostPassthroughForms covers the card
// 0428-434 review fix: an environment entry declared WITHOUT an explicit
// value ("- KEY", "KEY:", "KEY: null") is a host passthrough and must be
// classified before any os.Getenv resolution, so the resolved ambient secret
// never reaches the generated .env file.
func TestRenderComposeProjectQuadletsHostPassthroughForms(t *testing.T) {
	// Compose forbids mixing the sequence and mapping environment forms in
	// one file, so each passthrough shape gets its own Compose file.
	t.Setenv("SEQ_PASSTHROUGH", "seq-host-secret")
	t.Setenv("MAPPING_PASSTHROUGH", "mapping-host-secret")
	t.Setenv("NULL_PASSTHROUGH", "null-host-secret")
	cases := []struct {
		name  string
		yaml  string
		key   string
		value string
	}{
		{"sequence", "services:\n  api:\n    image: docker.io/library/alpine:3.22\n    environment:\n      - SEQ_PASSTHROUGH\n", "SEQ_PASSTHROUGH", "seq-host-secret"},
		{"mapping-empty", "services:\n  api:\n    image: docker.io/library/alpine:3.22\n    environment:\n      MAPPING_PASSTHROUGH:\n", "MAPPING_PASSTHROUGH", "mapping-host-secret"},
		{"mapping-null", "services:\n  api:\n    image: docker.io/library/alpine:3.22\n    environment:\n      NULL_PASSTHROUGH: null\n", "NULL_PASSTHROUGH", "null-host-secret"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			root := t.TempDir()
			compose := filepath.Join(root, "compose.yaml")
			if err := os.WriteFile(compose, []byte(testCase.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := RenderComposeProjectQuadlets(compose, "", "envpassthru")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(got.Files["envpassthru-api.env"], testCase.value) {
				t.Fatalf("resolved host passthrough secret %q leaked into the env file:\n%s", testCase.value, got.Files["envpassthru-api.env"])
			}
			if strings.Contains(got.Files["envpassthru-api.env"], testCase.key+"=") {
				t.Fatalf("host passthrough %s must not be in the env file at all:\n%s", testCase.key, got.Files["envpassthru-api.env"])
			}
			if !strings.Contains(got.Files["envpassthru-api.container"], `Environment="`+testCase.key+`"`) {
				t.Fatalf("host passthrough %s missing the valueless unit Environment projection:\n%s", testCase.key, got.Files["envpassthru-api.container"])
			}
		})
	}
}

// TestRenderComposeProjectQuadletsOverlayProvenance covers the card 0428-434
// review fix: provenance is captured per Compose file/overlay, and a later
// overlay replaces an earlier key's provenance only where it declares that
// key (literal and !override replacements included), while an ambient
// reference introduced by an overlay survives later files that do not
// redeclare it.
func TestRenderComposeProjectQuadletsOverlayProvenance(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "compose.yaml")
	literalOverlay := filepath.Join(root, "literal-overlay.yaml")
	forgeinOverlay := filepath.Join(root, "forgein-overlay.yaml")
	forceOverlay := filepath.Join(root, "force-overlay.yaml")
	if err := os.WriteFile(base, []byte(`services:
  api:
    image: docker.io/library/alpine:3.22
    environment:
      AMBIT: ${W396_OVERLAY_SECRET}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(literalOverlay, []byte(`services:
  api:
    environment:
      AMBIT: replaced-literal
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(forgeinOverlay, []byte(`services:
  api:
    environment:
      EXTRA: ${W396_OVERLAY_SECRET}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(forceOverlay, []byte(`services:
  api:
    environment:
      EXTRA: !override forced-literal
`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("W396_OVERLAY_SECRET", "overlay-super-secret")

	// A literal overlay replacement wins over the base ambient reference.
	got, err := RenderComposeProjectFilesQuadlets([]string{base, literalOverlay}, "", "overlay-literal")
	if err != nil {
		t.Fatalf("literal overlay over ambient reference must render: %v", err)
	}
	env := got.Files["overlay-literal-api.env"]
	if !strings.Contains(env, "AMBIT=replaced-literal") {
		t.Fatalf("literal overlay value missing from .env:\n%s", env)
	}
	if strings.Contains(env, "overlay-super-secret") {
		t.Fatalf("stale ambient provenance leaked the secret into .env:\n%s", env)
	}
	if strings.Contains(got.Files["overlay-literal-api.container"], `Environment="W396_OVERLAY_SECRET"`) {
		t.Fatalf("overridden literal kept the stale ambient unit reference:\n%s", got.Files["overlay-literal-api.container"])
	}

	// An overlay-introduced ambient reference survives a later file that
	// neither redeclares nor overrides the key.
	got, err = RenderComposeProjectFilesQuadlets([]string{base, forgeinOverlay}, "", "overlay-forgein")
	if err != nil {
		t.Fatalf("overlay-introduced ambient reference must render: %v", err)
	}
	env = got.Files["overlay-forgein-api.env"]
	if strings.Contains(env, "overlay-super-secret") {
		t.Fatalf("overlay-introduced ambient reference leaked the secret into .env:\n%s", env)
	}
	container := got.Files["overlay-forgein-api.container"]
	if count := strings.Count(container, `Environment="W396_OVERLAY_SECRET"`); count != 2 {
		t.Fatalf("base and overlay ambient references must both project valueless, got %d:\n%s", count, container)
	}

	// A !override replacement in the last file replaces the provenance too.
	got, err = RenderComposeProjectFilesQuadlets([]string{base, forgeinOverlay, forceOverlay}, "", "overlay-force")
	if err != nil {
		t.Fatalf("!override overlay over ambient reference must render: %v", err)
	}
	env = got.Files["overlay-force-api.env"]
	if !strings.Contains(env, "EXTRA=forced-literal") {
		t.Fatalf("!override replacement value missing from .env:\n%s", env)
	}
	if strings.Contains(env, "overlay-super-secret") {
		t.Fatalf("!override replacement leaked the secret into .env:\n%s", env)
	}
	container = got.Files["overlay-force-api.container"]
	// EXTRA was !override-replaced by a literal; only the un-replaced base
	// AMBIT reference may keep the ambient unit projection.
	if count := strings.Count(container, `Environment="W396_OVERLAY_SECRET"`); count != 1 {
		t.Fatalf("only the un-replaced AMBIT reference may keep the ambient unit projection, got %d:\n%s", count, container)
	}
	if strings.Contains(env, "EXTRA=") && !strings.Contains(env, "EXTRA=forced-literal") {
		t.Fatalf("!override replacement must project the literal value, not an ambient reference:\n%s", env)
	}
}
