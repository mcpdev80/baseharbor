# Laufzeit des Control Planes

BaseHarbor stellt seine geschützte Steuerungs-Plane API durch die `baha platform local serve` Prozess. Der Server ist bewusst von Anwendungsserviceprotokollen getrennt: PostgreSQL, Valkey, OpenBao und zukünftige S3-kompatible Dienste bleiben über ihre nativen Schnittstellen direkt konsumierbar.

## Gründungsvertrag

`baha platform local serve` Fehler, die vor dem Öffnen des Hörers geschlossen werden, es sei denn, alle erforderlichen Laufzeitabhängigkeiten können konstruiert werden:

- die Steuerebene PostgreSQL DSN ist konfiguriert und erreichbar
- der konfigurierte OIDC-Emittent ist HTTPS und Entdeckung gelingt
- mindestens ein OIDC-Publikum konfiguriert ist
- das TLS-Zertifikat und der private Schlüssel sind vorhanden und bilden ein brauchbares Schlüsselpaar
- Authentifizierung, Mieterauflösung, RBAC, Applikationseigentum und anwendungsgeheime Handler können zusammengesetzt werden

Der Server fällt nie auf einen nicht authentifizierten oder Klartext-API-Hörer zurück, wenn eine dieser Anforderungen fehlt.

## Einrichtung

Die aktuelle Laufzeitkonfiguration ist explizite Prozesskonfiguration:

```text
BASEHARBOR_API_DATABASE_URL
BASEHARBOR_API_OIDC_ISSUER
BASEHARBOR_API_OIDC_AUDIENCES
BASEHARBOR_API_TLS_CERT_FILE
BASEHARBOR_API_TLS_KEY_FILE
BASEHARBOR_API_LISTEN_ADDR
```

`BASEHARBOR_API_OIDC_AUDIENCES ` ist eine Komma-getrennte Liste.`BASEHARBOR_API_LISTEN_ADDR ` Standardwerte für`127.0.0.1:8443` wenn sie weggelassen werden.

Geheime Datenbank-URLs müssen durch die Laufzeitumgebung oder eine andere vertrauenswürdige Prozessgrenze injiziert werden und dürfen nicht zur Quellkontrolle verpflichtet werden.

### Server-interne HTTP-Budgets

Der zugrunde liegende `http.Server` wendet diese festen Zeitlimits auf alle Verbindungen an (sowohl den Haupt-Control-Plane-Listener als auch den Runtime-Dokumentations-Listener):

- `ReadHeaderTimeout`: 5 Sekunden – Zeit zum Lesen der anforderungsheader
- `ReadTimeout`: 30 Sekunden – Zeit zum Lesen der gesamten anforderung (einschließlich text)
- `WriteTimeout`: 30 Sekunden – Zeit zum Schreiben der antwort
- `IdleTimeout`: 60 Sekunden – Zeit zum Warten auf die nächste anfrage auf einer keep-alive-verbindung

Diese serverinternen Budgets gelten für alle Anfragen, bevor die Sicherheitskette läuft:

- **Header-Lese-Phase:** `ReadHeaderTimeout: 5 seconds` gilt für jede eingehende Anfrage. Eine Anfrage, die dieses Zeitlimit überschreitet, wird vom HTTP-Server selbst beendet, bevor die Authentifizierung startet.
- **Body-Lese- und Antwort-Schreib-Phasen:** Während der Handler-Ausführung gelten die serverinternen `ReadTimeout` (30 Sekunden) und `WriteTimeout` (30 Sekunden) direkt für den geschützten Handler. Diese Server-Timeouts greifen während der Handler-Ausführung.
- **Idle-Verbindungs-Timeout:** `IdleTimeout: 60 seconds` gilt für Keep-Alive-Verbindungen zwischen Anfragen.

MCP (model context protocol)-transport bleibt nur stdio; er unterliegt weder diesen HTTP-server-budgets.

### Endpunktspezifische Body-Limits

Einzelne API-Handler wendet `http.MaxBytesReader` an, um endpunktspezifische Anforderungs-Größenlimits durchzusetzen. Beispielsweise verwendet die Applikations-Secret-API `(1<<20)+(64<<10)` (1 MiB + 64 KiB) für dynamische Secret-Operationen und `64<<10` (64 KiB) für statische Secret-Operationen. Diese Limits werden durchgesetzt, wenn der Handler den Anforderungstext liest, nach Abschluss der Authentifizierung.

