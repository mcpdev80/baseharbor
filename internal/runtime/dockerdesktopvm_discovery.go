package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
)

// Docker Desktop discovery and observation.
//
// The proof above validates evidence its caller supplies; this adapter is
// that caller in production. It probes the Docker Desktop VM metadata surface
// (filesystem), the Docker CLI bound to the verified endpoint and the VM's
// own effective capacity, and builds the proof from what those probes
// actually establish. Every fact class has its own probe; a probe that cannot
// establish evidence leaves the fact unknown and the proof fails closed with
// a typed diagnosis. Nothing is inferred from context names, socket paths,
// host OS or physical RAM, and the adapter never probes a second engine or
// falls back to a host daemon.
//
// All probes are injected: production wires real filesystem, CLI and VM
// capacity probes through NewDockerDesktopVMDiscovery, and fixture tests
// inject them so the adapter stays fully deterministic without a real
// Desktop VM.

// dockerDesktopVMProbes is the injected probe surface of the Desktop VM
// discovery/observation adapter. Each platform fact class the proof needs has
// its own probe:
//
//   - vmStores/readFile/stat: filesystem probes of the Docker Desktop VM
//     metadata and the VM's run socket,
//   - runCLI: the Docker CLI bound to the verified endpoint,
//   - observeVMCapacity: the VM's own effective capacity collector,
//   - now: the capacity freshness clock.
//
// A probe that cannot establish evidence leaves the fact unknown; the proof
// then fails closed. Production never leaves a probe nil.
type dockerDesktopVMProbes struct {
	// vmStores resolves the Docker Desktop VM metadata locations the
	// discovery probes, in probe order.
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

// DockerDesktopVMDiscovery is the Docker Desktop discovery and observation
// adapter behind the host-platform boundary (D1/D2). It discovers whether a
// verified engine endpoint runs inside a Docker Desktop VM, observes the VM's
// owner, bind-mount/socket protection and fresh effective capacity through
// its injected probes, and verifies the DockerDesktopVMIsolation proof over
// that evidence. A discovered Desktop VM with any evidence gap fails closed
// with a typed Unsupported diagnosis; an endpoint without Desktop VM metadata
// carries no vm-isolated claim. The adapter never probes a second engine and
// never falls back to a host daemon.
type DockerDesktopVMDiscovery struct {
	probes dockerDesktopVMProbes
}

// NewDockerDesktopVMDiscovery wires the production probes: real filesystem
// reads and stats of the Docker Desktop VM metadata, a Docker CLI bound to
// the verified endpoint and the VM's own capacity collector. command is the
// Docker CLI binary the engine was resolved with.
func NewDockerDesktopVMDiscovery(command string) *DockerDesktopVMDiscovery {
	probes := dockerDesktopVMProbes{
		vmStores: desktopVMStorePaths,
		readFile: os.ReadFile,
		stat:     hostplatform.NewOSFilesystem().Stat,
		now:      time.Now,
	}
	probes.runCLI = func(ctx context.Context, endpoint string, args []string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, command, args...)
		// The probe is bound to exactly one endpoint: an ambient
		// DOCKER_HOST/DOCKER_CONTEXT must never drift it to another daemon.
		cmd.Env = dockerBoundEnvironment(os.Environ(), endpoint)
		return cmd.Output()
	}
	probes.observeVMCapacity = observeDesktopVMCapacity(&probes)
	return &DockerDesktopVMDiscovery{probes: probes}
}

// desktopVMStorePaths resolves the Docker Desktop VM metadata locations the
// discovery probes, in probe order: the Docker Desktop state stores on Linux
// and macOS. A host without any of them carries no Desktop VM.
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

