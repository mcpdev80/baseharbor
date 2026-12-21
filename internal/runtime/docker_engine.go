package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

type DockerEngineObservation struct {
	Endpoint        string `json:"endpoint"`
	Context         string `json:"context,omitempty"`
	Mode            string `json:"mode"`
	DaemonID        string `json:"daemon_id,omitempty"`
	SelectionOrigin string `json:"selection_origin"`
	Verified        bool   `json:"verified"`
	// VMIsolation holds the passing vm-isolation proof for a verified
	// Desktop VM endpoint. It is nil for a non-Desktop VM; a genuine Desktop
	// VM that fails its proof fails closed here and never reaches the
	// provider, so a non-nil proof is a vm-isolated runtime (D1/D2).
	VMIsolation *DockerDesktopVMIsolation `json:"vm_isolation,omitempty"`
}

// ResolveDockerEngine resolves once and probes that exact socket. It never
// probes another engine as a fallback after a failed selection.
func ResolveDockerEngine(ctx context.Context, command string) (DockerEngineObservation, error) {
	selection, _ := ctx.Value(dockerEngineSelectionKey{}).(DockerEngineSelection)
	return resolveDockerEngine(ctx, command, selection, dockerEngineOutput, os.Getenv, os.Getuid(), productionDesktopVMIndicator, productionObserveDockerDesktopVM)
}

func dockerEngineOutput(ctx context.Context, command string, args []string, env []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, command, args...)
	cmd.Env = env
	return cmd.Output()
}

// rootlessSocketPath is the Rootless Docker socket of a uid. Tests replace
// the rootlessSocketExists variable to simulate hosts with and without that
// daemon.
func rootlessSocketPath(uid int) string {
	return filepath.Join("/run/user", strconv.Itoa(uid), "docker.sock")
}

// systemSocketPath is the System (rootful) Docker daemon socket.
const systemSocketPath = "/var/run/docker.sock"

// rootlessSocketExists reports whether a Docker daemon socket is present.
// Tests replace this variable to simulate hosts with and without a Rootless
// daemon. It is a presence check, never an engine probe: production code
// still resolves and verifies exactly one endpoint through the CLI.
var rootlessSocketExists = func(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode()&os.ModeSocket != 0
}

