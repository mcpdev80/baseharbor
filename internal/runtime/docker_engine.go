package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
)

// DockerEngineSelection is explicit Target intent, never application environment.
type DockerEngineSelection struct{ Endpoint, Context, Mode string }
type dockerEngineSelectionKey struct{}

func WithDockerEngineSelection(ctx context.Context, selection DockerEngineSelection) context.Context {
	return context.WithValue(ctx, dockerEngineSelectionKey{}, selection)
}

// DockerEngineObservation records exactly what the single verified endpoint probe answered: endpoint, context, mode, daemon identity, selection origin and verification state.
type DockerEngineObservation struct {
	Endpoint        string `json:"endpoint"`
	Context         string `json:"context,omitempty"`
	Mode            string `json:"mode"`
	DaemonID        string `json:"daemon_id,omitempty"`
	SelectionOrigin string `json:"selection_origin"`
	Verified        bool   `json:"verified"`
	// DesktopVM carries the verified vm-isolation proof for an endpoint established by the Docker Desktop discovery/observation adapter. It is nil for a non-Desktop VM; only a discovered Desktop VM with a passing proof carries one.
	DesktopVM *DockerDesktopVMIsolation `json:"-"`
}

// ResolveDockerEngine resolves once and probes that exact socket. It never probes another engine as a fallback after a failed selection.
func ResolveDockerEngine(ctx context.Context, command string) (DockerEngineObservation, error) {
	selection, _ := ctx.Value(dockerEngineSelectionKey{}).(DockerEngineSelection)
	return resolveDockerEngine(ctx, command, selection, dockerEngineOutput, os.Getenv, os.Getuid(), NewDockerDesktopVMDiscovery(command))
}

func dockerEngineOutput(ctx context.Context, command string, args []string, env []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, command, args...)
	cmd.Env = env
	return cmd.Output()
}

// rootlessSocketPath is the Rootless Docker socket of a uid. Tests replace the rootlessSocketExists variable to simulate hosts with and without that daemon.
func rootlessSocketPath(uid int) string {
	return filepath.Join("/run/user", strconv.Itoa(uid), "docker.sock")
}

// systemSocketPath is the System (rootful) Docker daemon socket.
const systemSocketPath = "/var/run/docker.sock"

// rootlessSocketExists reports whether a Docker daemon socket is present.
var rootlessSocketExists = func(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode()&os.ModeSocket != 0
}

// rootlessCapable reports whether this host can run Rootless Docker at all: it needs unprivileged user namespaces, and a host that denies them runs System Docker as its active engine.
var rootlessCapable = func() bool {
	// 1. AppArmor gate: kernel.apparmor_restrict_unprivileged_userns (sysctl knob) — 1 means blocked, 0 means allowed, and it is the decisive signal on hardened / GitHub-hosted runners.
	data, err := os.ReadFile("/proc/sys/kernel/apparmor_restrict_unprivileged_userns")
	if err == nil {
		if strings.TrimSpace(string(data)) != "0" {
			return false // AppArmor blocks unprivileged user namespaces
		}
		// AppArmor knob exists and allows → continue to namespace check
	}
	// Fallback: older kernels expose unprivileged_userns_clone directly.
	data, err = os.ReadFile("/proc/sys/kernel/unprivileged_userns_clone")
	if err == nil && strings.TrimSpace(string(data)) == "0" {
		return false // kernel-level block
	}
	// 2. Namespace knob must exist for user namespaces to be usable.
	if _, err := os.Stat("/proc/sys/user/max_user_namespaces"); err != nil {
		return false // no namespace limit knob → cannot run user namespaces
	}
	return true
}

// hostDefaultEndpoint resolves the fully unconfigured host default the way the Docker CLI does: Rootless wins wherever it can exist on this host, and System Docker is the active daemon where the host denies unprivileged user namespaces.
func hostDefaultEndpoint(uid int) string {
	if uid <= 0 {
		return "unix://" + systemSocketPath
	}
	if !rootlessSocketExists(rootlessSocketPath(uid)) && !rootlessCapable() {
		return "unix://" + systemSocketPath
	}
	return "unix://" + rootlessSocketPath(uid)
}

