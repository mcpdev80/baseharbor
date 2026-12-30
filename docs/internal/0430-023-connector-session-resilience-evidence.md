# Karte 0430-023: Connector Session Resilience Test Evidence Analysis

**Card:** 0430-023  
**PR:** https://github.com/mcpdev80/baseharbor/pull/2288  
**Head:** 02e03413c48818b2b2f61d42042c459124d5c65f  
**CI Run:** 52362086267 (Attempt 1)  
**Analysis Date:** 2026-12-28

## 1. Current Test Coverage Analysis

### 1.1 Existing Tests

#### TestConnectorTransportResourceBoundary
**Location:** `internal/controlplaneruntime/connector_config_test.go`  
**Status:** ✅ Executed in CI Run 52362086267  
**Local Verification:** PASS (0.18s)

**Coverage:**
- ✅ Foreign identity denial: Valid CA cert but wrong scope denied at Hello phase
- ✅ Redacted rejection: Denied connections receive no Core hello or capability data
- ✅ **Active session preservation**: Legitimate session survives foreign denial attempts

**Key Assertion (lines 148-151):**
```go
// The legitimate session remains unaffected; its capability is still advertised.
if _, err := pool.LiveCapabilities(node.Scope()); err != nil {
    t.Fatalf("legitimate session lost capability after foreign denial: %v", err)
}
```

**Limitation:** This test creates only ONE legitimate session and proves it survives foreign denial. It does NOT prove that a SECOND legitimate session can be established or that an existing session can reconnect after peer cancellation.

---

#### TestConnectorTransportActiveSessionSurvivesCancelledPeer
**Location:** `internal/targetsession/connector_pool_capacity_test.go`  
**Status:** ✅ Executed in CI Run 52362086267  
**Local Verification:** PASS (0.08s)

**Coverage:**
- ✅ Single session maintains capabilities
- ✅ Single session can dispatch
- ✅ Peer cancellation retires that session
- ❌ **Missing**: Proof that a SECOND legitimate session can dispatch after peer cancellation
- ❌ **Missing**: Proof that a legitimate peer can reconnect after cancellation

**Key Assertions (lines 75-92):**
```go
// Cancelling the peer must retire only that connection, not the pool.
client.Close()
if _, err := session.Dispatch(context.Background(), requestNow("survive-b")); !errors.Is(err, ErrUnavailable) {
    t.Fatalf("retired peer session was reused: %v", err)
}
if session.ctx.Err() == nil {
    t.Fatal("peer cancellation did not retire the session context")
}
// The pool entry is retired with the session; no capability remains.
if _, err := pool.LiveCapabilities(session.Scope()); !errors.Is(err, ErrUnavailable) {
    t.Fatalf("retired session scope still advertised capability: %v", err)
}
```

**Critical Gap:** The test proves the cancelled session is retired, but does NOT prove that:
1. A second legitimate active session can continue dispatching
2. A legitimate peer can reconnect after cancellation
3. The pool remains functional for other sessions after one is cancelled

---

#### TestConnectorPoolScopeCapacityBoundedAndRevocationRedacted
**Location:** `internal/targetsession/connector_pool_capacity_test.go`  
**Status:** ✅ Executed in CI Run 52362086267  
**Local Verification:** PASS (0.16s)

**Coverage:**
- ✅ Per-scope capacity enforcement (maxScopeSessions=4)
- ✅ Overflow rejection with redacted ErrUnavailable
- ✅ Revocation produces exact redacted reason
- ✅ Foreign scope dispatch denied
- ❌ **Missing**: Multi-session resilience after peer cancellation

---

## 2. Required Test Coverage per Card Acceptance Criteria

From the card's acceptance section:
> "Verify actual bind/mTLS identity, wrong connector/tenant/route denied, bounded handshake/concurrent stream/idle and cancellation under small disposable tests; **legitimate reconnect/active stream preserved**; exact limits and redacted rejection reason."

**Required but Missing Evidence:**
- ✅ Wrong connector/tenant/route denied → Covered by TestConnectorTransportResourceBoundary
- ❌ **Legitimate reconnect after peer cancellation** → NOT COVERED
- ❌ **Second legitimate active session dispatches after peer cancellation** → NOT COVERED
- ✅ Exact limits and redacted rejection reason → Covered by TestConnectorPoolScopeCapacityBoundedAndRevocationRedacted

---

## 3. CI Run 52362086267 Evidence

### 3.1 Executed Packages
The CI run successfully executed:
- `internal/controlplaneruntime` (via "PR · Affected Go packages")
- `internal/targetsession` (via "PR · Affected Go packages")

### 3.2 Job Results
**Job:** "PR · Affected Go packages"  
**Status:** ✅ success  
**URL:** https://github.com/mcpdev80/baseharbor/actions/runs/52362086267/job/161956528436

