package application

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/providers/runtime/podman"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/testsupport/containersecurity"
	testruntime "github.com/mcpdev80/baseharbor/internal/testsupport/runtimeprovider"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

func TestMultiInstanceComposeLifecycleInCI(t *testing.T) {
	if os.Getenv("BASEHARBOR_CI_RUNTIME_INTEGRATION") != "1" && os.Getenv("BASEHARBOR_RUNTIME_SECURITY_ACCEPTANCE") != "1" {
		t.Skip("real multi-instance runtime verification requires BASEHARBOR_CI_RUNTIME_INTEGRATION=1 or BASEHARBOR_RUNTIME_SECURITY_ACCEPTANCE=1")
	}
	t.Setenv(ProviderScopeEnv(capability.ProviderPostgreSQL), string(capability.ScopeApplication))
	t.Setenv(ProviderScopeEnv(capability.ProviderValkey), string(capability.ScopeApplication))
	// Each instance must use its container credential, independent of host interpolation.
	t.Setenv("VALKEY_PASSWORD", "host-value-must-not-be-used-by-instance")

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	compose, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatalf("detect compose: %v", err)
	}

	store := Store{Root: filepath.Join(t.TempDir(), "apps")}
	m := New(fmt.Sprintf("multi-ci-%d", os.Getpid()), "dev", false, false, false)
	m = WithSQLInstances(m, "primary", "analytics")
	m = WithCacheInstances(m, "cache", "sessions")
	files, err := EnsureRuntime(ctx, serviceissuer.New(t), store, m)
	if err != nil {
		t.Fatal(err)
	}
	project := files.Project
	if err := compose.ConfigProject(ctx, project, files.Compose, files.Env); err != nil {
		t.Fatalf("validate generated multi-instance compose: %v", err)
	}
	if err := compose.UpProject(ctx, project, files.Compose, files.Env); err != nil {
		t.Fatalf("start multi-instance runtime: %v", err)
	}
	defer func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cleanupCancel()
		if err := compose.DestroyProject(cleanupCtx, project, files.Compose, files.Env); err != nil {
			t.Errorf("destroy multi-instance runtime: %v", err)
		}
	}()

	network := bhruntime.ProjectResource{Kind: "network", Name: ApplicationBackendNetworkName(m)}
	exists, err := compose.InspectProjectResource(ctx, project, network)
	if err != nil {
		t.Fatalf("inspect application backend network: %v", err)
	}
	if !exists {
		t.Fatalf("application backend network %s was not created", network.Name)
	}

	deadline := time.Now().Add(45 * time.Second)
	for {
		err = VerifyPostgresRuntime(ctx, compose, m, files)
		if err == nil {
			err = VerifyValkeyRuntime(ctx, compose, m, files)
		}
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("multi-instance runtime never became ready: %v", err)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("multi-instance runtime verification timed out: %v", ctx.Err())
		case <-time.After(time.Second):
		}
	}

	running, err := compose.RunningServicesProject(ctx, project, files.Compose, files.Env)
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(running)
	want := []string{"postgres-analytics", "postgres-primary", "valkey-cache", "valkey-cache-access", "valkey-sessions", "valkey-sessions-access"}
	if len(running) != len(want) {
		t.Fatalf("unexpected running services: got %#v want %#v", running, want)
	}
	// Engine-specific capability observation selection (card 0429-053). Podman
	// 5.7.0 rootless reports a bounded capability delta in HostConfig instead of
	// the configured cap_drop ALL and full cap_add lists. The selection is
	// derived from the actual engine identity; every other engine or version
	// keeps the strict configured cap_drop ALL assertion.
	podmanBoundedObservation := false
	if os.Getenv("BASEHARBOR_TEST_RUNTIME") == "podman" {
		observation, err := observePodmanEngine(ctx)
		if err != nil {
			t.Fatalf("observe Podman engine identity: %v", err)
		}
		podmanBoundedObservation = boundedPodmanCapabilityObservation(observation)
	}
	for i := range want {
		if running[i] != want[i] {
			t.Fatalf("unexpected running services: got %#v want %#v", running, want)
		}
		if want[i] == "postgres-analytics" || want[i] == "postgres-primary" {
			// The official postgres image starts its entrypoint as root to
			// initialize the data directory, then drops to the unprivileged
			// postgres user before launching the server. The running server is
			// verified to run non-root with no-new-privileges and zero effective
			// capabilities below.
			//
			// Layered capability verification (card 0429-053), without relaxing
			// any security property:
			// 1. Generated Compose artifact: cap_drop ALL, exactly the five
			//    declared cap_add entries, read_only and no-new-privileges.
			// 2. Podman realization: the rendered Quadlet unit and the installed
			//    unit file carry DropCapability=all, exactly the five declared
			//    AddCapability entries, ReadOnly=true and NoNewPrivileges=true.
			// 3. Native observation: Docker reports the configured lists and is
			//    verified with RequireCapDropAll. Podman 5.7.0 rootless reports
			//    the bounded delta; its exact observed CapDrop/CapAdd sets are
			//    verified and the full effective capability set is asserted
			//    through the unchanged containersecurity.VerifyComposeService
			//    API. Every other engine or Podman version keeps the strict
			//    RequireCapDropAll contract.
			allowedEntrypointCaps := []string{"CHOWN", "DAC_READ_SEARCH", "FOWNER", "SETGID", "SETUID"}
			if err := verifyGeneratedComposeDeclaredSecurity(files.Compose, want[i], allowedEntrypointCaps); err != nil {
				t.Fatalf("%s generated compose declared security: %v", want[i], err)
			}
			requirements := containersecurity.Requirements{
				ReadOnlyRootfs:      true,
				DropAllCaps:         true,
				NoNewPrivs:          true,
				AllowRootEntrypoint: true,
				AllowedCapAdd:       allowedEntrypointCaps,
				RequireCapDropAll:   true,
			}
			if os.Getenv("BASEHARBOR_TEST_RUNTIME") == "podman" {
				if err := verifyPodmanQuadletDeclaredSecurity(project, files, want[i], allowedEntrypointCaps); err != nil {
					t.Fatalf("%s quadlet declared security: %v", want[i], err)
				}
				if podmanBoundedObservation {
					// Podman 5.7.0 rootless: verify the exact observed native
					// capability sets before the effective-capability contract.
					native, err := inspectPodmanNativeCapabilitySets(ctx, project, files, want[i])
					if err != nil {
						t.Fatalf("%s native capability observation: %v", want[i], err)
					}
					if err := verifyPodmanBoundedNativeSets(native); err != nil {
						t.Fatalf("%s bounded native capability sets: %v", want[i], err)
					}
					requirements.AllowedCapAdd = []string{"DAC_READ_SEARCH"}
					requirements.AllowedEffectiveCaps = allowedEntrypointCaps
					requirements.RequireCapDropAll = false
				}
				// Otherwise the strict RequireCapDropAll contract above remains.
			}
			if err := containersecurity.VerifyComposeService(ctx, project, want[i], requirements); err != nil {
				t.Fatalf("%s runtime security: %v", want[i], err)
			}
			const processSecurity = `seen=0
for status in /proc/[0-9]*/status; do
  [ -r "$status" ] || continue
  name=$(awk '$1 == "Name:" { print $2; exit }' "$status" 2>/dev/null) || continue
  case "$name" in postgres*) ;; *) continue ;; esac
  uid_state=$(awk '$1 == "Uid:" {
    if ($2 == "0" || $3 == "0" || $4 == "0" || $5 == "0") print "root"
    else print "nonroot"
    exit
  }' "$status" 2>/dev/null) || continue
  caps=$(awk '$1 == "CapEff:" { print $2; exit }' "$status" 2>/dev/null) || continue
  nnp=$(awk '$1 == "NoNewPrivs:" { print $2; exit }' "$status" 2>/dev/null) || continue
  [ -n "$uid_state" ] && [ -n "$caps" ] && [ -n "$nnp" ] || continue
  seen=1
  [ "$uid_state" = "nonroot" ] || exit 1
  [ "$nnp" = "1" ] || exit 1
  case "$caps" in *[!0]*) exit 1 ;; esac
done
			[ "$seen" = "1" ]`
			if _, err := compose.ExecProject(ctx, project, files.Compose, files.Env, want[i], "sh", "-ec", processSecurity); err != nil {
				t.Fatalf("%s postgres server must run non-root with no-new-privileges and zero effective capabilities: %v", want[i], err)
			}
			continue
		}
		if err := containersecurity.VerifyComposeService(ctx, project, want[i], containersecurity.Requirements{
			ReadOnlyRootfs: true, DropAllCaps: true, NoNewPrivs: true,
		}); err != nil {
			t.Fatalf("%s runtime security: %v", want[i], err)
		}
	}
}

