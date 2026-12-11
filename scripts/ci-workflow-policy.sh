#!/usr/bin/env bash
set -euo pipefail

# jq is a hard prerequisite for this policy helper. Fail fast with a clear
# message instead of exposing an opaque "command not found" deep in the script.
if ! command -v jq >/dev/null 2>&1; then
  echo "Prerequisite 'jq' is not available on PATH." >&2
  echo "Install jq before running ci-workflow-policy.sh (for example: " >&2
  echo "  apt-get install -y jq   (Debian/Ubuntu) or  brew install jq   (macOS)." >&2
  exit 1
fi

workflow_dir=".github/workflows"

expected=(
  artifact-gc.yml
  ci.yml
  docker-runtime-acceptance.yml
  host-trust-owned-e2e.yml
  mcp-lifecycle-acceptance.yml
  nextjs-greenfield-e2e.yml
  observability-acceptance.yml
  pages.yml
  podman-acceptance.yml
  pre-release-runtime-suite.yml
  pre-release.yml
  receipt-post-run.yml
  release.yml
  renovate.yml
  runtime-broker.yml
  runtime-image.yml
  runtime-s3-acceptance.yml
  supplemental-release-validation.yml
  targeted-demo-acceptance.yml
  targeted-integration.yml
)

mapfile -t actual < <(
  find "$workflow_dir" -maxdepth 1 -type f \( -name '*.yml' -o -name '*.yaml' \) -printf '%f\n' | sort
)
mapfile -t wanted < <(printf '%s\n' "${expected[@]}" | sort)

if ! diff -u <(printf '%s\n' "${wanted[@]}") <(printf '%s\n' "${actual[@]}"); then
  echo >&2
  echo "GitHub Actions workflow policy violation." >&2
  echo "BaseHarbor uses a fixed workflow surface. Do not add issue-, retry-, debug-, proof-, or release-specific workflow YAML files." >&2
  echo "Extend an existing targeted workflow/gate instead, or deliberately update this allowlist as part of a reviewed CI architecture change." >&2
  exit 1
fi

echo "Workflow policy PASS: ${#actual[@]} approved workflow files."

# Explicit gate IDs have routing in the same change. Ordinary Go tests and
# scripts/test_*.py regressions are discovered from the verified source diff.
event_name="${GITHUB_EVENT_NAME:-}"
base_sha="${BASEHARBOR_POLICY_BASE_SHA:-}"
head_sha="${BASEHARBOR_POLICY_HEAD_SHA:-}"
compare=false

if [[ -n "$base_sha" ]]; then
  compare=true
elif [[ -n "${GITHUB_EVENT_PATH:-}" && -f "${GITHUB_EVENT_PATH:-}" ]]; then
  case "$event_name" in
    pull_request)
      base_sha="$(jq -r '.pull_request.base.sha // empty' "$GITHUB_EVENT_PATH")"
      head_sha="$(jq -r '.pull_request.head.sha // empty' "$GITHUB_EVENT_PATH")"
      compare=true
      ;;
    push)
      base_sha="$(jq -r '.before // empty' "$GITHUB_EVENT_PATH")"
      head_sha="${GITHUB_SHA:-HEAD}"
      if [[ "$base_sha" =~ ^0{40}$ ]]; then
        # A new branch has no previous commit; the push event carries the
        # all-zero before SHA and there is nothing to compare against.
        echo "Gate catalog consistency: skipped (new branch has no previous push base)."
        exit 0
      fi
      compare=true
      ;;
  esac
fi

if [[ "$compare" != true ]]; then
  echo "Gate catalog consistency: skipped (event has no PR/push comparison)."
  exit 0
fi

if [[ ! "$base_sha" =~ ^[0-9a-f]{40}$ || ! "$head_sha" =~ ^[0-9a-f]{40}$ ]]; then
  echo "Gate catalog consistency cannot resolve exact base/head commits; refusing an unverifiable comparison." >&2
  exit 1
fi

if ! git cat-file -e "${base_sha}^{commit}" 2>/dev/null; then
  git fetch --no-tags --depth=1 origin "$base_sha"
fi
if ! git cat-file -e "${head_sha}^{commit}" 2>/dev/null; then
  if [[ "$event_name" == pull_request && -n "${GITHUB_EVENT_PATH:-}" ]]; then
    pull_request_number="$(jq -r '.number // empty' "$GITHUB_EVENT_PATH")"
    [[ "$pull_request_number" =~ ^[0-9]+$ ]] || {
      echo "Gate catalog consistency cannot resolve the pull request head ref." >&2
      exit 1
    }
    git fetch --no-tags --depth=1 origin "refs/pull/${pull_request_number}/head"
    fetched_head="$(git rev-parse FETCH_HEAD)"
    [[ "$fetched_head" == "$head_sha" ]] || {
      echo "Gate catalog consistency fetched a different PR head than the event SHA." >&2
      exit 1
    }
  else
    git fetch --no-tags --depth=1 origin "$head_sha"
  fi
