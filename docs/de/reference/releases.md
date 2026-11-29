# Veröffentlichungen und Versionierung

[Pre-Release-Bereitschaft](../development/pre-release-readiness.md)
BaseHarbor verwendet Semantic Versioning für normale Versionen mit Git-Tags, die von `v`. Während der v0.4 Linie verwenden Notfall-Hotfixes den dokumentierten Vier-Teil ` MAJOR.MINOR.PATCH.HOTFIX`Erweiterung.

Beispiele:`v0.3.0 `, ` v0.4.15 `, ` v0.4.15.1 `, ` v1.0.0`.

## Stabilitätspolitik

BaseHarbor ist derzeit in der `0.x` Reihe.

Während `0.x`:

- Patch-Freisetzungen (`0.4.0 ` -> ` 0.4.1`) innerhalb der aktiven Nebenlinie rückwärtskompatibel bleiben und Korrekturen, Sicherheitsverhärtung und additive Fähigkeiten enthalten können;
- geringfügige Freisetzungen (`0.4.x ` -> ` 0.5.0`) können absichtlich dokumentierte Bruchänderungen oder größere Vertragsverlagerungen enthalten;
- jede Bruchänderung muss ausgerufen werden `CHANGELOG.md` und GitHub Release-Notizen;
- Verbraucher sollten einen expliziten kompatiblen Bereich statt Tracking pin `main`.

Nach `v1.0.0`, öffentliche CLI zu brechen, manifestieren, persistent-state oder unterstützt Integrationsänderungen erfordern eine neue Hauptversion.

## Vertrag über die Vereinbarkeit

Der versionierte Vertrag enthält dokumentierte `baha` Befehle und Flags, die `baseharbor.yaml` Schema, fortbestehender BaseHarbor-Status, unterstützte Backup/Restore-Formate, anwendungsorientierte Umgebungs-/Serviceverträge und Laufzeitbild-Tags, gekoppelt mit CLI-Versionen.

Interne Go-Pakete sind keine öffentliche API, es sei denn, explizit dokumentiert.

Das Manifest v1 bleibt die unterstützte v0.4 Kompatibilitätsoberfläche. v0.4 fügt anbieterneutrale Kontrakt-/Laufzeitnähte hinter dieser Oberfläche hinzu, anstatt Anwendungen zu zwingen, ihr Manifest für zukünftige Anbieter umzuschreiben.
### Optionale Beobachtbarkeits-Verwaltungsoberfläche

Beobachtbarkeits-Backends (Prometheus, Loki, Tempo) sind optionale, opt-in Datenanbieter, kein Pflicht-Core-Bundle. Für v0.4.28 ist die Visualisierungsoberfläche die optionale **Perses** (fixiert bei v0.55.1, Image `persesdev/perses:v0.55.1`; der Provider-Pin steht getrennt von der BaseHarbor-Eigenversion). Perses ist eine provider-basierte, Dashboard-as-Code-Oberfläche, keine Anwendungsfähigkeit und kein Teil des Pflicht-Core-Bundles. Die Visualisierungsoberfläche Perses ist optional; ihr Status kann `not_configured`, `configured_unverified` oder `verified` lauten. Die normative Zustandsdefinition steht in [Management surface access v1](../spec/management-access-v1.md). Die Daten-Backends Prometheus, Loki und Tempo bleiben unabhängig davon verfügbar, ob eine Visualisierungsoberfläche gewählt wird.


## Entwicklung versus Veröffentlichungen

BaseHarbor nutzt zwei langlebige Zweige und legt für jede aktive Release-Linie einen eigenen Zweig an.

- `main` enthält den veröffentlichten Quellstand. Der PR zur Freigabe kommt aus dem zugehörigen Release-Zweig.
- `develop` integriert die Änderungen für die nächste Version. Diese Arbeit läuft weiter, sobald die aktuelle Version in die Stabilisierung geht.
- `release/vX.Y.Z` bündelt die Korrekturen, festen Eingaben und Pre-Release-Prüfungen dieser Version. Korrektur-PRs richten sich gegen diesen Zweig.
- Für aktiv gepflegte ältere Versionen gibt es eigene Zweige. Gemeinsame Korrekturen werden über verknüpfte PRs in die tatsächlich betroffenen Linien übernommen.

Jede Aufgabe benennt ihre Version und ihren Zielzweig. Die Qualifikation verschiedener Versionen kann parallel laufen. `main` und `latest` sind gemeinsame Veröffentlichungskanäle.

Veröffentlichte Kanäle

- `vX.Y.Z` oder `vX.Y.Z.H` ist das unveränderliche Release-Tag auf `main`.
- `ghcr.io/mcpdev80/baseharbor-runtime:X.Y.Z` oder `X.Y.Z.H` ist das zugehörige Runtime-Image.
- `ghcr.io/mcpdev80/baseharbor-runtime:latest` zeigt auf das neueste stabile Release.
- `ghcr.io/mcpdev80/baseharbor-runtime:edge` enthält den Entwicklungsstand von `develop`.

