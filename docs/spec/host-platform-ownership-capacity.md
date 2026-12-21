# Host platform ownership and capacity

This specification defines D1 and D2 for the
[host-platform boundary](capability-first-v0425.md) and follows the reviewed
[v0.4.29 decisions](https://github.com/mcpdev80/baseharbor-plan/blob/main/releases/v0.4.29.md#reviewed-decisions).

## D1 — Endpoint and VM ownership

Before operating on an endpoint, the runtime adapter MUST establish that it
belongs to the selected running engine or VM, its owner and its access boundary.
`PlatformIdentity` carries a stable identity established by the adapter.
`ValidatePlatformIdentity` compares that evidence with the expected binding.
Context names, executable names, socket paths, host OS and reported rootful mode
alone are discovery hints.

Unknown ownership and mismatches MUST stop the operation with a typed
`Unsupported` diagnosis carrying a cause, remediation and next action.
An adapter MUST NOT fall back to a privileged host daemon in either case.

Keep observed privileges and execution location as separate facts.
`vm-isolated` requires separate verification and confers no rootless equivalence.
Verify VM-side resource ownership and host bind-mount and file-sharing
permissions. Preserve workload policy, user choice and explicit rootful-host
opt-in.

## D2 — Effective runtime capacity

Each metric from `HostResourceObservations` carries a `ResourceObservation` with
a value, collector source, timestamp and quality (`measured`, `estimated` or
`unknown`). The zero struct represents missing evidence. A measured zero with
valid source and timestamp is a genuine zero.

The consumer MUST validate each required metric independently.
`ValidateFresh` rejects negative values, unknown or invalid quality, missing
source and timestamps outside the freshness window. The caller supplies the
evaluation time and a positive maximum age. A timestamp at the age limit is
fresh. A missing or future timestamp is stale. An estimate retains its quality
after validation. Partial observations remain usable for the metrics they
actually describe.

The runtime observer supplies evidence for the selected engine or VM, including
its identity and applicable limits. Admission uses the constraining budget and
MUST NOT report SAFE with stale or missing required evidence. Physical host RAM
cannot establish effective runtime capacity. `MemTotal` is total capacity.
`MemFree` alone cannot establish `MemAvailable`. VM total memory minus container
stats is a partial estimate and cannot establish SAFE on its own. Prefer
non-mutating observations of runtime-visible available memory, pressure and
limits. Report uncertainty through the typed admission and remediation model.

## Adapter conformance

Import `internal/hostplatform/hostplatformtest` from adapter tests.
Use `CheckEndpointOwnership` with the adapter operation and instruments at both
execution boundaries, where the selected endpoint or privileged fallback would
be called. Feed it observations established by the adapter's provenance fixtures.
Use `CheckResourceObservations` with the real adapter's outputs for controlled
fixtures, including stale, estimated and partially missing metrics.
`CheckUnsupported` checks the diagnosis returned by an adapter operation.

## Call-site ownership

The inventory covers the main list and macOS supplement in
[#819](https://github.com/mcpdev80/baseharbor/issues/819).

| Call site | Ownership | Responsibility |
| --- | --- | --- |
| `internal/hostresource/memory.go` | Host platform | Linux memory and pressure collection via `/proc/meminfo` and PSI. |
| `cmd/baha/app_memory_preflight.go` | Local client | Presents capacity failures and Linux-specific remediation. |
| `cmd/baha/app_backup_restore_guided.go`, `cmd/baha/guided_password_file_{linux,darwin}.go` | Host platform | Temporary secret handoff and terminal mechanics. The guided flow consumes the build-tagged implementations introduced for #882. |
| `internal/hosttrust/hosttrust.go` | Host platform | System trust installation and capability detection. |
| `internal/operatorauth/login.go`, `cmd/baha/human_open.go` | Host platform | Browser launch mechanics shared by login and CLI handoff. |
| `internal/health/doctor.go`, `cmd/baha/control_plane_operations.go` | Local client | Reports OS identity, discovered executables and observed support. Discovery alone cannot establish support. |
| `cmd/baha/update.go`, `.goreleaser.yaml`, `scripts/install.sh`, `.github/workflows/release.yml` | Local client / distribution | Artifact and platform selection, install, update and attestation. |
| `internal/runtime/`, `internal/deployment/`, `internal/orgconfig/`, `internal/operatorauth/config.go` | Host platform / portable standard library | XDG defaults, state roots and custom home fallbacks are path policy. Calling `os.UserCacheDir`, joining paths and ordinary file I/O use portable library semantics directly. |
| `cmd/baha/tui_host_resources.go` | Local client | Presentation consumes capacity evidence. The direct `/proc` reads belong with host collection. |
| `internal/runtime/terminal/process_other.go`, `internal/runtimeexplorer/terminal.go` | Host platform | PTY availability and terminal mechanics. Runtime Explorer consumes the capability. |
| `internal/runtime/docker_engine.go` | Runtime Provider | Selected engine and observed privilege and isolation (D1). |
| `internal/providers/runtime/podman/provider.go`, `quadlet_runtime.go` (same package) | Runtime Provider | Quadlet availability and `systemctl --user` workload realization. |
| `internal/application/workload_security.go` | Runtime Provider | The engine observer supplies the selected socket facts. Workload security retains ownership of mount policy. |
| `cmd/baha/node.go` | Target Access | Node installation and its user service. Target Access owns the unsupported diagnosis. |
| `internal/devgateway/gateway.go`, `internal/devgateway/render.go` | Host platform / Runtime Provider | Host loopback and address-family behavior. Runtime provider owns port publication. Verify client reachability over the intended IPv4 and IPv6 paths. |