// podmanBoundedCapabilityVersion is the only Podman version whose rootless
// engine observation is proven to report the bounded capability delta instead
// of the configured cap_drop ALL and full cap_add lists (card 0429-053 native
// evidence on rootless Podman 5.7.0). Any other version keeps the strict
// configured contract.
const podmanBoundedCapabilityVersion = "5.7.0"

type podmanEngineObservation struct {
	Version  string
	Rootless bool
}

// podmanObservationEnv matches the production runtime adapter rule used by
// containersecurity.runtimeCommand: the isolated CI XDG paths must not select
// a different rootless Podman store. XDG_RUNTIME_DIR is kept because it
// identifies the actual user session and runtime socket.
func podmanObservationEnv() []string {
	env := []string{}
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "XDG_CONFIG_HOME=") || strings.HasPrefix(entry, "XDG_DATA_HOME=") {
			continue
		}
		env = append(env, entry)
	}
	return env
}

func observePodmanEngine(ctx context.Context) (podmanEngineObservation, error) {
	cmd := exec.CommandContext(ctx, "podman", "info", "--format", "json")
	cmd.Env = podmanObservationEnv()
	raw, err := cmd.Output()
	if err != nil {
		return podmanEngineObservation{}, fmt.Errorf("podman info --format json: %w", err)
	}
	return parsePodmanEngineObservation(raw)
}

