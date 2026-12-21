package runtime

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestRuntimeCommandEnvKeepsBaseHarborXDGIsolationOutOfPodman(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(t.TempDir(), "data"))
	t.Setenv("BASEHARBOR_TEST_MARKER", "present")

	env := runtimeCommandEnv("/usr/bin/podman")
	for _, entry := range env {
		if strings.HasPrefix(entry, "XDG_CONFIG_HOME=") || strings.HasPrefix(entry, "XDG_DATA_HOME=") {
			t.Fatalf("Podman runtime environment leaked BaseHarbor XDG isolation: %s", entry)
		}
	}
	found := false
	for _, entry := range env {
		if entry == "BASEHARBOR_TEST_MARKER=present" {
			found = true
		}
	}
	if !found {
		t.Fatal("unrelated environment was removed")
	}
}

// TestComposeChildEnvironmentDropsUnapprovedAmbientSecret is the card 0428-316
// (hunt H-V43 FUND-B) regression guard for the Docker compose expansion sink:
// composeChildEnvironment must drop an unapproved ambient secret so the compose
// child can neither expand it into a rendered value nor pass it to a container.
func TestComposeChildEnvironmentDropsUnapprovedAmbientSecret(t *testing.T) {
	t.Setenv("UNRELATED_AMBIENT_SECRET", "shh-should-not-escape")
	got, err := (&Compose{}).composeChildEnvironment(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range got {
		if strings.Contains(entry, "shh-should-not-escape") {
			t.Fatalf("unapproved ambient secret inherited by compose child: %q", entry)
		}
	}
}

// TestComposeChildEnvironmentKeepsDocumentedRuntimeInput is the positive half of
// the card 0428-316 (FUND-B) guard: the documented, explicitly supported runtime
// input BASEHARBOR_RUNTIME_IMAGE passes through the compose expansion sink.
func TestComposeChildEnvironmentKeepsDocumentedRuntimeInput(t *testing.T) {
	t.Setenv("BASEHARBOR_RUNTIME_IMAGE", "docker.io/library/nginx:1.27")
	got, err := (&Compose{}).composeChildEnvironment(nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range got {
		if strings.HasPrefix(entry, "BASEHARBOR_RUNTIME_IMAGE=") {
			found = true
			if entry != "BASEHARBOR_RUNTIME_IMAGE=docker.io/library/nginx:1.27" {
				t.Fatalf("documented runtime input altered: %q", entry)
			}
		}
	}
	if !found {
		t.Fatal("documented BASEHARBOR_RUNTIME_IMAGE input was dropped")
	}
}

// TestComposeChildEnvironmentOverrideWinsOverAmbient is the card 0428-316
// (FUND-B) guard that an explicitly supported override always wins for the
// compose expansion sink, even when the same key is absent from ambient.
func TestComposeChildEnvironmentOverrideWinsOverAmbient(t *testing.T) {
	t.Setenv("UNRELATED_AMBIENT_SECRET", "shh-should-not-escape")
	got, err := (&Compose{}).composeChildEnvironment(map[string]string{"BASEHARBOR_RUNTIME_IMAGE": "docker.io/library/redis:7"})
	if err != nil {
		t.Fatal(err)
	}
	var image string
	for _, entry := range got {
		if strings.HasPrefix(entry, "BASEHARBOR_RUNTIME_IMAGE=") {
			image = entry
		}
		if strings.Contains(entry, "shh-should-not-escape") {
			t.Fatalf("unapproved ambient secret inherited by compose child: %q", entry)
		}
	}
	if image != "BASEHARBOR_RUNTIME_IMAGE=docker.io/library/redis:7" {
		t.Fatalf("explicit override not applied: %q", image)
	}
}

// TestCommandEnvironmentDirectProbeKeepsBaseHarborAmbient confirms the direct
// runtime-probe path (which never expands compose values) still passes
// BaseHarbor's ambient environment, so only the compose expansion sink is bound
// (card 0428-316, FUND-B).
func TestCommandEnvironmentDirectProbeKeepsBaseHarborAmbient(t *testing.T) {
	t.Setenv("BASEHARBOR_AMBIENT_MARKER", "present")
	got, err := (&Compose{}).commandEnvironment(nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range got {
		if entry == "BASEHARBOR_AMBIENT_MARKER=present" {
			found = true
		}
	}
	if !found {
		t.Fatal("direct runtime probe lost BaseHarbor ambient environment")
	}
}

// TestComposeChildEnvironmentEmptyMapStillBindsSelectedEngine is the card
// 0428-316 (published acceptance) regression for the compose expansion sink:
// when the application carries no environment at all, the selected Docker
// engine is still bound. The compose child must pin DOCKER_HOST to the
// verified endpoint (never inherit an ambient DOCKER_HOST/DOCKER_CONTEXT) and
// still refuse an application DOCKER_* override, even with an empty map.
func TestComposeChildEnvironmentEmptyMapStillBindsSelectedEngine(t *testing.T) {
	endpoint := "unix:///run/user/1000/docker.sock"
	c := NewDockerCLIBackend("/usr/bin/docker", DockerEngineObservation{Endpoint: endpoint, Mode: "rootless", Verified: true})
	t.Setenv("DOCKER_HOST", "unix:///var/run/docker.sock")
	t.Setenv("DOCKER_CONTEXT", "system")

	got, err := c.composeChildEnvironment(nil)
	if err != nil {
		t.Fatal(err)
	}
	host, dockerContext := "", ""
	for _, entry := range got {
		if strings.HasPrefix(entry, "DOCKER_HOST=") {
			host = strings.TrimPrefix(entry, "DOCKER_HOST=")
		}
		if strings.HasPrefix(entry, "DOCKER_CONTEXT=") {
			dockerContext = strings.TrimPrefix(entry, "DOCKER_CONTEXT=")
		}
	}
	if host != endpoint {
		t.Fatalf("empty application environment did not bind selected engine: DOCKER_HOST=%q want %q", host, endpoint)
	}
	if dockerContext != "" {
		t.Fatalf("empty application environment leaked ambient DOCKER_CONTEXT: %q", dockerContext)
	}

	if _, err := c.composeChildEnvironment(map[string]string{"DOCKER_HOST": "unix:///var/run/docker.sock"}); err == nil {
		t.Fatal("application selected another daemon")
	}
}

// TestComposeChildEnvironmentEnginePathKeepsApplicationOverrides guards the
// selected-engine path against losing the application environment: the engine
// binding must be applied ON TOP of the merged application values, never in
// place of them. A compose child that loses its application environment breaks
// real workloads (their containers never become ready).
func TestComposeChildEnvironmentEnginePathKeepsApplicationOverrides(t *testing.T) {
	endpoint := "unix:///run/user/1000/docker.sock"
	c := NewDockerCLIBackend("/usr/bin/docker", DockerEngineObservation{Endpoint: endpoint, Mode: "rootless", Verified: true})
	t.Setenv("BASEHARBOR_RUNTIME_IMAGE", "docker.io/library/nginx:1.27")

	got, err := c.composeChildEnvironment(map[string]string{
		"POSTGRES_PASSWORD":        "application-secret",
		"BASEHARBOR_RUNTIME_IMAGE": "docker.io/library/redis:7",
	})
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	for _, entry := range got {
		key, value, _ := strings.Cut(entry, "=")
		values[key] = value
	}
	if values["POSTGRES_PASSWORD"] != "application-secret" {
		t.Fatalf("selected-engine path lost the application environment: POSTGRES_PASSWORD=%q", values["POSTGRES_PASSWORD"])
	}
	if values["BASEHARBOR_RUNTIME_IMAGE"] != "docker.io/library/redis:7" {
		t.Fatalf("selected-engine path did not keep the explicit override: %q", values["BASEHARBOR_RUNTIME_IMAGE"])
	}
	if values["DOCKER_HOST"] != endpoint {
		t.Fatalf("selected-engine binding missing: DOCKER_HOST=%q want %q", values["DOCKER_HOST"], endpoint)
	}
}

// TestComposeChildEnvironmentKeepsExplicitOverrideOverAmbientBase is the card
// 0428-316 (published acceptance) regression: when the same supported key is
// already present in the ambient base, an explicit application override must
// still win. The old code marked the key "seen" and then skipped the override
// in the second loop, silently keeping the ambient value; the explicit
// application value must now replace it instead of being lost.
func TestComposeChildEnvironmentKeepsExplicitOverrideOverAmbientBase(t *testing.T) {
	t.Setenv("BASEHARBOR_RUNTIME_IMAGE", "docker.io/library/nginx:1.27")
	got, err := (&Compose{}).composeChildEnvironment(map[string]string{"BASEHARBOR_RUNTIME_IMAGE": "docker.io/library/redis:7"})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range got {
		if strings.HasPrefix(entry, "BASEHARBOR_RUNTIME_IMAGE=") {
			found = true
			if entry != "BASEHARBOR_RUNTIME_IMAGE=docker.io/library/redis:7" {
				t.Fatalf("explicit application override lost: %q", entry)
			}
		}
	}
	if !found {
		t.Fatal("explicit BASEHARBOR_RUNTIME_IMAGE override was dropped")
	}
}

// TestComposeBuildChildEnvironmentKeepsWorkloadCredentialOutOfBuildPreparation
// is the card 0429-032 (runtime secret isolation) regression guard for the
// image-build environment preparation: a synthetic workload-only credential
// stays in the workload configuration and is absent from the environment
// prepared for the Docker Compose image build, while non-credential workload
// configuration and the documented runtime input still pass through.
func TestComposeBuildChildEnvironmentKeepsWorkloadCredentialOutOfBuildPreparation(t *testing.T) {
	t.Setenv("UNRELATED_AMBIENT_SECRET", "shh-should-not-escape")
	t.Setenv("BASEHARBOR_RUNTIME_IMAGE", "docker.io/library/nginx:1.27")
	const workloadCredential = "synthetic-workload-only-credential"
	got, err := (&Compose{}).composeBuildChildEnvironment(map[string]string{
		"WORKLOAD_ONLY_SECRET":     workloadCredential,
		"WORKLOAD_APP_MODE":        "workload-value",
		"BASEHARBOR_RUNTIME_IMAGE": "docker.io/library/redis:7",
	})
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	for _, entry := range got {
		if strings.Contains(entry, workloadCredential) {
			t.Fatal("workload-only credential reached the image-build environment")
		}
		key, value, _ := strings.Cut(entry, "=")
		values[key] = value
	}
	if _, present := values["WORKLOAD_ONLY_SECRET"]; present {
		t.Fatal("workload-only credential key present in the image-build environment")
	}
	if values["WORKLOAD_APP_MODE"] != "workload-value" {
		t.Fatal("non-credential workload configuration was dropped from the image-build environment")
	}
	if values["BASEHARBOR_RUNTIME_IMAGE"] != "docker.io/library/redis:7" {
		t.Fatal("documented runtime input override was lost in the image-build environment")
	}
	if _, present := values["UNRELATED_AMBIENT_SECRET"]; present {
		t.Fatal("unapproved ambient secret inherited by the image-build environment")
	}
}

// TestComposeBuildChildEnvironmentStillBindsSelectedEngine pins that the build
// environment inherits the selected-engine binding and the application
// DOCKER_* fail-closed check from the compose child environment, so the
// card 0429-032 build isolation never weakens engine selection (card
// 0428-316).
// TestComposeBuildChildEnvironmentDropsRealWorkloadCredentials extends the
// card 0429-032 build isolation to the workload credential keys that the stack
// actually projects: a URL that carries a password, telemetry authentication
// headers, and a rendered secrets.required/secrets.optional reference must all
// stay out of the image-build environment while a non-credential workload
// value still reaches it.
func TestComposeBuildChildEnvironmentDropsRealWorkloadCredentials(t *testing.T) {
	got, _ := (&Compose{}).composeBuildChildEnvironment(map[string]string{
		"DATABASE_URL":               "postgres://u:s3cret-db@db:5432/app",
		"REDIS_URL":                  "redis://:s3cret-redis@cache:6379",
		"VALKEY_URL":                 "valkey://:s3cret-valkey@cache:6379",
		"OTEL_EXPORTER_OTLP_HEADERS": "Authorization=Bearer s3cret-token",
		"SECRET_DB_PASSWORD":         "s3cret-from-secretstore",
		"WORKLOAD_APP_MODE":          "workload-value",
	})
	values := map[string]string{}
	for _, entry := range got {
		key, value, _ := strings.Cut(entry, "=")
		values[key] = value
	}
	for _, leaked := range []string{"s3cret-db", "s3cret-redis", "s3cret-valkey", "s3cret-token", "s3cret-from-secretstore"} {
		for _, entry := range got {
			if strings.Contains(entry, leaked) {
				t.Fatalf("workload credential value %s reached the image-build environment: %s", leaked, entry)
			}
		}
	}
	for _, dropped := range []string{"DATABASE_URL", "REDIS_URL", "VALKEY_URL", "OTEL_EXPORTER_OTLP_HEADERS", "SECRET_DB_PASSWORD"} {
		if _, present := values[dropped]; present {
			t.Fatalf("workload credential %s present in the image-build environment", dropped)
		}
	}
	if values["WORKLOAD_APP_MODE"] != "workload-value" {
		t.Fatal("non-credential workload configuration was dropped from the image-build environment")
	}
}

// TestComposeBuildChildEnvironmentDropsNamedInstanceURLs extends the card 0429-
// 032 build isolation to the named-instance connection URLs the stack projects:
// DATABASE_<INSTANCE>_URL, REDIS_<INSTANCE>_URL and VALKEY_<INSTANCE>_URL must
// stay out of the image-build environment exactly like the base keys, while a
// non-credential workload value still reaches it.
func TestComposeBuildChildEnvironmentDropsNamedInstanceURLs(t *testing.T) {
	got, _ := (&Compose{}).composeBuildChildEnvironment(map[string]string{
		"DATABASE_ORDERS_URL": "postgres://u:s3cret-orders@db:5432/orders",
		"VALKEY_HISTORY_URL":  "valkey://:s3cret-history@cache:6379",
		"REDIS_ORDERS_URL":    "redis://:s3cret-orders@cache:6379",
		"WORKLOAD_APP_MODE":   "workload-value",
	})
	values := map[string]string{}
	for _, entry := range got {
		key, value, _ := strings.Cut(entry, "=")
		values[key] = value
	}
	for _, leaked := range []string{"s3cret-orders", "s3cret-history"} {
		for _, entry := range got {
			if strings.Contains(entry, leaked) {
				t.Fatalf("workload credential value %s reached the image-build environment: %s", leaked, entry)
			}
		}
	}
	for _, dropped := range []string{"DATABASE_ORDERS_URL", "VALKEY_HISTORY_URL", "REDIS_ORDERS_URL"} {
		if _, present := values[dropped]; present {
			t.Fatalf("workload credential %s present in the image-build environment", dropped)
		}
	}
	if values["WORKLOAD_APP_MODE"] != "workload-value" {
		t.Fatal("non-credential workload configuration was dropped from the image-build environment")
	}
}

// TestScrubRuntimeStderrRedactsNamedInstanceAndNamedSecretValues pins that the
// error scrubber redacts the concrete values of named-instance connection URLs
// and arbitrary secrets.required/secrets.optional names, even though their keys
// carry no single predictable credential marker. The credential values are the
// same values the image-build path collects from the declared secret names
// (buildIsolatedWorkloadEnvironment in cmd/baha) and passes through
// credentialValues, so the scrub covers keys with no detectable marker.
func TestScrubRuntimeStderrRedactsNamedInstanceAndNamedSecretValues(t *testing.T) {
	// The credential values the image-build path collects and forwards for
	// defense-in-depth scrubbing; the scrub must redact both.
	credentialValues := []string{
		"postgres://u:s3cret-orders@db:5432/orders", // DATABASE_ORDERS_URL value
		"s3cret-app-key", // APP_KEY value
	}
	scrubbed := scrubRuntimeStderr(
		"error connecting postgres://u:s3cret-orders@db:5432/orders and APP_KEY=s3cret-app-key",
		credentialValues...,
	)
	for _, leaked := range []string{"s3cret-orders", "s3cret-app-key"} {
		if strings.Contains(scrubbed, leaked) {
			t.Fatalf("scrubbed error still contains leaked credential value %q: %s", leaked, scrubbed)
		}
	}
}

func TestComposeBuildChildEnvironmentStillBindsSelectedEngine(t *testing.T) {
	endpoint := "unix:///run/user/1000/docker.sock"
	c := NewDockerCLIBackend("/usr/bin/docker", DockerEngineObservation{Endpoint: endpoint, Mode: "rootless", Verified: true})
	t.Setenv("DOCKER_HOST", "unix:///var/run/docker.sock")

	got, err := c.composeBuildChildEnvironment(map[string]string{
		"WORKLOAD_ONLY_SECRET": "synthetic-workload-only-credential",
		"WORKLOAD_APP_MODE":    "workload-value",
	})
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	for _, entry := range got {
		key, value, _ := strings.Cut(entry, "=")
		values[key] = value
	}
	if _, present := values["WORKLOAD_ONLY_SECRET"]; present {
		t.Fatal("workload-only credential reached the image-build environment")
	}
	if values["WORKLOAD_APP_MODE"] != "workload-value" {
		t.Fatal("non-credential workload configuration was dropped from the image-build environment")
	}
	if values["DOCKER_HOST"] != endpoint {
		t.Fatalf("selected-engine binding missing in build environment: DOCKER_HOST=%q want %q", values["DOCKER_HOST"], endpoint)
	}
	if _, err := c.composeBuildChildEnvironment(map[string]string{"DOCKER_HOST": "unix:///var/run/docker.sock"}); err == nil {
		t.Fatal("application selected another daemon for the image build")
	}
}
