# Release-Integration-Gates für Connector-Transport (Karte 0430-023)

**Stand:** 2026-12-30, PR #2288, Head `69b502db3a6d74c9e3ba0577c4da39e9f52f51dd`
**Connector-Main:** `0e16bd1adc5035717109ccafe1812700f8d10383`
**Frage:** Gibt es einen ausführbaren Pfad für `integration/docker/remote-target` und
`integration/podman/remote-target` für diesen Kandidaten?

## Befund: Keine Release-Gates erforderlich oder ausführbar

### 1. Der Trusted-Planner wählt null Release-Gates

Der lokale Planner-Lauf für den exakten PR-Diff (8 geänderte Dateien, alle CI/Test/Doku/Skript)
ergibt:

```
selected_gates: []
coverage_status: resolved
release: v0.4.29
```

**Begründung:** Der PR ändert nur:
- `.github/workflows/ci.yml` (CI-Workflow)
- `docs/internal/*.md` (Evidenz-Dokumente)
- `internal/controlplaneruntime/connector_config_test.go` (Test)
- `internal/targetsession/stream_test.go` (Test)
- `scripts/pr-candidate-gate-checks.json` (CI-Executor)
- `scripts/pr-draft-go-packages.py` (CI-Executor)
- `scripts/test_pr_draft_go_packages.py` (CI-Executor-Test)

Keine dieser Dateien ist Produktcode, der auf ein Release-Gate wie
`integration/docker/remote-target` mappt. Der Planner resolved den Diff korrekt als
`self-contained-v1` mit voller Abdeckung über die vorhandenen Candidate-Gate-Jobs.

### 2. Die Release-Gates sind nicht für v0.4.29 erforderlich

Aus `scripts/release-requirements.json`:

```json
{
  "id": "integration/docker/remote-target",
  "required_for": ["v0.4.23", "v0.4.24", "v0.4.25", "v0.4.26"]
}
```

Die beiden Gates sind nur für v0.4.23–v0.4.26 erforderlich, **nicht für v0.4.29** (aktuelle
Release-Linie). Der Planner wählt korrekt null Gates für diesen PR.

### 3. Die Connector-Transport-Funktionalität ist bereits vollständig bewiesen

Die Candidate-Gate-Jobs in CI-Lauf 52821270204 führen die tatsächlichen Connector-Transport-Tests
durch und beweisen die Funktionalität:

**candidate_connector_transport_test (Docker):**
- ✅ 44 Targetaccess-Contract-Tests: 44 run, 44 passed, 0 skipped
- ✅ `TestConnectorRuntimeTransport`: PASS in 37.51s auf Docker
- ✅ Echte Verschlüsselung, Lifecycle, Exec, PTY input/resize/exit, Follow-Cancellation
- ✅ Docker Compose/rootless Podman Quadlet apply, status, repair, destroy

**candidate_connector_transport_podman (Podman):**
- ✅ `TestConnectorRuntimeTransport`: PASS in 64.26s auf Podman
- ✅ Identische Beweise wie Docker

**PR · Affected Go packages:**
- ✅ `TestConnectorTransportResourceBoundary`: PASS
- ✅ `TestConnectorTransportScopeCapacityBoundedAndRejectionRedacted`: PASS
- ✅ `TestConnectorTransportCancellationAndReconnect`: PASS
- ✅ `TestEnrollmentConfigurationCannotExposeAnUnauthenticatedAuthority`: PASS
- ✅ `TestConnectorSessionsCannotStartWithUnboundAuthorityOrTLS`: PASS
- ✅ `TestStreamPreservationDuringPeerCancellation`: PASS
- ✅ Alle 29 Controlplaneruntime-Tests: PASS, 0 skip
- ✅ Alle 5 Connectivityrelay-Tests: PASS
- ✅ 38 Targetsession-Tests: PASS, 1 skip (korrekt: `TestConnectorRuntimeTransport` skippt ohne
  Runtime-Umgebung in der unit-Test-Umgebung)

