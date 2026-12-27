# Loki Access Control Verification — Card 0430-016

**Card**: 0430-016  
**Verification Date**: 2026-12-27  

## Summary

The Loki proxy implementation satisfies card 0430-016 acceptance criteria:
- ✅ Equivalent access controls enforced (mTLS via Caddy gateway)
- ✅ No direct/admin bypass path to Loki detected
- ✅ Justified proxy pattern retained

## Verified Access Control Chain

### Network Isolation
- **Loki service**: Attached to `logs-internal` network only (declared `internal: true`)
- **No host port publication**: Loki services have no `ports:` directive
- **HA variant**: All 3 members (`loki-1/2/3`) internal-only

### Gateway Enforcement
- **Publish scope**: `127.0.0.1:${BASEHARBOR_LOKI_PORT}:8443` (loopback only)
- **Authentication**: `RequireClient: true` → Caddy enforces `mode require_and_verify`
- **Trust pool**: Client certificates verified against managed CA

### Access Path
```
Host (127.0.0.1) 
  → Caddy gateway (mTLS required)
    → logs-internal network (internal: true)
      → Loki container (loki:3100 or loki-1/2/3:3100)
```

## Test Verification

All relevant tests pass on current develop baseline:

```bash
$ go test ./internal/serviceaccess -run "TestCaddyfileRequiresClientCertificateWhenRequested|TestGatewayComposePublishesOnlyTLSPort" -count=1
PASS

$ go test ./internal/logs -run "TestLokiProvisionRejectsUndelegatedJournalGIDBeforeRuntimeWork|TestLokiProvisionStopsPromptlyOnCancelledContext|TestLokiRejectsAnonymousAccessWithoutClientCertificate" -count=1
PASS
```

**Required test files and paths**:

1. **`internal/logs/loki_consumer_assertion_test.go`** (Zeilen 82-100):
   - Verifies that anonymous access (no client certificate) receives HTTP 4xx response
   - CRITICAL FIX: Now fails explicitly on TLS handshake errors instead of silently accepting them
   - Proof: Lines 84-98 check `probeErr != nil` and fail with detailed error if transport layer fails

2. **`internal/logs/loki_anonymous_rejection_test.go`** (gesamte Datei, ~120 Zeilen):
   - Pure unit test with local TLS server requiring client certificates
   - No runtime environment dependencies (no `BASEHARBOR_LOKI_RUNTIME_URL` gate)
   - Verifies anonymous requests are rejected with HTTP 4xx, not TLS handshake failure
   - Lines 100-120: Explicit check that transport errors are NOT proof of HTTP rejection

3. **`internal/logs/loki_test.go`** (Zeilen 961-1025):
   - `TestLokiProvisionRejectsUndelegatedJournalGIDBeforeRuntimeWork` (Zeile 963)
   - `TestLokiProvisionStopsPromptlyOnCancelledContext` (Zeile 1002)

## Source Evidence

| Component | File | Evidence |
|-----------|------|----------|
| Loki network | `internal/logs/render.go:407,428,451` | `logs-internal` with `internal: true` |
| No Loki ports | `internal/logs/render.go:370-430` | No `ports:` directive on loki services |
| Gateway spec | `internal/logs/lifecycle.go:218-235` | `RequireClient: true` |
| mTLS enforcement | `internal/serviceaccess/http_gateway.go:480-495` | `mode require_and_verify` |
| Loopback publish | `internal/serviceaccess/http_gateway.go:283` | `127.0.0.1:${ENV}:PORT` |

## Conclusion

**No direct/admin bypass detected.** Loki's `auth_enabled: false` is compensated by:
1. Network isolation (Docker `internal: true`)
2. Gateway mTLS (client certificate required for all paths)
3. Loopback-only publication (no LAN exposure)

**Result**: Card 0430-016 acceptance criteria satisfied on current develop baseline.
