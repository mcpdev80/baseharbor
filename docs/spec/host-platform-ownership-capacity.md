# Host Platform: Endpoint/VM Ownership and Runtime Capacity

**Status:** Draft  
**Version:** 0.1.0  
**Last Updated:** 2026-12-20

## Overview

This document specifies two critical invariants for host platform adapters:

1. **D1: Endpoint/VM Ownership** - Platform identity validation prevents endpoint confusion
2. **D2: Effective Runtime Capacity** - Resource observations must be current and validated

These specifications define the contract that adapters must implement to prevent
security issues and incorrect resource allocation decisions.

---

## D1: Endpoint/VM Ownership

### Problem Statement

In multi-tenant or multi-instance environments, adapters must verify that they are
communicating with the expected platform endpoint. Without ownership validation,
an adapter might:

- Send data to the wrong VM or container instance
- Leak sensitive information across tenant boundaries
- Execute operations on unintended targets

### Specification

Every platform adapter **MUST** implement `PlatformIdentity` and validate ownership
before performing operations:

```go
type PlatformIdentity interface {
    // PlatformID returns a unique, stable identifier for this platform instance.
    PlatformID() string
    
    // PlatformType returns the platform kind (e.g., "docker", "podman", "kubernetes").
    PlatformType() string
}
```

#### Ownership Validation Rules

1. **Unique Identification**: Each platform instance must have a unique `PlatformID()`
   that remains stable across restarts.

2. **Endpoint Binding**: Adapters must bind to a specific `PlatformID` and reject
   operations when the actual platform ID differs.

3. **Mismatch Handling**: When a mismatch is detected, the adapter must:
   - Return a typed `Unsupported` result with cause "platform identity mismatch"
   - Provide remediation guidance (verify target configuration)
   - Suggest next action (check that the correct host is selected)
   - **Fail closed**: never proceed with operations on mismatched endpoints

#### Example Implementation

```go
func (a *Adapter) ValidateOwnership(expectedPlatformID string) error {
    actualID := a.platform.PlatformID()
    if actualID != expectedPlatformID {
        return hostplatform.NewUnsupported(
            "endpoint.validate",
            fmt.Sprintf("platform identity mismatch: expected %s but got %s", 
                expectedPlatformID, actualID),
            "verify the target configuration and retry",
            "check that the correct host is selected",
        )
    }
    return nil
}
```

#### Test Coverage

Adapters must include tests for:
- Same platform ID accepts operations
- Different platform ID rejects operations with typed error
- Empty platform ID rejects operations (fail closed)

---

## D2: Effective Runtime Capacity

### Problem Statement

Resource observations (memory, CPU, disk) are used for capacity planning and
scheduling decisions. Stale, partial, or invalid observations can lead to:

- Overcommitting resources (causing OOM kills or throttling)
- Underutilizing available capacity
- Incorrect scaling decisions
- Failed deployments due to assumed capacity

### Specification

Adapters **MUST** implement `HostResourceObservations` with validation:

```go
type HostResourceObservations interface {
    // AvailableMemoryMB returns available memory in megabytes for the host.
    AvailableMemoryMB() int64
    
    // AvailableCPUMillis returns available CPU capacity in millicores.
    AvailableCPUMillis() int64
    
    // DiskAvailableMB returns available disk space in megabytes.
    DiskAvailableMB() int64
}
```

#### Capacity Validation Rules

1. **Freshness**: Observations must be current (within a defined staleness window).
   Adapters should timestamp observations and reject those older than the window.

2. **Zero vs. Unavailable**: A value of `0` means "unavailable" or "unknown",
   **not** "zero capacity available". Adapters must distinguish:
   - `> 0`: Valid capacity measurement
   - `= 0`: Capacity unknown (request fresh observation)
   - `< 0`: Invalid measurement (reject and log error)

3. **Partial Observations**: Adapters may return partial observations (some metrics
   available, others not). Callers must handle partial data gracefully:
   - Do not assume missing metrics are zero
   - Request fresh observations or fail explicitly
   - Document which metrics are required vs. optional

4. **Negative Values**: Negative capacity values are invalid and must be rejected:
   ```go
   if obs.AvailableMemoryMB() < 0 {
       return errors.New("invalid negative capacity observation")
   }
   ```

#### Staleness Detection

Adapters should implement staleness detection:

```go
type ResourceObservation struct {
    MemoryMB          int64
    CPUMillis         int64
    DiskMB            int64
    Timestamp         time.Time
}

func (o *ResourceObservation) IsStale(maxAge time.Duration) bool {
    return time.Since(o.Timestamp) > maxAge
}

func (o *ResourceObservation) Validate() error {
    if o.MemoryMB < 0 || o.CPUMillis < 0 || o.DiskMB < 0 {
        return errors.New("negative capacity values are invalid")
    }
    return nil
}
```

#### Example: Safe Capacity Check

```go
func (a *Adapter) CheckCapacity(required Memory, requiredCPU int64) error {
    obs := a.platform.ObserveResources()
    
    // Check for invalid observations
    if obs.AvailableMemoryMB() < 0 || obs.AvailableCPUMillis() < 0 {
        return hostplatform.NewUnsupported(
            "capacity.validate",
            "invalid negative capacity observation",
            "restart the platform agent or check system health",
            "run diagnostics on the target host",
        )
    }
    
    // Check for unavailable (zero) observations
    if obs.AvailableMemoryMB() == 0 {
        return hostplatform.NewUnsupported(
            "capacity.validate",
            "memory capacity unavailable",
            "wait for fresh observation or check agent status",
            "retry in a few seconds",
        )
    }
    
    // Validate sufficient capacity
    if obs.AvailableMemoryMB() < required.MB {
        return hostplatform.NewUnsupported(
            "capacity.insufficient",
            fmt.Sprintf("insufficient memory: need %d MB, have %d MB",
                required.MB, obs.AvailableMemoryMB()),
            "free up memory or select a larger host",
            "review current resource usage",
        )
    }
    
    return nil
}
```

