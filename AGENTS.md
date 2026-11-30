# BaseHarbor: start here

BaseHarbor is a Go CLI (`baha`) that provisions, connects and verifies application
infrastructure on the developer's own Targets. Applications declare capabilities;
Target bindings select replaceable providers. Docker/Compose and rootless
Podman/Quadlet are implemented; consult [platform support](docs/reference/platform-support.md)
for current limits. Applications need only selected services and genuine
dependencies, not a compulsory SQL/secrets/identity stack. Optional management
services have their own security requirements.


## Planning transition

Planning lives in [baseharbor-plan](https://github.com/mcpdev80/baseharbor-plan), activated at `47474109ea69475e60be4f065ad17476c71665bb`. Read its `AGENTS.md` and the assigned task note for scope, dependencies, ownership and handoffs. Product engineering rules, PR reviews and release test results stay in their existing repositories. Migration-closed issues are historical references, not evidence of implementation.


## Read according to your task

Before implementation, read [development guidelines](docs/DEVELOPMENT_GUIDELINES.md).
Use these existing sources instead of duplicating their contents:

| Need | Source |
| --- | --- |
| Product and developer journey | [README](README.md), [getting started](docs/tutorials/getting-started.md) |
| Architecture and rationale | [Architecture](docs/explanation/architecture.md), [decisions](docs/decisions/) |
| Application intent and provider boundaries | [Application contract](docs/explanation/application-contract.md), [providers](docs/explanation/providers.md), [Targets](docs/explanation/targets.md) |
| Normative and machine contracts | [Specifications](docs/spec/README.md), [schemas](spec/), [CLI](docs/reference/cli.md), [MCP](docs/reference/mcp.md) |
| Contribution and documentation rules | [Contributing](CONTRIBUTING.md), [documentation style](docs/STYLE_GUIDE.md) |
| Planned work and release checks | [baseharbor-plan](https://github.com/mcpdev80/baseharbor-plan) task/release notes; the task's PR and [internal audits](docs/internal/) for results |

## Find the implementation

- `cmd/baha/`: CLI commands and lifecycle orchestration.
- `internal/application*/`: application intent, state and lifecycle.
- `internal/providers/`, `internal/runtime/`, `internal/deployment/`: providers, runtime realization and Targets.
- `contracts/`, `spec/`: shared contracts and schemas.
- `deploy/`: runtime assets; `scripts/` and `.github/workflows/`: validation and automation.

The ecosystem also includes [Demo](https://github.com/mcpdev80/baseharbor-demo),
[Console](https://github.com/mcpdev80/baseharbor-console) and
[Node Connector](https://github.com/mcpdev80/baseharbor-node-connector).
Check affected consumers against actual source pins when changing shared contracts.

## Work and verify

Check the actual branch, remote HEAD, task scope and existing PR before editing.
For an existing shared task, continue its branch/PR; preserve other sessions'
commits and integrate remote changes before pushing. Checkpoints are leads;
confirm their claims against current source, comments and results.

Several sessions often run in parallel; follow the
[development process](docs/DEVELOPMENT_GUIDELINES.md#development-process) for
ownership, Maintainer approval and multi-session rules.

Keep runtime, capability and delivery separate. Mutations follow
plan → preflight → apply → verify; CLI, JSON and MCP share domain semantics.
Preserve ownership, concrete consequence/consent checks and secret protection.

Run formatting, vet-style, build and other non-test prechecks locally where useful.
Execute test suites in Hosted CI; use VMs only for brief smoke checks. Broaden
checks in CI as the change requires:

```bash
go vet ./...
go build -o /tmp/baha ./cmd/baha
```

Use the toolchain from [go.mod](go.mod) and the relevant CI workflow.
For docs, follow [style](docs/STYLE_GUIDE.md) and run
`bash scripts/documentation-audit.sh`; for Go layout,
`bash scripts/source-readability-audit.sh`.
Native integration tests require isolated, verified runtimes; inspect their
workflow and explicit prerequisites before enabling them.

## CI checks and commit receipts

PR and Pre-Release checks run as Hosted CI jobs. Missing, failing, or cancelled required checks block. Select by actual affected inputs and dependencies. Pre-Release may retain a previously successful gate from the same release PR only if its inputs are demonstrably unchanged. Retry failed, missing, or newly affected gates. Release publishes the exact qualified tree and its Pre-Release artifacts. The develop merge receipt still records only merge SHA and PR number.

Keep code, new or updated tests, fixtures and any necessary CI routing in the same PR. Workers may implement separate contributions in isolated worktrees. Run the required checks on the common integration candidate against its exact target branch. The PR may add or update checks for its impact. A candidate cannot suppress an applicable trusted requirement, and a required check must actually execute or have a valid unchanged-input result under the relevant workflow policy.

At feature freeze, cut the release line and let the next version continue on `develop`. Each task declares its target version and branch. Keep qualification, dependency pins and retry decisions bound to that line. Port fixes only to other affected lines through explicit PRs. A release-specific failure blocks that release and any genuinely dependent change.

Preserve live required-check protection and verify it before changing check contexts. CI work does not authorize tagging, promotion, or publication.

## CI execution discipline

Ordinary branch pushes do not start CI. Draft PRs check formatting of changed
Go files, module metadata and changed CI routing as applicable. Marking a PR ready and subsequent pushes run
its selected checks. Bundle local commits into coherent pushes. Merging into
`develop` writes the small receipt without a duplicate Source & Quality run.
Explicit validation branches and manual validation remain available.

- Batch related implementation, test and formatting changes into one coherent
  verification candidate. Run available focused non-test prechecks
  before pushing; do not use one-file pushes as a CI debugging loop.
- For the same PR, inspect the current candidate's CI result before pushing
  another candidate. An urgent correctness fix or an intentionally superseded
  candidate is an exception: record the reason and preserve the required
  cleanup and test results. Independent tasks may continue in parallel.
- Start another run only for relevant changed inputs, a diagnosed failure, or
  an explicitly justified qualification step. Resolve queue/concurrency
  blockers before launching replacement runs.
- **As little as possible, as much as necessary.** Always choose the
  smallest, fastest, least expensive set of tests that fully verifies the
  actual changed risks. Prefer focused unit/contract/regression checks and
  bounded smoke tests over heavyweight runtime journeys. Before choosing an
  expensive gate (especially Backup/Restore), state what it uniquely proves
  and why cheaper checks are insufficient. Do not trade away required coverage,
  safety, runner isolation, actual test execution or fail-closed checks.
- Select checks from actual impact. Discover ordinary Go tests by affected package. Select native runtime gates only when needed to prove affected behavior. Classify an unclear impact in the same PR; no automatic full catalog or repository-wide fallback. Existing applicable trusted checks remain required.
- Run affected checks directly. Label deliberate negative pilots and their expected failure.
- Repeated pushes that unnecessarily cancel running checks are a process
  defect. Do not hide the churn by disabling required checks or cancellation
  globally. Record the tested SHA, run/attempt, scope and outcomes in the
  authoritative task handoff.

## Release tasks

For any readiness request, apply the [canonical release audit](docs/internal/pre-release-documentation-audit.md):
readiness covers the complete ecosystem, contracts, EN/DE docs, Pages candidate,
release notes, immutable pins and actual test results. Missing, failed,
skipped or unverified required checks remain open.
Pre-release-ready excludes complete pre-release validation and promotion.
Preparation alone does not authorize that full run, merge, tag, publication or
Pages deployment. Run the required checks for the selected immutable inputs.