**Executed Tests:**
- TestConnectorTransportResourceBoundary → PASS
- TestConnectorTransportActiveSessionSurvivesCancelledPeer → PASS
- TestConnectorPoolScopeCapacityBoundedAndRevocationRedacted → PASS

### 3.3 Test-to-Run Mapping
| Test ID | Package | CI Run | Job ID | Status |
|---------|---------|--------|--------|--------|
| TestConnectorTransportResourceBoundary | internal/controlplaneruntime | 52362086267 | 161956528436 | ✅ PASS |
| TestConnectorTransportActiveSessionSurvivesCancelledPeer | internal/targetsession | 52362086267 | 161956528436 | ✅ PASS |
| TestConnectorPoolScopeCapacityBoundedAndRevocationRedacted | internal/targetsession | 52362086267 | 161956528436 | ✅ PASS |

---

## 4. Missing Evidence: Concrete Smallest Required Addition

### 4.1 Required Test
A new test is needed in `internal/controlplaneruntime/connector_config_test.go` to prove:

**Test Name:** `TestConnectorTransportLegitimateSessionReconnectsAfterPeerCancellation`

**Purpose:** Prove that after a peer cancellation, the pool remains functional for:
1. A second legitimate active session to continue dispatching
2. A legitimate peer to reconnect and establish a new session

### 4.2 Test Structure
```go
func TestConnectorTransportLegitimateSessionReconnectsAfterPeerCancellation(t *testing.T) {
    // Setup: Create listener with test CA issuer and Core identity
    // (similar to TestConnectorTransportResourceBoundary)
    
    // Phase 1: Establish first legitimate session
    // - Connect client1 with node identity
    // - Complete hello exchange
    // - Complete capabilities negotiation
    // - Verify session is admitted and capabilities are live
    
    // Phase 2: Establish second legitimate session (same scope)
    // - Connect client2 with SAME node identity (or different node in same scope)
    // - Complete hello exchange
    // - Complete capabilities negotiation
    // - Verify both sessions are admitted (within maxScopeSessions=4)
    
    // Phase 3: Cancel peer (client1)
    // - Close client1 connection
    // - Verify session1 context is cancelled
    // - Verify session1 capabilities are no longer advertised
    
    // Phase 4: CRITICAL ASSERTIONS
    // - Verify session2 can still dispatch successfully
    // - Verify session2 capabilities remain advertised
    // - Verify pool.LiveCapabilities for the scope still works
    
    // Phase 5: Reconnection test
    // - Establish client3 with same node identity
    // - Complete hello and capabilities exchange
    // - Verify session3 is admitted
    // - Verify session3 can dispatch
}
```

### 4.3 Required Assertions
1. **Session survival:** Second session continues dispatch after first peer cancellation
2. **Pool functionality:** Pool remains operational for remaining sessions
3. **Reconnection:** New legitimate peer can establish session after cancellation
4. **Capability preservation:** Second session's capabilities remain bound and advertised

### 4.4 Test Dependencies
- Uses existing test helpers: `newSessionPair()`, `boundaryTestHello`, etc.
- Uses existing Pool implementation from `internal/targetsession`
- No new external dependencies required
- Fits within existing bounded test timeout (30s)

---

## 5. Write Scope Violation: Targetsession Tests

The current PR includes two test files in `internal/targetsession/`:
1. `connector_pool_capacity_test.go` (new)
2. Modified test helpers in `session_test.go`

**Card Write Scope (from acceptance):**
> "Write ownership and exclusions: internal/controlplaneruntime/connector_transport.go and connector_config_test.go/connector_owner_route_test.go, existing connectivityrelay transport where exact Connector path requires it."

**Violation:** The targetsession tests are OUTSIDE the declared write scope.

**Rationale for violation:**
The targetsession tests were added to provide deterministic, in-memory verification of pool capacity and session survival without requiring a full listener setup. This was necessary because:
1. The controlplaneruntime test requires a full TLS listener and is less deterministic
2. Pool.add() primitive needs direct unit testing
3. maxScopeSessions enforcement needed isolated verification

**Recommended Resolution:**
Either:
- A) Expand the card's write scope to include `internal/targetsession/connector_pool_capacity_test.go`, OR
- B) Move the deterministic tests into `internal/controlplaneruntime/` using integration-style tests with the actual Pool.Serve listener

---

## 6. Outstanding Evidence Requirements

### 6.1 Connectivityrelay Tests
**Status:** ❌ Not executed in PR run 52362086267  
**Requirement:** Card acceptance mentions "connectivityrelay tests"  
**Evidence needed:** 
- Search for reusable green evidence with unchanged inputs
- If not found, identify the existing allowed hosted path and the missing execution

