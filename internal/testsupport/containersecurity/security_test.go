package containersecurity

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSameCapabilitiesRequiresExactCapabilitySet(t *testing.T) {
	if !sameCapabilities([]string{"CAP_CHOWN", "SETUID"}, []string{"chown", "cap_setuid"}) {
		t.Fatal("capability names should compare case-insensitively with optional CAP_ prefix")
	}
	for _, actual := range [][]string{
		{"CHOWN"},
		{"CHOWN", "SETUID", "DAC_READ_SEARCH"},
		{"CHOWN", "CHOWN"},
	} {
		if sameCapabilities(actual, []string{"CHOWN", "SETUID"}) {
			t.Fatalf("unexpected capability set accepted: %v", actual)
		}
	}
}

func TestValidateEffectiveCapabilitiesAllowsOnlyExplicitPodmanEntrypointSet(t *testing.T) {
	allowed := []string{"CHOWN", "DAC_READ_SEARCH", "FOWNER", "SETGID", "SETUID"}
	if err := validateEffectiveCapabilities([]string{"CAP_CHOWN", "DAC_READ_SEARCH", "FOWNER", "SETGID", "SETUID"}, allowed); err != nil {
		t.Fatalf("bounded entrypoint capabilities rejected: %v", err)
	}
	for _, actual := range [][]string{
		{"CHOWN", "DAC_READ_SEARCH", "FOWNER", "SETGID"},
		{"CHOWN", "DAC_READ_SEARCH", "FOWNER", "SETGID", "SETUID", "NET_ADMIN"},
	} {
		if err := validateEffectiveCapabilities(actual, allowed); err == nil {
			t.Fatalf("unexpected effective capability set accepted: %v", actual)
		}
	}
	if err := validateEffectiveCapabilities([]string{"CHOWN"}, nil); err == nil {
		t.Fatal("nonempty capability set accepted when no entrypoint allowance is configured")
	}
}

// inspectFixture installs a fake runtime whose inspect emits the given
// record body, returning success for the documented container ls/inspect
// argument pairs. The body is written to a fixture file referenced by an
// absolute path baked into the script, so brackets or quotes in the JSON
// never trigger glob expansion. It returns the command name used so a caller
// can select the runtime contract under test.
func inspectFixture(t *testing.T, runtimeName, body string) string {
	t.Helper()
	root := t.TempDir()
	bodyPath := filepath.Join(root, "inspect.json")
	if err := os.WriteFile(bodyPath, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
case "$*" in
  *"container ls -aq") printf 'fixture\n' ;;
  *"container inspect"*) cat '` + bodyPath + `' ;;
  *) exit 1 ;;