func parsePodmanEngineObservation(raw []byte) (podmanEngineObservation, error) {
	var info struct {
		Version struct {
			Version string `json:"Version"`
		} `json:"version"`
		Host struct {
			Security struct {
				Rootless bool `json:"rootless"`
			} `json:"security"`
		} `json:"host"`
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		return podmanEngineObservation{}, fmt.Errorf("decode podman info: %w", err)
	}
	return podmanEngineObservation{Version: info.Version.Version, Rootless: info.Host.Security.Rootless}, nil
}

// boundedPodmanCapabilityObservation is true only for the proven Podman 5.7.0
// rootless observation semantics. Missing or unknown engine evidence never
// selects the bounded contract; it fails closed to the strict assertion.
func boundedPodmanCapabilityObservation(observation podmanEngineObservation) bool {
	return observation.Version == podmanBoundedCapabilityVersion && observation.Rootless
}

type nativeCapabilityObservation struct {
	CapAdd  []string
	CapDrop []string
}

// The exact native capability sets observed on rootless Podman 5.7.0 for the
// generated postgres service (cap_drop ALL plus the five declared cap_add
// entries). Podman reports the achievable drop list and the runtime-added
// delta instead of the configured values; any deviation is rejected.
var podmanBoundedNativeCapAdd = []string{"DAC_READ_SEARCH"}

var podmanBoundedNativeCapDrop = []string{"DAC_OVERRIDE", "FSETID", "KILL", "NET_BIND_SERVICE", "SETFCAP", "SETPCAP", "SYS_CHROOT"}

func inspectPodmanNativeCapabilitySets(ctx context.Context, project string, files RuntimeFiles, service string) (nativeCapabilityObservation, error) {
	rendered, err := podman.RenderComposeProjectQuadlets(files.Compose, files.Env, project)
	if err != nil {
		return nativeCapabilityObservation{}, fmt.Errorf("render quadlet project for container identity: %w", err)
	}
	containerName := strings.TrimSpace(rendered.Containers[service])
	if containerName == "" {
		return nativeCapabilityObservation{}, fmt.Errorf("no rendered container name for %s/%s", project, service)
	}
	cmd := exec.CommandContext(ctx, "podman", "container", "inspect", containerName)
	cmd.Env = podmanObservationEnv()
	raw, err := cmd.Output()
	if err != nil {
		return nativeCapabilityObservation{}, fmt.Errorf("inspect %s: %w", containerName, err)
	}
	var records []struct {
		HostConfig struct {
			CapAdd  []string `json:"CapAdd"`
			CapDrop []string `json:"CapDrop"`
		} `json:"HostConfig"`
	}
	if err := json.Unmarshal(raw, &records); err != nil {
		return nativeCapabilityObservation{}, fmt.Errorf("decode inspect for %s: %w", containerName, err)
	}
	if len(records) != 1 {
		return nativeCapabilityObservation{}, fmt.Errorf("inspect for %s returned %d records", containerName, len(records))
	}
	return nativeCapabilityObservation{CapAdd: records[0].HostConfig.CapAdd, CapDrop: records[0].HostConfig.CapDrop}, nil
}

