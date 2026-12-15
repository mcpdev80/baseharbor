#!/usr/bin/env bash
# Exercise the exact pinned Demo reporting scripts with a deterministic gate.
set -euo pipefail

demo_ref="${1:?exact Demo commit required}"
[[ "$demo_ref" =~ ^[0-9a-f]{40}$ ]]
work="$(mktemp -d)"
trap 'rm -rf -- "$work"' EXIT

demo="$work/demo"
git init --quiet "$demo"
git -C "$demo" fetch --quiet --depth=1 --no-tags \
  https://github.com/mcpdev80/baseharbor-demo.git "$demo_ref"
test "$(git -C "$demo" rev-parse FETCH_HEAD)" = "$demo_ref"

fixture="$work/fixture"
mkdir -p "$fixture/scripts" "$fixture/tests/config-matrix" "$work/bin"
for path in scripts/acceptance.sh scripts/report.sh tests/lib.sh; do
  git -C "$demo" show "$demo_ref:$path" > "$fixture/$path"
done
printf '%s\n' '[{"name":"config-matrix","requires":[]}]' > "$fixture/tests/gates.json"
printf '%s\n' '{"static":["config-matrix"]}' > "$fixture/tests/pre-release-suites.json"
printf '%s\n' 'raise SystemExit(0)' > "$fixture/tests/fixture-consent.py"
printf '%s\n' 'exit 0' > "$fixture/scripts/failure-runtime-diagnostics.sh"

cat > "$fixture/scripts/install-baseharbor.sh" <<'SH'
cat > "$BASEHARBOR_INSTALL_DIR/baha" <<'CLI'
#!/usr/bin/env bash
case "${1-} ${2-}" in
  'system version') echo 'BaseHarbor reporting fixture' ;;
  'target new') ;;
  *) printf 'Unexpected reporting fixture command: %s %s\n' "${1-}" "${2-}" >&2; exit 98 ;;
esac
CLI
chmod +x "$BASEHARBOR_INSTALL_DIR/baha"
SH
cat > "$work/bin/docker" <<'SH'
#!/usr/bin/env bash
echo 'Reporting fixture unexpectedly attempted to start a runtime.' >&2
exit 98
SH
chmod +x "$work/bin/docker"
cat > "$fixture/tests/config-matrix/run.sh" <<'SH'
#!/usr/bin/env bash
source "$DEMO_ROOT/tests/lib.sh"
if [[ "$REPORT_FIXTURE_FAILURE" == true ]]; then
  bash -c 'exit 37' reporting-fixture-assertion
fi
pass 'Reporting fixture' 'expected success'
SH

for fail in false true; do
  artifact="$work/report-$fail"
  status=0
  PATH="$work/bin:$PATH" RUNNER_TEMP="$work" ARTIFACT_DIR="$artifact" \
    BASEHARBOR_INSTALL_DIR="$work/app-bin" BASEHARBOR_TEST_RUNTIME=docker REPORT_FIXTURE_FAILURE="$fail" DEMO_ATOMIC_GATE=1 \
    bash "$fixture/scripts/acceptance.sh" config-matrix > "$work/output-$fail" 2>&1 || status=$?
  if [[ "$fail" == true ]]; then
    test "$status" -eq 37 || { cat "$work/output-$fail" >&2; exit 1; }
    grep -Fq 'reporting-fixture-assertion' "$work/output-$fail"
    jq -e '.result == "FAIL"' "$artifact/acceptance.json" >/dev/null
    jq -e 'length == 1 and .[0].status == "FAIL" and
           (.[0].detail | contains("assertion command failed (exit 37)") and contains("reporting-fixture-assertion"))' \
      "$artifact/acceptance-groups.json" >/dev/null
  else
    test "$status" -eq 0 || { cat "$work/output-$fail" >&2; exit 1; }
    jq -e '.result == "PASS"' "$artifact/acceptance.json" >/dev/null
    jq -e 'length == 1 and .[0].status == "PASS"' "$artifact/acceptance-groups.json" >/dev/null
  fi
done

# Exercise the exact cleanup helper with the pinned Demo's fake runtime tests.
# Keep these files outside the reporting fixture, which deliberately stubs cleanup.
diagnostics="$work/diagnostics"
mkdir -p "$diagnostics"
git -C "$demo" archive "$demo_ref" | tar -x -C "$diagnostics"
python3 "$diagnostics/scripts/test_owned_runtime_diagnostics.py" -v

# Retain the product invariants formerly exercised by both Demo failure gates.
go test ./internal/application -count=1 -json \
  -run '^(TestPrometheusExternalPlacementFailsClosedUntilAdapterExists|TestProviderImpactSecretReferencesNeverLeak)$' \
  | tee "$work/product-negative.jsonl"
python3 - "$work/product-negative.jsonl" <<'PY'
import json
from pathlib import Path
import sys

required = {
    "TestPrometheusExternalPlacementFailsClosedUntilAdapterExists",
    "TestProviderImpactSecretReferencesNeverLeak",
}
events = [json.loads(line) for line in Path(sys.argv[1]).read_text().splitlines()
          if line.startswith("{")]
for name in required:
    actions = [event["Action"] for event in events if event.get("Test") == name]
    if actions.count("run") != 1 or actions.count("pass") != 1 or {"skip", "fail"}.intersection(actions):
        raise SystemExit(f"Required exact negative regression did not pass: {name}")
PY