// resolveDockerEngine determines the active Docker endpoint from Target, environment, and the CLI's own context, in that precedence, and probes that one endpoint exactly; no path ever probes a second engine as a fallback.
func resolveDockerEngine(ctx context.Context, command string, selection DockerEngineSelection, run func(context.Context, string, []string, []string) ([]byte, error), getenv func(string) string, uid int, desktopVM *DockerDesktopVMDiscovery) (DockerEngineObservation, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	result := DockerEngineObservation{Mode: "unknown"}
	mode := strings.TrimSpace(selection.Mode)
	modeDeclared := mode != ""
	if mode == "" {
		mode = "rootless"
	}
	if mode != "rootless" && mode != "rootful" {
		return result, fmt.Errorf("Docker mode must be rootless or explicitly rootful")
	}
	if selection.Endpoint != "" && selection.Context != "" {
		return result, fmt.Errorf("select one Target Docker endpoint or context")
	}
	endpoint, selectedContext := strings.TrimSpace(selection.Endpoint), strings.TrimSpace(selection.Context)
	// Precedence: explicit Target endpoint or context, DOCKER_CONTEXT, DOCKER_HOST, then the CLI's active context. Exactly one endpoint is probed below; a declared docker-mode is an intent the engine must satisfy.
	switch {
	case endpoint != "":
		result.SelectionOrigin = "target-endpoint"
	case selectedContext != "":
		result.SelectionOrigin = "target-context"
	case strings.TrimSpace(getenv("DOCKER_CONTEXT")) != "":
		selectedContext = strings.TrimSpace(getenv("DOCKER_CONTEXT"))
		result.SelectionOrigin = "environment-context"
	case strings.TrimSpace(getenv("DOCKER_HOST")) != "":
		endpoint = strings.TrimSpace(getenv("DOCKER_HOST"))
		result.SelectionOrigin = "environment-endpoint"
	default:
		output, err := run(ctx, command, []string{"context", "show"}, os.Environ())
		if err != nil {
			return result, fmt.Errorf("cannot resolve active Docker context; configure the Target's Docker endpoint or context")
		}
		selectedContext = strings.TrimSpace(string(output))
		result.SelectionOrigin = "active-context"
		if selectedContext == "" {
			return result, fmt.Errorf("active Docker context is empty")
		}
		if !modeDeclared {
			// The active context decides the engine, not a hardcoded Rootless path; Rootless Docker wins where it can run, and "default" resolves from the host (a host denying those namespaces has System Docker as active daemon, on GitHub runners).
			if selectedContext == "default" {
				endpoint = hostDefaultEndpoint(uid)
				selectedContext = ""
				result.SelectionOrigin = "active-default"
			}
		}
	}
	if selectedContext != "" {
		if strings.HasPrefix(selectedContext, "-") || strings.ContainsAny(selectedContext, "\x00\r\n") {
			return result, fmt.Errorf("invalid Docker context name")
		}
		output, err := run(ctx, command, []string{"context", "inspect", selectedContext, "--format", "{{json .Endpoints.docker.Host}}"}, os.Environ())
		if err != nil || json.Unmarshal(output, &endpoint) != nil {
			return result, fmt.Errorf("Docker context %q endpoint could not be resolved; no engine fallback", selectedContext)
		}
	}
	result.Endpoint, result.Context = endpoint, selectedContext
	if !strings.HasPrefix(endpoint, "unix:///") || strings.ContainsAny(endpoint, "\x00\r\n") || strings.Contains(endpoint, "?") || strings.Contains(endpoint, "#") {
		return result, fmt.Errorf("local Docker Target requires an absolute unix socket endpoint; use authenticated Node access for remote engines")
	}
	output, err := run(ctx, command, []string{"--host", endpoint, "info", "--format", "{{json .}}"}, dockerBoundEnvironment(os.Environ(), endpoint))
	if err != nil {
		return result, fmt.Errorf("selected Docker endpoint %s is unavailable; start its rootless daemon or correct the Target endpoint/context; no fallback to System Docker", endpoint)
	}
	var info struct {
		ID              string
		SecurityOptions []string
	}
	if json.Unmarshal(output, &info) != nil || strings.TrimSpace(info.ID) == "" {
		return result, fmt.Errorf("Docker endpoint %s returned no verifiable daemon identity", endpoint)
	}
	result.Mode = "rootful"
	for _, option := range info.SecurityOptions {
		if option == "rootless" || option == "name=rootless" {
			result.Mode = "rootless"
		}
	}
	result.DaemonID = info.ID
	// A declared docker-mode is a Target intent that must match the single verified probe's real mode answer; a mismatch fails closed with no fallback or migration.
	if result.Mode != mode && !(mode == "rootless" && !modeDeclared && result.SelectionOrigin == "active-default") {
		return result, fmt.Errorf("Docker endpoint %s is %s, but Target requires %s; no engine fallback or automatic migration; explicitly configure docker-mode: rootful only to maintain an existing rootful installation", endpoint, result.Mode, mode)
	}
	result.Verified = true
	// The verified probe answers exactly one question: is this the selected, reachable daemon, and its real mode?
	// It never classifies vm-isolation from this JSON; docker info reports no VM owner, bind-mount/socket protection or capacity, and inferring isolation from context names, socket paths, host OS or physical RAM is forbidden (D1/D2).
	// The vm-isolated classification comes only from the adapter below: a discovered Desktop VM carries a passing proof as a runtime-only fact, or resolution fails closed with a typed diagnosis and no fallback.
	// An endpoint without Desktop VM metadata stays the engine it verified, with no vm-isolated claim.
	if desktopVM != nil {
		observation, err := desktopVM.Observe(ctx, result)
		if err != nil {
			return result, err
		}
		if observation.Discovered {
			result.DesktopVM = observation.Proof
		}
	}
	return result, nil
}