func verifyPodmanBoundedNativeSets(native nativeCapabilityObservation) error {
	if !sameExactCapabilitySet(native.CapDrop, podmanBoundedNativeCapDrop) {
		return fmt.Errorf("podman bounded CapDrop %v does not match the exact observed set %v", native.CapDrop, podmanBoundedNativeCapDrop)
	}
	if !sameExactCapabilitySet(native.CapAdd, podmanBoundedNativeCapAdd) {
		return fmt.Errorf("podman bounded CapAdd %v does not match the exact observed set %v", native.CapAdd, podmanBoundedNativeCapAdd)
	}
	return nil
}

func normalizeObservedCapability(value string) string {
	return strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(value)), "CAP_")
}

// sameExactCapabilitySet requires the exact capability set: no missing and no
// extra entries, independent of order, case and the optional CAP_ prefix that
// Podman reports in inspect output.
func sameExactCapabilitySet(actual, expected []string) bool {
	if len(actual) != len(expected) {
		return false
	}
	seen := make(map[string]bool, len(expected))
	for _, capability := range expected {
		seen[normalizeObservedCapability(capability)] = true
	}
	for _, capability := range actual {
		name := normalizeObservedCapability(capability)
		if !seen[name] {
			return false
		}
		delete(seen, name)
	}
	return len(seen) == 0
}

