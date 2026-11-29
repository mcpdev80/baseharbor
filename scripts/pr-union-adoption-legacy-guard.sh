#!/usr/bin/env bash
# Legacy workload-pattern guard for the adoption/conformance gate.
#
# This is the trusted copy of the guard executed by the release gate owner in
# .github/workflows/pre-release.yml:665-673.  The focused PR union runner
# (scripts/pr-focused-union-gate.sh) executes it from the trusted controller
# directory (BASEHARBOR_TRUSTED_SCRIPT_DIR), never from the PR checkout, so a
# candidate cannot weaken it.
set -euo pipefail

legacy="$(
  find cmd internal docs -type f \( -name '*.go' -o -name '*.md' -o -name '*.yaml' -o -name '*.yml' \) -print0 |
    xargs -0 grep -n -E -- '--workload-compose|--workload-service|workload\\.compose|workload\\.services|Manifest\\.Workload\\.(Compose|Services)' || true
)"
if [ -n "$legacy" ]; then
  echo "$legacy" >&2
  exit 1
fi