func dockerBoundEnvironment(env []string, endpoint string) []string {
	result := make([]string, 0, len(env)+1)
	for _, entry := range env {
		// DOCKER_CONTEXT must go: docker honours it over DOCKER_HOST, which would silently point a later probe at another daemon.
		if !strings.HasPrefix(entry, "DOCKER_HOST=") && !strings.HasPrefix(entry, "DOCKER_CONTEXT=") {
			result = append(result, entry)
		}
	}
	return append(result, "DOCKER_HOST="+endpoint)
}

func NewDockerCLIBackend(command string, engine DockerEngineObservation) Compose {
	return Compose{command: command, prefix: []string{"--host", engine.Endpoint, "compose"}, engineArgs: []string{"--host", engine.Endpoint}, dockerEngine: &engine}
}

func (c Compose) DockerEngine() *DockerEngineObservation {
	if c.dockerEngine == nil {
		return nil
	}
	value := *c.dockerEngine
	return &value
}

func DockerEngineForProvider(provider any) *DockerEngineObservation {
	if bound, ok := provider.(interface {
		DockerEngine() *DockerEngineObservation
	}); ok {
		return bound.DockerEngine()
	}
	return nil
}

func (c Compose) commandEnvironment(overrides map[string]string) ([]string, error) {
	if c.dockerEngine == nil {
		if overrides == nil {
			// Direct runtime probes (container ls/inspect/stop/rm, volume inventory, ...) never expand compose ${VAR} values, so they keep BaseHarbor's ambient environment as before (only XDG isolation knobs stripped).
			return runtimeCommandEnv(c.command), nil
		}
		return mergeProcessEnvironment(overrides, true)
	}
	for key := range overrides {
		if strings.HasPrefix(key, "DOCKER_") {
			return nil, fmt.Errorf("application environment cannot override the selected Docker engine: %s", key)
		}
	}
	base := composeRuntimeCommandEnv(c.command)
	result := make([]string, 0, len(base)+len(overrides))
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		if _, ok := overrides[key]; !ok {
			result = append(result, entry)
		}
	}
	for key, value := range overrides {
		if key == "" || strings.ContainsAny(key, "=\x00") || strings.ContainsRune(value, 0) {
			return nil, fmt.Errorf("invalid runtime environment variable")
		}
		result = append(result, key+"="+value)
	}
	return dockerBoundEnvironment(result, c.dockerEngine.Endpoint), nil
}

// composeChildEnvironment is the fail-closed environment for the Docker Compose EXPANSION SINK: it keeps only BaseHarbor's own XDG isolation knobs and the documented, explicitly supported runtime inputs, dropping every other ambient variable instead of expanding it into a rendered Compose value.
func (c Compose) composeChildEnvironment(environment map[string]string) ([]string, error) {
	base := composeRuntimeCommandEnv(c.command)
	for key, value := range environment {
		if key == "" || strings.ContainsRune(key, '=') || strings.ContainsRune(value, 0) {
			return nil, errors.New("invalid compose process environment")
		}
	}
	if c.dockerEngine != nil {
		// The selected-engine binding is checked before assembly so an application DOCKER_* override fails closed on every path, including an empty environment, and is applied to the fully merged environment below, never in place of the application values.
		for key := range environment {
			if strings.HasPrefix(key, "DOCKER_") {
				return nil, fmt.Errorf("application environment cannot override the selected Docker engine: %s", key)
			}
		}
	}
	// Drop every base entry the application overrides, then append the explicit application value. The explicit supported override wins even when the same key already sits in the ambient base (not skipped as "already present" and losing the value).
	merged := make([]string, 0, len(base)+len(environment))
	for _, entry := range base {
		key, _, ok := strings.Cut(entry, "=")
		if ok {
			if _, replaced := environment[key]; replaced {
				continue
			}
		}
		merged = append(merged, entry)
	}
	for key, value := range environment {
		merged = append(merged, key+"="+value)
	}
	if c.dockerEngine != nil {
		// Pin DOCKER_HOST to the verified endpoint and strip any inherited ambient DOCKER_HOST/DOCKER_CONTEXT, so the compose child can never fall back to another daemon.
		return dockerBoundEnvironment(merged, c.dockerEngine.Endpoint), nil
	}
	return merged, nil
}

// composeBuildChildEnvironment prepares the environment for the Docker Compose IMAGE-BUILD child: workload-only credential values stay in the workload configuration and are kept out of the build environment, the primary control that keeps credentials out of image builds.
func (c Compose) composeBuildChildEnvironment(environment map[string]string) ([]string, error) {
	merged, err := c.composeChildEnvironment(environment)
	if err != nil {
		return nil, err
	}
	build := make([]string, 0, len(merged))
	for _, entry := range merged {
		key, _, ok := strings.Cut(entry, "=")
		if ok && credentialEnvironmentKey(key) {
			continue
		}
		build = append(build, entry)
	}
	return build, nil
}

