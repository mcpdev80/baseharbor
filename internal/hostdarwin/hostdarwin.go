//go:build darwin

// Package darwin provides the native macOS host adapter behind the
// internal/hostplatform shared contract.
//
// The adapter exposes Darwin's native paths, browser launch, terminal
// detection and read-only trust status without claiming any automatic
// Keychain or system-trust mutation. It is build-tagged for darwin so the
// portable code paths keep using the shared interfaces on every other host.
package darwin

import (
	"os"
	"time"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
)

// HostAdapter is the concrete darwin host adapter. It implements the narrow
// host and observation interfaces the shared contract defines for adapters.
type HostAdapter struct {
	// platformID is the resolved machine identifier, resolved lazily so
	// repeated observations stay stable.
	platformID string

	// ephemeralDir is the operation-scoped directory for secure materials.
	// It defaults to the system temp dir when left empty.
	ephemeralDir string

	// clock returns the current time; overridable in tests.
	clock func() time.Time
}

// NewHostAdapter returns a darwin host adapter bound to this process.
func NewHostAdapter() *HostAdapter {
	return &HostAdapter{clock: time.Now}
}

// Host returns the darwin host adapter as the shared PlatformIdentity contract.
func Host() hostplatform.PlatformIdentity {
	return NewHostAdapter()
}

// PlatformID returns a stable, native identifier for this host.
//
// It resolves the Darwin machine identifier once and caches it, so every
// observation reports the same provenance without repeated system calls.
func (h *HostAdapter) PlatformID() string {
	if h.platformID == "" {
		h.platformID = resolvedPlatformID()
	}
	return h.platformID
}

// PlatformType returns the native runtime platform kind.
func (h *HostAdapter) PlatformType() string {
	return "native"
}

// HostID returns the resolved host identity, resolving it lazily on first use.
func (h *HostAdapter) HostID() string {
	return h.PlatformID()
}

// availableMemoryMB observes usable host memory the way the runtime sees it.
func (h *HostAdapter) AvailableMemoryMB() hostplatform.ResourceObservation {
	available, ok := availableMemoryBytes()
	if !ok {
		return hostplatform.ResourceObservation{}
	}
	return hostplatform.ResourceObservation{
		Value:     int64(available / (1 << 20)),
		Source:    "darwin.vm_statistics",
		Timestamp: h.now(),
		Quality:   hostplatform.QualityMeasured,
	}
}

// AvailableCPUMillis observes available host CPU capacity in millicores.
//
// Darwin reports load average rather than per-process usage, so the adapter
// derives a measured estimate from the 1-minute load and the core count.
func (h *HostAdapter) AvailableCPUMillis() hostplatform.ResourceObservation {
	load, cores := hostLoadAndCores()
	if load <= 0 || cores <= 0 {
		return hostplatform.ResourceObservation{}
	}
	// Available capacity is the core count minus the current load, in
	// millicores. Clamp the load at the core count so a load below the core
	// count cannot report negative used CPU, and clamp the result at zero so a
	// saturated host never reports available capacity.
	load = clampPositive(load)
	available := int64((float64(cores) - load) * 1000)
	if available < 0 {
		available = 0
	}
	if available <= 0 {
		return hostplatform.ResourceObservation{}
	}
	return hostplatform.ResourceObservation{
		Value:     available,
		Source:    "darwin.load_average",
		Timestamp: h.now(),
		Quality:   hostplatform.QualityMeasured,
	}
}

// DiskAvailableMB observes available host disk space for the home volume.
func (h *HostAdapter) DiskAvailableMB() hostplatform.ResourceObservation {
	available := availableDiskBytes()
	if available == 0 {
		return hostplatform.ResourceObservation{}
	}
	return hostplatform.ResourceObservation{
		Value:     int64(available / (1 << 20)),
		Source:    "darwin.statfs",
		Timestamp: h.now(),
		Quality:   hostplatform.QualityMeasured,
	}
}

func (h *HostAdapter) now() time.Time {
	if h.clock == nil {
		return time.Now()
	}
	return h.clock()
}

// ephemeralRoot resolves the secure-material working directory.
func (h *HostAdapter) ephemeralRoot() string {
	if h.ephemeralDir != "" {
		return h.ephemeralDir
	}
	return os.TempDir()
}
