# TestControlPlaneTimeoutBehavior — Evidence

## Card 0430-022 — Network Control-Plane Request Resource Budgets

### Summary

Added a focused TLS regression test `TestControlPlaneTimeoutBehavior` with two subtests that verify `ReadTimeout` and `IdleTimeout` on the production listener using real TLS/HTTP/1.1 connections and deliberately shortened test budgets.

### Test Coverage

#### Subtest: ReadTimeout
- **Scenario**: Complete headers sent, only partial body, handler entry synchronized, server-side timeout observed during body read before any side effect.
- **Isolation proof**: While the first request is stalled in the handler, a legitimate request on a second TLS connection completes successfully.
- **Post-timeout verification**: After the timeout, another legitimate request still succeeds.
- **Side-effect prevention**: The handler's side effect is never written for the stalled request, proving the timeout prevented handler completion.

#### Subtest: IdleTimeout
- **Scenario**: Successful response read fully, keep-alive connection observed in idle state, server-side close detected.
- **ReadHeaderTimeout isolation**: ReadHeaderTimeout is set well above the idle budget (5x) so it does not create a false positive.
- **Post-idle verification**: After the idle close, another legitimate request still succeeds.

### Key Properties Verified

1. **No separate global in-flight limit**: The listener has no separate global in-flight limit; parallelism is proven by the second connection completing while the first is still stalled.

2. **Production constructor usage**: The test uses `newControlPlaneServer` to read production budgets back before shortening them for the bounded test case.

3. **Bounded observation windows**: All timeouts use bounded observation windows (3–4x the shortened budget) as error limits.

4. **Safe cleanup and shutdown**: All tests perform successful cleanup and shutdown, proving the aborted connections did not wedge the server.

5. **Header and body phase documentation**: 
   - **ReadHeaderTimeout**: Aborts a connection whose request headers are never completed, before any handler runs.
   - **ReadTimeout**: Aborts a connection whose headers completed but whose body stalls mid-read, before any handler side effect.
   - **IdleTimeout**: Closes a keep-alive connection after the idle period expires.

### Authentication Order

The authentication order is:
1. TLS handshake (if client certificate required)
2. HTTP request parsing (headers)
3. OIDC token validation (for protected endpoints)
4. Handler execution

The timeouts act at different phases:
- **ReadHeaderTimeout**: Phase 2 (header parsing)
- **ReadTimeout**: Phase 2 (body reading, after headers complete)
- **IdleTimeout**: Between requests (keep-alive idle state)

### Implementation Details

- **Test budgets**: 
  - ReadTimeout shortened to 400ms (production: 30s)
  - IdleTimeout shortened to 500ms (production: 60s)
  - ReadHeaderTimeout set to 5x idle budget (2500ms) to avoid false positives

- **TLS connections**: All tests use real TLS/HTTP/1.1 connections with self-signed certificates from the existing test fixture.

- **Cleanup**: All tests close idle connections and verify successful shutdown within 5 seconds.

### Test Execution

```bash
go test -v ./internal/controlplaneruntime -run TestControlPlaneTimeoutBehavior
```

### Expected Output

```
=== RUN   TestControlPlaneTimeoutBehavior
=== RUN   TestControlPlaneTimeoutBehavior/ReadTimeout
    server_integration_test.go:XXX: handler entered at /api/v1/apps/demo/stall; waiting for ReadTimeout abort
    server_integration_test.go:XXX: parallel legitimate request succeeded while first request was stalled
    server_integration_test.go:XXX: server aborted stalled body request: ...
    server_integration_test.go:XXX: side effect correctly not written for stalled request
    server_integration_test.go:XXX: post-abort legitimate request succeeded
--- PASS: TestControlPlaneTimeoutBehavior/ReadTimeout (X.XXs)
=== RUN   TestControlPlaneTimeoutBehavior/IdleTimeout
    server_integration_test.go:XXX: initial request completed successfully
    server_integration_test.go:XXX: idle observation request completed
    server_integration_test.go:XXX: server closed idle connection: ...
    server_integration_test.go:XXX: post-idle legitimate request succeeded
--- PASS: TestControlPlaneTimeoutBehavior/IdleTimeout (X.XXs)
--- PASS: TestControlPlaneTimeoutBehavior (X.XXs)
PASS
```

### CI Integration

The test is automatically discovered by package-level test discovery in the `internal/controlplaneruntime` package. It will be executed as part of the "Affected Go packages" check in Hosted CI.

### Limitations

- The test uses shortened budgets to avoid long execution times; production budgets are 30s (ReadTimeout) and 60s (IdleTimeout).
- The test does not verify the exact production timeout values; those are verified by `TestControlPlaneServerBudgetsAreConfigured`.
- The test does not verify concurrent in-flight limits because none exist on this listener.

### Dependencies

- Uses existing test fixtures: `writeTestCertificate`, `freeTCPAddress`, `waitForHTTPS`, `mustGET`, `tlsConfigForTest`
- Uses production constructor: `newControlPlaneServer`
- Uses production budget constants: `controlPlaneReadTimeout`, `controlPlaneIdleTimeout`, `controlPlaneReadHeaderTimeout`