// mustComposeChildEnvironment is a helper for scrubbing; it ignores errors because the environment is already validated by the caller path.
func mustComposeChildEnvironment(c Compose, environment map[string]string) []string {
	env, _ := c.composeChildEnvironment(environment)
	return env
}

// Docker Desktop VM proof behind the host-platform boundary.
const capacityFreshness = 5 * time.Minute

// DockerDesktopVMState is the Desktop VM evidence an adapter's verified endpoint carries: ownership, bind-mount and socket protection, and the VM identity the proof verifies.
type DockerDesktopVMState struct {
	// EndpointID is the daemon identity of the verified endpoint and the ownership evidence ValidatePlatformIdentity compares with the binding.
	EndpointID string
	// VMOwner is the verified Desktop VM owner claim the endpoint carries. Empty means unknown ownership.
	VMOwner string
	// IsDesktopVM reports whether the endpoint evidence identified a Docker Desktop VM. A stopped, missing or non-Desktop VM is false.
	IsDesktopVM bool
	// BindMountProtected reports whether host bind-mounts are confined to the VM storage and cannot reach arbitrary host paths.
	BindMountProtected bool
	// SocketProtected reports whether the daemon socket is confined to the VM and cannot be reached as an unprivileged host socket.
	SocketProtected bool
}

// DockerDesktopVMCapacity is the effective Desktop VM capacity the endpoint's VM reports from its own evidence: memory, CPU and disk as measured observations.
type DockerDesktopVMCapacity struct {
	MemoryMB  hostplatform.ResourceObservation
	CPUMillis hostplatform.ResourceObservation
	DiskMB    hostplatform.ResourceObservation
}

// DockerDesktopVMCapacityRequirement is the minimum effective Desktop VM capacity a workload demands; a zero field means that metric is not required.
type DockerDesktopVMCapacityRequirement struct {
	MemoryMB  int64
	CPUMillis int64
	DiskMB    int64
}

// DockerDesktopVMIsolation proves that the selected Docker Desktop endpoint runs inside a verified Desktop VM, carrying the state, capacity and freshness clock the proof checks.
type DockerDesktopVMIsolation struct {
	state    DockerDesktopVMState
	capacity DockerDesktopVMCapacity
	// now is the evaluation time for capacity freshness; it defaults to time.Now so production calls need no clock, and tests inject a fixed time for a deterministic window.
	now func() time.Time
}

// NewDockerDesktopVMIsolation creates a Desktop VM proof from the endpoint evidence with the current time as its freshness clock.
func NewDockerDesktopVMIsolation(state DockerDesktopVMState, capacity DockerDesktopVMCapacity) *DockerDesktopVMIsolation {
	return &DockerDesktopVMIsolation{state: state, capacity: capacity, now: time.Now}
}

// NewDockerDesktopVMIsolationWithClock creates the same proof with an injected clock, so tests drive the freshness window deterministically.
func NewDockerDesktopVMIsolationWithClock(state DockerDesktopVMState, capacity DockerDesktopVMCapacity, now func() time.Time) *DockerDesktopVMIsolation {
	return &DockerDesktopVMIsolation{state: state, capacity: capacity, now: now}
}

// PlatformID returns the verified endpoint daemon identity as the Desktop VM's platform identity for ownership comparison.
func (v *DockerDesktopVMIsolation) PlatformID() string {
	return v.state.EndpointID
}

// PlatformType returns the Desktop VM platform kind.
func (v *DockerDesktopVMIsolation) PlatformType() string {
	return "docker-desktop-vm"
}

// AvailableMemoryMB observes effective VM memory from the VM's own evidence.
func (v *DockerDesktopVMIsolation) AvailableMemoryMB() hostplatform.ResourceObservation {
	return v.capacity.MemoryMB
}

// AvailableCPUMillis observes effective VM CPU from the VM's own evidence.
func (v *DockerDesktopVMIsolation) AvailableCPUMillis() hostplatform.ResourceObservation {
	return v.capacity.CPUMillis
}

// DiskAvailableMB observes effective VM disk from the VM's own evidence.
func (v *DockerDesktopVMIsolation) DiskAvailableMB() hostplatform.ResourceObservation {
	return v.capacity.DiskMB
}

// VerifyDockerDesktopVMIsolation proves the endpoint runs inside a verified Desktop VM: ownership, isolation and effective capacity all hold, or it fails closed.
func (v *DockerDesktopVMIsolation) VerifyDockerDesktopVMIsolation(expectedID string, required DockerDesktopVMCapacityRequirement) error {
	if v == nil {
		return hostplatform.NewUnsupported("endpoint.validate",
			"the selected endpoint carries no verified VM proof",
			"verify the Desktop VM that owns the endpoint is running and bound",
			"activate the Docker Desktop VM and select its verified endpoint")
	}
	if err := hostplatform.ValidatePlatformIdentity(v, expectedID); err != nil {
		return err
	}
	if err := v.checkDockerDesktopVMOwner(); err != nil {
		return err
	}
	if err := v.checkIsolation(); err != nil {
		return err
	}
	return v.checkEffectiveCapacity(required)
}

