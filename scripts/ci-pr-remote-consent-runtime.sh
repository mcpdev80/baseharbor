#!/usr/bin/env bash
set -euo pipefail

runtime="${1:-}"
case "$runtime" in docker|podman) ;; *) echo "unsupported runtime: $runtime" >&2; exit 2 ;; esac
test "${BASEHARBOR_TEST_RUNTIME:-}" = "$runtime"

# Keep the setup exports in this shell too: GITHUB_ENV is consumed only by
# later workflow steps, but the runtime pull below happens before this step ends.
source scripts/ci-core-rootless-runtime.sh
: "${XDG_RUNTIME_DIR:?rootless setup did not export XDG_RUNTIME_DIR}"
: "${DBUS_SESSION_BUS_ADDRESS:?rootless setup did not export DBUS_SESSION_BUS_ADDRESS}"
: "${DOCKER_HOST:?rootless setup did not export DOCKER_HOST}"
unset DOCKER_CONTEXT

if [[ "$runtime" == podman ]]; then
  quadlet_root="$XDG_RUNTIME_DIR/containers/systemd"
  if [[ ! -e "$quadlet_root" ]]; then
    touch "$RUNNER_TEMP/remote-consent-created-quadlet-dir"
  fi
fi

binary="$RUNNER_TEMP/baseharbor-node-connector"
(cd "$GITHUB_WORKSPACE/candidate-consent-connector" && go build -trimpath -o "$binary" ./cmd/baseharbor-node-connector)
echo "BASEHARBOR_TEST_CONNECTOR_BIN=$binary" >> "$GITHUB_ENV"

"$runtime" pull docker.io/library/alpine:3.23
raw_image="$("$runtime" image inspect docker.io/library/alpine:3.23 --format '{{index .RepoDigests 0}}')"
case "$raw_image" in
  alpine@sha256:[0-9a-f][0-9a-f]*) image="docker.io/library/$raw_image" ;;
  docker.io/library/alpine@sha256:*) image="$raw_image" ;;
  *) echo "unexpected Alpine repository digest from $runtime: $raw_image" >&2; exit 1 ;;
esac
[[ "$image" =~ ^docker\.io/library/alpine@sha256:[0-9a-f]{64}$ ]]
echo "BASEHARBOR_CONNECTOR_RUNTIME_IMAGE=$image" >> "$GITHUB_ENV"
echo "Remote consent runtime image: $image" >> "$GITHUB_STEP_SUMMARY"
