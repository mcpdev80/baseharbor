#!/usr/bin/env bash
set -euo pipefail

gate_id="${1:?native gate id required}"
runtime="${BASEHARBOR_TEST_RUNTIME:?runtime required}"
report="$(mktemp "${RUNNER_TEMP:-/tmp}/baseharbor-native-pr-gate.XXXXXX.jsonl")"
trap 'rm -f "$report"' EXIT

prepare_exact_runtime_image() {
  local source_sha image build_dir receipt_dir image_id image_revision host_sha image_sha context
  source_sha="$(git rev-parse HEAD)"
  [[ "$source_sha" =~ ^[0-9a-f]{40}$ ]]
  image="localhost/baseharbor-runtime:ci-native-${runtime}-${source_sha}"
  build_dir="${RUNNER_TEMP:-/tmp}/baseharbor-native-runtime-${runtime}-${source_sha}"
  receipt_dir="${RUNNER_TEMP:-/tmp}/baseharbor-native-receipt-${runtime}-${source_sha}"
  mkdir -p "$build_dir" "$receipt_dir"
  CGO_ENABLED=0 go build -trimpath \
    -ldflags="-s -w -X main.commit=${source_sha} -X main.date=unknown" \
    -o "$build_dir/baha" ./cmd/baha
  "$build_dir/baha" system version -o json | python3 -c '
import json, sys
version = json.load(sys.stdin)
if version.get("commit") != sys.argv[1]:
    raise SystemExit("native runtime binary does not match the checked-out source SHA")
' "$source_sha"
  host_sha="$(sha256sum "$build_dir/baha" | awk '{print $1}')"
  cp deploy/control-plane/Dockerfile.binary "$build_dir/Dockerfile"
  "$runtime" build --pull \
    --label "org.opencontainers.image.revision=${source_sha}" \
    --tag "$image" "$build_dir"
  image_id="$("$runtime" image inspect --format '{{.Id}}' "$image")"
  image_revision="$("$runtime" image inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$image")"
  image_sha="$("$runtime" run --rm --network none --entrypoint sha256sum "$image" /usr/local/bin/baha | awk '{print $1}')"
  "$runtime" run --rm --network none "$image" system version -o json | python3 -c '
import json, sys
version = json.load(sys.stdin)
if version.get("commit") != sys.argv[1]:
    raise SystemExit("native runtime image does not contain the checked-out source SHA")
' "$source_sha"
  [[ "$image_revision" == "$source_sha" ]]
  [[ "$host_sha" =~ ^[0-9a-f]{64}$ ]]
  [[ "$image_sha" == "$host_sha" ]]
  [[ "$image_id" =~ ^(sha256:)?[0-9a-f]{64}$ ]]
  context="${DOCKER_HOST:-}"
  if [[ -z "$context" ]]; then
    context="${BASEHARBOR_TEST_RUNTIME_CONTEXT:-$runtime-local}"
  fi
  receipt="$receipt_dir/runtime-image-receipt.json"
  python3 - "$receipt" "$source_sha" "$host_sha" "$image" "$image_id" "$runtime" "$context" <<'PY'
import json, pathlib, re, sys
path, source, binary, image, image_id, runtime, context = sys.argv[1:]
receipt = {
    "source_sha": source,
    "binary_sha256": binary,
    "image_ref": image,
    "image_id": image_id,
    "runtime": runtime,
    "context": context,
}
if (re.fullmatch(r"[0-9a-f]{40}", source) is None
        or re.fullmatch(r"[0-9a-f]{64}", binary) is None
        or re.fullmatch(r"(sha256:)?[0-9a-f]{64}", image_id) is None
        or runtime not in {"docker", "podman"}
        or not context):
    raise SystemExit("candidate runtime receipt is incomplete")
pathlib.Path(path).write_text(json.dumps(receipt, indent=2) + "\n")
PY
  export BASEHARBOR_RUNTIME_IMAGE="$image"
  export BASEHARBOR_CANDIDATE_RUNTIME_RECEIPT="$receipt"
  printf 'Using exact native runtime image %s\n' "$image"
}

