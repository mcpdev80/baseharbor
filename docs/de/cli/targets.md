# Target-Befehle

Targets wählen Deployment-Ziel, Runtime und Zugriffsweg. Sie sind keine Capability- oder Delivery-Provider-Auswahl.

`baha target list` und `baha target show` zeigen vorhandene Targets. Mit `baha target new` legst du ein Target an. Mit `baha target remove` entfernst du es aus der Konfiguration.

Die Auflösung verwendet zuerst globales `--target NAME`, dann das aktivierte Shell-Target, Organisations-/Plattform-Defaults und das konfigurierte Standardtarget. Vor Mutation zeigt `baha target show` Ziel und Herkunft.


## Lokaler Docker-Zugriff

```text
baha target
baha target list
baha target show
baha target new
baha target remove
baha context use
baha context clear
```

Mit `baha context clear --persisted` setzt du auch die gespeicherte Auswahl dieser Installation zurück, etwa eine Auswahl aus einem früheren Release. Target-Definition, Laufzeit und Daten bleiben erhalten.

## Grenze der lokalen Core-Isolation

Ein Host besitzt derzeit **eine lokale Core-Management-Instanz**. Mehrere Targets mit demselben Access `local` teilen dessen Core-Laufzeit und Provider-/Deployment-Registry. Ein zweiter lokaler Target-Name erzeugt **keinen** isolierten Core. Eine widersprüchliche Access-Definition wird ohne Änderung abgelehnt:

```text
access "local" already exists with different provider/reference
```

Zuerst die registrierten Targets mit `baha target list` prüfen. Den bestehenden lokalen Access nur wiederverwenden, wenn der gemeinsame Core gewollt ist. Für eine isolierte Docker-/Podman-Installation einen **separaten Host** mit dem vorhandenen `baha platform node add` / `baha platform node connect`-Enrollment anbinden. Die lokale Access-Registry nicht überschreiben oder löschen, um Isolation zu erzwingen.


Im Application-Repository mit funktionierender Runtime:

```text
runtime != capability != delivery
```

## Target-Definition entfernen und wiederherstellen

`baha target remove NAME` entfernt den ausgewählten Konfigurationseintrag nach
**Achtung** und zwei ausdrücklichen Bestätigungen seines aktuellen Folgenplans.
Bestehende Deployments, Provider-Bindungen, native Prozesse, Volumes, Daten und
Zugriffsdefinitionen bleiben erhalten. Der Befehl sichert eine geschützte Kopie der
ursprünglichen Target-/Zugriffsreferenzen und liefert deren `recovery_file`.
Erhaltung belegt keinen funktionierenden Zugriff, Zertifikatserneuerung oder
Authentifizierungskontinuität; unbekannte Verbraucherfolgen bleiben teilweise.

Versorgte der entfernte Eintrag die automatische Target-Auswahl, bleibt sie gesperrt.
BaseHarbor wählt weder eine andere Runtime noch eine andere Zugriffspolitik still aus.
Die ursprüngliche Definition lässt sich mit der ausgegebenen Recovery-Datei
wiederherstellen. Danach das wiederhergestellte Target bewusst auswählen:

```bash
baha target remove docker-dev -o json
baha target new docker-dev --from-recovery /path/from/recovery_file -o json
baha context use docker-dev
```

Ohne Zustimmung liefert der JSON-Aufruf den aktuellen strukturierten Plan.
`BASEHARBOR_PROVIDER_CHANGE_CONSENT` in einem vertrauenswürdigen CLI-Aufruf oder
das MCP-Objekt `provider_change_consent` enthalten dessen Plan-ID und beide
unabhängigen Bestätigungen. Auch die Wiederherstellung braucht ihren eigenen
aktuellen Plan. `--yes` erteilt diese Bestätigungen nicht.
Wiederherstellung überschreibt weder vorhandene Targets/Zugriffs-Owner noch die
ursprünglichen Runtime-/Zugriffs-/Auth-Referenzen und verschiebt keine erhaltenen
Daten still in einen anderen Daten-Root. Sie aktiviert die Route nicht automatisch.
Teilweise Vorbereitung erhält geschützte Recovery für Prüfung und frische Wiederholung.

