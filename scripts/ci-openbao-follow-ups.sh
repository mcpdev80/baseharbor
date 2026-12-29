#!/usr/bin/env bash
set -euo pipefail

# Runs the OpenBao 2.7.3 upgrade and HA follow-up journeys after the data-capabilities
# acceptance gate. This script is extracted from the inline workflow expression to stay
# below GitHub's 21000 character limit. It expects the following environment variables:
#   RUNTIME           - docker or podman
#   follow_up_base    - base SHA for diff detection
#   CANDIDATE_SHA     - candidate SHA for diff detection
#   RUNNER_TEMP       - temporary directory for logs and fixtures

run_openbao_follow_up() {
  local changed_name="$1" xdg_prefix="$2" output_name="$3" acceptance_env="$4" test_pattern="$5" test_name
  test_name="${test_pattern:1:-1}"
  local changed="$RUNNER_TEMP/$changed_name"
  git diff --no-renames --name-only "$follow_up_base" "$CANDIDATE_SHA" -- \
    cmd/baha/update_provider_runtime_test.go \
    internal/coreupdate/releases/v0.4.24.json > "$changed"
  [ -s "$changed" ] || return 0

  # Run each OpenBao 2.7.3 acceptance journey in its isolated fixture.
  # The shared runtime reset restores and republishes the candidate
  # image before every journey, matching the other data-capabilities
  # follow-ups.
  bash scripts/ci-runtime-reset.sh "$RUNTIME"
  if ! "$RUNTIME" image inspect localhost/baseharbor-runtime:pre-release >/dev/null 2>&1; then
    archive="$RUNNER_TEMP/pre-release-candidate/baseharbor-runtime-pre-release.tar"
    if [ -s "$archive" ]; then
      if [ "$RUNTIME" = "podman" ]; then
        env -u XDG_CONFIG_HOME -u XDG_DATA_HOME podman load -i "$archive"
      else
        docker load -i "$archive"
      fi
    fi
  fi
  bash scripts/ci-local-oci-registry.sh publish localhost/baseharbor-runtime:pre-release localhost:5000/baseharbor-runtime:pre-release
  unset BASEHARBOR_TARGET
  export XDG_CONFIG_HOME="$RUNNER_TEMP/$xdg_prefix/config"
  export XDG_DATA_HOME="$RUNNER_TEMP/$xdg_prefix/data"
  export XDG_CACHE_HOME="$RUNNER_TEMP/$xdg_prefix/cache"
  export BASEHARBOR_TEST_RUNTIME="$RUNTIME"
  export "$acceptance_env"
  go test -p 1 ./cmd/baha -run "$test_pattern" -count=1 -timeout 35m -v |
    tee "$RUNNER_TEMP/$output_name"
  grep -Fq "=== RUN   $test_name" "$RUNNER_TEMP/$output_name"
  grep -Eq "^--- PASS: $test_name([[:space:]]|$)" "$RUNNER_TEMP/$output_name"
}

run_openbao_follow_up "openbao-upgrade-changed.txt" \
  baseharbor-openbao-upgrade-xdg openbao-upgrade.log \
  BASEHARBOR_PROVIDER_UPGRADE_ACCEPTANCE=1 \
  '^TestCoreProviderVersionsRuntimeAcceptance$'
run_openbao_follow_up "openbao-ha-upgrade-changed.txt" \
  baseharbor-openbao-ha-upgrade-xdg openbao-ha-upgrade.log \
  BASEHARBOR_HA_OPENBAO_UPGRADE_ACCEPTANCE=1 \
  '^TestCoreHAOpenBaoVersionsRuntimeAcceptance$'