## Explizite PR-Prüfungen

Die CI wählt Go-Tests nach betroffenem Paket und geänderte Python-CI-Tests in `scripts/test_*.py` aus. Explizite Prüfungen stehen in `scripts/pr-candidate-gate-checks.json`. Dort werden die betroffenen Pfade und ein konkreter Go-Test, Python-Unittest oder Workflow-Job eingetragen. Ein Workflow-Job hat die ID `candidate_<id>` und den Anzeigenamen `Candidate gate · candidate_<id>`. Der gemeinsame PR muss die neue Prüfung und die betroffenen Pflichtprüfungen des Zielzweigs bestehen.

## Hotfix-Freisetzungen

Während der aktuellen v0.4 Zeile verwendet eine Notfallkorrektur zu einem bereits veröffentlichten Patch eine vierteilige BaseHarbor Hotfix-Version:

```text
MAJOR.MINOR.PATCH.HOTFIX
```

Beispiel:

```text
v0.4.15 -> v0.4.15.1
```

Hotfix-Workflow:

1. Starten Sie den Hotfix-Release-Zweig aus dem exakt freigegebenen `main` Linie, nie von in-progress `develop`.
2. Verknüpfen Sie jede Korrektur mit dem Problem hotfix release parent.
3. Bewahren Sie den Zweig nur auf: keine unabhängigen Features, Refaktors oder Abhängigkeitsupdates.
4. Verwenden Sie eine fokussierte Validierung bei der Implementierung individueller Korrekturen.
5. Update Changelog, Release Notes und alle betroffenen Operator/Referenz-Dokumentation.
6. Öffnen Sie den Hotfix-PR gegen `main`. Pre-Release wählt die vom Hotfix betroffenen Prüfungen aus.
7. Übernehmen Sie den Hotfix erst, wenn die erforderlichen Prüfungen grün sind.
8. Veröffentlichen Sie das unveränderliche vierteilige Tag und das passende Laufzeitbild aus dem zusammengeführten `main` Verpflichten.
9. Verifizieren Sie Release-Artefakte/Beweis, dann forward-port die gleichen Fixes zu `develop`.
10. Entfernt temporäre Hotfix/Validierungszweige erst nach Veröffentlichung und Forward-Port sind abgeschlossen.

Wenn eine vorgeschlagene Änderung die Laufzeitidentität, die anhaltende Migration von Staaten, öffentliche Aufträge oder Architektur über das hinaus verändert, was zur Behebung des freigegebenen Defekts erforderlich ist, schieben Sie sie zurück in die normale Roadmap, anstatt das Hotfix zu erweitern.

Rollback-Regel: Verschieben oder schreiben Sie kein veröffentlichtes Tag. Wenn ein Hotfix selbst defekt ist, geben Sie die Freigabeänderung auf der freigegebenen Zeile zurück und veröffentlichen Sie eine neue Hotfix-Version.

Quellregel: Die Release-Ausgabe und Release-Notes müssen den genauen BaseHarbor-Kandidaten SHA, die externe Demo-Revision, die von der Pre-Release-Validierung verwendet wird, und die erfolgreichen Release-Grenznachweise identifizieren.

## Vorbereitung der Freisetzung

1. Beim Feature-Freeze `release/vX.Y.Z` abzweigen. Die nächste Version läuft auf `develop` weiter. Wartungs- und Hotfix-Releases beginnen auf der unterstützten Release-Linie.
2. Release Notes, Changelog und die exakten Eingaben der aktiven Consumer im Release-Zweig festhalten. Korrektur-PRs prüfen gegen diesen Zweig.
3. Den PR vom Release-Zweig nach `main` öffnen. Pre-Release betrachtet die Änderungen seit dem letzten veröffentlichten stabilen Tag auf der Ziellinie. Der Inhalt des Kandidaten muss mit dem resultierenden Merge übereinstimmen.
4. Pre-Release wählt die betroffenen Prüfungen anhand der Änderungen und Abhängigkeiten aus. Bei demselben Kandidaten lassen sich fehlgeschlagene Jobs erneut starten. Bei einem neuen Kandidaten laufen offene oder neu betroffene Prüfungen erneut. Eine erfolgreiche Prüfung bleibt gültig, wenn ihre Eingaben nachweislich gleich geblieben sind.
5. Nach erfolgreichem `PR · Main release checks` und Freigabe den Release-PR übernehmen und den resultierenden `main`-Commit markieren. Ein Squash-Merge kann die Commit-ID ändern, während der Quellbaum gleich bleibt.
6. Release ordnet das Tag dem qualifizierten PR und dem geprüften Quellbaum zu. Der Workflow prüft die Prüfsummen und veröffentlicht die vorbereiteten Archive und das Multi-Arch-OCI-Image mit Herkunftsnachweisen. Stabile Aliasse werden nur auf eine neuere Version gesetzt.
7. Die veröffentlichten Artefakte und Herkunftsnachweise verifizieren. Eine fehlgeschlagene Veröffentlichung kann mit demselben Tag wiederholt werden, solange die qualifizierten Artefakte verfügbar sind.

