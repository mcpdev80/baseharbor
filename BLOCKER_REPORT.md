# Card 0430-015: Blockade-Report

## Status: BLOCKIERT

## Problem

Card 0430-015 ist durch die Trusted Base Policy blockiert. Die CI verweigert die Registrierung der neuen Produktionsquelle `internal/telemetry/otlp_identity.go`, weil diese in der Vertrauensbasis (develop) keine Mindest-Zuordnung hat.

### Exakter Fehler

```
ValueError: missing trusted native minimum mapping for new production source 
internal/telemetry/otlp_identity.go: add an exact entry with its required native 
surfaces to scripts/pr-native-source-minima.json before registering the source
```

**Fundstelle:** `scripts/validate-pr-gate-coverage.py:516` in Funktion `enforce_native_source_minimum()`

### CI Run

- **Run ID:** 52392492968
- **Status:** failure
- **Failed Job:** PR · Trusted Plan (ID 162060319055)
- **Timestamp:** 2026-12-28T21:47:18Z
- **Link:** https://github.com/mcpdev80/baseharbor/actions/runs/52392492968

## Technische Ursache

Die Funktion `immutable_native_minima()` in `scripts/pr-gate-plan.py:3912` lädt die Mindest-Zuordnungen aus dem **Trusted Base Commit** (`target_base_sha`), nicht aus dem Candidate-Branch:

```python
def immutable_native_minima(commit, repository='.'):
    content = subprocess.check_output(
        ['git', '-C', str(repository), 'show', commit + ':scripts/pr-native-source-minima.json'])
```

Dies ist eine **gewollte Fail-Closed-Policy**: Ein Candidate darf nur Quellen registrieren, die bereits in der Vertrauensbasis eine gültige Mindest-Zuordnung haben.

### Aktuelles Commit-Setup

- **Trusted Base (develop):** `e39caa6b92fe95b01fb684ddf6a8a2f91c692a2a`
- **Branch HEAD:** `7fe1f3a2f1` (enthält Minima-Eintrag)
- **PR #2283 HEAD:** `7fe1f3a2f1`

**Problem:** Der Minima-Eintrag existiert nur im Branch, **nicht** in der Trusted Base.

## Durchgeführte Maßnahmen

### 1. Planner-Route hinzugefügt ✓

**Commit:** `7fe1f3a2f1` in Branch `card-0430-015`

**Datei:** `scripts/pr-gate-plan.py`

**Änderung:** Explizite Klassifizierung für `internal/telemetry/otlp_identity.go` hinzugefügt:

```python
elif path == 'internal/telemetry/otlp_identity.go':
    # Card 0430-015: native TLS for OTLP identity requires both existing
    # observability gates to prove authentication, CA/SAN verification,
    # and rotation on real Docker and rootless Podman runtimes.
    area = 'telemetry-otlp-native-tls'
    require(CODE_CHECKS)
    selected.update(('atomic/docker/observability',
                     'atomic/podman/observability'))
```

### 2. Strukturale Verifikation ✓

Alle strukturellen Tests bestanden:

```bash
✓ Test 1 PASSED: Minima entry is structurally correct
✓ Test 2 PASSED: Coverage entry exists and is runtime_specific
✓ Test 3 PASSED: Planner route is correct
✓ Test 4 PASSED: Surfaces match between minima and coverage
```

### 3. Lokale Tests ✓

**Bestandene Unit-Tests:**
- ✓ `TestOTLPHighAvailabilityGatewayRegression` (0.00s)
- ✓ `TestOTelPKIRotationReconcilesNativeCollector` (0.00s)

**Nicht ausführbar in dieser Umgebung (erfordern vollständige Runtime):**
- ✗ `TestManagedCollectorRealOTLPExport` - benötigt reale Collector-Container
- ✗ `TestOTelHARuntimeFailoverAcceptanceInCI` - benötigt Caddy-Gateway mit vollständiger Konfiguration

Diese Tests werden in der CI ausgeführt, sobald die Blockade behoben ist.

### 4. Coverage-Validierung ✓

```bash
$ python3 scripts/validate-pr-gate-coverage.py
PR gate coverage catalog is valid
```

## vorgeschlagene Lösung

### Separate PR zu develop (erforderlich)

**Datei:** `scripts/pr-native-source-minima.json`

**Hinzuzufügen in das `minima`-Array:**

```json
{
  "path": "internal/telemetry/otlp_identity.go",
  "surfaces": [
    "source.gate.atomic.docker.observability",
    "source.gate.atomic.podman.observability"
  ]
}
```

### Begründung

1. **Kein neuer Gate:** Die Observability-Gates `atomic/docker/observability` und `atomic/podman/observability` existieren bereits
2. **Keine Politäderung:** Nur eine Registrierung einer bestehenden Surface-Zuordnung
3. **Korrekte Surfaces:** Stimmen exakt mit `pr-gate-coverage.json` überein
4. **Erforderlich für Production:** `otlp_identity.go` ist eine Produktionsquelle (nicht ein Test)

### Verifikation des Vorschlags

Der Eintrag wurde strukturell verifiziert und matches die Coverage-Registrierung:

**In `pr-gate-coverage.json` (bereits im Branch):**
```json
{
  "id": "source.internal_telemetry_otlp_identity_go",
  "path": "internal/telemetry/otlp_identity.go",
  "surfaces": [
    "source.gate.atomic.docker.observability",
    "source.gate.atomic.podman.observability"
  ],
  "runtime_specific": true
}
```

**Vorgeschlagener Eintrag für `pr-native-source-minima.json`:**
```json
{
  "path": "internal/telemetry/otlp_identity.go",
  "surfaces": [
    "source.gate.atomic.docker.observability",
    "source.gate.atomic.podman.observability"
  ]
}
```

## Alternativen, die nicht in Frage kommen

Gemäß den Anweisungen in der Karte:

❌ **CI-Check deaktivieren:** Verstoßt gegen "keine Quelldatei zur Umgehung umbenennen"  
❌ **Datei umbenennen/verschieben:** Verstoßt gegen explizite Anweisung  
❌ **Helper PR erstellen:** Verstoßt gegen "kein Zusatz-/Baseline-PR"  
❌ **Direktpush zu develop:** Verboten  
❌ **Candidate Minima via Advisory:** Ermöglicht ohne Trusted Base Entry nicht  

## Nächste Schritte

1. **Separate PR zu develop erstellen**, die nur den Minima-Eintrag hinzufügt
2. **Auf Merge warten**
3. **Branch aktualisieren** auf neuen develop Head
4. **CI erneut ausführen** - Trusted Plan sollte dann bestehen

## Evidence

- **Lokale Tests:** Bestanden (strukturelle Verifikation + Unit-Tests)
- **Coverage-Validierung:** Bestanden
- **CI-Status:** Blockiert durch Trusted Base Policy
- **Proposed Solution:** Minimal, korrekt, folgt existierendem Pattern

## Kontakt

Worker: BaseHarbor Card 0430-015  
Worktree: /home/marcel/orca/workspaces/baseharbor/card-0430-015  
PR: https://github.com/mcpdev80/baseharbor/pull/2283  
Status: **BLOCKIERT** - Warte auf separate Minima-Registrierung in develop
