#!/usr/bin/env bash
# Small exact-candidate smoke. No Core bootstrap, services, networks or volumes.
set -euo pipefail
runtime="${BASEHARBOR_TEST_RUNTIME:?runtime required}"
case "$runtime" in docker|podman) ;; *) echo "Unsupported runtime" >&2; exit 2 ;; esac
source_sha="${1:?exact checked-out commit required}"
[[ "$source_sha" =~ ^[0-9a-f]{40}$ ]]
tmp="$(mktemp -d "${RUNNER_TEMP:-/tmp}/baseharbor-runtime-smoke.XXXXXX")"
trap 'rm -rf -- "$tmp"' EXIT
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.commit=$source_sha -X main.date=unknown" \
  -o "$tmp/baha" ./cmd/baha
tag=docker.io/library/alpine:3.23
"$runtime" pull "$tag"
ref="$("$runtime" image inspect "$tag" --format '{{index .RepoDigests 0}}')"
digest="${ref##*@}"
[[ "$digest" =~ ^sha256:[0-9a-f]{64}$ ]]
"$runtime" run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
  --volume "$tmp/baha:/baha:ro" \
  "docker.io/library/alpine@$digest" /baha system version -o json | python3 -c '
import json, sys
if json.load(sys.stdin).get("commit") != sys.argv[1]:
    raise SystemExit("smoke executed a different binary")
print("PASS: exact BaseHarbor candidate runs in the selected container engine")
' "$source_sha"
