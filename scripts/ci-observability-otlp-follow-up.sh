#!/usr/bin/env bash
set -euo pipefail

# Runs after the observability gate has reset and published the candidate
# runtime. Tests prove OTLP native TLS with producer authentication, verified
# CA/SAN, rotation, and HA gateway failover. Keep every check fail-closed:
# the selected test must execute, emit its named RUN record, and emit exactly
# the expected PASS result. The optional linker arguments are supplied by the
# caller and must remain the same ldflags used by the surrounding native
# runtime gate.

LINKER_ARGS=("$@")

# Test 1: Single-member Collector with native TLS and producer authentication.
run_otlp_test() {
  local test_name="$1"
  local timeout="$2"
  local log_name="$3"
  local opt_in_env="$4"
  local log="$RUNNER_TEMP/$log_name"

  env "$opt_in_env" \
    go test "${LINKER_ARGS[@]}" -p 1 ./internal/telemetry \
    -run "^${test_name}$" -count=1 -timeout "$timeout" -v |
    tee "$log"

  grep -Fxq "=== RUN   ${test_name}" "$log"
  grep -Eq "^--- PASS: ${test_name}([[:space:]]|$)" "$log"
}

run_otlp_test TestManagedCollectorRealOTLPExport 10m \
  otlp-export.log BASEHARBOR_OTLP_INTEGRATION=1

run_otlp_test TestOTelHARuntimeFailoverAcceptanceInCI 12m \
  otlp-ha-failover.log BASEHARBOR_OTEL_HA_ACCEPTANCE=1