# Abnahmematrix: Karte 0430-020

## Ziel
Bound public/selected Target gateway request handling und Verhinderung, dass nicht vertrauenswürdige Forwarded-Header Sicherheitsentscheidungen beeinflussen.

## Acceptance-Kriterien und Evidenz-Zuordnung

### 1. Kleine, disposable Burst-/Oversize-/Slow-Request-Tests
**Status:** ✓ Belegt
- **Test:** `TestGatewayBodyBudgetLiveListener` (gateway_body_budget_live_test.go:27)
- **Nachweis:** 
  - Valider Upload (1 MiB) → 200 OK
  - Oversize-Upload (65 MiB > 64 MiB Limit) → 413 Request Entity Too Large
  - Follow-up-Upload nach Ablehnung → 200 OK
  - Upstream-Empfang: genau 2 MiB (oversize erreicht upstream nicht)
- **CI-Gate:** `candidate_gateway_continuity_docker` und `candidate_gateway_continuity_podman`

### 2. Bounded concurrent handling mit erfolgreicher Follow-up-Anfrage
**Status:** ⚠ Teilweise belegt, Lücke in Grenzen
- **Test:** `TestGatewayParallelHandlingProvesConcurrencyBoundary` (gateway_body_budget_live_test.go:404)
- **Aktueller Nachweis:**
  - Burst von 24 parallelen Anfragen
  - Mindestens eine Anfrage muss erfolgreich sein (aktuell: 24/24)
  - Follow-up-Anfrage nach Burst → 200 OK
  - Gateway bleibt operational
- **LÜCKE:** Test beweist nur Burst-Verträglichkeit, **keine obere Parallelitätsgrenze**
  - Keine Beobachtung einer tatsächlichen Begrenzung
  - Keine Messung, wann Anfragen abgelehnt/gedrosselt werden
  - Beide Jobs melden 24/24 Erfolge und keine Ablehnung
- **Erforderliche Ergänzung:** kleinste belastbare Assertion, die belegte Grenze und erfolgreiche Folgeanfrage beobachtet

### 3. Forged forwarded/client-IP headers werden nicht vertraut
**Status:** ✓ Belegt
- **Tests:** 
  - `TestGatewayConfigurationDoesNotTrustForwardedHeaders` (gateway_security_test.go:49)
  - `TestGatewayTargetTrustBoundary` (gateway_target_test.go)
- **Nachweis:**
  - Konfiguration enthält keine `header_up X-Forwarded-For`, `header_up X-Real-IP`, `header_up X-Forwarded-Proto`, `header_up Forwarded`
  - Nur explizit verifizierte Upstream-Trust wird konfiguriert

### 4. Nur explizit verifizierte Upstream-Trust
**Status:** ✓ Belegt
- **Test:** `TestGatewayConfigurationEnforcesUpstreamTrust` (gateway_security_test.go:83)
- **Nachweis:**
  - Kein `tls_insecure_skip_verify`
  - Explizites `tls_trust_pool file` konfiguriert
  - `tls_server_name` für SNI gesetzt
  - Transport-Timeouts konfiguriert (dial_timeout, expect_continue_timeout, read_timeout, write_timeout, tls_timeout)

### 5. Legitime Uploads/Streaming/Websockets und bestehende mTLS/Routing unberührt
**Status:** ✓ Belegt
- **Tests:**
  - `TestGatewayStreamingAndWebSocket` (gateway_streaming_websocket_test.go)
  - `TestGatewayRuntimeContinuityAcceptanceInCI` (gateway_runtime_integration_test.go)
  - `TestGatewayTwoOwnerIsolationAcceptanceInCI` (gateway_two_owner_test.go)
- **Nachweis:**
  - Streaming und WebSocket-Funktionalität getestet
  - Zwei-Owner-Isolation funktioniert
  - Bestehende mTLS-Routing unberührt

### 6. Redigierte Ablehnungsevidenz
**Status:** ⚠ Teilweise belegt, Lücke in Laufzeitnachweis
- **Test:** `TestGatewayConfigurationHasRejectionEvidence` (gateway_security_test.go:133)
- **Aktueller Nachweis:**
  - Logging konfiguriert (`log {`)
  - Log-Sampling konfiguriert (`sampling {`)
  - 404-Antwort für nicht gematchte Routen
- **LÜCKE:** Header-Stringchecks und Log-Sampling sind **allein kein Laufzeitnachweis** für Redigierung
  - Keine Beobachtung, dass sensible Daten in Logs redigiert werden
  - Keine Verifikation, dass reject-evidence tatsächlich sensibel filtert
- **Erforderliche Ergänzung:** Laufzeitbeobachtung der Redigierung bei Ablehnung

