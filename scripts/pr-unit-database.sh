#!/usr/bin/env bash
# Ephemeral PostgreSQL fixture for PR go-unit-tests only.
set -euo pipefail

mode="${1:-all}"
if [[ "$mode" == affected || "$mode" == changed-paths ]]; then
  if [[ "$mode" == changed-paths ]]; then
    scope=none
    base="${2:?verified release comparison base required}"
    selected_paths="$(jq -er 'map(select(endswith(".go") or . == "go.mod" or . == "go.sum")) | .[]'
                       <<< "${CHANGED_PATHS:?required changed paths}")"
    mapfile -t changed <<< "$selected_paths"
  else
    base="${2:?verified comparison base required}"
    scope="${3:-none}"
    case "$scope" in
      full) exit 0 ;; # Existing canonical shards cover all Go packages.
      cli|none) ;;
      *) exit 2 ;;
    esac
    diff="$(mktemp)"
    trap 'rm -f "$diff"' EXIT
    git diff --no-renames --name-only -z "$base" HEAD -- '*.go' go.mod go.sum > "$diff"
    mapfile -d '' -t changed < "$diff"
    rm -f "$diff"
  fi
  [[ "$base" =~ ^[0-9a-f]{40}$ ]]
  selected="$(python3 scripts/pr-draft-go-packages.py --base "$base" "${changed[@]}")"
  packages=()
  while IFS= read -r item; do
    [[ -n "$item" ]] || continue
    if [[ "$scope" == cli && ( "$item" == ./cmd/baha || "$item" == */cmd/baha ) ]]; then
      continue
    fi
    packages+=("$item")
  done <<< "$selected"
  if (( ${#packages[@]} == 0 )); then
    if [[ -z "$selected" ]]; then
      echo "No Go packages depend on the changed dependency inputs."
      exit 0
    fi
    if [[ "$scope" == cli && ( "$selected" == ./cmd/baha || "$selected" == */cmd/baha ) ]]; then
      exit 0
    fi
    echo "Affected Go package selection is empty." >&2
    exit 1
  fi
fi

name="baha-pr-unit-db-${GITHUB_RUN_ID:-local}-$$"
cleanup() {
  docker rm -f "$name" >/dev/null 2>&1 || true
}
trap cleanup EXIT

docker run --detach --rm --name "$name" \
  --publish 127.0.0.1:5433:5432 \
  --env POSTGRES_DB=baseharbor_test \
  --env POSTGRES_USER=postgres \
  --env POSTGRES_PASSWORD=postgres \
  postgres:18-alpine >/dev/null

ready=false
for _ in $(seq 1 30); do
  if docker exec "$name" pg_isready -U postgres -d baseharbor_test >/dev/null 2>&1; then
    ready=true
    break
  fi
  sleep 2
done
if [ "$ready" != true ]; then
  docker logs "$name" >&2 || true
  echo 'PR Go unit test database did not become ready' >&2
  exit 1
fi

export BASEHARBOR_TEST_DATABASE_URL="postgres://postgres:postgres@127.0.0.1:5433/baseharbor_test?sslmode=disable"
case "$mode" in
  affected|changed-paths)
    # If cmd/baha is affected and scope is none, use sharding to avoid timeout
    if [[ "$scope" == none ]] && printf '%s\n' "${packages[@]}" | grep -qE '^\./(cmd/baha|\*/cmd/baha)$'; then
      echo "cmd/baha affected with UNIT_SCOPE=none: using sharded execution"
      for shard in cli-0 cli-1 cli-2 cli-3; do
        python3 scripts/pr-go-unit-shard.py --mode "$shard"
      done
    else
      go test -p 1 "${packages[@]}" -count=1
    fi
    if [[ "$mode" == changed-paths ]]; then go vet "${packages[@]}"; fi
    exit 0
    ;;
  all)
    go test ./... -count=1
    ;;
  cli-0|cli-1|cli-2|cli-3|packages)
    python3 scripts/pr-go-unit-shard.py --mode "$mode"
    exit 0
    ;;
  owner)
    ;;
  *)
    echo "Unsupported Go unit shard: $mode" >&2
    exit 2
    ;;
esac

# Keep the owner-only onboarding and authorization package contracts mandatory.
# CLI-owned contracts run exactly once in the parallel CLI shards. Go exits
# successfully if -run matches nothing, so assert exact PASS events here too.
owner_node_report="$(mktemp "${RUNNER_TEMP:-/tmp}/baseharbor-owner-node.XXXXXX.jsonl")"
trap 'rm -f "$owner_node_report"; cleanup' EXIT
go test -p 1 ./cmd/baha ./internal/onboardingwizard ./internal/targetenrollment ./internal/database ./internal/identityprovider \
  -run '^(TestFirstOwnerWizardDefaultCustomAndCancel|TestOwnerContextRequiresVerifiedAuthorizedScope|TestBootstrapInitialOperatorTenantIntegration|TestManagedOperatorCanonicalBaseURL)$' \
  -count=1 -json > "$owner_node_report"
python3 - "$owner_node_report" <<'PY'
import json
import pathlib
import sys

required = {
    "TestFirstOwnerWizardDefaultCustomAndCancel",
    "TestOwnerContextRequiresVerifiedAuthorizedScope",
    "TestBootstrapInitialOperatorTenantIntegration",
    "TestManagedOperatorCanonicalBaseURL",
}
events = [
    json.loads(line)
    for line in pathlib.Path(sys.argv[1]).read_text().splitlines()
    if line.strip()
]
passed = {event.get("Test") for event in events if event.get("Action") == "pass"}
skipped = {event.get("Test") for event in events if event.get("Action") == "skip"}
failed = {event.get("Test") for event in events if event.get("Action") == "fail"}
missing = required - passed
if missing or (required & skipped) or (required & failed):
    raise SystemExit(
        "Mandatory owner/tenant/Keycloak/node test did not PASS: "
        + ", ".join(sorted(missing | (required & skipped) | (required & failed)))
    )
print(f"Verified {len(required)} required owner/tenant/Keycloak/node tests: PASS")
PY
