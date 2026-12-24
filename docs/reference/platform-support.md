# Platform support

Support applies to a specific runtime, operating system and architecture.
A published binary, container image or cross-build is not a runtime acceptance
result. This table records the v0.4.29 qualification of frozen candidate
[`0e8e1d7896017f2761071ae6151d2cfa7e88d2d1`](https://github.com/mcpdev80/baseharbor/commit/0e8e1d7896017f2761071ae6151d2cfa7e88d2d1)
on `develop` (2026-12-23). Every label follows exact-source evidence from the
existing GitHub Actions lanes; the [v0.4.29 qualification record](#v0429-qualification-record)
binds each claim to its exact candidate, OS, architecture, engine, runner,
job URL and elapsed time. A real smoke qualifies only its exercised subset; a
build, mock or cross-build never earns TESTED or SUPPORTED.

| Host / execution context | Runtime | amd64 | arm64 | Evidence / limitation |
| --- | --- | --- | --- | --- |
| Native Linux | Docker / Compose | TESTED (runtime) | Build/published artifact; runtime unproven | [Candidate runtime acceptance](https://github.com/mcpdev80/baseharbor/actions/runs/51461412758/job/159027585586): ubuntu-latest, Docker engine, 9m39s, success; plus the broad Linux unit suite (record row 3) |
| Native Linux, user systemd | Rootless Podman / Quadlet | TESTED (runtime) | Build/published artifact; runtime unproven | [Candidate runtime acceptance](https://github.com/mcpdev80/baseharbor/actions/runs/51461413224/job/159027592997): ubuntu-latest, rootless Podman + Quadlet, 9m42s, success; user systemd is required |
| WSL2 Linux guest | Prepared TLS/mTLS target (Dev Remote; no container-engine claim) | TESTED (exercised subset) | Unproven | [Genuine WSL2 remote journey](https://github.com/mcpdev80/baseharbor/actions/runs/51454249359/job/159003377763): windows-2025 with a genuine imported WSL2 guest, GOOS=linux amd64 inside the guest, 2m35s, success. Dev Local remains a guide plus a fail-closed real-host binding; see the [WSL2 Dev Local guide](../how-to/wsl2-dev-local.md). A Linux binary does not prove WSL service/network/terminal behavior |
| Native Windows | Any | Unsupported release binary/runtime | Unsupported | No native Windows Core artifact or live lifecycle qualification. The Doctor fails closed on native Windows toward a WSL2 Linux guest |
| Native macOS | Remote/VM Target client | Published binary; cross-build/vet and packaging verified; no native run | Published binary; PORTABILITY-VERIFIED (native conformance, installer and updater on macos-15 arm64) | Hosted Darwin lanes (record rows 5–10). Core runtime on macOS is NOT RUN / deferred under [core-884](https://github.com/mcpdev80/baseharbor-plan/blob/main/tasks/core-884-tests-macos-runtime-real-mac.md); macOS Docker Desktop and Podman Machine runtime evidence is neither TESTED nor SUPPORTED |
| Linux | Kubernetes / K3s | Architecture/adoption proof only | Unproven | Kubernetes source/adoption tests do not deliver a supported Runtime Provider |
| Linux | OpenShift / OKD | Planned | Unproven | Later runtime implementation; no support from namespace design alone |
| Linux remote node | [Node Connector](https://github.com/mcpdev80/baseharbor-node-connector) -> Docker / Podman | Integration pending | Unproven | Public package tests/CI prove Connector-local boundaries; full pinned Core -> Connector -> remote runtime lifecycle evidence is still required |
| Browser | [Console](https://github.com/mcpdev80/baseharbor-console) -> HTTPS Core | Partial live qualification | Host-independent UI; architecture-specific browser evidence | Native evidence proves authenticated admission, runtime list/inspect/metrics, terminal and log streaming; complete application mutation/rotation/final release pinning remains pending |

Linux amd64/arm64 release artifacts are configured by `.goreleaser.yaml`.
Runtime acceptance must retain its original runner/host identity and input
references. New architectures and hosts become supported only after their own
lifecycle, security, ownership, recovery and cleanup evidence passes. Browser
versions require separate UI/authentication coverage.

Lifecycle commands use an embedded cross-process lock probe on Linux amd64.
On other platforms, the probe is built on demand and requires Go on `PATH`
in the environment running `baha`. Lifecycle commands that need the probe
stop if it cannot be built or run.

## v0.4.29 qualification record

One frozen candidate qualifies this matrix:
`0e8e1d7896017f2761071ae6151d2cfa7e88d2d1` (`develop`, 2026-12-23), which
contains every merged platform lane. The dependency lanes ran on their exact
PR heads, which this repository squash-merges into that candidate; each row
below binds its receipt to the exact source SHA, OS, architecture, engine,
runner, job URL and elapsed time. No lane was replayed for this record.

| # | Lane | Exact source | OS / architecture | Engine | Runner | Job | Elapsed | Result |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 1 | Native Linux runtime acceptance (Docker/Compose) | candidate `0e8e1d789` (develop push) | Linux amd64 | Docker Engine | ubuntu-latest | [job 159027585586](https://github.com/mcpdev80/baseharbor/actions/runs/51461412758/job/159027585586) | 9m39s | success |
| 2 | Native Linux runtime acceptance (rootless Podman/Quadlet) | candidate `0e8e1d789` (develop push) | Linux amd64 | rootless Podman + Quadlet | ubuntu-latest | [job 159027592997](https://github.com/mcpdev80/baseharbor/actions/runs/51461413224/job/159027592997) | 9m42s | success |
| 3 | Broad Linux unit suite (Go unit shards cli-0..cli-3, affected Go packages) | `031058154` (PR #2219 head) | Linux amd64 | — | ubuntu-latest | [run 51454249359](https://github.com/mcpdev80/baseharbor/actions/runs/51454249359) | shards 3m21s–5m21s; affected packages 2m7s | success |
| 4 | Genuine WSL2 Dev Remote journey | `e673878bc` (PR #2216 head), `031058154` (PR #2219 head) | Windows host; genuine imported WSL2 guest; GOOS=linux amd64 inside the guest | prepared TLS/mTLS target (no container-engine claim) | windows-2025 | [job 158395060513](https://github.com/mcpdev80/baseharbor/actions/runs/51276905953/job/158395060513), [job 159003377763](https://github.com/mcpdev80/baseharbor/actions/runs/51454249359/job/159003377763) | 2m17s; 2m35s | success |
| 5 | Hosted Darwin cross-build/vet (arm64 + amd64) | `031058154` (PR #2219 head, Source format job) | Darwin targets, cross-built | — | ubuntu-latest | [job 159003166091](https://github.com/mcpdev80/baseharbor/actions/runs/51454249359/job/159003166091) | 2m35s | success |
| 6 | Native Darwin platform conformance | `e673878bc` (PR #2216 head), `aaa0b8e57` (PR #2217 head) | darwin/arm64 | — | macos-15 | [job 158395060466](https://github.com/mcpdev80/baseharbor/actions/runs/51276905953/job/158395060466), [job 157879670612](https://github.com/mcpdev80/baseharbor/actions/runs/51124751848/job/157879670612) | 33s; 41s | success |
| 7 | Native Windows platform conformance (WSL2 boundary) | `e673878bc` (PR #2216 head), `aaa0b8e57` (PR #2217 head) | windows/amd64 | — | windows-2025 | [job 158395060538](https://github.com/mcpdev80/baseharbor/actions/runs/51276905953/job/158395060538), [job 157879670766](https://github.com/mcpdev80/baseharbor/actions/runs/51124751848/job/157879670766) | 1m1s; 58s | success |
| 8 | Darwin host adapter conformance (incl. Docker Desktop adapter behavior) | `aaa0b8e57` (PR #2217 head) | darwin/arm64 | no real engine/VM; deterministic injected fixtures | macos-15 | [job 157879670548](https://github.com/mcpdev80/baseharbor/actions/runs/51124751848/job/157879670548) | 1m2s | success |
| 9 | Darwin installer verification (archive selection + checksum rejection) | `f06398723` (PR #2197 head) | darwin/arm64 | local candidate archive via stub (no published artifact) | macos-15 | [job 156457644608](https://github.com/mcpdev80/baseharbor/actions/runs/50703488069/job/156457644608) | 8s | success |
| 10 | Darwin self-update tests | `4c49bf989` (PR #2196 head) | darwin/arm64 | — | macos-15 | [job 156611060457](https://github.com/mcpdev80/baseharbor/actions/runs/50752036928/job/156611060457) | 1m30s | success |

Darwin arm64/amd64 release archives ship with checksums and provenance
subjects (merged as
[`020155e182144757169038c2fa9cba4fb28dd829`](https://github.com/mcpdev80/baseharbor/commit/020155e182144757169038c2fa9cba4fb28dd829)).
The Release Source Preflight flow verifies the release snapshot, asserting
both Darwin archives and their checksums on release-source qualification;
published Darwin artifact verification follows the authorized v0.4.29
publication. macOS Docker Desktop and Podman Machine runtime evidence is
NOT RUN and deferred under core-884; neither a mock nor a build earns TESTED
or SUPPORTED there.

## macOS and Docker Desktop

Hosted macOS CI qualifies the Darwin Docker Desktop adapter without starting
a runtime VM: Darwin-side command selection, endpoint parsing, fail-closed
endpoint ownership and unavailable/insufficient VM diagnostics run against
deterministic injected fixtures (record row 8). This is adapter-behavior
proof only. It is not an end-to-end startup claim, it does not establish Dev
Local runtime support, and the live engine smoke plus actual HTTPS and
owned-cleanup verification are deferred to the separate real Mac runner
qualification
([core-884](https://github.com/mcpdev80/baseharbor-plan/blob/main/tasks/core-884-tests-macos-runtime-real-mac.md)).
Native macOS remains an unsupported Core release runtime.

## Doctor support claims

The Doctor reports its host-OS claim from this same matrix: Linux is the
supported runtime host; Darwin is a published, portability-verified client
host; native Windows and other unpublished platforms fail closed toward a
WSL2 Linux guest instead of claiming support.

Companion repositories are public, but they remain optional implementations
behind Core-owned contracts. The Console never talks directly to a runtime or
Node Connector. The Node Connector transports bounded operations selected and
authorized by Core; it does not own desired state, authorization, placement or
reconciliation. Their own CI is necessary but not sufficient for BaseHarbor
release support: the current release line requires exact-ref
cross-repository evidence through the release requirements.
