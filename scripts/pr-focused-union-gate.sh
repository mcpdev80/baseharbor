#!/usr/bin/env bash
# Execute one trusted PR-focused union gate (card 0428-356).
#
# The caller (workflow, Owner scope) passes a validated trusted executor
# descriptor from scripts/pr-union-executors.py as a bounded
# --kind/--gate/--runtime/--gate-id tuple.  This runner never evaluates
# candidate-provided shell text, never runs release, tag, deployment or other
# productive actions, and never reports a placeholder or skipped result as
# execution: each dispatch runs the concrete existing PR-safe focused check and
# exits with its real terminal status.  An unmapped tuple or a missing required
# input fails before any green result.
set -euo pipefail

kind=""
gate=""
runtime=""
gate_id=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --kind) kind="${2:-}"; shift 2 ;;
    --gate) gate="${2:-}"; shift 2 ;;
    --runtime) runtime="${2:-}"; shift 2 ;;
    --gate-id) gate_id="${2:-}"; shift 2 ;;
    *) echo "REJECT: unknown runner argument $1" >&2; exit 2 ;;
  esac
done
[[ -n "$gate_id" ]] || reject "gate ID required"

reject() { echo "REJECT: $1" >&2; exit 2; }

[[ "$gate_id" =~ ^[a-z0-9][a-z0-9._-]*(/[a-z0-9][a-z0-9._-]*){1,2}$ ]] ||
  reject "invalid gate ID"
[[ "$kind" =~ ^[a-z][a-z0-9-]*$ ]] || reject "invalid executor kind"
if [[ "$gate" != "" && ! "$gate" =~ ^[a-z0-9][a-z0-9._-]*$ ]]; then
  reject "invalid gate name"
fi
if [[ -z "$runtime" ]]; then
  runtime="static"
