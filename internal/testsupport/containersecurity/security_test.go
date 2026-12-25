package containersecurity

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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

// fixtureInspectRecord is the fake runtime inspect payload used by the
// VerifyComposeService contract fixtures below. It mirrors the field shapes
// consumed by the unchanged containersecurity verification.
type fixtureInspectRecord struct {
	State struct {
		Running bool `json:"Running"`
	} `json:"State"`
	Config struct {
		User   string            `json:"User"`
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	HostConfig struct {
		Privileged     bool     `json:"Privileged"`
		ReadonlyRootfs bool     `json:"ReadonlyRootfs"`
		CapAdd         []string `json:"CapAdd"`
		CapDrop        []string `json:"CapDrop"`
		SecurityOpt    []string `json:"SecurityOpt"`
	} `json:"HostConfig"`
	EffectiveCaps []string `json:"EffectiveCaps,omitempty"`
}

func podmanBoundedFixtureRecord() fixtureInspectRecord {
	var record fixtureInspectRecord
	record.State.Running = true
	record.Config.Labels = map[string]string{
		"io.podman.compose.project": "proj",
		"io.podman.compose.service": "sql",
	}
	record.HostConfig.ReadonlyRootfs = true
	record.HostConfig.CapAdd = []string{"CAP_DAC_READ_SEARCH"}
	record.HostConfig.CapDrop = []string{"CAP_DAC_OVERRIDE", "CAP_FSETID", "CAP_KILL", "CAP_NET_BIND_SERVICE", "CAP_SETFCAP", "CAP_SETPCAP", "CAP_SYS_CHROOT"}
	record.HostConfig.SecurityOpt = []string{"no-new-privileges:true"}
	record.EffectiveCaps = []string{"CHOWN", "DAC_READ_SEARCH", "FOWNER", "SETGID", "SETUID"}
	return record
}

func dockerStrictFixtureRecord() fixtureInspectRecord {
	var record fixtureInspectRecord
	record.State.Running = true
	record.Config.User = "postgres"
	record.HostConfig.ReadonlyRootfs = true
	record.HostConfig.CapAdd = []string{"CHOWN", "DAC_READ_SEARCH", "FOWNER", "SETGID", "SETUID"}
	record.HostConfig.CapDrop = []string{"ALL"}
	record.HostConfig.SecurityOpt = []string{"no-new-privileges:true"}
	return record
}

func marshalFixtureRecord(t *testing.T, record fixtureInspectRecord) string {
	t.Helper()
	raw, err := json.Marshal([]fixtureInspectRecord{record})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// runVerifyComposeServiceFixture drives the unchanged VerifyComposeService
// against a fake runtime CLI. The Podman fake enforces the production XDG
// isolation rule (isolated XDG_CONFIG_HOME/XDG_DATA_HOME must not reach the
// engine; XDG_RUNTIME_DIR must be present), matching runtimeCommand.
func runVerifyComposeServiceFixture(t *testing.T, runtimeKind, recordJSON string, req Requirements) error {
	t.Helper()
	root := t.TempDir()
	var script strings.Builder
	script.WriteString("#!/bin/sh\n")
	if runtimeKind == "podman" {
		script.WriteString("if [ -n \"${XDG_CONFIG_HOME:-}\" ] || [ -n \"${XDG_DATA_HOME:-}\" ]; then exit 2; fi\n")
		script.WriteString("if [ -z \"${XDG_RUNTIME_DIR:-}\" ]; then exit 3; fi\n")
		script.WriteString("case \"$*\" in\n")
		script.WriteString("  'info --format {{.Host.Security.Rootless}}') printf 'true' ;;\n")
		script.WriteString("  'container ls -aq') printf '%s\\n' 'live' ;;\n")
	} else {
		script.WriteString("case \"$*\" in\n")
		script.WriteString("  'ps -q --filter label=com.docker.compose.project=proj --filter label=com.docker.compose.service=sql') printf '%s\\n' 'live' ;;\n")
	}
	script.WriteString("  'container inspect live') printf '%s\\n' '" + recordJSON + "' ;;\n")
	script.WriteString("  *) exit 1 ;;\n")
	script.WriteString("esac\n")
	runtimePath := filepath.Join(root, runtimeKind)
	if err := os.WriteFile(runtimePath, []byte(script.String()), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("BASEHARBOR_TEST_RUNTIME", runtimeKind)
	if runtimeKind == "podman" {
		t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	}
	return VerifyComposeService(context.Background(), "proj", "sql", req)
}

// TestVerifyComposeServicePodmanBoundedObservationContract pins the native
// observation contract of rootless Podman 5.7.0 (card 0429-053): the engine
// reports the runtime-added CapAdd delta, the achievable CapDrop list and the
// full effective capability set. The positive case is the proven observation;
// every extra, missing or wrong set fails closed.
func TestVerifyComposeServicePodmanBoundedObservationContract(t *testing.T) {
	boundedReq := Requirements{
		ReadOnlyRootfs:       true,
		DropAllCaps:          true,
		NoNewPrivs:           true,
		AllowRootEntrypoint:  true,
		AllowedCapAdd:        []string{"DAC_READ_SEARCH"},
		AllowedEffectiveCaps: []string{"CHOWN", "DAC_READ_SEARCH", "FOWNER", "SETGID", "SETUID"},
		// RequireCapDropAll stays false: Podman 5.7.0 rootless does not report
		// the configured cap_drop ALL. The exact bounded CapDrop/CapAdd sets
		// are verified separately by the native multi-instance test.
	}
	if err := runVerifyComposeServiceFixture(t, "podman", marshalFixtureRecord(t, podmanBoundedFixtureRecord()), boundedReq); err != nil {
		t.Fatalf("proven bounded observation rejected: %v", err)
	}

	for name, fixture := range map[string]struct {
		mutate  func(*fixtureInspectRecord)
		wantErr string
	}{
		"extra CapAdd": {
			mutate:  func(r *fixtureInspectRecord) { r.HostConfig.CapAdd = append(r.HostConfig.CapAdd, "CAP_NET_RAW") },
			wantErr: "adds unexpected Linux capabilities",
		},
		"missing CapAdd": {
			mutate:  func(r *fixtureInspectRecord) { r.HostConfig.CapAdd = nil },
			wantErr: "adds unexpected Linux capabilities",
		},
		"wrong CapAdd": {
			mutate:  func(r *fixtureInspectRecord) { r.HostConfig.CapAdd = []string{"CAP_CHOWN"} },
			wantErr: "adds unexpected Linux capabilities",
		},
		"missing effective capability": {
			mutate:  func(r *fixtureInspectRecord) { r.EffectiveCaps = r.EffectiveCaps[:len(r.EffectiveCaps)-1] },
			wantErr: "unexpected effective capabilities",
		},
		"extra effective capability": {
			mutate:  func(r *fixtureInspectRecord) { r.EffectiveCaps = append(r.EffectiveCaps, "NET_ADMIN") },
			wantErr: "unexpected effective capabilities",
		},
		"writable rootfs": {
			mutate:  func(r *fixtureInspectRecord) { r.HostConfig.ReadonlyRootfs = false },
			wantErr: "root filesystem is writable",
		},
		"missing no-new-privileges": {
			mutate:  func(r *fixtureInspectRecord) { r.HostConfig.SecurityOpt = nil },
			wantErr: "does not enable no-new-privileges",
		},
		"privileged": {
			mutate:  func(r *fixtureInspectRecord) { r.HostConfig.Privileged = true },
			wantErr: "is privileged",
		},
	} {
		record := podmanBoundedFixtureRecord()
		fixture.mutate(&record)
		err := runVerifyComposeServiceFixture(t, "podman", marshalFixtureRecord(t, record), boundedReq)
		if err == nil {
			t.Fatalf("%s accepted for bounded Podman observation", name)
		}
		if !strings.Contains(err.Error(), fixture.wantErr) {
			t.Fatalf("%s failed with %q, want %q", name, err, fixture.wantErr)
		}
	}

	// The bounded CapDrop list must NOT satisfy the configured cap_drop ALL
	// assertion; this is why the strict RequireCapDropAll contract cannot be
	// applied blindly to the bounded observation.
	strictReq := boundedReq
	strictReq.RequireCapDropAll = true
	err := runVerifyComposeServiceFixture(t, "podman", marshalFixtureRecord(t, podmanBoundedFixtureRecord()), strictReq)
	if err == nil || !strings.Contains(err.Error(), "does not configure cap_drop ALL") {
		t.Fatalf("bounded CapDrop list vs cap_drop ALL assertion: err=%v", err)
	}
}

// TestVerifyComposeServiceDockerStrictContract pins the unchanged Docker
// contract (card 0429-053): HostConfig.CapAdd carries the exact configured
// list, cap_drop ALL is asserted on any runtime via RequireCapDropAll, and
// every extra, missing or privileged deviation fails closed.
func TestVerifyComposeServiceDockerStrictContract(t *testing.T) {
	strictReq := Requirements{
		ReadOnlyRootfs:      true,
		DropAllCaps:         true,
		NoNewPrivs:          true,
		AllowRootEntrypoint: true,
		AllowedCapAdd:       []string{"CHOWN", "DAC_READ_SEARCH", "FOWNER", "SETGID", "SETUID"},
		RequireCapDropAll:   true,
	}
	if err := runVerifyComposeServiceFixture(t, "docker", marshalFixtureRecord(t, dockerStrictFixtureRecord()), strictReq); err != nil {
		t.Fatalf("strict Docker observation rejected: %v", err)
	}

	for name, fixture := range map[string]struct {
		mutate   func(*fixtureInspectRecord)
		wantErr  string
		denyRoot bool
	}{
		"extra CapAdd": {
			mutate:  func(r *fixtureInspectRecord) { r.HostConfig.CapAdd = append(r.HostConfig.CapAdd, "NET_RAW") },
			wantErr: "adds unexpected Linux capabilities",
		},
		"missing CapAdd": {
			mutate:  func(r *fixtureInspectRecord) { r.HostConfig.CapAdd = r.HostConfig.CapAdd[:len(r.HostConfig.CapAdd)-1] },
			wantErr: "adds unexpected Linux capabilities",
		},
		"missing cap_drop ALL": {
			mutate:  func(r *fixtureInspectRecord) { r.HostConfig.CapDrop = nil },
			wantErr: "does not drop ALL capabilities",
		},
		"wrong cap_drop": {
			mutate:  func(r *fixtureInspectRecord) { r.HostConfig.CapDrop = []string{"NET_RAW"} },
			wantErr: "does not drop ALL capabilities",
		},
		"writable rootfs": {
			mutate:  func(r *fixtureInspectRecord) { r.HostConfig.ReadonlyRootfs = false },
			wantErr: "root filesystem is writable",
		},
		"missing no-new-privileges": {
			mutate:  func(r *fixtureInspectRecord) { r.HostConfig.SecurityOpt = nil },
			wantErr: "does not enable no-new-privileges",
		},
		"privileged": {
			mutate:  func(r *fixtureInspectRecord) { r.HostConfig.Privileged = true },
			wantErr: "is privileged",
		},
		"root entrypoint without allowance": {
			mutate:   func(r *fixtureInspectRecord) { r.Config.User = "root" },
			wantErr:  "runs as root",
			denyRoot: true,
		},
	} {
		record := dockerStrictFixtureRecord()
		fixture.mutate(&record)
		req := strictReq
		if fixture.denyRoot {
			req.AllowRootEntrypoint = false
		}
		err := runVerifyComposeServiceFixture(t, "docker", marshalFixtureRecord(t, record), req)
		if err == nil {
			t.Fatalf("%s accepted for strict Docker observation", name)
		}
		if !strings.Contains(err.Error(), fixture.wantErr) {
			t.Fatalf("%s failed with %q, want %q", name, err, fixture.wantErr)
		}
	}
}