// dockerDesktopVMStore is the Docker Desktop VM metadata record the
// observation reads from the VM's own state store. It establishes the VM's
// owner, its run socket and its bind-mount protection. A fact the store does
// not record stays unknown, and the proof fails closed on it; the parser
// never invents a value.
type dockerDesktopVMStore struct {
	// VMOwner identifies the Desktop VM that owns the endpoint. Empty means
	// unknown ownership.
	VMOwner string `json:"vmOwner"`
	// RunSocket is the Desktop VM's own daemon socket. The selected endpoint
	// must be exactly this socket for socket protection.
	RunSocket string `json:"runSocket"`
	// BindMountProtected reports the VM's file-sharing policy: host
	// bind-mounts confined to the VM storage. Nil means unrecorded.
	BindMountProtected *bool `json:"bindMountProtected"`
}

// parseDesktopVMStore parses a Docker Desktop VM metadata store. A store that
// is not a valid JSON object fails closed instead of being read as partial
// evidence.
func parseDesktopVMStore(data []byte) (*dockerDesktopVMStore, error) {
	var store dockerDesktopVMStore
	if err := json.Unmarshal(data, &store); err != nil {
		return nil, err
	}
	return &store, nil
}

// DockerDesktopVMObservation is the outcome of one Desktop VM discovery for a
// verified engine endpoint.
type DockerDesktopVMObservation struct {
	// Discovered reports whether the endpoint runs inside a Docker Desktop
	// VM, established by the Desktop VM metadata probe.
	Discovered bool
	// Proof is the verified vm-isolation proof for the discovered Desktop
	// VM. It is non-nil exactly when Discovered is true: a genuine Desktop
	// VM with any evidence gap fails closed and never yields an observation.
	Proof *DockerDesktopVMIsolation
}

// Observe discovers whether the verified engine endpoint runs inside a Docker
// Desktop VM and, when it does, observes the VM's owner, bind-mount and
// socket protection and fresh effective capacity through the injected probes,
// then verifies the proof against the endpoint's own verified daemon identity.
//
// An endpoint without Docker Desktop VM metadata is not a Desktop VM: the
// observation reports not discovered and carries no vm-isolated claim, and
// its caller operates the endpoint as the engine it verified. A discovered
// Desktop VM with any evidence gap — unknown owner, unprotected bind-mount or
// socket, or missing, stale or unknown capacity — fails closed with a typed
// Unsupported diagnosis. The adapter probes exactly the selected endpoint and
// never falls back to a host daemon.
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
		// No Docker Desktop VM metadata on this host: the endpoint is not a
		// Desktop VM and carries no vm-isolated claim. That is not a
		// failure; the caller operates the endpoint as the engine it
		// verified.
		return DockerDesktopVMObservation{}, nil
	}
	state, err := d.observeState(engine, store)
	if err != nil {
		return DockerDesktopVMObservation{}, err
	}
	capacity, err := d.probes.observeVMCapacity(ctx, engine.Endpoint)
	if err != nil {
		// A capacity probe failure fails closed as a typed diagnosis,
		// whatever the probe returned; an already-typed diagnosis passes
		// through unchanged.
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
	// The proof is verified against the endpoint's own verified daemon
	// identity, so the observed VM evidence and the verified probe must name
	// the same daemon; any gap fails closed with a typed diagnosis.
	if err := proof.VerifyDockerDesktopVMIsolation(engine.DaemonID, DockerDesktopVMCapacityRequirement{}); err != nil {
		return DockerDesktopVMObservation{}, err
	}
	return DockerDesktopVMObservation{Discovered: true, Proof: proof}, nil
}