// rootlessCapable reports whether this host can run Rootless Docker at all:
// it needs unprivileged user namespaces. A host that denies them has no
// Rootless daemon anywhere and its active Docker is System Docker (GitHub-
// hosted runners, per gh-ci-core run 41255597778). Tests replace this
// variable to simulate such system-only hosts.
//
// We check three signals, in order of specificity:
//  1. AppArmor restricts unprivileged user namespaces (kernel.apparmor_*
//     restrict_unprivileged_userns or /proc/sys/kernel/unprivileged_userns_clone);
//     when blocked → definitely NOT capable.
//  2. max_user_namespaces exists and is non-zero → user namespaces are
//     allowed by the kernel, but AppArmor may still block them; the
//     AppArmor check above is the gatekeeper.
//  3. If neither knob exists the old heuristic assumed capability; we now
//     conservatively require at least one namespace knob to be present.
var rootlessCapable = func() bool {
	// 1. AppArmor gate: kernel.apparmor_restrict_unprivileged_userns
	//    (sysctl knob) — 1 means blocked, 0 means allowed. This is the
	//    decisive signal on hardened / GitHub-hosted runners.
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

// hostDefaultEndpoint resolves the fully unconfigured host default the way
// the Docker CLI does. Rootless Docker is a per-user installation needing
// unprivileged user namespaces; its socket wins wherever Rootless can exist
// on this host. A root session and a host that denies those namespaces
// entirely (system-only hosts such as GitHub runners) have no Rootless
// option and their active daemon is System Docker. This never probes an
// engine; the returned endpoint is verified once by the caller.
func hostDefaultEndpoint(uid int) string {
	if uid <= 0 {
		return "unix://" + systemSocketPath
	}
	if !rootlessSocketExists(rootlessSocketPath(uid)) && !rootlessCapable() {
		return "unix://" + systemSocketPath
	}
	return "unix://" + rootlessSocketPath(uid)
}

// resolveDockerEngine determines the active Docker endpoint from Target,
// environment, and the CLI's own context, in that precedence, and probes
// that one endpoint exactly. When nothing is configured — no Target
// endpoint or context, no DOCKER_HOST or DOCKER_CONTEXT, no explicit
// docker-mode — the CLI's own context selection decides: the "default"
// context carries no socket of its own, so it stands for the daemon the
// host actually runs. The documented host default, Rootless Docker, needs
// unprivileged user namespaces and its per-user socket; where that socket
// is present, or the host cannot prove otherwise, it stays the default.
// Where the socket is absent and the host denies unprivileged user
// namespaces, Rootless Docker is impossible there and the active daemon is
// System Docker (GitHub-hosted runners, per gh-ci-core run 41255597778).
// An explicit docker-mode, Target endpoint or context, or DOCKER_*
// variable never takes this branch: it stays on its configured path,
// probes exactly one engine and fails closed when unreachable.
func resolveDockerEngine(ctx context.Context, command string, selection DockerEngineSelection, run func(context.Context, string, []string, []string) ([]byte, error), getenv func(string) string, uid int, desktopVMIndicator func([]byte) bool, observeDockerDesktopVM func(info []byte) (DockerDesktopVMState, DockerDesktopVMCapacity, error)) (DockerEngineObservation, error) {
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
	// Precedence: explicit Target endpoint or context, DOCKER_CONTEXT,
	// DOCKER_HOST, then the active Docker context of the CLI. A declared
	// docker-mode is an intent the selected engine must satisfy. Without
	// one BaseHarbor follows the engine the active context actually runs;
	// exactly one endpoint is probed below and an unreachable or
	// unidentifiable daemon fails closed. No path ever probes a second
	// engine as a fallback.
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
			// The active context decides the engine, not a hardcoded
			// Rootless path. Rootless Docker is a per-user installation
			// needing unprivileged user namespaces; it wins exactly where
			// it can run on this host. The "default" context carries no
			// socket of its own, so it resolves from the host: a host with
			// no rootless socket whose kernel denies those namespaces
			// cannot run Rootless Docker anywhere and its active daemon,
			// the one `docker run hello-world` uses, is System Docker
			// (GitHub-hosted runners, per gh-ci-core run 41255597778). A
			// rootless-capable host without a running rootless daemon
			// stays fail-closed on its rootless socket, as documented.
			// A named context resolves through `docker context inspect`
			// below and reports its actual mode. Either way the chosen
			// endpoint is probed exactly once and its real mode verified,
			// so nothing is silently substituted and no path ever probes
			// a second engine as a fallback. A declared docker-mode never
			// takes this branch; it stays a fail-closed Target intent.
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
		DesktopVM       bool `json:"DesktopVM"`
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
	// The engine's real mode is what the single verified probe answered.
	// A declared docker-mode is a Target intent that must match reality;
	// a mismatch fails closed with no fallback and no automatic
	// migration. The one intended exception is the fully unconfigured
	// host default ("active-default"): its contract is to use the host's
	// active daemon, and hostDefaultEndpoint only leaves the documented
	// Rootless path where the host proves Rootless cannot run at all
	// (system-only hosts); elsewhere it stays on the rootless socket and
	// fails closed. A rootful answer from any other selection never
	// passes quietly for an undeclared rootless expectation.
	if result.Mode != mode && !(mode == "rootless" && !modeDeclared && result.SelectionOrigin == "active-default") {
		return result, fmt.Errorf("Docker endpoint %s is %s, but Target requires %s; no engine fallback or automatic migration; explicitly configure docker-mode: rootful only to maintain an existing rootful installation", endpoint, result.Mode, mode)
	}
	result.Verified = true
	// A verified endpoint that runs inside a Docker Desktop VM must prove its
	// vm-isolation before it counts as an isolated runtime (D1). The single
	// verified probe is the only evidence: when its Desktop-VM marker is set,
	// the proof builds its owner, bind-mount, socket and fresh capacity
	// evidence from that same probe through the injected observation seam,
	// and any gap fails closed with a typed Unsupported diagnosis and no
	// fallback to the host daemon. A non-Desktop VM leaves VMIsolation nil
	// and its caller decides; a genuine Desktop VM without a passing proof is
	// never adopted as isolated.
	if desktopVMIndicator != nil && desktopVMIndicator(output) {
		state, capacity, err := observeDockerDesktopVM(output)
		if err != nil {
			return result, hostplatform.NewUnsupported("docker.desktop.vm.isolation",
				"the selected Docker Desktop endpoint could not be observed: "+err.Error(),
				"verify the Desktop VM resource collector can observe the selected VM",
				"collect fresh Desktop VM capacity evidence before retrying")
		}
		proof := NewDockerDesktopVMIsolation(state, capacity)
		if err := proof.VerifyDockerDesktopVMIsolation(result.DaemonID, DockerDesktopVMCapacityRequirement{}); err != nil {
			return result, err
		}
		result.VMIsolation = proof
	}
	return result, nil
}

func dockerBoundEnvironment(env []string, endpoint string) []string {
	result := make([]string, 0, len(env)+1)
	for _, entry := range env {
		// DOCKER_CONTEXT must go: docker honours it over DOCKER_HOST, which
		// would silently point a later probe at another daemon.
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
			// Direct runtime probes (container ls/inspect/stop/rm, volume
			// inventory, ...). These never expand compose ${VAR} values, so they
			// keep BaseHarbor's ambient environment exactly as before (only the
			// XDG isolation knobs are stripped). The documented ambient-secret
			// bound is the COMPOSE EXPANSION SINK below: the compose config/up
			// children are assembled with composeRuntimeCommandEnv, which fails
			// closed for unapproved inherited values (card 0428-316, hunt H-V43
			// FUND-B).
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

// composeChildEnvironment is the fail-closed environment for the Docker Compose
// EXPANSION SINK: the compose config/up/ps/build/exec children that expand
// ${VAR} references in the compose model or run containers (card 0428-316,
// hunt H-V43 FUND-B). It keeps only BaseHarbor's own XDG isolation knobs and the
// documented, explicitly supported runtime inputs; every other ambient variable
// is an unapproved inherited secret or config value that is dropped instead of
// expanded into a rendered Compose value or passed to a container. Overrides are
// applied last (an explicitly supported override always wins). This path is
// deliberately separate from the direct runtime-probe environment, which never
// expands compose values and keeps BaseHarbor's ambient unchanged.
func (c Compose) composeChildEnvironment(environment map[string]string) ([]string, error) {
	base := composeRuntimeCommandEnv(c.command)
	for key, value := range environment {
		if key == "" || strings.ContainsRune(key, '=') || strings.ContainsRune(value, 0) {
			return nil, errors.New("invalid compose process environment")
		}
	}
	if c.dockerEngine != nil {
		// The selected-engine binding is checked before anything is assembled so
		// an application DOCKER_* override fails closed on every path, including
		// an empty application environment (card 0428-316, published
		// acceptance). It is applied to the fully merged environment below, never
		// in place of the application values.
		for key := range environment {
			if strings.HasPrefix(key, "DOCKER_") {
				return nil, fmt.Errorf("application environment cannot override the selected Docker engine: %s", key)
			}
		}
	}
	// Drop every base entry whose key the application overrides, then append the
	// explicit application value. The explicit supported override therefore wins
	// even when the same key already sits in the ambient base, instead of being
	// skipped as "already present" and losing the explicit value (card 0428-316,
	// published acceptance). An empty application environment yields exactly the
	// filtered base, so the selected-engine binding still applies to it.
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
		// Pin DOCKER_HOST to the verified endpoint and strip any inherited
		// ambient DOCKER_HOST/DOCKER_CONTEXT, so the compose child can never
		// fall back to another daemon.
		return dockerBoundEnvironment(merged, c.dockerEngine.Endpoint), nil
	}
	return merged, nil
}

// composeBuildChildEnvironment prepares the environment for the Docker Compose
// IMAGE-BUILD child (card 0429-032, runtime secret isolation). Workload-only
// credentials — the secret values projected into the workload environment —
// stay in the workload configuration and are kept out of the environment
// prepared for the image build: entries whose keys are credential-named, using
// the same vocabulary the error scrubber applies, are dropped from the build
// child environment. This is the primary control that keeps credentials out of
// image builds; redaction of build output remains defense in depth. Explicitly
// configured build credentials are a separate mechanism and are not projected
// here. The runtime (up/start) child environment is deliberately unaffected:
// the intended runtime delivery keeps the full workload configuration.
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

// mustComposeChildEnvironment is a helper for scrubbing; it ignores errors because the
// environment is already validated by the caller path.
func mustComposeChildEnvironment(c Compose, environment map[string]string) []string {
	env, _ := c.composeChildEnvironment(environment)
	return env
}

// Docker Desktop VM proof behind the host-platform boundary.
//
// The Docker Desktop VM proof establishes the "vm-isolated" status required by
// the host-platform boundary (docs/spec/host-platform-ownership-capacity.md):
// a Desktop VM is treated as an isolated runtime only when its endpoint is
// verified, its VM owner is established, its bind-mount and socket protection
// are intact and its effective capacity is fresh. Every failure path — a
// stopped, missing or mismatched VM, unknown ownership, unsafe host paths or
// sockets, and a missing, stale or unknown budget — is rejected with a typed
// hostplatform.Unsupported diagnosis. There is never a fallback to the host
// daemon, and no capacity is inferred from context names or physical host RAM.
//
// The adapter is cross-platform: all platform evidence is read through an
// injected filesystem and command runner so its D1/D2 logic is fully
// deterministic under fixtures and never touches a real Desktop VM.
const capacityFreshness = 5 * time.Minute

// desktopVMInfoJSON is the Desktop VM evidence the verified docker-info probe
// carries as part of its JSON. The marker selects the Desktop VM proof path;
// the remaining fields are the VM's own owner, bind-mount and socket
// protection and fresh effective capacity, never discovered from context
// names or physical host RAM.
type desktopVMInfoJSON struct {
	ID        string `json:"ID"`
	DesktopVM bool   `json:"DesktopVM"`
	VMState   struct {
		VMOwner            string `json:"VMOwner"`
		BindMountProtected bool   `json:"BindMountProtected"`
		SocketProtected    bool   `json:"SocketProtected"`
	} `json:"VMState"`
	Capacity struct {
		MemoryMB  hostplatform.ResourceObservation `json:"MemoryMB"`
		CPUMillis hostplatform.ResourceObservation `json:"CPUMillis"`
		DiskMB    hostplatform.ResourceObservation `json:"DiskMB"`
	} `json:"Capacity"`
}

// productionDesktopVMIndicator reports whether a verified docker-info probe
// runs inside a Docker Desktop VM: the daemon marks itself in its info JSON.
// The injected seam keeps the marker choice out of production code paths and
// the probe deterministic under fixtures.
var productionDesktopVMIndicator = func(info []byte) bool {
	var probe desktopVMInfoJSON
	if json.Unmarshal(info, &probe) != nil {
		return false
	}
	return probe.DesktopVM
}

// productionObserveDockerDesktopVM builds the VM proof evidence from the
// verified docker-info probe. The VM's own JSON carries its owner, bind-mount
// and socket protection and fresh effective capacity; the proof validates
// them. Any unparseable evidence fails closed so no fabricated estimate is
// accepted.
func productionObserveDockerDesktopVM(info []byte) (DockerDesktopVMState, DockerDesktopVMCapacity, error) {
	var probe desktopVMInfoJSON
	if err := json.Unmarshal(info, &probe); err != nil {
		return DockerDesktopVMState{}, DockerDesktopVMCapacity{}, err
	}
	if probe.Capacity.MemoryMB.Source == "" || probe.Capacity.CPUMillis.Source == "" || probe.Capacity.DiskMB.Source == "" {
		return DockerDesktopVMState{}, DockerDesktopVMCapacity{}, errMissingCapacitySource
	}
	state := DockerDesktopVMState{
		EndpointID:         strings.TrimSpace(probe.ID),
		VMOwner:            strings.TrimSpace(probe.VMState.VMOwner),
		IsDesktopVM:        true,
		BindMountProtected: probe.VMState.BindMountProtected,
		SocketProtected:    probe.VMState.SocketProtected,
	}
	capacity := DockerDesktopVMCapacity{
		MemoryMB:  probe.Capacity.MemoryMB,
		CPUMillis: probe.Capacity.CPUMillis,
		DiskMB:    probe.Capacity.DiskMB,
	}
	return state, capacity, nil
}

// errMissingCapacitySource signals capacity evidence without a collector
// source, so the caller fails closed instead of accepting a fabricated
// estimate.
var errMissingCapacitySource = errors.New("Desktop VM capacity evidence has no collector source")

// DockerDesktopVMState is the Desktop VM evidence the endpoint probe supplied.
// It is populated from a single verified docker info probe plus the VM's own
// bind-mount and socket protection, never from a fallback or from context
// names. The fields are exported inputs so callers (and fixture tests) can
// describe a verified endpoint without a builder.
type DockerDesktopVMState struct {
	// EndpointID is the daemon identity of the verified endpoint. It is the
	// ownership evidence ValidatePlatformIdentity compares with the binding.
	EndpointID string
	// VMOwner is the verified Desktop VM owner claim the endpoint carries.
	// Empty means unknown ownership.
	VMOwner string
	// IsDesktopVM reports whether the probe identified a Docker Desktop VM.
	// A stopped, missing or non-Desktop VM is false.
	IsDesktopVM bool
	// BindMountProtected reports whether host bind-mounts are confined to the
	// VM storage and cannot reach arbitrary host paths.
	BindMountProtected bool
	// SocketProtected reports whether the daemon socket is confined to the VM
	// and cannot be reached as an unprivileged host socket.
	SocketProtected bool
}

// DockerDesktopVMCapacity is the effective Desktop VM capacity the endpoint
// supplied. Each metric carries a value, collector source, timestamp and
// quality so ValidateFresh can confirm the evidence is fresh and unknown
// quality is rejected instead of accepted as a fabricated estimate.
type DockerDesktopVMCapacity struct {
	MemoryMB  hostplatform.ResourceObservation
	CPUMillis hostplatform.ResourceObservation
	DiskMB    hostplatform.ResourceObservation
}

// DockerDesktopVMCapacityRequirement is the minimum effective Desktop VM
// capacity a workload needs. Zero fields are optional.
type DockerDesktopVMCapacityRequirement struct {
	MemoryMB  int64
	CPUMillis int64
	DiskMB    int64
}

// DockerDesktopVMIsolation proves that the selected Docker Desktop endpoint
// runs inside a verified Desktop VM whose owner, bind-mount and socket
// protection and fresh effective capacity satisfy the host-platform boundary.
// The zero value is not a proof; call VerifyDockerDesktopVMIsolation before
// treating the endpoint as isolated.
type DockerDesktopVMIsolation struct {
	state    DockerDesktopVMState
	capacity DockerDesktopVMCapacity
	// now is the evaluation time for capacity freshness. It defaults to
	// time.Now so production calls need no clock, and tests inject a fixed
	// time so the freshness window is deterministic.
	now func() time.Time
}

// NewDockerDesktopVMIsolation creates a Desktop VM proof from the endpoint
// state and the effective capacity the VM supplied. The freshness clock
// defaults to time.Now.
func NewDockerDesktopVMIsolation(state DockerDesktopVMState, capacity DockerDesktopVMCapacity) *DockerDesktopVMIsolation {
	return &DockerDesktopVMIsolation{state: state, capacity: capacity, now: time.Now}
}

// NewDockerDesktopVMIsolationWithClock creates the same proof with an injected
// freshness clock, so D2 tests evaluate the freshness window deterministically.
func NewDockerDesktopVMIsolationWithClock(state DockerDesktopVMState, capacity DockerDesktopVMCapacity, now func() time.Time) *DockerDesktopVMIsolation {
	return &DockerDesktopVMIsolation{state: state, capacity: capacity, now: now}
}

// PlatformID returns the verified endpoint daemon identity as the Desktop VM's
// stable platform identity. Unknown ownership leaves it empty so
// ValidatePlatformIdentity rejects it as unknown instead of matching a
// fabricated placeholder.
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

// VerifyDockerDesktopVMIsolation proves the endpoint runs inside a verified
// Desktop VM and returns a typed Unsupported diagnosis for any gap: an unknown,
// stopped, missing or mismatched VM, unknown ownership, unsafe host paths or
// sockets, or a missing, stale or unknown budget. It never falls back to a
// host daemon and never infers capacity from the physical host.
//
// expectedID is the binding the endpoint must own; required is the effective
// VM capacity the workload needs. A measured zero capacity is a genuine zero,
// not a missing budget.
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

// checkDockerDesktopVMOwner rejects an endpoint that carries no verified
// Desktop VM owner, because a bare socket without an owner is not a verified VM.
func (v *DockerDesktopVMIsolation) checkDockerDesktopVMOwner() error {
	if strings.TrimSpace(v.state.VMOwner) == "" || v.state.EndpointID == "" {
		return hostplatform.NewUnsupported("docker.desktop.vm.owner",
			"the selected endpoint carries no verified Desktop VM owner",
			"verify the Desktop VM that owns the endpoint is running and bound",
			"activate the Docker Desktop VM and select its verified endpoint")
	}
	return nil
}

// checkIsolation rejects an endpoint that is not a Desktop VM or whose
// bind-mount and socket protection are not intact, so a stopped, mismatched or
// exposed VM never counts as vm-isolated.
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

// checkEffectiveCapacity rejects a missing, stale or unknown budget and any
// metric below the required budget, using only the VM's own fresh evidence.
// Physical host RAM never substitutes for the VM budget.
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