// checkDockerDesktopVMOwner rejects an endpoint that carries no verified Desktop VM owner claim.
func (v *DockerDesktopVMIsolation) checkDockerDesktopVMOwner() error {
	if strings.TrimSpace(v.state.VMOwner) == "" || v.state.EndpointID == "" {
		return hostplatform.NewUnsupported("docker.desktop.vm.owner",
			"the selected endpoint carries no verified Desktop VM owner",
			"verify the Desktop VM that owns the endpoint is running and bound",
			"activate the Docker Desktop VM and select its verified endpoint")
	}
	return nil
}

// checkIsolation rejects an endpoint that is not a Desktop VM or whose bind-mount or socket protection is not intact.
func (v *DockerDesktopVMIsolation) checkIsolation() error {
	switch {
	case !v.state.IsDesktopVM:
		return hostplatform.NewUnsupported("docker.desktop.vm.isolated",
			"the selected endpoint is not a verified Docker Desktop VM",
			"verify Docker Desktop is running and its VM is active",
			"activate Docker Desktop and select its VM endpoint")
	case !v.state.BindMountProtected:
		return hostplatform.NewUnsupported("docker.desktop.vm.bindmount",
			"the Desktop VM bind-mount protection is not intact",
			"verify bind-mounts are confined to the VM storage",
			"reconfigure the Desktop VM bind-mount scope and retry")
	case !v.state.SocketProtected:
		return hostplatform.NewUnsupported("docker.desktop.vm.socket",
			"the Desktop daemon socket is not confined to the VM",
			"verify the daemon socket is unreachable as a host socket",
			"select the VM-bound socket or relaunch the Desktop VM")
	default:
		return nil
	}
}

// checkEffectiveCapacity rejects a missing, stale or unknown budget and any metric below the required minimum.
func (v *DockerDesktopVMIsolation) checkEffectiveCapacity(required DockerDesktopVMCapacityRequirement) error {
	var now time.Time
	if v.now != nil {
		now = v.now()
	}
	if err := v.capacity.MemoryMB.ValidateFresh(now, capacityFreshness); err != nil {
		return capacityUnavailable("memory", err)
	}
	if err := v.capacity.CPUMillis.ValidateFresh(now, capacityFreshness); err != nil {
		return capacityUnavailable("CPU", err)
	}
	if err := v.capacity.DiskMB.ValidateFresh(now, capacityFreshness); err != nil {
		return capacityUnavailable("disk", err)
	}
	if required.MemoryMB > 0 && v.capacity.MemoryMB.Value < required.MemoryMB {
		return hostplatform.NewUnsupported("docker.desktop.vm.capacity.memory.insufficient",
			"effective VM memory is "+strconv.FormatInt(v.capacity.MemoryMB.Value, 10)+
				" MB, below the required "+strconv.FormatInt(required.MemoryMB, 10)+" MB",
			"free memory inside the Desktop VM or raise its limit",
			"adjust the Desktop VM memory limit or reduce the workload and retry")
	}
	if required.CPUMillis > 0 && v.capacity.CPUMillis.Value < required.CPUMillis {
		return hostplatform.NewUnsupported("docker.desktop.vm.capacity.cpu.insufficient",
			"effective VM CPU is "+strconv.FormatInt(v.capacity.CPUMillis.Value, 10)+
				" millicores, below the required "+strconv.FormatInt(required.CPUMillis, 10)+" millicores",
			"free CPU inside the Desktop VM or raise its limit",
			"adjust the Desktop VM CPU limit or reduce the workload and retry")
	}
	if required.DiskMB > 0 && v.capacity.DiskMB.Value < required.DiskMB {
		return hostplatform.NewUnsupported("docker.desktop.vm.capacity.disk.insufficient",
			"effective VM disk is "+strconv.FormatInt(v.capacity.DiskMB.Value, 10)+
				" MB, below the required "+strconv.FormatInt(required.DiskMB, 10)+" MB",
			"free disk inside the Desktop VM or raise its limit",
			"adjust the Desktop VM disk limit or reduce the workload and retry")
	}
	return nil
}

func capacityUnavailable(metric string, err error) error {
	return hostplatform.NewUnsupported("docker.desktop.vm.capacity.validate",
		"effective VM "+metric+" capacity evidence is unusable: "+err.Error(),
		"verify the Desktop VM resource collector can observe the selected VM",
		"collect fresh Desktop VM capacity evidence before retrying")
}