Handler-spezifische Limits bleiben für ihre eigenen Endpunkte maßgeblich; sie werden durch server-interne Budgets niemals geschwächt. Die beiden Grenzen wirken unabhängig und werden nie gegeneinander verglichen: Das server-interne `ReadTimeout` (30 Sekunden) ist ein Zeitbudget für die gesamte anforderung, während das endpunktspezifische `http.MaxBytesReader`-Limit eine Größengrenze für den anforderungstext ist. Ein Endpunkt wird von derjenigen Grenze begrenzt, die für die jeweilige anfrage zuerst eintrifft, nicht von der strengeren der beiden. `ReadHeaderTimeout` begrenzt ausschließlich die Header-Lese-Phase und endet damit, dass der Server die Verbindung schließt, bevor der Handler läuft; es ist ein eigenes Budget getrennt von der endpunktspezifischen Byte-Grenze.

### Probe-Endpunkte

`GET /healthz` und `GET /readyz` sind Prozesslebendigkeits- und Abhängigkeitsbereitschafts-Probes, die auf demselben Control-Plane-Mux registriert sind:

- `GET /healthz` gibt `{"status":"ok"}` zurück und legt keine Konfigurations- oder Abhängigkeitsdetails offen.
- `GET /readyz` prüft Abhängigkeiten (Datenbank, OpenBao, Runtime-Executor) und gibt bei Fehlschlag HTTP 503 mit dem Namen der betroffenen Abhängigkeit zurück (z. B. `"dependency": "database"`) und, wenn konfiguriert, optionale Build-Metadaten (`"version"` und `"commit"`).

Diese Probes durchlaufen die Bearer-Token- oder OIDC-Middleware nicht, die `/api/...`-Endpunkte schützt. In gebundener Runtime werden sie weiterhin über die TLS-Konfiguration des Haupt-Listeners erreicht; dadurch gilt Client-Zertifikatsprüfung an der Transportschicht weiter. Die Probes lassen nur ihre eigene zusätzliche HTTP-Bearer-Prüfung weg. Beide Probes unterliegen weiterhin den serverinternen HTTP-Timeouts (`ReadHeaderTimeout`, `ReadTimeout`, `WriteTimeout`, `IdleTimeout`).

## HTTP-Grenzen

Die Laufzeit entlarvt:

```text
GET /healthz
/api/v1/...
```

`/healthz` ist ein Endpunkt für die Prozesslebendigkeit auf dem Control-Plane-Listener und legt keine Konfigurations- oder Abhängigkeitsdetails offen.

Jede `/api/` Anfrage geht durch die obligatorische Sicherheitskette:

```text
TLS
  -> bearer token parsing
  -> OIDC discovery/JWKS-backed token verification
  -> identity-scoped membership resolution under PostgreSQL RLS
  -> tenant context
  -> RBAC
  -> authoritative application ownership
  -> protected application API
```

Die aktuelle geschützte API-Oberfläche enthält die anwendungsgeheimen Endpunkte. Geheimwerte werden niemals durch einen enthüllen Endpunkt freigelegt.

## Entwicklungsgateway im LAN (explizite Freigabe)

Eine reine Core-Installation kann den verwalteten Operator-Keycloak vor dem
ersten App-Deployment einrichten. Dazu wird die gemeinsam genutzte Gateway-
Route vor dem Abruf der OIDC-Discovery erzeugt.

Standardmäßig lauscht das Gateway nur auf `127.0.0.1`. Namen unter
`*.baha.localhost` oder `*.localhost` eignen sich nicht als Adresse für
andere Rechner.

Für einen ausdrücklich freigegebenen LAN-Zugriff:

1. Mit `baha system domain DOMAIN` einen auf beiden Rechnern auflösbaren
   Ziel-Domainnamen konfigurieren. Insbesondere muss `auth.DOMAIN` von
   beiden Rechnern auf den Core-Host zeigen.
2. `BASEHARBOR_DEV_GATEWAY_BIND_ADDRESS` beim Aufruf
   `baha access tenant init` und bei späteren Gateway-Reconciles auf die
   konkrete, nicht lokale IPv4-Adresse des Core-Hosts setzen. Ein leerer
   Wert behält den bisherigen Loopback-Standard. Wildcard-Binds sind
   verboten.
3. Die echte verwaltete Core-CA über die vorgesehenen Operator- und
   Verbindungsprofile verifizieren. Keine TLS-Prüfung abschalten.
4. `baha platform local serve` mit vorbereiteten, CA-signierten API- und Connector-
   Zertifikaten und korrekten SAN-Einträgen starten. Erst danach erstellt
   `node add` das Enrollment auf Basis der verifizierten
   `node-authority-profile.json`.