#### Test Coverage

Adapters must include tests for:
- Fresh, valid observations accepted
- Stale observations rejected or refreshed
- Zero values treated as "unavailable", not "zero capacity"
- Negative values rejected with error
- Partial observations handled gracefully

---

## Integration with Host Platform Package

Both D1 and D2 integrate with the `hostplatform` package:

- **PlatformIdentity** interface provides ownership validation (D1)
- **HostResourceObservations** interface provides capacity validation (D2)
- **Unsupported** typed result provides structured error information
- **Capability** struct allows adapters to advertise support status

Adapters should use these interfaces rather than implementing platform-specific
ownership or capacity logic directly.

---

## Architecture Guard

The architecture guard test (`internal/hostplatform/architecture_guard_test.go`)
enforces that:

1. New platform-specific code (GOOS checks, `/proc` access, browser opening) is
   centralized in the `hostplatform` package
2. Adapters use the shared interfaces rather than duplicating platform logic
3. Existing code is grandfathered in via an allowlist-ratchet

This prevents fragmentation and ensures consistent ownership/capacity validation
across all adapters.

---

## Call-Site Classification (from core-819)

Per [baseharbor-plan core-819](https://github.com/mcpdev80/baseharbor-plan/blob/main/tasks/core-819-architecture-host-interface-guard.md),
host-specific call sites are classified by ownership:

- **Generic host-platform semantic**: Shared interfaces in `internal/hostplatform/` (this spec)
- **Runtime Provider implementation detail**: Provider-specific code (e.g., Podman Quadlet `systemctl --user`)
- **Target Access concern**: Target enrollment/node management (e.g., `cmd/baha/node.go`)
- **Local presentation/client concern**: CLI/UI code (e.g., `cmd/baha/tui_host_resources.go`)
- **Safe portable stdlib behavior**: No abstraction needed

### D1 Classification: VM/Endpoint Provenance without Rootful Fallback

D1 applies to engine/VM provenance validation. Per [v0.4.29 release notes](https://github.com/mcpdev80/baseharbor-plan/blob/main/releases/v0.4.29.md):

> D1 — observed engine isolation. `vm-isolated` is a separately reviewed engine classification, not proof of security equivalence to rootless. Keep observed privilege and execution location as separate facts. Require positive evidence that the selected endpoint belongs to the selected running VM/machine, its owner and access boundary; a context name, executable, socket path, Darwin host or reported rootful status alone is insufficient. Mismatch or unknown provenance yields a typed diagnosis, never a fallback to a privileged host daemon.

**Implementation ownership**: `internal/hostplatform/PlatformIdentity` interface provides the contract;
individual runtime adapters (Docker, Podman, Kubernetes) implement validation logic.

**Negative tests required** (per card 0429-002 acceptance):
- Unknown VM ownership (empty PlatformID) → fail closed
- Endpoint mismatch (wrong PlatformID) → typed `Unsupported` error
- Rootful fallback denial when provenance unknown → explicit typed diagnosis

### D2 Classification: Engine/VM Capacity with Source/Timestamp/Limits/Quality

D2 applies to effective runtime capacity observations. Per [v0.4.29 release notes](https://github.com/mcpdev80/baseharbor-plan/blob/main/releases/v0.4.29.md):

> D2 — effective runtime capacity. Capacity evidence identifies the selected engine/VM, source, timestamp, applicable limits and quality (measured/estimated/unknown). Physical-host RAM is not effective runtime capacity. `MemTotal` is capacity, not available memory; `MemFree` alone is not `MemAvailable`. `VM MemTotal − sum(docker stats)` is a partial estimate and must not by itself establish SAFE. Prefer non-mutating observations of runtime-visible available memory/pressure and limits; report uncertainty; never turn missing evidence into safe admission.

**Implementation ownership**: `internal/hostplatform/HostResourceObservations` interface provides
the generic host property (without VM budget coupling); runtime/engine observers supply
selected runtime/VM evidence with source, timestamp and quality metadata.

**Negative tests required** (per card 0429-002 acceptance):
- Stale capacity (zero values) → treated as "unknown", not "zero capacity"
- Negative capacity values → fail closed with typed error
- Partial observations → callers must check each metric independently

---

## References

- [Host Platform Interfaces](https://github.com/mcpdev80/baseharbor/blob/HEAD/internal/hostplatform/host.go)
- [Capability Result Types](https://github.com/mcpdev80/baseharbor/blob/HEAD/internal/hostplatform/capability.go)
- [Architecture Guard Test](https://github.com/mcpdev80/baseharbor/blob/HEAD/internal/hostplatform/architecture_guard_test.go)
- [Contract Tests](https://github.com/mcpdev80/baseharbor/blob/HEAD/internal/hostplatform/contract_test.go)
- [core-819 Task](https://github.com/mcpdev80/baseharbor-plan/blob/main/tasks/core-819-architecture-host-interface-guard.md)
- [v0.4.29 Release Scope](https://github.com/mcpdev80/baseharbor-plan/blob/main/releases/v0.4.29.md)