esac
`
	fake := filepath.Join(root, runtimeName)
	if err := os.WriteFile(fake, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("BASEHARBOR_TEST_RUNTIME", runtimeName)
	return runtimeName
}

// TestDockerConfiguredCapabilitySetIsAssertedDirectly keeps the Docker
// fail-closed contract: `docker inspect` reports the exact compose-declared
// cap_add list, so a mismatch must still be rejected.
func TestDockerConfiguredCapabilitySetIsAssertedDirectly(t *testing.T) {
	record := `[{"Config":{},"State":{"Running":true},"HostConfig":{"CapAdd":["CHOWN","DAC_READ_SEARCH"]}}]`
	inspectFixture(t, "docker", record)
	req := Requirements{
		AllowedCapAdd: []string{"CHOWN", "DAC_READ_SEARCH", "FOWNER", "SETGID", "SETUID"},
	}
	if err := VerifyComposeService(context.Background(), "owned", "sql", req); err == nil {
		t.Fatal("Docker configured capability mismatch not rejected")
	}
}

// TestPodmanBypassesConfiguredDeltaInFavorOfEffectiveCaps documents the
// Podman contract: `docker inspect` reports only the runtime-added capability
// delta, not the declared list. The bounded capability property is verified at
// the effective-capability layer, so the configured delta must not abort the
// check when the effective set is exactly the bounded entrypoint set.
func TestPodmanBypassesConfiguredDeltaInFavorOfEffectiveCaps(t *testing.T) {
	record := `[{"Config":{"Labels":{"io.podman.compose.project":"owned","io.podman.compose.service":"sql"}},"State":{"Running":true},"HostConfig":{"CapAdd":["DAC_READ_SEARCH"],"CapDrop":["ALL"],"SecurityOpt":["no-new-privileges:true"]},"EffectiveCaps":["CHOWN","DAC_READ_SEARCH","FOWNER","SETGID","SETUID"]}]`
	inspectFixture(t, "podman", record)
	req := Requirements{
		AllowRootEntrypoint:  true,
		AllowedCapAdd:        []string{"CHOWN", "DAC_READ_SEARCH", "FOWNER", "SETGID", "SETUID"},
		AllowedEffectiveCaps: []string{"CHOWN", "DAC_READ_SEARCH", "FOWNER", "SETGID", "SETUID"},
	}
	if err := VerifyComposeService(context.Background(), "owned", "sql", req); err != nil {
		t.Fatalf("Podman effective capability evidence rejected: %v", err)
	}
}

// TestPodmanForbidsExtraEffectiveCapability keeps the bounded entrypoint
// guarantee: a capability beyond the allowed set is still rejected even under
// Podman, because the effective-capability check enforces an exact match.
func TestPodmanForbidsExtraEffectiveCapability(t *testing.T) {
	record := `[{"Config":{"Labels":{"io.podman.compose.project":"owned","io.podman.compose.service":"sql"}},"State":{"Running":true},"HostConfig":{"CapAdd":["DAC_READ_SEARCH"],"CapDrop":["ALL"],"SecurityOpt":["no-new-privileges:true"]},"EffectiveCaps":["CHOWN","DAC_READ_SEARCH","FOWNER","SETGID","SETUID","NET_ADMIN"]}]`
	inspectFixture(t, "podman", record)
	req := Requirements{
		DropAllCaps:          true,
		AllowRootEntrypoint:  true,
		AllowedCapAdd:        []string{"CHOWN", "DAC_READ_SEARCH", "FOWNER", "SETGID", "SETUID"},
		AllowedEffectiveCaps: []string{"CHOWN", "DAC_READ_SEARCH", "FOWNER", "SETGID", "SETUID"},
	}
	if err := VerifyComposeService(context.Background(), "owned", "sql", req); err == nil {
		t.Fatal("Podman extra effective capability not rejected")
	}
}

// TestPodmanMissingEffectiveCapabilityRejects documents that a bounded
// entrypoint that drops a declared capability fails the exact effective set.
func TestPodmanMissingEffectiveCapabilityRejects(t *testing.T) {
	record := `[{"Config":{"Labels":{"io.podman.compose.project":"owned","io.podman.compose.service":"sql"}},"State":{"Running":true},"HostConfig":{"CapAdd":["DAC_READ_SEARCH"],"CapDrop":["ALL"],"SecurityOpt":["no-new-privileges:true"]},"EffectiveCaps":["CHOWN","DAC_READ_SEARCH","FOWNER","SETGID"]}]`
	inspectFixture(t, "podman", record)
	req := Requirements{
		DropAllCaps:          true,
		AllowRootEntrypoint:  true,
		AllowedCapAdd:        []string{"CHOWN", "DAC_READ_SEARCH", "FOWNER", "SETGID", "SETUID"},
		AllowedEffectiveCaps: []string{"CHOWN", "DAC_READ_SEARCH", "FOWNER", "SETGID", "SETUID"},
	}
	if err := VerifyComposeService(context.Background(), "owned", "sql", req); err == nil {
		t.Fatal("Podman missing effective capability not rejected")
	}
}

func TestPodmanOwnershipUsesInspectedRunningState(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX command fixture")
	}
	root := t.TempDir()
	script := `#!/bin/sh
if [ -n "${XDG_CONFIG_HOME:-}" ] || [ -n "${XDG_DATA_HOME:-}" ]; then exit 2; fi
if [ "${XDG_RUNTIME_DIR:-}" != 'runtime-session' ]; then exit 3; fi
case "$*" in
  'container ls -aq') printf 'live\nstopped\n' ;;
  'container inspect live') printf '%s\n' '[{"Config":{"Labels":{"com.docker.compose.project":"owned","com.docker.compose.service":"sql"}},"State":{"Running":true}}]' ;;
  'container inspect stopped') printf '%s\n' '[{"Config":{"Labels":{"com.docker.compose.project":"owned","com.docker.compose.service":"sql"}},"State":{"Running":false}}]' ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(root, "podman"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("BASEHARBOR_TEST_RUNTIME", "podman")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", "runtime-session")
	id, err := composeServiceContainerID(context.Background(), "owned", "sql")
	if err != nil || id != "live" {
		t.Fatalf("live owned selection: id=%s err=%v", id, err)
	}
	if _, err := composeServiceContainerID(context.Background(), "foreign", "sql"); err == nil {
		t.Fatal("foreign ownership accepted")
	}
}