// verifyGeneratedComposeDeclaredSecurity verifies the generated Compose
// artifact that both engines consume: the postgres service declares cap_drop
// ALL, exactly the five declared cap_add entries, read_only and
// no-new-privileges. Missing or altered declarations fail closed.
func verifyGeneratedComposeDeclaredSecurity(composePath, service string, allowedEntrypointCaps []string) error {
	data, err := os.ReadFile(composePath)
	if err != nil {
		return fmt.Errorf("read generated compose %s: %w", composePath, err)
	}
	var document struct {
		Services map[string]struct {
			CapDrop     []string `yaml:"cap_drop"`
			CapAdd      []string `yaml:"cap_add"`
			ReadOnly    *bool    `yaml:"read_only"`
			SecurityOpt []string `yaml:"security_opt"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(data, &document); err != nil {
		return fmt.Errorf("decode generated compose %s: %w", composePath, err)
	}
	serviceConfig, ok := document.Services[service]
	if !ok {
		return fmt.Errorf("generated compose has no service %q", service)
	}
	if len(serviceConfig.CapDrop) != 1 || !strings.EqualFold(strings.TrimSpace(serviceConfig.CapDrop[0]), "ALL") {
		return fmt.Errorf("%s compose cap_drop %v is not exactly [ALL]", service, serviceConfig.CapDrop)
	}
	if !sameExactCapabilitySet(serviceConfig.CapAdd, allowedEntrypointCaps) {
		return fmt.Errorf("%s compose cap_add %v does not match the exact declared set %v", service, serviceConfig.CapAdd, allowedEntrypointCaps)
	}
	if serviceConfig.ReadOnly == nil || !*serviceConfig.ReadOnly {
		return fmt.Errorf("%s compose read_only is not true", service)
	}
	if !composeSecurityOptEnablesNoNewPrivileges(serviceConfig.SecurityOpt) {
		return fmt.Errorf("%s compose security_opt %v does not enable no-new-privileges", service, serviceConfig.SecurityOpt)
	}
	return nil
}

func composeSecurityOptEnablesNoNewPrivileges(options []string) bool {
	for _, option := range options {
		trimmed := strings.TrimSpace(option)
		if strings.EqualFold(trimmed, "no-new-privileges:true") || strings.EqualFold(trimmed, "no-new-privileges") {
			return true
		}
	}
	return false
}

// verifyPodmanQuadletDeclaredSecurity verifies the Podman realization of the
// generated Compose artifact: the freshly rendered Quadlet unit and the
// installed unit file (~/.config/containers/systemd/<project>-<service>.container)
// both carry DropCapability=all, exactly the five declared AddCapability
// entries, ReadOnly=true and NoNewPrivileges=true.
func verifyPodmanQuadletDeclaredSecurity(project string, files RuntimeFiles, service string, allowedEntrypointCaps []string) error {
	rendered, err := podman.RenderComposeProjectQuadlets(files.Compose, files.Env, project)
	if err != nil {
		return fmt.Errorf("render quadlet project: %w", err)
	}
	unitName := strings.TrimSuffix(rendered.ServiceUnits[service], ".service") + ".container"
	renderedContent, ok := rendered.Files[unitName]
	if !ok {
		return fmt.Errorf("rendered quadlet project has no unit file %q for %s", unitName, service)
	}
	if err := verifyQuadletUnitDeclaredSecurity(renderedContent, "rendered quadlet unit "+unitName, allowedEntrypointCaps); err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home directory for installed quadlet units: %w", err)
	}
	installedPath := filepath.Join(home, ".config", "containers", "systemd", unitName)
	installed, err := os.ReadFile(installedPath)
	if err != nil {
		return fmt.Errorf("read installed quadlet unit %s: %w", installedPath, err)
	}
	return verifyQuadletUnitDeclaredSecurity(string(installed), "installed quadlet unit "+installedPath, allowedEntrypointCaps)
}

func verifyQuadletUnitDeclaredSecurity(content, source string, allowedEntrypointCaps []string) error {
	var (
		dropAllCount    int
		extraDrops      []string
		addCapabilities []string
		readOnly        string
		noNewPrivs      string
	)
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, found := strings.Cut(line, "=")
		if !found {
			continue
		}
		switch strings.TrimSpace(key) {
		case "DropCapability":
			value = strings.TrimSpace(value)
			if strings.EqualFold(value, "all") {
				dropAllCount++
			} else {
				extraDrops = append(extraDrops, value)
			}
		case "AddCapability":
			addCapabilities = append(addCapabilities, strings.TrimSpace(value))
		case "ReadOnly":
			readOnly = strings.TrimSpace(value)
		case "NoNewPrivileges":
			noNewPrivs = strings.TrimSpace(value)
		}
	}
	if dropAllCount != 1 {
		return fmt.Errorf("%s does not declare exactly one DropCapability=all", source)
	}
	if len(extraDrops) != 0 {
		return fmt.Errorf("%s declares unexpected DropCapability entries %v", source, extraDrops)
	}
	if !sameExactCapabilitySet(addCapabilities, allowedEntrypointCaps) {
		return fmt.Errorf("%s AddCapability %v does not match the exact declared set %v", source, addCapabilities, allowedEntrypointCaps)
	}
	if !strings.EqualFold(readOnly, "true") {
		return fmt.Errorf("%s does not set ReadOnly=true", source)
	}
	if !strings.EqualFold(noNewPrivs, "true") {
		return fmt.Errorf("%s does not set NoNewPrivileges=true", source)
	}
	return nil
}

// The tests below are pure unit regressions for the card 0429-053 observation
// contract. They run in ordinary unit CI (no native runtime required) and pin
// the selection matrix and the exact positive/forbidden-extra/missing sets.

func TestPodmanCapabilityObservationSelectionMatrix(t *testing.T) {
	bounded := podmanEngineObservation{Version: "5.7.0", Rootless: true}
	if !boundedPodmanCapabilityObservation(bounded) {
		t.Fatal("Podman 5.7.0 rootless must select the bounded observation contract")
	}
	for _, observation := range []podmanEngineObservation{
		{Version: "5.7.0", Rootless: false},
		{Version: "5.6.1", Rootless: true},
		{Version: "5.8.0", Rootless: true},
		{Version: "", Rootless: false},
		{Version: "5.7.0", Rootless: false},
	} {
		if boundedPodmanCapabilityObservation(observation) {
			t.Fatalf("observation %+v must not select the bounded contract", observation)
		}
	}
}

func TestParsePodmanEngineObservation(t *testing.T) {
	observation, err := parsePodmanEngineObservation([]byte(`{"version":{"Version":"5.7.0","GitCommit":"abc"},"host":{"security":{"rootless":true}}}`))
	if err != nil {
		t.Fatalf("parse proven engine fixture: %v", err)
	}
	if observation.Version != "5.7.0" || !observation.Rootless {
		t.Fatalf("unexpected engine fixture observation: %+v", observation)
	}
	rootful, err := parsePodmanEngineObservation([]byte(`{"version":{"Version":"5.7.0"},"host":{"security":{"rootless":false}}}`))
	if err != nil {
		t.Fatalf("parse rootful fixture: %v", err)
	}
	if rootful.Version != "5.7.0" || rootful.Rootless {
		t.Fatalf("unexpected rootful fixture observation: %+v", rootful)
	}
	if _, err := parsePodmanEngineObservation([]byte(`not json`)); err == nil {
		t.Fatal("malformed podman info accepted")
	}
	// Missing fields fail closed: no bounded selection without proven evidence.
	empty, err := parsePodmanEngineObservation([]byte(`{}`))
	if err != nil {
		t.Fatalf("parse empty object: %v", err)
	}
	if boundedPodmanCapabilityObservation(empty) {
		t.Fatal("empty podman info selected the bounded contract")
	}
}

func TestPodmanBoundedNativeSetsRequireExactObservation(t *testing.T) {
	// Positive: the exact observed sets, as reported with CAP_ prefixes and
	// arbitrary order by Podman 5.7.0 rootless inspect.
	if err := verifyPodmanBoundedNativeSets(nativeCapabilityObservation{
		CapAdd:  []string{"CAP_DAC_READ_SEARCH"},
		CapDrop: []string{"CAP_SYS_CHROOT", "CAP_DAC_OVERRIDE", "CAP_KILL", "CAP_SETPCAP", "CAP_FSETID", "CAP_NET_BIND_SERVICE", "CAP_SETFCAP"},
	}); err != nil {
		t.Fatalf("exact observed native sets rejected: %v", err)
	}
	for name, native := range map[string]nativeCapabilityObservation{
		"extra CapAdd": {
			CapAdd:  []string{"CAP_DAC_READ_SEARCH", "CAP_NET_RAW"},
			CapDrop: podmanBoundedNativeCapDrop,
		},
		"missing CapAdd": {
			CapAdd:  nil,
			CapDrop: podmanBoundedNativeCapDrop,
		},
		"wrong CapAdd": {
			CapAdd:  []string{"CAP_CHOWN"},
			CapDrop: podmanBoundedNativeCapDrop,
		},
		"extra CapDrop": {
			CapAdd:  podmanBoundedNativeCapAdd,
			CapDrop: append(append([]string{}, podmanBoundedNativeCapDrop...), "CAP_NET_RAW"),
		},
		"missing CapDrop": {
			CapAdd:  podmanBoundedNativeCapAdd,
			CapDrop: podmanBoundedNativeCapDrop[:6],
		},
		"duplicate CapDrop": {
			CapAdd:  podmanBoundedNativeCapAdd,
			CapDrop: append(append([]string{}, podmanBoundedNativeCapDrop[:6]...), "CAP_KILL"),
		},
	} {
		if err := verifyPodmanBoundedNativeSets(native); err == nil {
			t.Fatalf("%s accepted for bounded native sets", name)
		}
	}
}

func writeComposeFixture(t *testing.T, service, capDrop, capAdd, readOnly, securityOpt string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "compose.yaml")
	content := "services:\n  " + service + ":\n    image: docker.io/library/postgres:18-alpine\n"
	if capDrop != "" {
		content += "    cap_drop: [" + capDrop + "]\n"
	}
	if capAdd != "" {
		content += "    cap_add: [" + capAdd + "]\n"
	}
	if readOnly != "" {
		content += "    read_only: " + readOnly + "\n"
	}
	if securityOpt != "" {
		content += "    security_opt: [" + securityOpt + "]\n"
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestGeneratedComposeDeclaredSecurity(t *testing.T) {
	caps := "\"CHOWN\", \"DAC_READ_SEARCH\", \"FOWNER\", \"SETGID\", \"SETUID\""
	allowed := []string{"CHOWN", "DAC_READ_SEARCH", "FOWNER", "SETGID", "SETUID"}
	path := writeComposeFixture(t, "postgres-primary", "\"ALL\"", caps, "true", "\"no-new-privileges:true\"")
	if err := verifyGeneratedComposeDeclaredSecurity(path, "postgres-primary", allowed); err != nil {
		t.Fatalf("generated compose declared security rejected: %v", err)
	}
	for name, fixture := range map[string]struct{ capDrop, capAdd, readOnly, securityOpt string }{
		"missing cap_drop":     {capAdd: caps, readOnly: "true", securityOpt: "\"no-new-privileges:true\""},
		"wrong cap_drop":       {capDrop: "\"NET_RAW\"", capAdd: caps, readOnly: "true", securityOpt: "\"no-new-privileges:true\""},
		"missing cap_add":      {capDrop: "\"ALL\"", readOnly: "true", securityOpt: "\"no-new-privileges:true\""},
		"extra cap_add":        {capDrop: "\"ALL\"", capAdd: caps + ", \"NET_RAW\"", readOnly: "true", securityOpt: "\"no-new-privileges:true\""},
		"short cap_add":        {capDrop: "\"ALL\"", capAdd: "\"CHOWN\", \"DAC_READ_SEARCH\", \"FOWNER\", \"SETGID\"", readOnly: "true", securityOpt: "\"no-new-privileges:true\""},
		"writable rootfs":      {capDrop: "\"ALL\"", capAdd: caps, readOnly: "false", securityOpt: "\"no-new-privileges:true\""},
		"missing read_only":    {capDrop: "\"ALL\"", capAdd: caps, securityOpt: "\"no-new-privileges:true\""},
		"missing security_opt": {capDrop: "\"ALL\"", capAdd: caps, readOnly: "true"},
	} {
		fixturePath := writeComposeFixture(t, "postgres-primary", fixture.capDrop, fixture.capAdd, fixture.readOnly, fixture.securityOpt)
		if err := verifyGeneratedComposeDeclaredSecurity(fixturePath, "postgres-primary", allowed); err == nil {
			t.Fatalf("%s accepted for generated compose", name)
		}
	}
	if err := verifyGeneratedComposeDeclaredSecurity(path, "postgres-analytics", allowed); err == nil {
		t.Fatal("missing service accepted for generated compose")
	}
}

const quadletSecurityFixture = `[Unit]
Description=podman

[Container]
Image=docker.io/library/postgres:18-alpine
ContainerName=proj-postgres-primary
ReadOnly=true
DropCapability=all
AddCapability=CHOWN
AddCapability=DAC_READ_SEARCH
AddCapability=FOWNER
AddCapability=SETGID
AddCapability=SETUID
NoNewPrivileges=true
Tmpfs=/tmp:rw,noexec,nosuid,nodev

[Service]
Restart=always
`

func TestQuadletUnitDeclaredSecurity(t *testing.T) {
	allowed := []string{"CHOWN", "DAC_READ_SEARCH", "FOWNER", "SETGID", "SETUID"}
	if err := verifyQuadletUnitDeclaredSecurity(quadletSecurityFixture, "fixture", allowed); err != nil {
		t.Fatalf("quadlet declared security rejected: %v", err)
	}
	for name, mutated := range map[string]string{
		"missing DropCapability":   strings.Replace(quadletSecurityFixture, "DropCapability=all\n", "", 1),
		"wrong DropCapability":     strings.Replace(quadletSecurityFixture, "DropCapability=all", "DropCapability=net_raw", 1),
		"duplicate DropCapability": quadletSecurityFixture + "DropCapability=all\n",
		"extra AddCapability":      strings.Replace(quadletSecurityFixture, "AddCapability=SETUID", "AddCapability=SETUID\nAddCapability=NET_RAW", 1),
		"missing AddCapability":    strings.Replace(quadletSecurityFixture, "AddCapability=SETUID\n", "", 1),
		"wrong AddCapability":      strings.Replace(quadletSecurityFixture, "AddCapability=SETUID", "AddCapability=SETUID2", 1),
		"missing ReadOnly":         strings.Replace(quadletSecurityFixture, "ReadOnly=true\n", "", 1),
		"wrong ReadOnly":           strings.Replace(quadletSecurityFixture, "ReadOnly=true", "ReadOnly=false", 1),
		"missing NoNewPrivileges":  strings.Replace(quadletSecurityFixture, "NoNewPrivileges=true\n", "", 1),
		"wrong NoNewPrivileges":    strings.Replace(quadletSecurityFixture, "NoNewPrivileges=true", "NoNewPrivileges=false", 1),
	} {
		if err := verifyQuadletUnitDeclaredSecurity(mutated, "mutated fixture "+name, allowed); err == nil {
			t.Fatalf("%s accepted for quadlet unit", name)
		}
	}
}
