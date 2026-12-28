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
BASEHARBOR_MAX_REQUEST_BODY_BYTES
BASEHARBOR_MAX_CONCURRENT_REQUESTS
BASEHARBOR_REQUEST_TIMEOUT
```

`BASEHARBOR_API_OIDC_AUDIENCES ` ist eine Komma-getrennte Liste.`BASEHARBOR_API_LISTEN_ADDR ` Standardwerte für`127.0.0.1:8443` wenn sie weggelassen werden.

Geheime Datenbank-URLs müssen durch die Laufzeitumgebung oder eine andere vertrauenswürdige Prozessgrenze injiziert werden und dürfen nicht zur Quellkontrolle verpflichtet werden.

### Ressourcengrenzen

Optionale Umgebungsvariablen schränken die Control-Plane-Anfragebehandlung ein, ohne Authentifizierung oder TLS zu schwächen:

- `BASEHARBOR_MAX_REQUEST_BODY_BYTES` – maximale Anforderungs-Größe in Bytes (Ganzzahl). Wenn weggelassen oder null, gelten handler-spezifische Standardwerte. Negative Werte werden beim Start abgelehnt.
- `BASEHARBOR_MAX_CONCURRENT_REQUESTS` – maximale Anzahl gleichzeitig laufender Anfragen (Ganzzahl). Wenn weggelassen oder null, gibt es keine explizite Grenze. Negative Werte werden beim Start abgelehnt.
- `BASEHARBOR_REQUEST_TIMEOUT` – Zeitlimit pro Anfrage als Go-Dauer-String (z. B. `30s`, `2m`). Wenn weggelassen oder null, gelten server-interne Zeitlimits. Negative Werte werden beim Start abgelehnt.

Ungültige Werte (Nicht-Ganzzahl, negativ) führen dazu, dass `baha platform local serve` vor dem Öffnen des Listeners fehlschlägt. Die obligatorische Sicherheitskette selbst bleibt unverändert: Authentifizierung, Autorisierung und Eigentumsrichtlinien werden durch Ressourcengrenzen niemals geschwächt oder umgangen.

**Wichtiges Verhalten der Grenzen:**

- Bei Nebenläufigkeitssättigung kann eine Anfrage `429 Too Many Requests` erhalten, **bevor** die Authentifizierung läuft. Die middleware für Ressourcengrenzen prüft das Nebenläufigkeitsbudget, bevor sie an die Sicherheitskette delegiert.
- Die Größenbegrenzung des Anforderungstexts wird durchgesetzt, wenn der Handler den Anforderungstext über `http.MaxBytesReader` liest. Die Bounds-Middleware wickelt den Text ein, aber die tatsächliche Ablehnung erfolgt, wenn der geschützte Handler versucht, über das Limit hinauszulesen. Der `ReadTimeout` von 30 Sekunden gilt für die gesamte Body-Lese-Phase.
- Das Zeitlimit pro Anfrage setzt ein Context-Deadline. Es erfordert kooperierende Verarbeitung: Ein Handler muss `r.Context().Done()` überprüfen oder blockierende Operationen ausführen, die Context-Stornierung respektieren. Ein Handler, der Context-Stornierung ignoriert, wird durch das Zeitlimit nicht unterbrochen.

Die tatsächliche Reihenfolge folgt aus `newControlPlaneServer`, das TLS auf dem Listener terminiert, und `buildServerHandler`, das die Handler darunter zusammensetzt:

```text
TLS termination (server TLSConfig)
  -> resource bounds (body size, concurrency, per-request timeout)
  -> authentication, tenant resolution, RBAC, application ownership
  -> protected application API
