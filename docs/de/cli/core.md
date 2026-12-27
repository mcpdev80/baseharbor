# Core-Workflow

Den ersten Tenant richtest du auf dem eigenen Core ausdrücklich mit
`baha access tenant init -e dev` ein. `baha platform local up` weist den ersten Tenant-Owner
nicht automatisch zu. Siehe [Befehle für Sicherheit und Vertrauen](security-trust.md).

## Entwicklungsrechner verbinden

Starte den Core und richte den ersten Operator ein, wie unter [Einrichtung und Konvergenz](#einrichtung-und-konvergenz) beschrieben. Führe danach
`baha access user invite` aus. `baha platform local up` prüft ORAS und lädt das BaseHarbor-Runtime-Image
anhand seines unveränderlichen Digests, bevor es den Core startet. Fehlt ORAS,
erklärt Baha den Zweck und fragt vor der Installation.
`baha access user invite` wartet auf den startbereiten Core, richtet den verwalteten
LAN-HTTPS-Endpunkt ein und schreibt eine private Einmal-Einladung als JSON-Datei.
Ein separater `baha platform local serve`-Prozess ist nicht nötig.

Übertrage die Datei sicher. Führe auf dem Entwicklungsrechner
`baha platform remote connect FILE` aus. Übernimm den vorgeschlagenen Target-Namen, etwa
`dev-docker-1`, oder gib `--target-name NAME` an. Wähle das Target anschließend
mit `baha context use NAME` aus. Der Name ändert nicht das Core-Target; ein lokales
Target bleibt verfügbar. Anwendungsbefehle laufen danach auf dem
Entwicklungsrechner über das ausgewählte Core-Target. Der verbindliche Ablauf steht in
[Core-zu-Workstation-Onboarding](../spec/zero-friction-workstation-onboarding-v0427.md).

Die Geräteeinschreibung ist von der interaktiven OIDC-Anmeldung eines Operators
getrennt. Siehe [Befehle für Sicherheit und Vertrauen](security-trust.md).

| Befehl | Aufgabe | Eingriff |
| --- | --- | --- |
| `baha app setup init` | Aktuelles Repository übernehmen und benötigten Core einrichten | Verändernd |
| `baha platform local up` | Core wiederverwenden/einrichten und Application abgleichen | Verändernd |
| `baha platform local down` | Im Repository die Application, sonst die Control Plane stoppen | Verändernd |
| `baha platform local status` | Im Repository Application-, sonst Control-Plane-Status | Lesend |
| `baha app plan` | Application-Plan anzeigen | Lesend |
| `baha platform local doctor` | Application/Control Plane diagnostizieren | Standardmäßig lesend |
| `baha platform destroy` | Gesamte Installation über konfigurierte Targets entfernen | Destruktiv |
| `baha system update` | Unterstützten Update-Pfad ausführen | Verändernd |
| `baha system version` | Build-Version anzeigen | Lesend |

## Control-Plane-Topologie

```bash
# Default single-server control plane outside an application repository
baha platform local up --yes
# Explicit HA on a separate fresh target
baha platform local up --ha --yes
```

## Einrichtung und Konvergenz

Das implizite Target `local` verwendet Docker. Auf einem Rechner mit Podman registrierst du zuerst Rootless Podman mit `baha target new podman-local --runtime-provider podman --access local-podman --reference local --default`. Danach startest du den Core mit `baha platform local up`.

Starte einen neuen Core mit `baha platform local up` auf dem Rechner, dem die
Installation gehört. Verwende unter Linux verifiziertes Rootless Docker oder
Podman. Für Docker Desktop oder eine Rootless Podman Machine unter macOS folge
der [Anleitung für Dev Local auf Apple Silicon](../how-to/macos-dev-local.md).
Der Erststart prüft den lokalen Besitz und kann seine eigene unterbrochene Installation
fortsetzen. Sobald der Core `READY` meldet, führe `baha access tenant init -e dev`
aus, wähle **Managed/shared Keycloak** und schließe die Anmeldung im Browser ab.
Für spätere Core-Änderungen brauchst du ein Operator-Login. Wenn bereits externes
OIDC konfiguriert ist, gilt die vorhandene Operator-Richtlinie.
Siehe [Operator-Zugriff](../explanation/authentication.md#operator-zugriff).

Der Core benötigt SQL, Secrets und Identity mit PostgreSQL, OpenBao und Keycloak. `baha platform local up` richtet den Core ein. Verwende `baha app up` für den Abgleich einer Anwendung. Baha bietet einen fehlenden Core beim ersten Anwendungsablauf an und setzt diesen nach geprüfter Bereitschaft fort. TLS und geschützte Zugangsdaten bleiben verpflichtend.

Frische Standard-Targets verwenden einen nativen PostgreSQL- und einen OpenBao-Server; Endpunkte, Administration und Bootstrap sind zusätzliche Dienste. Identity kann weitere Abhängigkeiten benötigen. Capability-Anzahl ist keine Container-Anzahl. [Gemessene Topologien](../explanation/core-resources.md) sind von Planungsbudgets zu unterscheiden.

`--ha` ist explizite HA-Auswahl. Bestehende Targets behalten ihre aufgezeichnete Topologie; ein inkompatibler HA-Wechsel scheitert vor Mutation. Es gibt keinen impliziten Migrationspfad. Status und Doctor zeigen effektive Mitglieder und Garantien.

`--target NAME` setzt das Ziel ausdrücklich. `--no-input` unterdrücken Prompts; `--yes` genehmigt unterstützte Entscheidungen, ersetzt aber keine fehlenden Secrets oder Policy.

Den Zustand eines verbundenen Cores zeigt `baha platform remote status`. Bei einem Remote-Target vergleicht `baha platform remote doctor` die Versionen von Entwickler-CLI
und Core. Eine Abweichung schlägt den Versionscheck fehl und nennt den exakten
Befehl `baha system update --version <CLI_VERSION> --yes` für den Core-Host.
Entwicklungs-Builds haben kein veröffentlichtes Release-Kommando; Doctor weist
dann auf die Installation desselben Builds auf dem Core-Host hin.

## Application prüfen und stoppen

In einem eingerichteten Application-Repository:

```bash
baha app plan -e dev
baha app up -e dev
baha app status -o json
baha app doctor
baha app down
```

Mit `baha app up` wird sie fortgesetzt. `doctor --fix` ist ausdrücklich verändernd.

## Vollständiges Entfernen

`baha platform destroy` entfernt die BaseHarbor-Installation über alle konfigurierten Targets, unabhängig vom aktuellen Verzeichnis. Dabei werden registrierte Apps, eigene Provider und Runtime-Ressourcen, Core-Dienste sowie BaseHarbor-Konfiguration und lokaler Zustand entfernt. App-Quellcode und externe Infrastruktur bleiben erhalten. `baha app setup destroy NAME` entfernt dagegen nur eine einzelne App und lässt die Installation bestehen.

Der Befehl zeigt den konkreten Auswirkungsplan und verlangt die dazugehörigen Bestätigungen; `--yes` überspringt diese nicht. Eigene Daten werden zur dauerhaften Löschung ausgewählt und benötigen eine separate Datenlöschungs-Bestätigung. Ist ein Target nicht erreichbar, bleiben dessen Runtime-Ressourcen erhalten. Die erreichbaren Targets werden trotzdem bereinigt; Recovery-Dateien bleiben als operatorverwahrtes Material erhalten.

Ist ein entferntes Core-Target konfiguriert, führt `baha platform destroy` den vollständigen Abbau über dessen authentifizierte Core-Verbindung vom Entwicklerrechner aus und bereinigt danach lokale Docker-/Podman-Targets nativ. Der Core sendet den Abschluss über dieselbe HTTPS-Anfrage zurück, da der Abbau sein Ausführungsjournal und seine Identitätsdienste entfernt. Bei mehreren entfernten Cores bricht der Befehl vor Änderungen ab, damit jede Installation einen eigenen geprüften Plan erhält. Ohne entfernte Targets bleibt der native lokale Ablauf bestehen.

```bash
baha platform destroy -o json
baha platform destroy --yes -o json
```

Diese Ausgabe zeigt Ressourcen und separat erhaltene operatorverwahrte Recovery-Dateien. Deren Inhalte werden nie gelesen oder ausgegeben. Die bestätigte Ausführung löscht nur verifiziert BaseHarbor-eigene Runtime-Ressourcen. Nicht erreichbare Targets werden als `PRESERVED` gemeldet; Container-Alter oder rekonstruierte Namen beweisen keinen Besitz.

Exakte Referenz: [Core-Befehle (EN)](https://mcpdev80.github.io/baseharbor/cli/core/).


Technische Bezeichner: `ha: true`, `baha app doctor`, `baha app setup new orders-api --stack go --http --sql`, `preserved`, `results`.

Entfernt der Installationsabbau ein Deployment, kann sich der verbleibende
Verbraucherplan ändern. Vor dem nächsten Deployment zeigt BaseHarbor diesen
aktuellen Restplan und verlangt zwei neue Bestätigungen sowie separate Zustimmung
zur Datenlöschung. JSON liefert dafür `approval_required` /
`impact-confirmation-required` mit Restplan und `continuation`: vorherige Plan-ID
und tatsächlich abgeschlossene Deployment-IDs. `destroyed: false` und `results`
erhalten den bisherigen Fortschritt. Bestätige den neuen Plan zur Fortsetzung;
wiederhole keine fehlgeschlagene Mutation mit der alten Zustimmung.

## Provider-Update und Point-Recovery

`baha system update --check` prüft ein veröffentlichtes Release, ohne Provider zu verändern. Ein unterstütztes Update benötigt `--yes`, unveränderliche Image-Identitäten und verifizierte Recovery-Punkte.

`baha system update --recover --version VERSION --yes` stellt den eigenen HA-PostgreSQL-/DCS-Zustand ausdrücklich zum verifizierten Backup-Punkt dieses Updates wieder her und bewahrt verdrängte Volumes. Die CLI wird nicht ersetzt. Transaktionen nach dem Backup-Punkt gehen verloren; ein Update-Fehler löst diesen Rücksprung nie automatisch aus. Unklare Commit-/Fencing-Zustände benötigen Reconciliation. Topologie- und Versionsgrenzen stehen im [Provider-Update-Vertrag](../spec/core-provider-update-v1.md).