// discoverVMStore probes the Docker Desktop VM metadata locations and returns
// the first store that exists and parses. A host without any store carries no
// Desktop VM; a store that exists but cannot be read or parsed is an evidence
// gap on a Desktop host and fails closed instead of passing quietly.
func (d *DockerDesktopVMDiscovery) discoverVMStore() (*dockerDesktopVMStore, error) {
	paths, err := d.probes.vmStores()
	if err != nil {
		return nil, hostplatform.NewUnsupported("docker.desktop.vm.discovery",
			"the Docker Desktop VM metadata locations could not be resolved: "+err.Error(),
			"verify the host user's Docker Desktop state directory is readable",
			"check the Desktop VM installation and retry the observation")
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

// observeState maps the Desktop VM metadata and the endpoint socket probe into
// the proof's evidence. Unknown facts stay unknown (empty owner, false
// protection) so the proof fails closed on them; nothing is inferred from
// context names, socket paths or the host OS alone.
func (d *DockerDesktopVMDiscovery) observeState(engine DockerEngineObservation, store *dockerDesktopVMStore) (DockerDesktopVMState, error) {
	state := DockerDesktopVMState{
		EndpointID:         engine.DaemonID,
		VMOwner:            strings.TrimSpace(store.VMOwner),
		IsDesktopVM:        true,
		BindMountProtected: store.BindMountProtected != nil && *store.BindMountProtected,
	}
	// Socket protection: the selected endpoint must be the Desktop VM's own
	// recorded run socket, and that socket must exist as a socket on the
	// host. The path match alone is a discovery hint; the metadata record
	// plus the filesystem probe together establish the confinement.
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

// dockerEndpointSocketPath extracts the filesystem path of a unix socket
// endpoint. Non-unix endpoints have no host socket path.
func dockerEndpointSocketPath(endpoint string) string {
	const prefix = "unix://"
	if !strings.HasPrefix(endpoint, prefix) {
		return ""
	}
	return strings.TrimPrefix(endpoint, prefix)
}

// observeDesktopVMCapacity wires the production effective-capacity collector:
// memory and CPU come from the verified endpoint's own daemon evidence — the
// daemon runs inside the Desktop VM, so its info reports the VM's resources —
// and disk comes from the Desktop VM metadata store's disk record. A metric
// the probes cannot establish fails closed with a typed diagnosis; physical
// host RAM never substitutes for the VM budget.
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
			MemTotalKB int64 `json:"MemTotal"`
			NCPU       int64 `json:"NCPU"`
		}
		if err := json.Unmarshal(output, &info); err != nil {
			return capacity, hostplatform.NewUnsupported("docker.desktop.vm.capacity",
				"the Desktop VM endpoint returned unreadable capacity evidence: "+err.Error(),
				"verify the Desktop VM endpoint reports its daemon resource info",
				"relaunch the Desktop VM and retry the capacity observation")
		}
		if info.MemTotalKB <= 0 || info.NCPU <= 0 {
			return capacity, hostplatform.NewUnsupported("docker.desktop.vm.capacity",
				"the Desktop VM endpoint reports no usable memory or CPU evidence",
				"verify the Desktop VM resource collector can observe the selected VM",
				"collect fresh Desktop VM capacity evidence before retrying")
		}
		capacity.MemoryMB = hostplatform.ResourceObservation{
			Value:     info.MemTotalKB / 1024,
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
		// Disk: the Desktop VM's own disk allocation from its metadata
		// store. A store without a disk record leaves disk unknown and the
		// proof fails closed on the missing metric.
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

// desktopVMDiskAllocation reads the Desktop VM disk allocation from the VM's
// metadata store. It reports (megabytes, found): found is false when no store
// records the allocation, and an unreadable or unparseable store fails closed.
func desktopVMDiskAllocation(probes *dockerDesktopVMProbes) (int64, bool, error) {
	paths, err := probes.vmStores()
	if err != nil {
		return 0, false, hostplatform.NewUnsupported("docker.desktop.vm.capacity.disk",
			"the Docker Desktop VM metadata locations could not be resolved: "+err.Error(),
			"verify the host user's Docker Desktop state directory is readable",
			"check the Desktop VM installation and retry the observation")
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

// VerifyEndpointOwnership runs the Desktop VM observation for the engine
// endpoint and verifies the discovered proof against the expected binding at
// the adapter's execution boundaries. executeEndpoint marks the
// endpoint-execution boundary and fires exactly once when the verified
// endpoint is adopted; executePrivilegedFallback marks the host-daemon
// fallback boundary, which the adapter never executes, so it never fires.
// Unknown ownership, a mismatch, a missing Desktop VM and every evidence gap
// fail closed with a typed Unsupported diagnosis before either boundary
// fires.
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