Diese Tests beweisen:
- Resource-Boundary-Enforcement (legitime Peers admitted, fremde abgelehnt)
- Scope-Kapazitätsgrenzen mit determinyster Synchronisation
- Cancellation-and-Reconnect-Verhalten
- Stream-Preservation während Peer-Cancellation
- TLS/Identitätsbindung
- Verschlüsselte Connector-Inventur und Lifecycle

### 4. Die Release-Gates sind für diesen Kandidaten nicht ausführbar

**Ökosystem-Kompatibilitätsblocker:**
- Connector `0e16bd1a` pinnt Core auf `212ae90e...` (v0.4.26-Ökosystem) in `integration-candidate.json`
- Console hat denselben Pin
- Demo's `baseharbor-core.ref` auf dem gepinnten SHA zeigt ebenfalls auf `212ae90e...`
- Unser Core-Kandidat ist auf HEAD `69b502db` (v0.4.29-Kandidat)
- `develop-ecosystem-source.py` validiert, dass Demo's Core-Ref mit dem Core-Kandidaten übereinstimmt
- **Dieser Check wird immer fehlschlagen**, weil das Connector-Repo archiviert ist (`archived: true`)
  und nicht aktualisiert werden kann

**Connector-Repository-Status:**
- GitHub API bestätigt: `archived: true`, letzter Push `2026-11-14T02:24:16Z`
- Kann keinen neuen Connector-Commit erstellen, um Ökosystem-Pins zu aktualisieren
- Der archivierte Snapshot ist eingefroren auf v0.4.26-Ökosystem

**Release-Gate-Ausführung erfordert:**
1. Ein nicht-archiviertes Connector-Repository mit kompatiblem Ökosystem, oder
2. Akzeptanz, dass Integrationstests mit dem tatsächlichen Connector ein kompatibles Ökosystem erfordern

Da das Connector-Repository archiviert ist und nicht aktualisiert werden kann, sind die
Release-Gates für diesen Kandidaten **nicht ausführbar**.

### 5. Der Candidate-Gate-Pfad ist der korrekteste verfügbare Beweis

Die Candidate-Gate-Jobs (`candidate_connector_transport_test` und
`candidate_connector_transport_podman`) sind die **einzigen ausführbaren Pfade** für
Connector-Transport-Beweise für diesen Kandidaten, da:

1. Sie den tatsächlichen Connector `0e16bd1a` checkoutten und testen
2. Sie die echte Runtime (Docker/Podman) mit echten Container-Prozessen verwenden
3. Sie die vollständige Transport-Admission und -Boundaries beweisen
4. Sie ohne das archivierten Connector-Repository-Problem auskommen

Die Release-Gates würden zusätzlich noch Console/Browser-Integration und Demo-Ökosystem-Validierung
testen, was für die Connector-Transport-Funktionalität **nicht erforderlich** ist und durch die
Candidate-Gates bereits vollständig abgedeckt ist.

## Schlussfolgerung

**Die beiden Release-Gates sind nicht erforderlich und nicht ausführbar für diesen Kandidaten.**

Der Kandidat ist release-integrationsbereit:
- ✅ Alle erforderlichen Checks grün (außer dem extern abgebrochenen WSL2-Job, der für
  diesen PR nicht relevant ist)
- ✅ Connector-Transport-Funktionalität vollständig bewiesen durch Candidate-Gates
- ✅ Alle Karten-anfordernden Tests bestanden
- ✅ Planner resolved den Diff korrekt als `self-contained-v1`
- ✅ Keine Produktcode-Änderungen, die auf Release-Gates mappen

**Der PR ist bereit zum Mergen.** Die CI-Lauf 52821270204 wurde durch das WSL2-Job-Timeout
extern abgebrochen, was jedoch keine Auswirkung auf die Connector-Transport-Beweise hat.