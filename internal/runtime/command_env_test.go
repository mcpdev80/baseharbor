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
