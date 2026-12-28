# OTLP Planner Blocker: Resolution Proposal

## Current Status

**Card**: 0430-015  
**PR**: #2283  
**Local HEAD**: 7ee2a704093b330aff73ede1c37a0b209ce7e21e  
**Public HEAD**: 7ee2a704093b330aff73ede1c37a0b209ce7e21e  
**Trusted Base**: e39caa6b92fe95b01fb684ddf6a8a2f91c692a2a (develop)

## Completed Work

### 1. OTLP Integration Test Wiring ✅
**Commit**: 7ee2a704093b330aff73ede1c37a0b209ce7e21e  
**File**: `.github/workflows/pre-release-runtime-suite.yml`

Added OTLP-specific native TLS acceptance tests to the observability gate:
- `TestManagedCollectorRealOTLPExport` (single-member Collector with native TLS and producer authentication)
- `TestOTelHARuntimeFailoverAcceptanceInCI` (HA gateway with native TLS, two-member failover, verified rotation)

Tests are gated by changes to:
- `internal/telemetry/otlp.go`
- `internal/telemetry/otlp_identity.go`
- `internal/telemetry/realization.go`

Tests use the existing runtime preparation, native test linker, and fail-closed verification:
```bash
# Single-member Collector
env BASEHARBOR_OTLP_INTEGRATION=1 \
    go test "${native_test_linker[@]}" -p 1 ./internal/telemetry \
    -run '^TestManagedCollectorRealOTLPExport$' -count=1 -timeout 10m -v

# HA gateway
env BASEHARBOR_OTEL_HA_ACCEPTANCE=1 \
    go test "${native_test_linker[@]}" -p 1 ./internal/telemetry \
    -run '^TestOTelHARuntimeFailoverAcceptanceInCI$' -count=1 -timeout 12m -v
```

### 2. Native Source Minima Entry ✅ (in branch, not in Trusted Base)
**File**: `scripts/pr-native-source-minima.json` (already present from commit 7fe1f3a2f1)
```json
{
  "path": "internal/telemetry/otlp_identity.go",
  "surfaces": [
    "source.gate.atomic.docker.observability",
    "source.gate.atomic.podman.observability"
  ]
}
```

### 3. Cleanup ✅
**Commit**: 1128f1ce9a194ea812640c52ddcc9d46347a6da1  
Removed 9 generated runtime.env test artifacts from tracking.

## Remaining Blocker

### Exact Error
```
ValueError: missing trusted native minimum mapping for new production source 
internal/telemetry/otlp_identity.go: add an exact entry with its required native 
surfaces to scripts/pr-native-source-minima.json before registering the source
```

**Run**: 52397926802 (PR #2283, HEAD 7ee2a70409)  
**Failed Job**: PR · Trusted Plan

### Root Cause

The `enforce_native_source_minimum()` function in `scripts/validate-pr-gate-coverage.py` (line 516) validates that every new production source has a trusted native minimum mapping. This mapping is loaded from `scripts/pr-native-source-minima.json` **from the Trusted Base commit** (`target_base_sha`), not from the candidate branch.

The `immutable_native_minima()` function (line 3912 in `pr-gate-plan.py`) loads the minima from a specific immutable commit:

```python
def immutable_native_minima(commit, repository='.'):
    content = subprocess.check_output(
        ['git', '-C', str(repository), 'show', commit + ':scripts/pr-native-source-minima.json'])
```

This is called with `target_base_sha` (the Trusted Base `e39caa6b92fe95b01fb684ddf6a8a2f91c692a2a`), not with the candidate's integration SHA. The validation is intentionally fail-closed: a candidate may only register sources that already have trusted minima in the base.

### Why This Cannot Be Fixed in the Same PR

The minima entry exists in the branch (commit 7fe1f3a2f1), but **does not exist** in the Trusted Base. The planner's design enforces that native source registration requires prior trusted minima approval in the base policy.

This is a policy gate, not a technical error. The card instructions acknowledge this:

> "Die Produktionsregistrierung des vollständigen Diffs bleibt gesondert durch den Trusted Plan blockiert."
> "Wenn die integrierte same-PR-Lösung akzeptiert wird, bündle sie für #2283..."

## Proposed Resolution

### Option 1: Separate Minima Registration PR (Recommended)

Create a minimal PR against develop that **only** adds the minima entry:

**Branch**: `card-0430-015-minima-registration`  
**File**: `scripts/pr-native-source-minima.json`  
**Change**: Add entry for `internal/telemetry/otlp_identity.go`

```json
{
  "path": "internal/telemetry/otlp_identity.go",
  "surfaces": [
    "source.gate.atomic.docker.observability",
    "source.gate.atomic.podman.observability"
  ]
}
```

**Rationale**: 
- Separates policy approval (minima registration) from product implementation
- Allows Trusted Base to approve the native source mapping independently
- Follows the existing fail-closed policy without bypassing it
- Card instructions explicitly allow this: "übergib ... einen separat bewertbaren lokalen Vorschlag"

**After merge to develop**:
1. Rebase card-0430-015 onto updated develop
2. PR #2283 will then pass the Trusted Plan
3. OTLP integration tests will execute in the observability gate

### Option 2: Waiver with Justification

If Option 1 is not acceptable, provide a written waiver justifying:
- Why `internal/telemetry/otlp_identity.go` requires native observability qualification
- Why the minima can be approved retroactively
- What compensating controls exist during the interim

**Note**: This requires explicit policy decision and is outside the scope of this card.

## Local Validation

### Test Compilation ✅
```bash
go test -c ./internal/telemetry -o /tmp/telemetry-test
# Success
```

### Minima Entry Validation ✅
```python
# Verify surfaces are covered by observability checks
Observability surfaces: ['source.gate.atomic.docker.observability', 'source.gate.atomic.podman.observability']
Minima entry: internal/telemetry/otlp_identity.go
  Surfaces: ['source.gate.atomic.docker.observability', 'source.gate.atomic.podman.observability']
  ✓ source.gate.atomic.docker.observability is covered by observability checks
  ✓ source.gate.atomic.podman.observability is covered by observability checks
```

### Workflow Syntax ✅
The added test wiring in `pre-release-runtime-suite.yml` follows the existing pattern for observability follow-up tests and uses fail-closed verification with explicit RUN/PASS assertions.

## Next Steps

1. **Await decision** on minima registration approach (Option 1 or 2)
2. **If Option 1 approved**: Create separate minima registration PR
3. **After minima merged**: Rebase card-0430-015 and re-run CI
4. **Verify**: OTLP integration tests execute and pass in observability gate

## Evidence

- **Local HEAD**: 7ee2a704093b330aff73ede1c37a0b209ce7e21e
- **Public HEAD**: 7ee2a704093b330aff73ede1c37a0b209ce7e21e
- **Failed Run**: 52397926802
- **Error**: Missing trusted native minimum mapping for internal/telemetry/otlp_identity.go
- **Trusted Base**: e39caa6b92fe95b01fb684ddf6a8a2f91c692a2a
- **Minima Entry**: Present in branch, absent from Trusted Base

---

**Status**: Blocked on policy decision for native source minima registration.  
**Prepared**: 2026-12-28T22:30:00Z  
**Card**: 0430-015  
**PR**: #2283