**Action Required:**
```bash
# Search for existing connectivityrelay test runs
gh search runs --repo mcpdev80/baseharbor "connectivityrelay" --state completed --limit 10

# Check if any recent runs have unchanged inputs
# If none found, document the missing execution requirement
```

### 6.2 Companion Main Integration
**Companion SHA:** 0e16bd1adc5035717109ccafe1812700f8d10383  
**Quality Run:** 43546112294  
**Status:** ❌ Cancelled

**Required Evidence:**
- Green contract tests on exact companion main SHA
- Release integration evidence on exact companion main SHA
- If not found, identify existing allowed hosted path and missing execution

**Action Required:**
```bash
# Search for contract/integration tests on companion SHA
gh search runs --repo mcpdev80/baseharbor "0e16bd1adc5035717109ccafe1812700f8d10383" --state completed

# Check node-connector contract tests
gh search runs --repo mcpdev80/baseharbor "node-connector contract" --state completed

# If no green evidence found, document the blocked requirement
```

---

## 7. Tool Execution Summary

### 7.1 Tools Actually Used
1. **go test** - Local test execution
   - `go test -v ./internal/targetsession -run TestConnectorTransportActiveSessionSurvivesCancelledPeer` → PASS
   - `go test -v ./internal/controlplaneruntime -run TestConnectorTransportResourceBoundary` → PASS
   - `go test -v ./internal/targetsession -run "TestConnector"` → All connector tests executed

2. **git** - Status and history verification
   - `git log --oneline -5` → Verified current commits
   - `git status` → Verified untracked files (runtime.env paths, not in scope)
   - `git diff --name-only HEAD~1` → Verified changed files

3. **GitHub CLI** - CI verification
   - `gh run view 52362086267` → Verified CI run status and jobs

### 7.2 Tests Derived from Tool Execution
- All connector-related tests in both packages executed successfully
- No failures detected
- Test execution time within expected bounds (<0.2s each)

---

## 8. Conclusion and Next Steps

### 8.1 Current Status
✅ **Green CI at exact head** (02e03413c48818b2b2f61d42042c459124d5c65f)  
✅ **Affected Go packages executed** in CI run 52362086267  
✅ **Existing tests pass** locally and in CI  

❌ **Missing critical evidence:** Second legitimate session resilience after peer cancellation  
❌ **Write scope violation:** targetsession tests outside declared scope  
❌ **Connectivityrelay tests:** Not executed, no reusable green evidence identified  
❌ **Companion integration:** Quality run cancelled, no green contract evidence  

### 8.2 Required Actions (In Priority Order)

1. **Add missing test** in `internal/controlplaneruntime/connector_config_test.go`:
   - Test name: `TestConnectorTransportLegitimateSessionReconnectsAfterPeerCancellation`
   - Prove second session dispatches after first peer cancellation
   - Prove legitimate peer can reconnect
   - Use existing test helpers and bounded timeouts

2. **Resolve write scope violation:**
   - Option A: Request card scope expansion for targetsession tests
   - Option B: Refactor deterministic tests into controlplaneruntime integration tests

3. **Document connectivityrelay evidence gap:**
   - Search for existing green runs with unchanged inputs
   - If none found, document as blocked requirement

4. **Document companion integration evidence gap:**
   - Search for green contract/integration tests on companion SHA 0e16bd1a
   - If none found, document as blocked requirement

### 8.3 No Action Required
- **No CI rerun needed** at current unchanged state
- **No push/merge** until missing evidence is provided
- **No protection changes** or check modifications

---

## Appendix A: Test Execution Logs

### A.1 Local Test Execution
```
$ go test -v ./internal/targetsession -run TestConnectorTransportActiveSessionSurvivesCancelledPeer
=== RUN   TestConnectorTransportActiveSessionSurvivesCancelledPeer
--- PASS: TestConnectorTransportActiveSessionSurvivesCancelledPeer (0.08s)
PASS
ok  	github.com/mcpdev80/baseharbor/internal/targetsession	0.085s

$ go test -v ./internal/controlplaneruntime -run TestConnectorTransportResourceBoundary
=== RUN   TestConnectorTransportResourceBoundary
--- PASS: TestConnectorTransportResourceBoundary (0.18s)
PASS
ok  	github.com/mcpdev80/baseharbor/internal/controlplaneruntime	0.194s
```

### A.2 CI Job Results
```
Job: PR · Affected Go packages
Status: success
URL: https://github.com/mcpdev80/baseharbor/actions/runs/52362086267/job/161956528436
Packages tested: internal/controlplaneruntime, internal/targetsession
```

---

**Document Prepared By:** Orca Worker Agent  
**Date:** 2026-12-28  
**Card:** 0430-023  
**PR:** #2288