fi
case "$runtime" in docker|podman|static) ;; *) reject "invalid runtime" ;; esac
case "$gate_id" in
  atomic/static/mcp|atomic/static/shell-ux|atomic/static/ci-fast-check)
    reject "release-only gate is not PR-executable: $gate_id" ;;
  native/*)
    reject "native checks run through the native planner executor: $gate_id" ;;
esac

# Requires python3, git and bash (>= 4).  No network, no container runtime and
# no writable path outside RUNNER_TEMP is needed for descriptor validation.

# The trusted executor registry is the sole command authority.  The workflow
# must point BASEHARBOR_TRUSTED_REGISTRY at the trusted controller-pool copy
# (`git show "$controller:scripts/pr-union-executors.py"`, same bootstrap
# pattern as the trusted pr-gate-plan.py/pr-gate-coverage.json policy files in
# .github/workflows/ci.yml pr_plan).  Without a set and valid path this runner
# fails closed: the PR checkout copy is candidate data, never executor
# authority.  The bounded tuple must re-resolve to exactly the command
# arguments the trusted descriptor names; candidate-controlled data never
# reaches this comparison.
python3 - "$kind" "$gate" "$runtime" "$gate_id" <<'PY' || reject "gate ID does not match a trusted executor descriptor"
import importlib.util
import os
import pathlib
import sys

raw = os.environ.get("BASEHARBOR_TRUSTED_REGISTRY", "").strip()
if not raw:
    raise SystemExit("BASEHARBOR_TRUSTED_REGISTRY is not set: no executor authority")
registry = pathlib.Path(raw)
if not registry.is_absolute() or registry.name != "pr-union-executors.py" or not registry.is_file():
    raise SystemExit("BASEHARBOR_TRUSTED_REGISTRY is not a trusted registry file")
spec = importlib.util.spec_from_file_location("pr_union_executors_trusted", registry)
if spec is None or spec.loader is None:
    raise SystemExit("cannot load trusted registry")
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
if module.ROOT != registry.parent:
    raise SystemExit("trusted registry path mismatch")
if module.registry_errors():
    raise SystemExit("trusted registry is incomplete: " + "; ".join(module.registry_errors()))
kind, gate, runtime, gate_id = sys.argv[1:5]
executor = module.executor_for(gate_id)
if executor is None:
    raise SystemExit("unmapped gate ID")
if executor["kind"] != kind:
    raise SystemExit("kind differs from registry")
if executor["gate"] != gate:
    raise SystemExit("gate name differs from registry")
if executor["runtime"] != runtime:
    raise SystemExit("runtime differs from registry")
PY

emit() {
  # One machine-readable result line with the exact gate ID, then the real
  # terminal status flows through the caller's exit code.
  printf 'UNION-GATE %s\n' "{\"gate_id\":\"$gate_id\",\"kind\":\"$kind\",\"runtime\":\"$runtime\",\"executor\":\"$1\",\"result\":\"$2\"}"
}

cd "$(git rev-parse --show-toplevel)"

case "$kind" in
  adoption)
    case "$gate_id" in
      adoption/conformance)
        # Exact adoption/conformance gate-owner parity (Owner correction
        # 2026-11-29).  Original owner commands:
        #  1. .github/workflows/pre-release.yml:666 — six -run expressions
        #     with -count=1 (executed verbatim, first).
        #  2. scripts/adoption-conformance.sh:11-13 — run_conformance, the
        #     repo script of the adoption gate owner; its additional pattern
        #     TestRealWorldCorpusComposition executes as its own expression.
                #  3. .github/workflows/pre-release.yml:667-673 — the legacy
        #     workload-pattern guard, executed trusted from
        #     BASEHARBOR_TRUSTED_SCRIPT_DIR/pr-union-adoption-legacy-guard.sh.
        #     The directory requirement is checked here (dispatch point), not
        #     at the kind header: gates whose check needs no trusted helper
        #     (the realworld corpus family) stay executable without it.
        if [[ -z "${BASEHARBOR_TRUSTED_SCRIPT_DIR:-}" ]]; then
          reject "trusted script directory required"
        fi
        [[ -d "$BASEHARBOR_TRUSTED_SCRIPT_DIR" ]] ||
          reject "trusted script directory is not a directory"
        go test ./internal/repositoryinspect -run 'TestAdoptionConformanceCorpus|TestInspectionBudget|TestCollectSnapshotSkips|TestKubernetesDocumentLimit|TestWorkloadSourceCrossSourceSemanticParity|TestWorkloadSourceResolution' -count=1
        go test ./internal/repositoryinspect -run 'TestAdoptionConformanceCorpus|TestCollectSnapshotSkips|TestInspectionBudget|TestKubernetesDocumentLimit|TestRealWorldCorpusComposition' -count=1
        # The guard ALWAYS scans the PR candidate checkout, never the
        # controller copy: the controller provides only the immutable guard
        # program (fail-closed below), the scan target stays the candidate
        # tree, exactly like the release owner job.
        trusted_guard="${BASEHARBOR_TRUSTED_SCRIPT_DIR}/pr-union-adoption-legacy-guard.sh"
        [[ -f "$trusted_guard" ]] || reject "trusted legacy guard unavailable: $trusted_guard"
        bash "$trusted_guard"
        ;;
      adoption/realworld-compose)
        go build -o "${RUNNER_TEMP:-/tmp}/baha-union-adoption" ./cmd/baha
        BAHA="${RUNNER_TEMP:-/tmp}/baha-union-adoption" CORPUS_CATEGORY=compose \
          bash scripts/realworld-workload-source-corpus.sh
        ;;
      adoption/realworld-quadlet)
        go build -o "${RUNNER_TEMP:-/tmp}/baha-union-adoption" ./cmd/baha
        BAHA="${RUNNER_TEMP:-/tmp}/baha-union-adoption" CORPUS_CATEGORY=quadlet \
          bash scripts/realworld-workload-source-corpus.sh
        ;;
      adoption/realworld-kubernetes)
        go build -o "${RUNNER_TEMP:-/tmp}/baha-union-adoption" ./cmd/baha
        BAHA="${RUNNER_TEMP:-/tmp}/baha-union-adoption" CORPUS_CATEGORY=kubernetes \
          bash scripts/realworld-workload-source-corpus.sh
        ;;
      *) reject "unmapped adoption gate: $gate_id" ;;
    esac
    emit pr_focused_union_gate pass
    ;;
  ha)
    [[ "$gate" =~ ^(data|identity|observability|routing)$ ]] || reject "unknown HA group: $gate"
    [[ "$runtime" == docker || "$runtime" == podman ]] || reject "HA gate requires a container runtime"
    BASEHARBOR_TEST_RUNTIME="$runtime" bash scripts/v0.4.21-ha-acceptance.sh "$gate"
    emit pr_focused_union_gate pass
    ;;
  integration-static)
    case "$gate" in
      configuration-policy|browser-terminal) ;;
      *) reject "unmapped static integration gate: $gate_id" ;;
    esac
    [[ "$runtime" == static ]] || reject "static integration gate requires the static runtime"
    # The real check needs the exact candidate and Demo revisions; the trusted
    # workflow passes them explicitly.  Missing inputs fail before any green.
    candidate="${BASEHARBOR_UNION_CANDIDATE_SHA:-}"
    demo="${BASEHARBOR_UNION_DEMO_SHA:-}"
    [[ "$candidate" =~ ^[0-9a-f]{40}$ ]] || reject "candidate SHA required for $gate_id"
    [[ "$demo" =~ ^[0-9a-f]{40}$ ]] || reject "demo SHA required for $gate_id"
    python3 scripts/pre-release-integration.py --gate "$gate_id" \
      --candidate "$candidate" --demo "$demo" --tag pr \
      --output "${RUNNER_TEMP:-/tmp}/pr-focused-union-$gate"
    emit pr_focused_union_gate pass
    ;;
  integration-core-bootstrap)
    [[ "$runtime" == docker || "$runtime" == podman ]] || reject "core bootstrap requires a container runtime"
    candidate="${BASEHARBOR_UNION_CANDIDATE_SHA:-}"
    demo="${BASEHARBOR_UNION_DEMO_SHA:-}"
    [[ "$candidate" =~ ^[0-9a-f]{40}$ ]] || reject "candidate SHA required for $gate_id"
    [[ "$demo" =~ ^[0-9a-f]{40}$ ]] || reject "demo SHA required for $gate_id"
    python3 scripts/pre-release-integration.py --gate "$gate_id" \
      --candidate "$candidate" --demo "$demo" --tag pr \
      --output "${RUNNER_TEMP:-/tmp}/pr-focused-union-$gate"
    emit pr_focused_union_gate pass
    ;;
  static)
    case "$gate" in
      config-matrix|init|agent) ;;
      *) reject "unmapped or release-only static gate: $gate_id" ;;
    esac
    workdir="${DEMO_ROOT:-}"
    [[ -n "$workdir" && -d "$workdir/tests/$gate" ]] ||
      reject "PR static profile checkout unavailable for $gate_id"
    export BAHA="${BAHA:-$(command -v baha || true)}"
    [[ -n "${BAHA:-}" || -x "$workdir/../baha" ]] || reject "baha binary required for $gate"
    DEMO_SUITE="$gate" bash "$workdir/tests/$gate/run.sh"
    emit pr_focused_union_gate pass
    ;;
  atomic-runtime|coreless-integration|public-contracts)
    # These classes run inside their existing dedicated blocking PR jobs
    # (pr_runtime_selected / pr_selected_integration / pr_public_contracts).
    # The runner only validates the trusted descriptor and tuple here; the
    # job's own real check and terminal result stay authoritative.
    emit "${EXECUTOR_JOB_ID:-pr_plan}" descriptor-validated
    ;;
  *)
    reject "unknown executor kind: $kind"
    ;;
esac