Aktive Release-Zweige erfordern `PR Selected Checks`. Die Übernahme nach `main` erfordert `PR · Main release checks`. Der reguläre Develop-Vermerk enthält den Merge-SHA und die PR-Nummer. Siehe [minimale CI-Receipts](../development/minimal-ci-receipts.md).

### Historische Ökosystem-Eingaben

Die veröffentlichten v0.4.24-/v0.4.25-Aufzeichnungen und ihre unveränderlichen Consumer-Pins bleiben historische Daten. Ihre früheren Browser-Receipts, Run-Artefakte und Freigabemanifeste sind keine aktive CI-Voraussetzung. Aktuelle Prüfungen verwenden die tatsächlichen festgelegten Quellstände und führen die erforderlichen Tests direkt aus.

## Freigabe von Artefakten

Jede Veröffentlichung veröffentlicht:

- `baseharbor_linux_amd64.tar.gz`
- `baseharbor_linux_arm64.tar.gz`
- `checksums.txt`
- GitHub Baubeweisbescheinigungen
- passende versionierte GHCR-Laufzeitbilder

Verifizieren Sie binäre Metadaten mit:

```bash
baha version
```

Überprüfen Sie die Prüfsummen mit:

```bash
sha256sum -c checksums.txt --ignore-missing
```

GitHub Provenienz kann zusätzlich mit:

```bash
gh attestation verify baseharbor_linux_amd64.tar.gz -R mcpdev80/baseharbor
```

## Verbraucherberatung

Eine echte Anwendung sollte nie schweigend folgen `main`. während der ` 0.x`serie, ein Antrag validiert gegen ` v0.4.15`sollte sich normalerweise auf die kompatible Nebenleitung beschränken, z.B.`>=0.4.0 <0.5.0`, es sei denn, es bestätigt absichtlich gegen eine neuere kleinere Freigabe.

Anwendungen, die sich durch die v0.4 Linie bewegen, halten Manifest v1 und die bestehende Compose-Entwicklerreise. v0.4.3 fügte den offenen Provider-Integrationsvertrag und die deterministische Lese-only-Repository-Inspektion hinzu. v0.4.4 hinzugefügt: Provider-neutral verwaltete HTTP/HTTPS-Exposition. v0.4.5 hinzugefügt: Provider-neutrale Semantik für sichere Bindung/Workload-Identität. v0.4.6 hinzugefügt: Anbieter-neutrale Semantik `object-storage.s3/v1` mit einem austauschbaren SeaweedFS Compose-Referenzanbieter, Bucket-Scope-Anmeldeinformationen und authentifizierter S3-Präsenz. v0.4.7 hinzugefügter Provider-neutral `telemetry.otlp/v1`, ein faul geteilter OpenTelemy Collector Referenzanbieter, externe OTLP-Bindung und echte OTLP-Export-Überprüfung. v0.4,8 hinzugefügt ` metrics/v1`, Prometheus-Platzierung/Isolierung, Runtime Resource API-Ausführung und gerichtete Cross-Application-Konnektivität. v0.4.9 hinzugefügte Anbieter-neutrale zentrale Workload-Protokolle durch Loki/Alloy, gerenderte Workload-Sicherheit vor dem Flug und ausführbare Provider-Konformität/Fehlerinjektion. v0.4.10 hinzugefügte generische Anbieter-Beobachtungsfähigkeit und Trace-Speicher, v0.4.11 gehärtete Repository-Adoption und Lifecycle UX, v0.4.12 hinzugefügte Agent-native Maschine/MCP-Oberfläche, v0.4.13 hinzugefügte explizite Umgebungs- und Richtliniensemantik, v0.4.14 abgeschlossene typisierte Reconciliation/Eigentum/Konvergenzse-Semantik, v0.4.15 hinzugefügte erstklassige Targets, native Podman-Quadlet-Ausführung, die TLS/Service-Zugangsbasis, komplette Anbieter/Laufobservabilität Semantik, der vollständige Agent-native MCP/JSON-Lebenszyklus und installationsweite vollständige Zerstörung, v0.4.16 hinzugefügte, v0.4.4.16 ausgewählte Anwendungseinheitene Audit/Evidierte Semantik v1 Semantik, v1 hinzugefügte, v.