```

In Kurzform: TLS-Terminierung, dann Ressourcengrenzen (Anforderungsgröße, Nebenläufigkeit, Zeitlimit pro Anfrage), dann Authentifizierung, Mandantenauflösung, RBAC und Applikations-Eigentum, dann die geschützte Applikations-API.

Die Grenzen werden somit **nach** abgeschlossener TLS-Terminierung und **vor** der Authentifizierungs-, Autorisierungs- und Eigentumsprüfung der geschützten Route erzwungen.

**429 vor Authentifizierung:** Bei Nebenläufigkeitssättigung kann eine Anfrage `429 Too Many Requests` erhalten, **bevor** die Authentifizierung läuft. Die Bounds-Middleware prüft das Nebenläufigkeitsbudget, bevor sie an die Sicherheitskette delegiert.

**401 auf der geschützten Route (freier Slot):** Wenn das Nebenläufigkeitsbudget frei ist und die Anfrage die Bounds-Middleware passiert, wird eine nicht authentifizierte Anfrage mit zu großem Anforderungstext auf eine geschützte Route weiterhin von der Sicherheitskette mit `401` abgelehnt; die Grenzen antworten nie in ihrem Namen und gewähren keinen Zugriff.

### Server-interne HTTP-Budgets

Der zugrunde liegende `http.Server` wendet diese festen Zeitlimits auf alle Verbindungen an (sowohl den Haupt-Control-Plane-Listener als auch den Runtime-Dokumentations-Listener):

- `ReadHeaderTimeout`: 5 Sekunden – Zeit zum Lesen der anforderungsheader
- `ReadTimeout`: 30 Sekunden – Zeit zum Lesen der gesamten anforderung (einschließlich text)
- `WriteTimeout`: 30 Sekunden – Zeit zum Schreiben der antwort
- `IdleTimeout`: 60 Sekunden – Zeit zum Warten auf die nächste anfrage auf einer keep-alive-verbindung

Diese serverinternen Budgets wirken unabhängig von der optionalen Ressourcengrenzen-Konfiguration:

- **Header-Lese-Phase:** `ReadHeaderTimeout: 5 seconds` gilt, bevor die Bounds-Middleware läuft. Eine Anfrage, die dieses Zeitlimit überschreitet, wird vom HTTP-Server selbst beendet.
- **Body-Lese- und Antwort-Schreib-Phasen:** Die Bounds-Middleware gibt an den geschützten Handler weiter. Während des Body-Lesens (`http.MaxBytesReader`) und Antwort-Schreibens gelten die serverinternen `ReadTimeout` (30 Sekunden) und `WriteTimeout` (30 Sekunden) direkt für den Handler. Diese Server-Timeouts greifen während der Handler-Ausführung, **bevor** das Anfrage-Timeout der Bounds das Ablehnen veranlasst, weil der Handler aktiv liest oder schreibt.

Das Anfrage-Timeout der Bounds (`BASEHARBOR_REQUEST_TIMEOUT`) setzt eine Context-Deadline, die der Handler kooperativ respektieren muss. Es unterbricht die Handler-Ausführung nicht; es kündigt nur den Context für Handler an, die `r.Context().Done()` überprüfen.

MCP (model context protocol)-transport bleibt nur stdio; er unterliegt weder diesen HTTP-server-budgets noch der middleware für ressourcengrenzen.

Zwei ausdrückliche Ausnahmen und Grenzen:

- `GET /healthz` und `GET /readyz` umgehen die Bounds vollständig, sodass Orchestrator-Probes unter Last oder bei Ressourcenerschöpfung nicht mit `429` abgewiesen werden. `GET /healthz` gibt `{"status":"ok"}` zurück und legt keine Konfigurations- oder Abhängigkeitsdetails offen. `GET /readyz` prüft Abhängigkeiten (Datenbank, OpenBao, Runtime-Executor) und gibt bei Fehlschlag HTTP 503 mit dem Namen der betroffenen Abhängigkeit zurück (z. B. `"dependency": "database"`) und, wenn konfiguriert, optionale Build-Metadaten (`"version"` und `"commit"`). Beide Probes bleiben nicht authentifiziert und unterliegen weiterhin den serverinternen HTTP-Timeouts (`ReadHeaderTimeout`, `ReadTimeout`, `WriteTimeout`, `IdleTimeout`).
- Die Grenzen gelten für jeden Pfad, den der zusammengesetzte Handler ausliefert, außer diese zwei Probes: die geschützten `/api/`-Routen, der einmalige Connector-Bootstrap-Austausch, `/runtime/` und `GET /metrics` auf einem gebundenen Runtime-Broker. Der separate Runtime-Dokumentations-Listener (`BASEHARBOR_RUNTIME_DOCS_LISTEN_ADDR`) ist ein unabhängiger Server und unterliegt diesen Grenzen nicht. Keiner davon ist ein neuer öffentlicher Listener oder eine neue Offenlegung.
- Das Header-Budget (`ReadHeaderTimeout: 5 Sekunden`) verwendet den Standard-`net/http`-Wert für `MaxHeaderBytes`; es ist nicht über Umgebungsvariablen separat konfigurierbar.
- Das Anforderungsgrößenlimit pro Anfrage ist ein zusätzlicher `http.MaxBytesReader` und kein Ersatz. Handler-spezifische Limits (beispielsweise für die Applikations-Secret- und Runtime-APIs) bleiben für ihre eigenen Endpunkte maßgeblich; wirksam ist auf einem solchen Endpunkt das strengere der beiden Limits.

## HTTP-Grenzen

Die Laufzeit entlarvt:

```text
GET /healthz
/api/v1/...
```

`/healthz` ist ein nicht authentifizierter Endpunkt für die Prozesslebendigkeit und legt keine Konfigurations- oder Abhängigkeitsdetails offen.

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