## Runtime und Target-Zugriff

Eine Registrierung installiert keine Runtime und beweist nicht alle Capabilities.

```text
Target
├── Runtime Provider
└── Target Access Provider
```

## Remote-Zugriff

Runtime Provider und Target Access Provider sind getrennt:

```bash
baha target new docker-dev \
  --runtime-provider docker \
  --access local-docker \
  --access-provider local \
  --reference local
```

Entfernte Docker-/Podman-Hosts werden nicht mehr durch manuelles Erstellen des Connector-Access-Eintrags aufgenommen. Auf dem Core-System wird der geführte Node-Workflow verwendet:

```bash
baha platform node add node-a --runtime podman
baha platform node list
baha platform node status node-a
```

Der Standardweg verwendet ein geschütztes Core-Verbindungsprofil mit verifizierten öffentlichen API-/Connector-Endpunkten und gepinnter CA. Die Tenant-UUID kommt ausschließlich aus der authentifizierten Operator-Mitgliedschaft, nicht aus einer manuellen Eingabe. Im erweiterten Pfad dürfen Endpunkte und CA individuell gesetzt werden, aber keine fremde Tenant-Zugehörigkeit. Bei fehlender oder mehrdeutiger öffentlicher TLS-Identität wird sicher abgebrochen.

`baha platform node add` erzeugt das Remote-Target und genau eine owner-only Enrollment-Datei mit kurzlebiger Einmal-Autorisierung. Diese Datei wird auf den Remote-Host kopiert und dort konsumiert:

```bash
baha platform node connect /path/to/node-a.json
```

Der Connector erzeugt seinen privaten Schlüssel ausschließlich lokal, verwendet die bestehende Bootstrap-API und baut anschließend die outbound-initiierte mTLS-Verbindung als rootless User-Service auf. Token und Nonce werden weder als Prozessargumente noch in Logs ausgegeben. Non-TTY-Automation verwendet die expliziten Optionen aus `baha platform node add --help` und fragt niemals interaktiv nach.

Zum Trennen wird der Zustand geprüft und der konkrete aktuelle Plan in zwei ausdrücklichen Schritten bestätigt:

```bash
baha platform node status node-a
baha platform node disconnect node-a --yes
```

Disconnect widerruft den Connector-Zugang und übergibt sein aktuelles Zertifikat zum Widerruf an den Aussteller. Target-Definition, Node-Registrierung, Provider-Bindings und Deployment-Recovery bleiben erhalten. Native Workloads, Provider-Daten und fremde Infrastruktur werden nicht gelöscht; erhaltenes Material belegt keinen weiter funktionierenden Service-Zugang.

Prüfe den aktuellen konkreten Plan vor der Bestätigung. `--yes` und MCP `approval=true` geben nur den allgemeinen Auftrag frei. Unbekannte Remote-Folgen und der Verlust des Steuerungszugangs erfordern **Achtung** und zwei getrennte ausdrückliche Bestätigungen dieses Plans. JSON-Clients verwenden `BASEHARBOR_PROVIDER_CHANGE_CONSENT` für einen vertrauenswürdigen CLI-Aufruf; MCP verwendet `provider_change_consent`. Ohne Bestätigungen wird der strukturierte Plan ohne Widerruf zurückgegeben. Core-HTTP-Clients erhalten den maßgeblichen Plan über `POST /api/v1/connectors/disconnect-plan` und bestätigen dessen aktuelle Scope-ID über `POST /api/v1/connectors/disconnect`; der Plan-Endpunkt führt übermittelte Bestätigungen nie aus.

Das Ergebnis trennt Zugangswiderruf, Zertifikatswiderruf, erhaltene Eigentümer und ungeprüfte Remote-Daten/-Zugänge. Fehler beim Aussteller oder bei der Recovery-Prüfung bleiben Teilergebnisse; der Eigentümer bleibt für einen erneut geprüften Versuch erhalten. CLI/MCP verbinden bekannte lokale Recovery-Eigentümer mit dem authentifizierten Core-Plan; direktes Core-HTTP deckt dessen eigene maßgebliche Eigentümer ab. Ein Wiederanschluss benötigt das vorhandene autorisierte Enrollment-/Renewal-Verfahren und umgeht mTLS nicht. Native Kubernetes-/OpenShift-Zugriffe verwenden weiterhin normalerweise ihre nativen APIs und benötigen dafür keinen Node Connector.