// dockerDesktopVMProbes is the injectable Docker Desktop discovery/observation probe surface behind the host-platform boundary.
type dockerDesktopVMProbes struct {
	// vmStores resolves the Docker Desktop VM metadata locations, in probe order.
	vmStores func() ([]string, error)
	// readFile reads a Docker Desktop VM metadata file.
	readFile func(path string) ([]byte, error)
	// stat probes a host filesystem path, e.g. the Desktop VM's run socket.
	stat func(path string) (hostplatform.FileInfo, error)
	// runCLI probes the Docker CLI bound to the verified endpoint.
	runCLI func(ctx context.Context, endpoint string, args []string) ([]byte, error)
	// observeVMCapacity collects the VM's own effective capacity.
	observeVMCapacity func(ctx context.Context, endpoint string) (DockerDesktopVMCapacity, error)
	// now is the capacity freshness clock.
	now func() time.Time
}

// DockerDesktopVMDiscovery is the Docker Desktop discovery/observation adapter: it discovers a Desktop VM behind the verified endpoint and yields the proof, or fails closed on any evidence gap.
type DockerDesktopVMDiscovery struct {
	probes dockerDesktopVMProbes
}

// NewDockerDesktopVMDiscovery wires the production probes: real filesystem access, the endpoint-bound CLI and the VM capacity collector.
func NewDockerDesktopVMDiscovery(command string) *DockerDesktopVMDiscovery {
	probes := dockerDesktopVMProbes{
		vmStores: desktopVMStorePaths,
		readFile: os.ReadFile,
		stat:     hostplatform.NewOSFilesystem().Stat,
		now:      time.Now,
	}
	probes.runCLI = func(ctx context.Context, endpoint string, args []string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, command, args...)
		// Bound to exactly one endpoint: an ambient DOCKER_HOST/DOCKER_CONTEXT must never drift it to another daemon.
		cmd.Env = dockerBoundEnvironment(os.Environ(), endpoint)
		return cmd.Output()
	}
	probes.observeVMCapacity = observeDesktopVMCapacity(&probes)
	return &DockerDesktopVMDiscovery{probes: probes}
}

// desktopVMStorePaths resolves the Docker Desktop VM metadata locations the discovery probes, in order.
func desktopVMStorePaths() ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return []string{
		filepath.Join(home, ".docker", "desktop", "settings-store.json"),
		filepath.Join(home, "Library", "Group Containers", "group.com.docker", "settings.json"),
	}, nil
}

// dockerDesktopVMStore is the Docker Desktop VM metadata record the store files carry: owner, run socket and bind-mount policy.
type dockerDesktopVMStore struct {
	// VMOwner identifies the Desktop VM that owns the endpoint. Empty means unknown ownership.
	VMOwner string `json:"vmOwner"`
	// RunSocket is the Desktop VM's own daemon socket. The selected endpoint must be exactly this socket for socket protection.
	RunSocket string `json:"runSocket"`
	// BindMountProtected reports the VM's file-sharing policy: host bind-mounts confined to the VM storage. Nil means unrecorded.
	BindMountProtected *bool `json:"bindMountProtected"`
}

// parseDesktopVMStore parses a Docker Desktop VM metadata store. A store that cannot be parsed returns an error and the discovery fails closed on it.
func parseDesktopVMStore(data []byte) (*dockerDesktopVMStore, error) {
	var store dockerDesktopVMStore
	if err := json.Unmarshal(data, &store); err != nil {
		return nil, err
	}
	return &store, nil
}

// DockerDesktopVMObservation is the outcome of one Desktop VM discovery for a verified endpoint.
type DockerDesktopVMObservation struct {
	// Discovered reports whether the endpoint runs inside a Docker Desktop VM, established by the Desktop VM metadata probe.
	Discovered bool
	// Proof is the verified vm-isolation proof for the discovered Desktop VM, non-nil exactly when Discovered is true: a genuine Desktop VM with any evidence gap fails closed and never yields an observation.
	Proof *DockerDesktopVMIsolation
}

// Observe discovers whether the verified engine endpoint runs inside a Docker Desktop VM and returns the passing proof, or fails closed on any evidence gap.
func (d *DockerDesktopVMDiscovery) Observe(ctx context.Context, engine DockerEngineObservation) (DockerDesktopVMObservation, error) {
	if !engine.Verified || strings.TrimSpace(engine.Endpoint) == "" || strings.TrimSpace(engine.DaemonID) == "" {
		return DockerDesktopVMObservation{}, hostplatform.NewUnsupported("docker.desktop.vm.discovery",
			"the Desktop VM observation requires a verified engine endpoint with a daemon identity",
			"resolve and verify the Target's Docker endpoint first",
			"re-resolve the Docker engine and retry the Desktop VM observation")
	}
	store, err := d.discoverVMStore()
	if err != nil {
		return DockerDesktopVMObservation{}, err
	}
	if store == nil {
		// No Docker Desktop VM metadata on this host: the endpoint is not a Desktop VM and carries no vm-isolated claim.
		return DockerDesktopVMObservation{}, nil
	}
	state, err := d.observeState(engine, store)
	if err != nil {
		return DockerDesktopVMObservation{}, err
	}
	capacity, err := d.probes.observeVMCapacity(ctx, engine.Endpoint)
	if err != nil {
		// A capacity probe failure fails closed as a typed diagnosis; an untyped collector error is wrapped into one.
		var unsupported *hostplatform.Unsupported
		if !errors.As(err, &unsupported) {
			err = hostplatform.NewUnsupported("docker.desktop.vm.capacity",
				"the Desktop VM capacity collector could not observe the selected VM: "+err.Error(),
				"verify the Desktop VM resource collector can observe the selected VM",
				"collect fresh Desktop VM capacity evidence before retrying")
		}
		return DockerDesktopVMObservation{}, err
	}
	proof := NewDockerDesktopVMIsolationWithClock(state, capacity, d.probes.now)
	// Verified against the endpoint's own verified daemon identity, so the observed VM evidence and the verified probe must name the same daemon; any gap fails closed with a typed diagnosis.
	if err := proof.VerifyDockerDesktopVMIsolation(engine.DaemonID, DockerDesktopVMCapacityRequirement{}); err != nil {
		return DockerDesktopVMObservation{}, err
	}
	return DockerDesktopVMObservation{Discovered: true, Proof: proof}, nil
}