`baha platform local serve` verifiziert den Operator-OIDC-Issuer über dieselbe verwaltete
Trust-Auflösung wie `baha access login`: zuerst ein explizites
`BASEHARBOR_OPERATOR_OIDC_CA_FILE` (fehlend oder kein Zertifikat bricht ab),
dann die verwaltete CA, die der Bootstrap für den owned Core-Target geschrieben
hat, danach den zustandsweiten Standardpfad. Die verwaltete CA wird dem
System-Trust-Pool nur hinzugefügt; eine Installation in den System-Trust ist
nicht erforderlich und die Prüfung wird nie abgeschwächt.

Das Gateway-Zertifikat stammt aus der bereits vorhandenen verwalteten
OpenBao-Service-PKI. Die API- und Connector-Zertifikate werden normalerweise getrennt
bereitgestellt. Für eine ausdrücklich verwaltete LAN-Einrichtung kann
`baha platform local serve` mit `BASEHARBOR_MANAGED_CORE_TLS=true` sowie
`BASEHARBOR_API_PUBLIC_URL`, `BASEHARBOR_CONNECTOR_PUBLIC_ADDRESS` und
passenden `BASEHARBOR_API_LISTEN_ADDR`- und
`BASEHARBOR_CONNECTOR_LISTEN_ADDR`-Werten beide Zertifikate aus der
**bereits READY gemeldeten** OpenBao-Service-PKI ausstellen. Das ist eine
explizite Dev-Option: keine neue CA, keine automatische Netzfreigabe,
kein ACME und kein allgemeiner PKI-Dienst. Die privaten Schlüssel verbleiben
im geschützten Core-Target unter `managed-serving/`. Fehlt in diesem expliziten Modus `BASEHARBOR_API_DATABASE_URL`, verwendet
die Operator-API die geschützte PostgreSQL-Verbindung und die verifizierte
Datenbank-CA ihrer lokalen Core-Installation. Zugangsdaten werden niemals an
Remote-Targets kopiert. Extern bereitgestellte Zertifikate werden niemals
überschrieben. Domainkonfiguration und Listener eröffnen keine zusätzlichen
Operator-, Tenant- oder Node-Rechte.

## Anwendungsbereich des TLS

Diese Laufzeit verbraucht ein bereits vorbereitetes Zertifikat/Schlüsselpaar. Zertifikatsausgabe, ACME, interne PKI, BYOC Entdeckung, Kettenbau und Erneuerung gehören zum dedizierten Zertifikatsmanagement-Meilenstein und werden hier absichtlich nicht umgesetzt.

Der Server benötigt TLS und verwendet TLS 1.2 oder neuer. Ein fehlendes oder ungültiges Zertifikat/Schlüsselpaar verhindert das Starten.
Die Maschinen-API verweigert den Start zusätzlich, wenn dem Ausführungsjournal kein
dauerhaftes Operationsverzeichnis gesetzt ist. Das geprüfte Startverhalten
dokumentiert das [Core-Bediene-API-Runbook](../how-to/operator-api.md).

## Herunterfahren

Die wichtigsten `baha` Prozess wandelt SIGINT und SIGTERM in Kontextstornierung um.`baha platform local serve` führt dann eine begrenzte anmutige HTTP-Abschaltung vor dem Schließen seines PostgreSQL-Pools durch.

## Zuständigkeitsgrenze (Server vs. lokale Ausführung)

Der Control-Plane-Server ist eine Remote-Grenze. Sie adressiert die ausgewählte
Installation-Autorität, die maßeblichen Deployment-, Anbieter-, Identitäts-,
Consent-Revision- und Mutationszustand für seine admitted Environment verwaltet.

Die lokale Direktausführung ist unabhängig davon, ob der Server präsent oder
erreichbar ist: sie wiederverwendet denselben semantischen Kern
(`internal/coreinstallation`, `internal/deployment`), ohne die OIDC/PostgreSQL-
Operatorgrenze zu verpflichtet, die die Remote-API verlangt. Ein Remote-Client,
der die ausgewählte Installation nicht durch seine Managerverbindung erreichen
kann, schließt fehl; sie ersetzt niemals lokale Ausführung für eine fehlende,
fremde oder abgelaufene Remote-Autorität, und eine gecachte last-known-Zustand
ist eine veraltete `observed-at`-Beobachtung, niemals aktuelle „READY".

Siehe [ADR 0021](../decisions/0021-one-installation-authority.md).