`--provider` bleibt Alias von `--runtime-provider`; nicht lokaler Zugriff braucht einen ausdrücklichen `--access-provider`.

Weiter: [Target-Konzept](../explanation/targets.md), [exakte Befehle (EN)](https://mcpdev80.github.io/baseharbor/cli/targets/).


## Zusätzliche Befehlsbeispiele


```text
runtime = kubernetes|openshift
access.provider = native-api
```

```bash
baha target list
baha target show docker-dev -o json
baha --target docker-dev plan -e dev
baha --target docker-dev up -e dev
```


Technische Bezeichner: `runtime_provider`.

## Remote-Zugriff auf Core-lokales Docker/Podman

Wenn Docker oder Podman auf demselben Host wie Core läuft, benötigt der Entwicklungsrechner keinen Node Connector. Er verwendet ein Target mit dem Access-Provider `baseharbor-core` sowie dem Namen und der Runtime der Core-Installation. Die `--tenant-id` muss zur tatsächlichen Operator-Mitgliedschaft passen und wird anhand des hinterlegten HTTPS-/OIDC-Profils und des aktiven Core geprüft. Die lokale Runtime des Entwicklungsrechners bleibt ungenutzt.

```bash
baha target new vm-core --runtime-provider docker --access vm-core-management --access-provider baseharbor-core --reference vm-core --tenant-id 11111111-1111-4111-8111-111111111111
baha context use vm-core
```

Vor `baha context use` sind `BASEHARBOR_CONNECTION_PROFILE` und eine gültige Operator-Sitzung erforderlich. Das Target legt nur eine Client-Route an. Quellprüfung, Zustimmung und Anwendungsablauf bleiben beim Core.

## Geführte Rootless-Docker-Einrichtung beim ersten Start

Für ein neues, noch nicht konfiguriertes lokales Docker-Target prüft `baha platform local up` den ausgewählten Rootless-Daemon vor dem Download des Core-Images. Ist der Socket nicht erreichbar, erklärt BaseHarbor das Problem und den konkreten Reparaturplan. Dazu können die Installation des Ubuntu-/Debian-Pakets `uidmap` mit `sudo`, die Konfiguration per `dockerd-rootless-setuptool.sh install --force` und das Aktivieren des systemd-Benutzerdienstes gehören. **Vor Systemänderungen ist eine gesonderte ausdrückliche Zustimmung erforderlich** (Vorgabe: Nein); `--yes` erlaubt keine stille Rechteerweiterung.

System-Docker bleibt unverändert und wird nicht automatisch als Ersatz verwendet. Nach der Einrichtung stellt BaseHarbor den ursprünglichen Docker-Kontext wieder her und prüft den tatsächlich ausgewählten Rootless-Endpunkt. Bereits vorhandene Benutzerdienste werden gestartet statt neu installiert. Explizite Docker-Endpoints/-Kontexte, Remote-Targets und Podman bleiben von dieser lokalen Reparatur unberührt.

Die geführte Reparatur unterstützt derzeit Ubuntu/Debian unter Linux mit einer aktiven systemd-Benutzersitzung, installiertem Rootless-Setup-Tool und bereits zugewiesenen, nicht überlappenden Sub-UID-/Sub-GID-Bereichen von mindestens 65536 IDs in `/etc/subuid` und `/etc/subgid`. Fehlende Zuordnungen oder Setup-Werkzeuge meldet BaseHarbor mit Hinweisen, ohne den Host zu verändern. Nichtinteraktive Aufrufe führen weder `sudo` noch eine Installation aus. Bei Fehlern gibt es keinen Wechsel zu Rootful-Docker.

## Lokale Docker-Engine auswählen

Rootless-Docker ist der Standard. Vor jeder Lifecycle-Aktion löst der Provider genau einen Unix-Socket auf und verifiziert ihn. Compose, Inspektion, Exec, Volume-Recovery und Cleanup verwenden danach `docker --host SOCKET`. Eine nicht erreichbare oder unerwartet Rootful laufende Engine führt zum Abbruch; es gibt keinen Wechsel zu System-Docker.

Bei einem neuen Target gilt die Reihenfolge: expliziter Target-Endpoint oder -Kontext, `DOCKER_CONTEXT`, `DOCKER_HOST`, aktiver Docker-Kontext. Beim Kontext `default` ohne ausdrücklichen Rootful-Wunsch wählt BaseHarbor `/run/user/<uid>/docker.sock`. Ein aktiver Rootless-Kontext wird auf seinen tatsächlichen Socket aufgelöst. Anwendungsvariablen können diese Auswahl nicht überschreiben.

```bash
baha target new local-dev --runtime-provider docker --access local-docker --reference local --docker-context rootless --default
baha target show local-dev --json
baha --target local-dev status --json
baha --target local-dev doctor --json
```

Die Leseergebnisse enthalten `docker_engine.endpoint`, `mode`, `daemon_id`, `selection_origin` und `verified`. Auch die Textausgabe zeigt Socket und Modus. Ist Rootless-Docker nicht erreichbar, muss dessen Daemon gestartet oder die explizite Target-Auswahl korrigiert werden. BaseHarbor verwendet dann nicht ersatzweise `/var/run/docker.sock`.

Die erste eigene Lifecycle-Aktion speichert eine geschützte Bindung `runtime/docker-engine.json` im Target-Zustandsverzeichnis. Weitere CLI- und MCP-Aktionen verwenden diese Bindung auch bei unterschiedlichen geerbten Docker-Kontexten. Ein geänderter Endpoint, Modus oder eine andere Daemon-ID verhindert Änderungen, einen zweiten Bootstrap und Cleanup. Vorhandener Core-Zustand ohne Bindung verlangt nachweislich eigene Ressourcen auf der gewählten Engine. Ist System-Docker erreichbar, verhindern dort vorhandene Ressourcen desselben Targets ebenfalls einen zweiten Core-Bootstrap auf Rootless-Docker.

Vorhandene Rootful-Installationen bleiben erhalten. Ihre Wartung erfordert die explizite Target-Konfiguration `docker-endpoint: unix:///var/run/docker.sock` und `docker-mode: rootful`. Dafür gibt es auch die Target-create-Optionen `--docker-endpoint` und `--docker-mode` sowie die Machine-/MCP-Felder `docker_endpoint` und `docker_mode`. Das ist eine ausdrückliche Wartungsentscheidung, keine Migration. Geschützten Zustand nicht löschen und den Socket eines gebundenen Targets nicht ändern, um Daten zu verschieben. Für eine getrennte Installation ein eigenes Target verwenden.

## Editierbare Deployment-Policies

Neue Targets können mit `baha target new NAME ... --deployment-preset development|test|staging|production|custom` editierbare Best-Practice-Vorlagen verwenden. Der Wizard schlägt `development` vor; Abweichungen müssen bewusst gewählt werden. Bestehende Targets bekommen durch das Upgrade keine neuen Regeln.

`baha target policy show NAME` zeigt die gespeicherte Policy. Mit `baha target policy edit NAME --deployment-preset test` wird ein Preset neu angewendet. Einzelne Werte lassen sich ohne Zurücksetzen der anderen Vorgaben ändern, z. B. mit `baha target policy edit NAME --deployment-dirty yes`. Weitere Optionen: `--deployment-branches`, `--deployment-commit`, `--deployment-remote-commit`, `--deployment-approval`, `--deployment-image-digest`. `--deployment-preset none` entfernt eine lokale Target-Policy ausdrücklich.

Änderungen laufen über den geschützten Konfigurations-Owner mit Compare-and-Swap. Laufzeit, Tenant, Zugriffsrechte und Deployments bleiben unberührt. Die Funktion gilt derzeit nur für Targets, die lokal zu Core gehören. Änderungen an entfernten Targets werden bis zu einer authentifizierten Core-Operator-API abgewiesen. Lokale Workstation-Dateien dürfen die Core-Policy nicht ersetzen. Ohne vom Core bestätigte Herkunftsdaten werden restriktive Deployments abgewiesen.
