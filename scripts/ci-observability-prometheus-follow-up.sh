#!/usr/bin/env bash
set -euo pipefail

# Runs after the full-stack observability proof has reset and published the
# candidate runtime. Keep every check here fail-closed: the selected test must
# execute, emit its named RUN record, and emit exactly the expected PASS result.
# The optional linker arguments are supplied by the caller and must remain the
# same ldflags used by the surrounding native runtime gate.
run_test() {
  local test_name="$1"
  local timeout="$2"
  local log_name="$3"
  local opt_in_env="${4:-}"
  local log="$RUNNER_TEMP/$log_name"

  if [ -n "$opt_in_env" ]; then
    env "$opt_in_env" \
      go test "${LINKER_ARGS[@]}" -p 1 ./internal/metrics \
      -run "^${test_name}$" -count=1 -timeout "$timeout" -v |
      tee "$log"
  else
    go test "${LINKER_ARGS[@]}" -p 1 ./internal/metrics \
      -run "^${test_name}$" -count=1 -timeout "$timeout" -v |
      tee "$log"
  fi

  grep -Fxq "=== RUN   ${test_name}" "$log"
  grep -Eq "^--- PASS: ${test_name}([[:space:]]|$)" "$log"
}

LINKER_ARGS=("$@")
run_test TestPrometheusHARuntimeFailoverAcceptanceInCI 12m \
  prometheus-ha-failover.log BASEHARBOR_PROMETHEUS_HA_ACCEPTANCE=1
run_test TestManagedPrometheusScrapesTwoIsolatedApplications 10m \
  prometheus-two-apps.log BASEHARBOR_METRICS_INTEGRATION=1
run_test TestPersesPrometheusDatasourceRuntimeProxyQueryTLS 5m \
  perses-prometheus-query-tls.log
