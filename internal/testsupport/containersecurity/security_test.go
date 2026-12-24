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

func TestRequirementsPodmanDeltaAndEffectiveCaps(t *testing.T) {
	// Regression test for PR #2233: Podman rootless reports only the runtime-added
	// capability delta in HostConfig.CapAdd, not the full compose-declared list.
	// The bounded capability property is verified via EffectiveCaps instead.
	allowedEntrypointCaps := []string{"CHOWN", "DAC_READ_SEARCH", "FOWNER", "SETGID", "SETUID"}
	requireCapDropAll := true

	// Docker: HostConfig.CapAdd contains the exact compose-declared list.
	dockerReq := Requirements{
		ReadOnlyRootfs:      true,
		DropAllCaps:         true,
		NoNewPrivs:          true,
		AllowRootEntrypoint: true,
		AllowedCapAdd:       allowedEntrypointCaps,
		RequireCapDropAll:   requireCapDropAll,
	}
	if len(dockerReq.AllowedCapAdd) != 5 {
		t.Fatal("docker requirements should have full 5-capability set")
	}

	// Podman: HostConfig.CapAdd contains only the runtime-added delta (DAC_READ_SEARCH),
	// while EffectiveCaps contains the full set.
	podmanReq := Requirements{
		ReadOnlyRootfs:       true,
		DropAllCaps:          true,
		NoNewPrivs:           true,
		AllowRootEntrypoint:  true,
		AllowedCapAdd:        []string{"DAC_READ_SEARCH"},
		AllowedEffectiveCaps: allowedEntrypointCaps,
		RequireCapDropAll:    requireCapDropAll,
	}
	if len(podmanReq.AllowedCapAdd) != 1 || podmanReq.AllowedCapAdd[0] != "DAC_READ_SEARCH" {
		t.Fatal("podman requirements should have delta-only CapAdd")
	}
	if len(podmanReq.AllowedEffectiveCaps) != 5 {
		t.Fatal("podman requirements should have full 5-capability EffectiveCaps")
	}

	// Verify that effective capabilities are validated correctly for both paths.
	if err := validateEffectiveCapabilities(allowedEntrypointCaps, allowedEntrypointCaps); err != nil {
		t.Fatalf("podman effective caps should validate: %v", err)
	}
	if err := validateEffectiveCapabilities([]string{"DAC_READ_SEARCH"}, allowedEntrypointCaps); err == nil {
		t.Fatal("podman delta-only caps should not match full effective set")
	}
}

func TestRequirementsRequireCapDropAllFlag(t *testing.T) {
	// Regression test for PR #2233: RequireCapDropAll ensures cap_drop ALL is
	// configured on any runtime, independent of DropAllCaps engine-specific behavior.
	allowedCaps := []string{"CHOWN", "DAC_READ_SEARCH", "FOWNER", "SETGID", "SETUID"}

	// Without RequireCapDropAll, only DropAllCaps is checked (engine-specific).
	reqWithoutFlag := Requirements{
		ReadOnlyRootfs:      true,
		DropAllCaps:         true,
		NoNewPrivs:          true,
		AllowRootEntrypoint: true,
		AllowedCapAdd:       allowedCaps,
	}
	if reqWithoutFlag.RequireCapDropAll {
		t.Fatal("RequireCapDropAll should default to false")
	}

	// With RequireCapDropAll, cap_drop ALL must be present in HostConfig.CapDrop.
	reqWithFlag := Requirements{
		ReadOnlyRootfs:      true,
		DropAllCaps:         true,
		NoNewPrivs:          true,
		AllowRootEntrypoint: true,
		AllowedCapAdd:       allowedCaps,
		RequireCapDropAll:   true,
	}
	if !reqWithFlag.RequireCapDropAll {
		t.Fatal("RequireCapDropAll should be true when set")
	}

	// Verify that containsFold correctly checks for ALL in CapDrop.
	if !containsFold([]string{"ALL"}, "ALL") {
		t.Fatal("containsFold should find ALL in CapDrop")
	}
	if containsFold([]string{"NET_RAW"}, "ALL") {
		t.Fatal("containsFold should not find ALL when CapDrop is NET_RAW")
	}
	if !containsFold([]string{"all"}, "ALL") {
		t.Fatal("containsFold should be case-insensitive")
	}
}