run_exact_test() {
  local test_name="$1" timeout="$2" package="${3:-./cmd/baha}" env_assignment="${4:-}"
  if [[ -n "$env_assignment" ]]; then
    env "$env_assignment" go test -p 1 "$package" -run "^${test_name}$" -count=1 -timeout "$timeout" -json | tee "$report"
  else
    go test -p 1 "$package" -run "^${test_name}$" -count=1 -timeout "$timeout" -json | tee "$report"
  fi
  python3 - "$report" "$test_name" <<'PY'
import json
import pathlib
import sys

events = [json.loads(line) for line in pathlib.Path(sys.argv[1]).read_text().splitlines()
          if line.startswith('{')]
test = sys.argv[2]
actions = [event.get('Action') for event in events if event.get('Test') == test]
if actions.count('pass') != 1 or 'skip' in actions or 'fail' in actions:
    raise SystemExit(f'REJECT: {test} did not PASS exactly once')
if any(event.get('Action') == 'fail' for event in events):
    raise SystemExit(f'REJECT: native package failed while running {test}')
print(f'PASS: {test}')
PY
}

case "$gate_id" in
  native/docker/installation-destroy|native/podman/installation-destroy)
    export BASEHARBOR_INSTALLATION_DESTROY_ACCEPTANCE=1
    run_exact_test TestInstallationDestroyCurrentChildrenInterruptedVolumeAndRetry 16m
    ;;
  native/docker/second-target-conflict|native/podman/second-target-conflict)
    export BASEHARBOR_CI_RUNTIME_INTEGRATION=1
    export BASEHARBOR_SECOND_TARGET_NATIVE_ACCEPTANCE=1
    run_exact_test TestSecondSameHostCoreNativeConflictInCI 12m
    ;;
  native/docker/greenfield|native/podman/greenfield)
    export BASEHARBOR_GREENFIELD_NATIVE_ACCEPTANCE=1
    run_exact_test TestGreenfieldIsolatedCoreNativeInCI 20m
    ;;
  native/docker/onboarding|native/podman/onboarding|native/podman/workstation-onboarding|native/docker/guided|native/podman/guided)
    export BASEHARBOR_CI_RUNTIME_INTEGRATION=1
    export BASEHARBOR_GREENFIELD_NATIVE_ACCEPTANCE=1
    export BASEHARBOR_ONBOARDING_NATIVE_ACCEPTANCE=1
    binary="${RUNNER_TEMP:-/tmp}/baha-onboarding-native"
    go build -o "$binary" ./cmd/baha
    export BASEHARBOR_CI_BAHA_BINARY="$binary"
    go test -p 1 ./cmd/baha -run '^(TestGreenfieldIsolatedCoreNativeInCI|TestWorkstationOnboardingRemoteNativeInCI)$' \
      -count=1 -timeout 30m -json | tee "$report"
    python3 - "$report" <<'PY'
import json
import pathlib
import sys

expected = {'TestGreenfieldIsolatedCoreNativeInCI', 'TestWorkstationOnboardingRemoteNativeInCI'}
events = [json.loads(line) for line in pathlib.Path(sys.argv[1]).read_text().splitlines()
          if line.startswith('{')]
actions = {name: [event.get('Action') for event in events if event.get('Test') == name]
           for name in expected}
for name, result in actions.items():
    if result.count('pass') != 1 or 'skip' in result or 'fail' in result:
        raise SystemExit(f'REJECT: {name} did not PASS exactly once')
if any(event.get('Action') == 'fail' for event in events):
    raise SystemExit('REJECT: native onboarding package failed')
