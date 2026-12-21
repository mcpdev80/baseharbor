#!/usr/bin/env bash
set -euo pipefail

# Targeted host-platform conformance evidence for exactly one native lane
# (card 0429-026). The lane runs the shared conformance suite natively on a
# GitHub-hosted runner and records platform-bound evidence.
#
# Fail-closed rules:
# - The runner's real GOOS and OS must equal the lane's expected platform
#   before any test runs. A Linux fixture or a cross-compiled job can never
#   substitute for Darwin/Windows evidence.
# - The shared conformance suite must execute and PASS every required test on
#   this runner. A skipped required test, a missing result or missing evidence
#   fails the lane; skipping is never a PASS.
# - The evidence record is generated from the live runtime values at execution
#   time and re-validated afterwards; a copied or fabricated record fails.
#
# This lane is evidence for the host-platform conformance class only. Real
# runtime lanes (Linux containers, WSL2, Mac runtimes) keep their separate
# trusted execution and are never claimed here.

usage() {
  echo "usage: $0 --expected-goos darwin|windows" >&2
  exit 2
}

expected_goos=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --expected-goos)
      [[ $# -ge 2 ]] || usage
      expected_goos="$2"
      shift 2
      ;;
    *) usage ;;
  esac
done
[[ -n "$expected_goos" ]] || usage

case "$expected_goos" in
  darwin|windows) ;;
  *) echo "REJECT: unsupported lane platform '$expected_goos'" >&2; exit 2 ;;
esac

command -v go >/dev/null 2>&1 || { echo "REJECT: the Go toolchain is required on the lane runner" >&2; exit 1; }

# 1. Prove the actual runner platform before any test executes. The evidence
#    can only be as real as the runtime that produces it.
actual_goos="$(go env GOOS)"
if [[ "$actual_goos" != "$expected_goos" ]]; then
  echo "REJECT: runner GOOS=$actual_goos cannot provide native $expected_goos conformance evidence" >&2
  exit 1
fi
runner_os="$(uname -s)"
case "$expected_goos" in
  darwin)
    [[ "$runner_os" == "Darwin" ]] || { echo "REJECT: runner OS '$runner_os' is not Darwin" >&2; exit 1; }
    ;;
  windows)
    case "$runner_os" in
      MINGW*|MSYS*|CYGWIN*) ;;
      *) echo "REJECT: runner OS '$runner_os' is not a native Windows shell" >&2; exit 1 ;;
    esac
    ;;
esac
runner_arch="$(go env GOARCH)"
go_version="$(go version)"

# 2. Execute the shared conformance suite natively and keep the full log.
log="$RUNNER_TEMP/platform-conformance-tests.log"
evidence="$RUNNER_TEMP/platform-conformance-evidence.json"
rm -f "$evidence"
if ! go test -count=1 -v -timeout 8m ./internal/hostplatform/... 2>&1 | tee "$log"; then
  echo "REJECT: the host-platform conformance suite did not pass on the $expected_goos runner" >&2
  exit 1
fi

# 3. Fail closed on skipped or missing required conformance evidence.
required_tests=(
  TestArchitectureGuardHostPlatformBoundaries
  TestArchitectureGuardPlatformSpecificCode
  TestContractEndpointOwnership
  TestContractResourceObservations
  TestConformanceEvidenceBinding
  TestFakePlatformIdentity
)
for name in "${required_tests[@]}"; do
  if ! grep -Fq -- "--- PASS: $name " "$log"; then
    echo "REJECT: required conformance test $name has no PASS result on the $expected_goos runner" >&2
    exit 1
  fi
  if grep -Fq -- "--- SKIP: $name" "$log"; then
    echo "REJECT: required conformance test $name was skipped; skipped evidence is not a PASS" >&2
    exit 1
  fi
done

# 4. Record and re-validate the platform-bound evidence. The values come from
#    the live runner, so the Go binding rule rejects any foreign platform.
source_sha="$(git rev-parse HEAD)"
cat > "$evidence" <<EOF
{"class":"host-platform-conformance","platform":"$actual_goos","architecture":"$runner_arch","goVersion":"$go_version","lane":"$expected_goos","sourceSha":"$source_sha"}
EOF
if [[ ! -s "$evidence" ]]; then
  echo "REJECT: conformance evidence file is missing or empty" >&2
  exit 1
fi

# Validate JSON structure and bindings using Go (no python3 dependency on
# Windows runners where setup-python is not available). The validator is
# compiled from the same repository to avoid trusting unreviewed code.
validator_dir="$RUNNER_TEMP/pr-conformance-validate"
mkdir -p "$validator_dir"
cp "$GITHUB_WORKSPACE/scripts/pr-conformance-validate/main.go" "$validator_dir/"
# Name the executable explicitly per lane platform. Go writes the -o target
# verbatim (no .exe appended), and executing an extension-less Windows binary
# depends on shell loader quirks; validator.exe removes that ambiguity on the
# Windows lane (card 0429-026).
validator_name="validator"
if [[ "$actual_goos" == "windows" ]]; then
  validator_name="validator.exe"
fi
if ! go build -o "$validator_dir/$validator_name" "$validator_dir/main.go"; then
  echo "REJECT: failed to compile the conformance evidence validator" >&2
  exit 1
fi
if ! "$validator_dir/$validator_name" "$evidence" "$expected_goos"; then
  echo "REJECT: conformance evidence validation failed" >&2
  exit 1
fi

echo "platform conformance evidence PASS: native $expected_goos ($runner_arch) on $runner_os at $source_sha"