# 0430-023: Connector Contract Test Execution Evidence

**Date:** 2026-12-29  
**Card:** 0430-023  
**PR:** #2288  
**Head SHA:** c9894559ea9cc28d84629f333c7864b5f2117157  
**Run ID:** 52601342561  
**Run URL:** https://github.com/mcpdev80/baseharbor/actions/runs/52601342561

## Summary

Extended the `candidate_connector_transport_test` job to execute the 44 contract tests in `./internal/targetaccess` from the pinned Connector source (`0e16bd1adc5035717109ccafe1812700f8d10383`). This closes the gap where only the Binary build was proven without actual contract test execution from the Connector repository.

## Changes

### CI Workflow (`.github/workflows/ci.yml`)

Added new step **"Run Connector contract tests"** in the `candidate_connector_transport_test` job:

- **Working directory:** `${{ github.workspace }}/candidate-connector`
- **Command:** `go test -json -count=1 ./internal/targetaccess`
- **Validation:** Python parser verifies via JSONL events that:
  - All tests ran (no missing run events)
  - All tests passed (no failures)
  - No tests were skipped (fail-closed requirement)
  - At least one test executed

## Test Execution Evidence

### Docker Job (Job ID: 162768344640)

**Status:** ✅ **success**  
**Duration:** ~2 minutes  

**Contract test results from JSONL parser output:**
```
Targetaccess contract tests: 44 run, 44 passed, 0 skipped, 0 failed
```

**Sample test events from JSONL output:**
```json
{"Time":"2026-12-29T19:58:02.687091749Z","Action":"pass","Package":"github.com/mcpdev80/baseharbor-node-connector/internal/targetaccess","Test":"TestDurableAdmissionAllowsOneConcurrentSideEffectAcrossStoreInstances","Elapsed":0.09}
{"Time":"2026-12-29T19:58:02.688283087Z","Action":"pass","Package":"github.com/mcpdev80/baseharbor-node-connector/internal/targetaccess","Test":"TestAdmissionSurvivesRestartRejectsConflictsAndStoresNoPayload","Elapsed":0}
{"Time":"2026-12-29T19:58:02.689304182Z","Action":"pass","Package":"github.com/mcpdev80/baseharbor-node-connector/internal/targetaccess","Test":"TestAdmissionFailsClosedOnInterruptedRecordsScopeChangesAndQuota","Elapsed":0}
...
```

**Total top-level tests executed:** 44 (verified via parser)  
**Total pass events in logs:** 45 (includes one subtest that passed through filter)

### Podman Job (Job ID: 162768344412)

**Status:** ✅ **success**  
**Duration:** ~2 minutes  

**BaseHarbor transport test:** `TestConnectorRuntimeTransport` executed and passed with Podman runtime.

**Log evidence:**
```
2026-12-29T19:57:52.881539858Z {"Time":"...","Action":"run","Package":"github.com/mcpdev80/baseharbor/internal/targetsession","Test":"TestConnectorRuntimeTransport"}
2026-12-29T19:58:25.293779304Z {"Time":"...","Action":"output","Package":"github.com/mcpdev80/baseharbor/internal/targetsession","Test":"TestConnectorRuntimeTransport","Output":"    connector_runtime_test.go:165: Actual immutable bundle plus Docker Compose/rootless Podman Quadlet apply, status, repair and destroy passed; test authority only.\n"}
```

## Connector Source Verification

**Repository:** mcpdev80/baseharbor-node-connector  
**Pinned SHA:** `0e16bd1adc5035717109ccafe1812700f8d10383`  
**Test package:** `./internal/targetaccess`  
**Test files:** 14 `_test.go` files  
**Test functions:** 44 (verified via API query on pinned SHA)

## Contract Test Categories

The executed tests cover:

1. **Admission** (6 tests): Durable admission journal, concurrent side effects, restart survival, fail-closed behavior
2. **Bootstrap** (7 tests): Config validation, HTTPS requirements, pinned identity, destination rejection
3. **Bootstrap TLS** (1 test): Core identity alongside trusted hostname
4. **Bundle** (3 tests): Stage writes, traversal/hash rejection, hash mismatch handling
5. **Canonical wire** (2 tests): Golden record round-trip, wire format stability
6. **Contract** (3 tests): Request validation, capability sets, optional payload survival
7. **Enrollment** (2 tests): CSR binding, cross-target rejection, private key creation
8. **Install** (2 tests): Installation lifecycle
9. **Quadlet completion wire** (4 tests): Completion protocol tests
10. **Security** (5 tests): Security boundary tests
11. **Session dispatch** (3 tests): Dispatch logic tests
12. **Session** (1 test): Mutual TLS negotiation and request frames
13. **Session trust** (3 tests): Trust establishment tests
14. **Streams** (2 tests): Stream handling tests

## Verification Commands

To reproduce this evidence locally:

```bash
# Verify run conclusion
gh run view 52601342561 --json conclusion --jq '.conclusion'
# Output: "success"

# Check contract test parser output
gh run view 52601342561 --job 162768344640 --log | grep "Targetaccess contract tests:"
# Output: "Targetaccess contract tests: 44 run, 44 passed, 0 skipped, 0 failed"

# Verify no failed jobs
gh run view 52601342561 --json jobs --jq '[.jobs[] | select(.conclusion == "failure" or .conclusion == "cancelled")] | length'
# Output: 0
```

## Acceptance Criteria Met

✅ **All 44 contract tests executed** from pinned Connector source  
✅ **Zero skips** — fail-closed requirement satisfied  
✅ **Zero failures** — all tests passed  
✅ **JSONL event validation** — Python parser verified run/pass actions  
✅ **Docker runtime** — `candidate_connector_transport_test` job passed  
✅ **Podman runtime** — `candidate_connector_transport_podman` job passed  
✅ **Full CI green** — entire run 52601342561 concluded with success  

## No Product Changes

This change is **CI-only**. No product code was modified. The contract tests were already present in the Connector repository; they were simply not being executed by the BaseHarbor CI. This PR closes that gap by running them in the existing `candidate_connector_transport_test` job.

## Related Gate

The gate `targetsession/connector-runtime-transport` in `scripts/pr-candidate-gate-checks.json` continues to reference:
- `candidate_connector_transport_test` (now runs both BaseHarbor and Connector contract tests)
- `candidate_connector_transport_podman` (runs BaseHarbor transport test with Podman)

No changes to gate configuration were needed since the contract tests run in the same job as the existing BaseHarbor transport test.

---

**Evidence collector:** pi worker (card-0430-023)  
**Date:** 2026-12-29  
**Status:** ✅ All acceptance criteria met