// discoverVMStore probes the VM metadata locations and returns the first store it finds, or nil when the host carries no Desktop VM metadata.
func (d *DockerDesktopVMDiscovery) discoverVMStore() (*dockerDesktopVMStore, error) {
	paths, err := sharedVMStorePaths(&d.probes)
	if err != nil {
		return nil, err
	}
	for _, path := range paths {
		data, err := d.probes.readFile(path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, hostplatform.NewUnsupported("docker.desktop.vm.discovery",
				"the Docker Desktop VM metadata store at "+path+" could not be read: "+err.Error(),
				"verify the Desktop VM state store is readable by the host user",
				"repair the Desktop VM state store and retry the observation")
		}
		store, err := parseDesktopVMStore(data)
		if err != nil {
			return nil, hostplatform.NewUnsupported("docker.desktop.vm.discovery",
				"the Docker Desktop VM metadata store at "+path+" could not be parsed: "+err.Error(),
				"verify the Desktop VM state store records a valid VM metadata object",
				"repair the Desktop VM state store and retry the observation")
		}
		return store, nil
	}
	return nil, nil
}

// observeState maps the Desktop VM metadata and endpoint socket probe into the state evidence the proof verifies.
func (d *DockerDesktopVMDiscovery) observeState(engine DockerEngineObservation, store *dockerDesktopVMStore) (DockerDesktopVMState, error) {
	state := DockerDesktopVMState{
		EndpointID:         engine.DaemonID,
		VMOwner:            strings.TrimSpace(store.VMOwner),
		IsDesktopVM:        true,
		BindMountProtected: store.BindMountProtected != nil && *store.BindMountProtected,
	}
	// Socket protection: the selected endpoint must be the Desktop VM's own recorded run socket, and that socket must exist as a socket on the host. The path match alone is a discovery hint;
	// the metadata record plus the filesystem probe together establish the confinement.
	runSocket := strings.TrimSpace(store.RunSocket)
	if runSocket == "" {
		return state, nil // unrecorded run socket: the proof rejects it as unprotected
	}
	info, err := d.probes.stat(runSocket)
	if err != nil || !isDesktopVMSocket(info) || runSocket != dockerEndpointSocketPath(engine.Endpoint) {
		return state, nil
	}
	state.SocketProtected = true
	return state, nil
}

// isDesktopVMSocket reports whether a filesystem stat describes a socket.
func isDesktopVMSocket(info hostplatform.FileInfo) bool {
	return os.FileMode(info.Mode)&os.ModeSocket != 0
}

// dockerEndpointSocketPath extracts the filesystem path of a unix socket endpoint; any other endpoint yields the empty string.
func dockerEndpointSocketPath(endpoint string) string {
	const prefix = "unix://"
	if !strings.HasPrefix(endpoint, prefix) {
		return ""
	}
	return strings.TrimPrefix(endpoint, prefix)
}

