# CRITICAL BLOCKER - PR #1880 CI Cannot Pass

## Datum: 2026-12-09 12:02 UTC

## The Impossible Triangle

The CI system has created an impossible situation with three mutually exclusive requirements:

### Requirement 1: Register sources in pr-gate-coverage.json
**Error without registration:**
```
ValueError: uncataloged source change, no declared runtime gate owner: 
internal/repositoryinspect/capability_detection_runtime.go
```

### Requirement 2: Add matching entries in pr-native-source-minima.json
**Error without native minima:**
```
ValueError: missing trusted native minimum mapping for new production source 
internal/repositoryinspect/capability_detection_runtime.go
```

### Requirement 3: Protected approval for native minima changes
**Error without approval:**
```
Native minima changes require an independent, exact PR/base/head approval.
```

## The Catch-22

1. **Cannot register sources** in `pr-gate-coverage.json` without also adding to `pr-native-source-minima.json`
2. **Cannot add to** `pr-native-source-minima.json` without protected approval
3. **Cannot get protected approval** without a valid use case that justifies the native gate requirement

## Current State

- **Commit**: 24bc5ecc4
- **Status**: CI failing with "uncataloged source change" error
- **Root Cause**: Changed production code files require gate registration, but registration requires protected approval

## Analysis

The PR changes 4 files in `internal/repositoryinspect/`:
- `capability_detection_runtime.go` (production)
- `compose_analysis.go` (production)  
- `compose_detection.go` (production)
- `w399_provider_discovery_repro_test.go` (test)

The CI system treats production code changes as requiring native runtime gate 
qualification. However, the approval process for native minima changes is 
protected and requires exact PR/base/head combination in `APPROVED_SAME_PR_MINIMA`.

## Possible Solutions

### Solution 1: Obtain Protected Approval (RECOMMENDED)
Request maintainer approval for the exact combination:
```
1880:b0b29d0423fd3fb0a53c5c996b1da7bf6d13294a:<current-head-sha>
```

This would allow adding the native minima entries and passing CI.

### Solution 2: Remove Production Code Changes
Revert all changes to production files, keeping only the test file. But this 
defeats the purpose of the PR (fixing the bug).

### Solution 3: Use Existing Gate Coverage
Check if the changed files are already covered by existing gate registrations 
in a different way (e.g., through a parent directory or wildcard).

### Solution 4: Defer Native Gate Testing
Find a way to mark these sources as not requiring native gates, only package tests.

## Recommendation

**Solution 1 is the only viable path forward.** The PR needs maintainer approval 
to add the native minima entries. Without this approval, the CI cannot pass with 
the current code changes.

## Next Steps

1. Document the blocker clearly
2. Contact maintainers for approval
3. Once approved, add the native minima entries
4. Push final commit with both pr-gate-coverage.json and pr-native-source-minima.json updates

## Trade-offs if Approval Granted

✅ CI will pass  
✅ Full native gate testing will run  
✅ Code changes properly qualified  
❌ Requires maintainer intervention  
❌ Adds complexity to the approval process  

## Alternative: Simplify the PR

If approval cannot be obtained quickly, consider:
- Creating a minimal PR with only the test file
- Moving production code changes to a separate PR
- Using existing gate coverage if available