print('PASS: greenfield baseline and remote workstation onboarding')
PY
    python3 scripts/ci-onboarding-native-proof.py --input "$report" \
      --test TestWorkstationOnboardingRemoteNativeInCI
    ;;
  native/docker/perses-runtime-smoke)
    export BASEHARBOR_PERSES_RUNTIME_SMOKE=1
    run_exact_test TestPersesRuntimeSmokeDockerIsolated 5m ./internal/application
    run_exact_test TestPersesDashboardImportDockerIsolated 5m ./internal/metrics
    ;;
  native/docker/data-capabilities|native/podman/data-capabilities)
    run_exact_test TestEnvironmentWizardNativeRegistryAuthority 2m ./cmd/baha \
      BASEHARBOR_ENV_WIZARD_ACCEPTANCE=1
    run_exact_test TestApplicationFullResetRequiresNativeCurrentScopeAndDeletesSelectedData 12m ./cmd/baha \
      BASEHARBOR_APP_FULL_RESET_ACCEPTANCE=1
    if [[ "${CORE_CAPABILITY_TESTS_ALSO_SELECTED:-false}" == "true" ]]; then
      printf 'The required %s Core-less lifecycle job runs both existing-Core capability tests.\n' "$runtime"
    else
      prepare_exact_runtime_image
      run_exact_test TestApplicationCapabilityLifecycleExistingCore 20m ./cmd/baha \
        BASEHARBOR_CORELESS_ACCEPTANCE=1
      run_exact_test TestApplicationCapabilityLifecycleFootprintShowDigestConsent 20m ./cmd/baha \
        BASEHARBOR_CORELESS_ACCEPTANCE=1
    fi
    if [[ "$gate_id" == native/docker/data-capabilities ]]; then
      recovery_engine=docker
    else
      recovery_engine=podman
    fi
    run_exact_test TestDestroyRealRecoveryVolumes 5m ./cmd/baha \
      "BASEHARBOR_REAL_VOLUME_REGRESSION=$recovery_engine"
    ;;
  native/docker/coreless-lifecycle|native/podman/coreless-lifecycle)
    prepare_exact_runtime_image
    run_exact_test TestSelectiveBackendCleanupPreservesRuntimeBaseline 30m ./cmd/baha \
      BASEHARBOR_BACKEND_LIFECYCLE_ACCEPTANCE=1
    run_exact_test TestSelectiveApplicationBackendRuntimeAddRemoveReAdd 30m ./cmd/baha \
      BASEHARBOR_BACKEND_LIFECYCLE_ACCEPTANCE=1
    run_exact_test TestApplicationCapabilityLifecycleExistingCore 30m ./cmd/baha \
      BASEHARBOR_CORELESS_ACCEPTANCE=1
    run_exact_test TestApplicationCapabilityLifecycleFootprintShowDigestConsent 30m ./cmd/baha \
      BASEHARBOR_CORELESS_ACCEPTANCE=1
    run_exact_test TestSelectiveHTTPSRuntimeAddRemoveReAdd 30m ./cmd/baha \
      BASEHARBOR_HTTPS_LIFECYCLE_ACCEPTANCE=1
    run_exact_test TestManagedRegisteredOTLPNativeConsumerHandoff 30m ./cmd/baha \
      BASEHARBOR_OTLP_HANDOFF_ACCEPTANCE=1
    ;;
  native/docker/environment-destroy|native/podman/environment-destroy)
    run_exact_test TestEnvironmentDestroyNativeLifecycle 30m ./cmd/baha \
      BASEHARBOR_ENV_DESTROY_ACCEPTANCE=1
    ;;
  native/docker/core-ha-cutover-rollback|native/podman/core-ha-cutover-rollback)
    prepare_exact_runtime_image
    GOFLAGS="${GOFLAGS:+$GOFLAGS }-race" run_exact_test TestCoreHACutoverRollbackRuntimeAcceptance 25m ./cmd/baha \
      BASEHARBOR_CORE_HA_CUTOVER_ACCEPTANCE=1
    ;;
  native/docker/observability|native/podman/observability)
    # The managed OTLP native TLS surfaces: the single-member Collector export
    # and the HA gateway failover acceptance. Both are the exact tests the
    # catalog binds to source.internal_telemetry_otlp_identity_go, so they run
    # on the runtime the gate names instead of resolving to a gray matrix.
    export XDG_CONFIG_HOME="${RUNNER_TEMP:-/tmp}/baseharbor-otlp-xdg/config"
    export XDG_DATA_HOME="${RUNNER_TEMP:-/tmp}/baseharbor-otlp-xdg/data"
    export XDG_CACHE_HOME="${RUNNER_TEMP:-/tmp}/baseharbor-otlp-xdg/cache"
    export BASEHARBOR_TEST_RUNTIME="$runtime"
    # Single-member Collector with native TLS and producer authentication.
    run_exact_test TestManagedCollectorRealOTLPExport 10m ./internal/telemetry \
      BASEHARBOR_OTLP_INTEGRATION=1
    # HA gateway with native TLS, two-member failover and verified rotation.
    run_exact_test TestOTelHARuntimeFailoverAcceptanceInCI 12m ./internal/telemetry \
      BASEHARBOR_OTEL_HA_ACCEPTANCE=1
    ;;
  native/podman/service-stop)
    run_exact_test TestSelectedStopAcceptsPinnedContainerName 5m ./internal/runtime
    ;;
  *)
    echo "REJECT: unsupported native PR gate $gate_id" >&2
    exit 2
    ;;
esac