### 7. Per-Instanz-Limit-Semantik
**Status:** ⚠ Teilweise belegt, Lücke in Grenzen
- **Tests:**
  - `TestGatewayConfigurationEnforcesConcurrencyBounds` (gateway_security_test.go:164)
  - `TestGatewayRequestBodyBudgetOnAllListeners` (gateway_body_budget_test.go:12)
- **Aktueller Nachweis:**
  - Konfiguration explizit KEINE "unlimited concurrency" settings
  - request_body Limit auf allen Listenern (regular + direct-IP)
- **LÜCKE:** Wie Kriterium 2: keine Beobachtung tatsächlicher Grenzen
  - Kein Nachweis, was passiert bei Überschreitung der Limiten
  - Kein Nachweis der Recovery nach Grenzüberschreitung

### 8. read_header Timeout (Slowloris-Schutz)
**Status:** ✓ Belegt
- **Test:** `TestGatewayReadHeaderBudgetLiveListener` (gateway_body_budget_live_test.go:195)
- **Nachweis:**
  - Unvollständiger Header-Request wird nach 5sterminiert
  - Gateway schließt Verbindung innerhalb Budget (7s Limit)
  - Unvollständiger Request erreicht upstream nicht
  - Follow-up-Request nach Timeout erfolgreich
- **CI-Gate:** `candidate_gateway_continuity_docker` und `candidate_gateway_continuity_podman`

### 9. Server-Level Security Bounds
**Status:** ✓ Belegt
- **Test:** `TestGatewayConfigurationEnforcesRequestBounds` (gateway_security_test.go:10)
- **Nachweis:**
  - `max_header_size 1MiB` konfiguriert
  - `read_header 5s`, `read_body 30s`, `idle 30s` konfiguriert
  - Global `servers` Block vorhanden

### 10. Upstream Transport Timeouts
**Status:** ✓ Belegt
- **Test:** `TestGatewayConfigurationEnforcesUpstreamTrust` (gateway_security_test.go:83)
- **Nachweis:**
  - `dial_timeout 5s`
  - `expect_continue_timeout 5s`
  - `read_timeout 10m`
  - `write_timeout 30s`
  - `tls_timeout 5s`

## Kritische Lücken (erfordern Korrektur)

### Lücke 1: Parallel-Handling-Grenze nicht belegt
**Kriterium:** 2 (Bounded concurrent handling)
**Problem:** Test beweist nur Burst-Verträglichkeit, keine tatsächliche Grenze
**Lösung:** Kleinste belastbare Assertion ergänzen, die:
1. Eine tatsächlich gemeinte Begrenzungssemantik am vorhandenen Renderer nachweist
2. Beobachtet, was bei Grenzüberschreitung passiert (Ablehnung/Drosselung)
3. Erfolgreiche Folgeanfrage nach Grenzüberschreitung beobachtet

### Lücke 2: Redigierte Ablehnungsevidenz nur per String-Check
**Kriterium:** 6 (Redigierte Ablehnungsevidenz)
**Problem:** Header-Stringchecks und Log-Sampling allein kein Laufzeitnachweis
**Lösung:** Laufzeitbeobachtung, dass bei Ablehnung sensible Daten redigiert werden

### Lücke 3: Per-Instanz-Limit-Semantik ohne Grenzbeobachtung
**Kriterium:** 7 (Per-Instanz-Limit-Semantik)
**Problem:** Wie Kriterium 2: keine Beobachtung tatsächlicher Grenzen
**Lösung:** Beobachtung, was bei Überschreitung der request_body/budget-Limite passiert

## Empfohlene nächste Schritte

1. **Priorität 1:** Parallel-Handling-Test erweitern
   - Observations einbauen, die zeigen, WAS die Grenze ist
   - Nicht nur "mind. eine Anfrage erfolgreich", sondern tatsächliches Verhalten bei Grenzüberschreitung
   - Beispiel: Caddy hat interne Limits? Go HTTP Transport Limits? connection pooling?

2. **Priorität 2:** Laufzeitnachweis für Redigierung
   - Nicht nur String-Check, sondern tatsächliche Log-Ausgabe bei Ablehnung inspizieren
   - Verifizieren, dass z.B. IP-Adressen oder sensitive Header-Felder redigiert werden

3. **Priorität 3:** Per-Instanz-Limit-Grenzbeobachtung
   - Ähnlich wie Parallel-Handling: nicht nur Konfiguration prüfen, sondern tatsächliches Verhalten bei Grenzüberschreitung

## CI-Integration
Alle oben genannten Tests sind bereits in den `candidate_gateway_continuity_docker` und `candidate_gateway_continuity_podman` Gates integriert und werden dort ausgeführt.

---
**Erstellt:** 2025-12-30  
**Karte:** 0430-020  
**PR:** https://github.com/mcpdev80/baseharbor/pull/2302