fi
git cat-file -e "${base_sha}^{commit}"
git cat-file -e "${head_sha}^{commit}"

# A validation can also be registered in an existing file without adding a
# new check file. Watch the planner's check IDs, the runner's accepted IDs,
# and dispatch arms in the existing PR validation workflow for those changes.
planner_registration_changes="$(git diff --no-color --unified=0 "$base_sha" "$head_sha" -- scripts/pr-gate-plan.py |
  grep -E '^[+-][[:space:]]*\{[[:space:]]*'"'"'id'"'"'[[:space:]]*:[[:space:]]*'"'"'[a-zA-Z0-9][a-zA-Z0-9_-]*'"'"'' || true)"

runner_validation_ids() {
  git show "$1:scripts/pr-check-runner.py" |
    sed -n '/^VALIDATIONS = {/,/} | set(WIZARD_TEST_FAMILIES)/p' |
    grep -oE "'([a-zA-Z0-9][a-zA-Z0-9_-]*)'" | tr -d "'" | sort -u
}
runner_registration_changes="$(diff -u \
  <(runner_validation_ids "$base_sha") \
  <(runner_validation_ids "$head_sha") || true)"

planner_validation_ids() {
  git show "$1:scripts/pr-gate-plan.py" |
    grep -E "^[[:space:]]*\{'id': '[a-zA-Z0-9][a-zA-Z0-9_-]*'" |
    sed -E "s/^[[:space:]]*\{'id': '([^']+)'.*/\1/" | sort -u
}
known_validation_ids="$( {
  planner_validation_ids "$base_sha"
  runner_validation_ids "$base_sha"
  planner_validation_ids "$head_sha"
  runner_validation_ids "$head_sha"
} | sort -u)"

# CI dispatch labels for validation IDs are case arms (for example,
# `ci-policy)`). Match only IDs present in either planner/runner revision so
# edits to unrelated status enums in this workflow do not block the change.
workflow_registration_changes="$(
  while IFS= read -r line; do
    if [[ "$line" =~ ^[-+][[:space:]]+([a-z][a-z0-9_-]*(\|[a-z][a-z0-9_-]*)*)\)[[:space:]].*$ ]]; then
      IFS='|' read -r -a dispatch_ids <<< "${BASH_REMATCH[1]}"
      for dispatch_id in "${dispatch_ids[@]}"; do
        if grep -Fxq -- "$dispatch_id" <<< "$known_validation_ids"; then
          printf '%s\n' "$line"
          break
        fi
      done
    fi
  done < <(git diff --no-color --unified=0 "$base_sha" "$head_sha" -- .github/workflows/ci.yml)
)"

registration_changes=()
[[ -n "$planner_registration_changes" ]] && registration_changes+=("planner validation ID")
[[ -n "$runner_registration_changes" ]] && registration_changes+=("runner validation registry")
[[ -n "$workflow_registration_changes" ]] && registration_changes+=("CI workflow validation dispatch")

catalogued_gate_ids_changed=false
if git cat-file -e "${base_sha}:scripts/release-requirements.json" 2>/dev/null &&
    [[ -f scripts/release-requirements.json ]]; then
  git show "${base_sha}:scripts/release-requirements.json" | jq -e '.gates | type == "array" and all(.[]; (.id | type) == "string")' >/dev/null
  jq -e '.gates | type == "array" and all(.[]; (.id | type) == "string")' scripts/release-requirements.json >/dev/null
  if ! diff -q \
      <(git show "${base_sha}:scripts/release-requirements.json" | jq -r '.gates[].id' | sort -u) \
      <(jq -r '.gates[].id' scripts/release-requirements.json | sort -u) >/dev/null; then
    catalogued_gate_ids_changed=true
  fi
fi

# A workflow job can aggregate existing checks or transport an artifact.
# Gate catalog entries and routed validation IDs identify executable checks.
if [[ "$catalogued_gate_ids_changed" == true ]]; then
  echo "Release gate catalog changed; verifying matching PR routing."
fi

if [[ "$catalogued_gate_ids_changed" == true ]] &&
    git diff --quiet "$base_sha" "$head_sha" -- scripts/pr-gate-plan.py; then
  echo "Gate catalog consistency violation: added/removed release gate IDs require a same-change update to scripts/pr-gate-plan.py." >&2
  exit 1
fi

if ((${#registration_changes[@]} > 0)); then
  missing=()
  git diff --quiet "$base_sha" "$head_sha" -- scripts/pr-gate-plan.py &&
    missing+=("scripts/pr-gate-plan.py")
  git diff --quiet "$base_sha" "$head_sha" -- scripts/release-requirements.json &&
    missing+=("scripts/release-requirements.json")
  if ((${#missing[@]})); then
    printf 'New validation registrations require same-change updates to: %s\n' "${missing[*]}" >&2
    exit 1
  fi
fi
echo 'Gate catalog consistency PASS.'
