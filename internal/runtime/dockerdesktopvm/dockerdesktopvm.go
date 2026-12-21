// Package dockerdesktopvm provides the Docker Desktop VM proof for the Docker
// runtime provider. It establishes the "vm-isolated" status required by the
// host-platform boundary (docs/spec/host-platform-ownership-capacity.md): a
// Desktop VM is treated as an isolated runtime only when its endpoint is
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
package dockerdesktopvm

import (
	"strconv"
	"time"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
)

// capacityFreshness is the maximum age of effective Desktop VM capacity evidence
// before ValidateFresh must reject it as stale.
const capacityFreshness = 5 * time.Minute

// VMState is the Desktop VM evidence the endpoint probe supplied. It is
// populated from a single verified docker info probe plus the VM's own
// bind-mount and socket protection, never from a fallback or from context
// names. The fields are exported inputs so callers (and fixture tests) can
// describe a verified endpoint without a builder.
type VMState struct {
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

// VMCapacity is the effective Desktop VM capacity the endpoint supplied. Each
// metric carries a value, collector source, timestamp and quality so
// ValidateFresh can confirm the evidence is fresh and unknown quality is
// rejected instead of accepted as a fabricated estimate.
type VMCapacity struct {
	MemoryMB  hostplatform.ResourceObservation
	CPUMillis hostplatform.ResourceObservation
	DiskMB    hostplatform.ResourceObservation
}

// CapacityRequirement is the minimum effective Desktop VM capacity a workload
// needs. Zero fields are optional.
type CapacityRequirement struct {
	MemoryMB  int64
	CPUMillis int64
	DiskMB    int64
}

// VMIsolation proves that the selected Docker Desktop endpoint runs inside a
// verified Desktop VM whose owner, bind-mount and socket protection and fresh
// effective capacity satisfy the host-platform boundary. The zero value is not
// a proof; call VerifyVMIsolation before treating the endpoint as isolated.
type VMIsolation struct {
	state    VMState
	capacity VMCapacity
	// now is the evaluation time for capacity freshness. It defaults to
	// time.Now so production calls need no clock, and tests inject a fixed
	// time so the freshness window is deterministic.
	now func() time.Time
}

// NewVMIsolation creates a Desktop VM proof from the endpoint state and the
// effective capacity the VM supplied. The freshness clock defaults to
// time.Now.
func NewVMIsolation(state VMState, capacity VMCapacity) *VMIsolation {
	return &VMIsolation{state: state, capacity: capacity, now: time.Now}
}

// NewVMIsolationWithClock creates the same proof with an injected freshness
// clock, so D2 tests evaluate the freshness window deterministically.
func NewVMIsolationWithClock(state VMState, capacity VMCapacity, now func() time.Time) *VMIsolation {
	return &VMIsolation{state: state, capacity: capacity, now: now}
}

// PlatformID returns the verified endpoint daemon identity as the Desktop VM's
// stable platform identity. Unknown ownership leaves it empty so
// ValidatePlatformIdentity rejects it as unknown instead of matching a
// fabricated placeholder.
func (v *VMIsolation) PlatformID() string {
	return v.state.EndpointID
}

// PlatformType returns the Desktop VM platform kind.
func (v *VMIsolation) PlatformType() string {
	return "docker-desktop-vm"
}

// AvailableMemoryMB observes effective VM memory from the VM's own evidence.
func (v *VMIsolation) AvailableMemoryMB() hostplatform.ResourceObservation {
	return v.capacity.MemoryMB
}

// AvailableCPUMillis observes effective VM CPU from the VM's own evidence.
func (v *VMIsolation) AvailableCPUMillis() hostplatform.ResourceObservation {
	return v.capacity.CPUMillis
}

// DiskAvailableMB observes effective VM disk from the VM's own evidence.
func (v *VMIsolation) DiskAvailableMB() hostplatform.ResourceObservation {
	return v.capacity.DiskMB
}

// VerifyVMIsolation proves the endpoint runs inside a verified Desktop VM and
// returns a typed Unsupported diagnosis for any gap: an unknown, stopped,
// missing or mismatched VM, unknown ownership, unsafe host paths or sockets,
// or a missing, stale or unknown budget. It never falls back to a host daemon
// and never infers capacity from the physical host.
//
// expectedID is the binding the endpoint must own; required is the effective
// VM capacity the workload needs. A measured zero capacity is a genuine zero,
// not a missing budget.
func (v *VMIsolation) VerifyVMIsolation(expectedID string, required CapacityRequirement) error {
	if err := hostplatform.ValidatePlatformIdentity(v, expectedID); err != nil {
		return err
	}
	if err := v.checkVMOwner(); err != nil {
		return err
	}
	if err := v.checkIsolation(); err != nil {
		return err
	}
	return v.checkEffectiveCapacity(required)
}

// checkVMOwner rejects an endpoint that carries no verified Desktop VM owner,
// because a bare socket without an owner is not a verified VM.
func (v *VMIsolation) checkVMOwner() error {
	if v.state.VMOwner == "" || v.state.EndpointID == "" {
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
func (v *VMIsolation) checkIsolation() error {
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
func (v *VMIsolation) checkEffectiveCapacity(required CapacityRequirement) error {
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