// observeDesktopVMCapacity wires the production effective-capacity collector: the endpoint CLI reports memory in bytes and CPU count, and the VM metadata store records the disk allocation.
func observeDesktopVMCapacity(probes *dockerDesktopVMProbes) func(ctx context.Context, endpoint string) (DockerDesktopVMCapacity, error) {
	return func(ctx context.Context, endpoint string) (DockerDesktopVMCapacity, error) {
		now := probes.now()
		var capacity DockerDesktopVMCapacity
		output, err := probes.runCLI(ctx, endpoint, []string{"--host", endpoint, "info", "--format", "{{json .}}"})
		if err != nil {
			return capacity, hostplatform.NewUnsupported("docker.desktop.vm.capacity",
				"the selected Desktop VM endpoint could not answer its capacity probe: "+err.Error(),
				"verify the Desktop VM is running and its endpoint is reachable",
				"relaunch the Desktop VM and retry the capacity observation")
		}
		var info struct {
			MemTotalBytes int64 `json:"MemTotal"`
			NCPU          int64 `json:"NCPU"`
		}
		if err := json.Unmarshal(output, &info); err != nil {
			return capacity, hostplatform.NewUnsupported("docker.desktop.vm.capacity",
				"the Desktop VM endpoint returned unreadable capacity evidence: "+err.Error(),
				"verify the Desktop VM endpoint reports its daemon resource info",
				"relaunch the Desktop VM and retry the capacity observation")
		}
		if info.MemTotalBytes <= 0 || info.NCPU <= 0 {
			return capacity, hostplatform.NewUnsupported("docker.desktop.vm.capacity",
				"the Desktop VM endpoint reports no usable memory or CPU evidence",
				"verify the Desktop VM resource collector can observe the selected VM",
				"collect fresh Desktop VM capacity evidence before retrying")
		}
		capacity.MemoryMB = hostplatform.ResourceObservation{
			Value:     info.MemTotalBytes / (1024 * 1024),
			Source:    "docker-desktop-vm/daemon-info-memtotal",
			Timestamp: now,
			Quality:   hostplatform.QualityMeasured,
		}
		capacity.CPUMillis = hostplatform.ResourceObservation{
			Value:     info.NCPU * 1000,
			Source:    "docker-desktop-vm/daemon-info-ncpu",
			Timestamp: now,
			Quality:   hostplatform.QualityMeasured,
		}
		// Disk: the Desktop VM's own disk allocation from its metadata store; a store without a disk record leaves disk unknown and the proof fails closed on the missing metric.
		diskMB, ok, err := desktopVMDiskAllocation(probes)
		if err != nil {
			return capacity, err
		}
		if !ok {
			return capacity, hostplatform.NewUnsupported("docker.desktop.vm.capacity.disk",
				"the Desktop VM metadata records no disk allocation for the selected VM",
				"verify the Desktop VM disk allocation is recorded in its state store",
				"configure the Desktop VM disk allocation and retry the observation")
		}
		capacity.DiskMB = hostplatform.ResourceObservation{
			Value:     diskMB,
			Source:    "docker-desktop-vm/state-store-disk",
			Timestamp: now,
			Quality:   hostplatform.QualityMeasured,
		}
		return capacity, nil
	}
}

// desktopVMDiskAllocation reads the first VM metadata store that records a positive disk allocation, in probe order.
func desktopVMDiskAllocation(probes *dockerDesktopVMProbes) (int64, bool, error) {
	paths, err := sharedVMStorePaths(probes)
	if err != nil {
		return 0, false, err
	}
	for _, path := range paths {
		data, err := probes.readFile(path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return 0, false, hostplatform.NewUnsupported("docker.desktop.vm.capacity.disk",
				"the Docker Desktop VM metadata store at "+path+" could not be read: "+err.Error(),
				"verify the Desktop VM state store is readable by the host user",
				"repair the Desktop VM state store and retry the observation")
		}
		var record struct {
			DiskMB *int64 `json:"diskSizeMiB"`
		}
		if err := json.Unmarshal(data, &record); err != nil {
			return 0, false, hostplatform.NewUnsupported("docker.desktop.vm.capacity.disk",
				"the Docker Desktop VM metadata store at "+path+" could not be parsed: "+err.Error(),
				"verify the Desktop VM state store records a valid VM metadata object",
				"repair the Desktop VM state store and retry the observation")
		}
		if record.DiskMB != nil && *record.DiskMB > 0 {
			return *record.DiskMB, true, nil
		}
	}
	return 0, false, nil
}

// sharedVMStorePaths resolves the VM metadata locations the discovery and disk-allocation probes share.
func sharedVMStorePaths(probes *dockerDesktopVMProbes) ([]string, error) {
	paths, err := probes.vmStores()
	if err != nil {
		return nil, hostplatform.NewUnsupported("docker.desktop.vm.discovery",
			"the Docker Desktop VM metadata locations could not be resolved: "+err.Error(),
			"verify the host user's Docker Desktop state directory is readable",
			"check the Desktop VM installation and retry the observation")
	}
	return paths, nil
}

// VerifyEndpointOwnership runs the observation and verifies the discovered proof against the expected daemon identity before the endpoint is used.
func (d *DockerDesktopVMDiscovery) VerifyEndpointOwnership(ctx context.Context, engine DockerEngineObservation, expectedID string, executeEndpoint, executePrivilegedFallback func()) error {
	observation, err := d.Observe(ctx, engine)
	if err != nil {
		return err
	}
	if !observation.Discovered {
		return hostplatform.NewUnsupported("docker.desktop.vm.isolated",
			"the selected endpoint is not a Docker Desktop VM",
			"verify Docker Desktop is running and its VM is active",
			"activate Docker Desktop and select its VM endpoint")
	}
	if err := observation.Proof.VerifyDockerDesktopVMIsolation(expectedID, DockerDesktopVMCapacityRequirement{}); err != nil {
		return err
	}
	executeEndpoint()
	return nil
}
