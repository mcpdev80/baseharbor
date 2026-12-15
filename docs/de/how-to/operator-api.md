# Core-Bediene-API starten

Die Core-Bediene-API ist die authentifizizierte HTTPS-Oberfläche, die `baha platform local serve`
auf dem Rechner startet, dem ein BaseHarbor-Core gehört. Entwicklungspc und
Console erreichen sie über TLS statt über SSH. Diese Seite sagt, welcher Prozess
welche Routen bedient, welche `BASEHARBOR_*`-Variablen die Bediene-API verlangt
oder kennt, und wie ein Client darauf gezeigt wird.

Die begrifflichen Verträge und die vollständigen Routensemantiken bleiben in
[Laufzeit des Control Planes](../spec/control-plane-runtime.md) und
[Protected Machine HTTP v1](../spec/machine-http-v1.md). Dies ist das Start-Runbook;
es dokumentiert manuell nachgeprüfte Pfade und kennzeichnet den Rest.

## Welcher Prozess die Bediene-API bedient

`baha platform local serve` ist ein Befehl mit drei klar getrennten Modi, ausgewählt über
Umgebungsvariablen. Nur die ersten beiden betreffen die Bediene-API.

- Steuerungs-/Bediene-API (dieses Runbook): `BASEHARBOR_RUNTIME_APP_NAME` leer.
- Anwendungseigener Runtime-Broker: `BASEHARBOR_RUNTIME_APP_NAME` gesetzt. Das
  ist eine andere, anwendungsscopeierte Oberfläche und kann die Bediene-API nie
  bereitstellen.
- Verbindungs-Relay / Runtime-Executor: `BASEHARBOR_CONNECTIVITY_RELAY_MODE`
  oder `BASEHARBOR_RUNTIME_EXECUTOR_MODE` auf `true`.

Die öffentliche HTTP-API ist aktiv, wenn `BASEHARBOR_API_OIDC_ISSUER` gesetzt
ist oder mindestens ein `BASEHARBOR_API_OIDC_AUDIENCES`-Eintrag vorliegt. Ohne
sie startet `baha platform local serve` nur die Runtime-Oberfläche; Anfragen unter `/api/`
werden gar nicht bedient.

## Voraussetzungen

Der Server lehnt den Start ab, bevor er lauscht, wenn eine Anforderung fehlt. Alle
Schritte laufen auf dem Core-Rechner.

1. `baha platform local up` ist fertig und `baha platform local status` meldet einen READY-Core (PostgreSQL,
   OpenBao und Keycloak dieser Installation).
2. Das First-Owner-Onboarding lief: `baha access tenant init -e dev` (siehe
   [Authentifizierung](../explanation/authentication.md)). Es legt den
   OIDC-Issuer und -Client fest, gegen den die API später prüft.
3. Die echte Nicht-Loopback-Adresse des Core-Rechners ist bekannt (DNS oder
   Clients) und die verwaltete Core-CA kann an Clients übergeben werden.
4. Ein Schlüssel/Zertifikat-Paar mit SANs für diese Adresse, oder der
   Opt-in-Ausstellungspfad unten. Ausstellung und Erneuerung sind hier nicht
   enthalten.

## Pflichtumgebung

Für eine Bediene-API mit eigenen (BYOC) Zertifikatsdateien:

```text
BASEHARBOR_API_TLS_CERT_FILE
BASEHARBOR_API_TLS_KEY_FILE
BASEHARBOR_API_OIDC_ISSUER
BASEHARBOR_API_OIDC_AUDIENCES
```

Zusätzlich verlangt jede aktivierte Bediene-API `BASEHARBOR_API_DATABASE_URL`.
Der DSN muss die Core-Datenbank erreichen; `baha platform local serve` prüft das Migrationsschema
bei jedem Start gegen die ausgelieferten Migrationen und öffnet den Lauscher nur,
wenn Zustand und Schema zusammenpassen. Die Maschinen-API verlangt ein dauerhaftes
Operationsverzeichnis (`BASEHARBOR_RUNTIME_OPERATIONS_DIR`). In der
Managed-Core-Standardsetzung unten ergeben sich beide Werte aus der Installation.

`BASEHARBOR_API_OIDC_AUDIENCES` ist eine Komma-Liste. Das Audience muss den
Operator-OIDC-Client enthalten, den das Onboarding des Cores eingerichtet hat,
und der Issuer muss zum geprüften Operator-Realm passen; sonst wird der Start
abgewiesen.

## Managed Core: Minimalstart

Für eine von `baha` auf diesem Rechner verwaltete Installation werden die
Standardwerte aus dem READY-Zustand abgeleitet; keine Zertifikatsvariablen und
kein wiederholter Issuer sind nötig:

```bash
BASEHARBOR_WORKSTATION_ENROLLMENT_ENABLED=true baha platform local serve
```

`baha platform local serve` wählt dann das eigene Core-Target als Genehmigungsinstanz, bindet
Issuer und Audience aus dem geprüften Realm, schaltet die
Workstation-Registrierung ein, setzt den Lauscher auf die LAN-Adresse des
Rechners Port `18443` und das Maschinen-Operationsverzeichnis unter dem
Target-Zustandsroot. Ein explizites `BASEHARBOR_API_LISTEN_ADDR` behält ihre
Autorität. `BASEHARBOR_MANAGED_CORE_TLS=false` deaktiviert nur diese
Standardsetzung.

Soll die vorhandene OpenBao-Dienst-Ausstellung die serving-Zertifikate statt
BYOC-Dateien erzeugen, alle folgenden Variablen setzen; Loopback- oder
Wildcard-Lauscher, abweichende beworbene Häfen und bereits externe
Zertifikatsdateien schließen fehl:

```bash
BASEHARBOR_MANAGED_CORE_TLS=true \
BASEHARBOR_API_LISTEN_ADDR=<lan-ip>:18443 \
BASEHARBOR_API_PUBLIC_URL=https://<lan-ip>:18443 \
BASEHARBOR_WORKSTATION_ENROLLMENT_ENABLED=true \
baha platform local serve
```

Der Core prüft seinen OIDC-Issuer über dieselbe verwaltete
Vertrauensauflösung wie `baha access login`: zuerst
`BASEHARBOR_OPERATOR_OIDC_CA_FILE`, dann die vom Bootstrap geschriebene
verwaltete CA, dann der Systembestand. Die verwaltete CA wird nur ergänzt;
die TLS-Prüfung wird nie abgeschaltet.

## Routen

Der Server bindet TLS 1.2 oder neuer, lauscht standardmäßig auf
`127.0.0.1:8443` (`BASEHARBOR_API_LISTEN_ADDR`) und bedient:

| Routengruppe | Bedingung | Zweck |
| --- | --- | --- |
| `GET /healthz` | immer | Prozess-Liveness ohne Authentifizierung |
| `GET /readyz` | Broker-Modus | Abhängigkeits-Reife ohne Authentifizierung |
| `GET /api/v1/management/installation` | Bediene-API | Installationsidentität und Tenant nach Operator-Authentifizierung |
| `GET /api/v1/machine/discovery` | Bediene-API | Operationen und kanonische `http`-Endpoint-Bindings |
| `POST /api/v1/machine/executions`, `GET /api/v1/machine/executions/{execution_id}` | Bediene-API | Ausführung zulassen (`202` ist nur Zulassung) und ablesen |
| `GET /api/v1/machine/executions/{execution_id}/events` (SSE), `POST /api/v1/machine/streams/logs`, `POST /api/v1/machine/streams/exec` | Bediene-API, capability-gesteuert | Ausführungsereignisse, Log- und Exec-Streams |
| `POST/GET/DELETE /api/v1/machine/terminals…` | Bediene-API | interaktive Terminal-Streams |
| `GET/POST/PUT /api/v1/machine/source-transfers…` | Bediene-API | begrenzter Quell-Transfer-Hochlad |
| `GET /api/v1/apps/…` | Bediene-API | geschützte Application-Secret-API |
| `POST /api/v1/connectors/enroll` | `BASEHARBOR_CONNECTOR_ENROLLMENT_ENABLED=true` | einmaliger Connector-Bootstrap-Tausch, einziger anonyme Endpunkt |
| `POST /api/v1/connectors/authorizations`, `/owner-context` (GET), `/renewal-authorizations`, `/status`, `/disconnect-plan`, `/disconnect` | Connector-Registrierung an | Node-Connector-Gewährung und Lifecycle hinter Operator-Authentifizierung |
| `POST /api/v1/workstations/enroll` | `BASEHARBOR_WORKSTATION_ENROLLMENT_ENABLED=true` | löst eine bereits erzeugte Einladung genau einmal ein |
| `POST /api/v1/workstations/bootstrap`, `POST /api/v1/workstations/renew` | Workstation-Registrierung an | Gewährungserzeugung und mTLS-Gerneuerung |
| `GET /metrics` | Runtime-Executor | OpenMetrics-Scrape-Endpunkt für den Ressourcen-Manager des Executors |

Der Runtime-Executor bietet seine eigene Operator-HTTP-Oberfläche auf
`0.0.0.0:9443` (überschreibbar über `BASEHARBOR_EXECUTOR_LISTEN_ADDR`),
nicht auf dem Operator-Listener `127.0.0.1:8443` von Core. Sein `GET /metrics`
gibt OpenMetrics vom Executor-Observer hinter derselben TLS-1.2-oder-neuer- und
Client-Zertifikat-Authentifizierung wie die `/internal/`- und `/healthz`-Routen
des Executors zurück; ein Scrape muss einen verifizierten Executor-Clientzertifikat
präsentieren. Dies ist ein provider-interner Operator-Endpunkt, getrennt
von der obigen Operator-API-Routentabelle.


Jede `/api`-Anfrage durchläuft TLS, Bearer-OIDC-Prüfung, Mitgliedschaft,
Tenant-Kontext, RBAC und Eigentumsprüfung; Klartext-HTTP erreicht keinen
Handler und es gibt keinen Downgrade. Registrierte Workstations authentisieren
sich mit ihrem mTLS-Blatt statt einem Operator-Token. Die Connector-Ausgeh-
Sitzungen sind ein eigener mTLS-Lauscher (`BASEHARBOR_CONNECTOR_LISTEN_ADDR`
mit `BASEHARBOR_CONNECTOR_TLS_{CERT,KEY,CA}_FILE`, Core-SPIFFE-Blatt nötig);
sie gehören nicht zur Bediene-API.

## CLI darauf zeigen

Auf dem Entwicklungspc eine Einladung einlösen (siehe
[Entfernte Workstation](remote-workstation.md)) oder das Core-eigene Remote-
Target mit Verbindungsprofil wie in
[Target-Befehle](https://mcpdev80.github.io/baseharbor/cli/targets/#remote-core-owned-dockerpodman) anlegen:

```bash
baha target new vm-core --runtime-provider docker \
  --access vm-core-management --access-provider baseharbor-core \
  --reference vm-core --tenant-id <tenant-uuid>
BASEHARBOR_CONNECTION_PROFILE=<profile> baha context use vm-core
baha --target vm-core status
```

`BASEHARBOR_CONNECTION_PROFILE` hinterlegt die HTTPS-CA und die
Operator-Sitzung muss vor `baha context use` gültig sein. Autorität für Quellprüfung,
Zustimmung und Lifecycle bleibt beim Core.

## Verifikation und Grenzen

Die Routen- und Konfigurationsangaben oben stammen aus dem Code auf `develop`
und wurden zweimal gegen einen echten `baha platform local serve`-Prozess geprüft: einmal mit
PostgreSQL auf dem Host und lokaler HTTPS-OIDC-Attrappe, einmal mit PostgreSQL
und OIDC-Anbieter in Containern auf einem Docker-Netz. Beide Läufe nutzten ein
selbstsigniertes Blatt, den ausgelieferten Migrationsstand und gesetztes
`BASEHARBOR_RUNTIME_OPERATIONS_DIR`.

| Anfrage | Ergebnis |
| --- | --- |
| `GET https://<addr>/healthz` | 200 `{"status":"ok"}` |
| `GET https://<addr>/readyz` | 200 `{"status":"ready"}` |
| `GET https://<addr>/api/v1/machine/discovery` | 401 `{"code":"unauthorized","message":"authentication required"}` |
| `GET https://<addr>/api/v1/management/installation` | 401, gleiche Fehlerhülle |
| `GET https://<addr>/api/v1/<unknown>` | 401, Authentifizierung vor Routing |
| `GET http://<addr>/healthz` | 400; es gibt keinen Klartext-Pfad |

Fehlendes Zertifikat oder Schlüssel, fehlender Datenbank-DSN und ein
unerreichbarer Issuer stoppen den Prozess vor jedem Lauscher. Die Prüfung des
Schemas ist exakt: eine Datenbank mit einem anderen als dem ausgelieferten
Migrationsstand wird mit `database has unexpected migration` oder
`database schema is not ready` abgewiesen; die Meldungen stehen in den vorigen
Abschnitten. Eine unbekannte Issuer-Kette wird über
`BASEHARBOR_OPERATOR_OIDC_CA_FILE` aufgelöst, was beide Läufe genutzt haben.
Der Start auf dem Core-Rechner bleibt:

```bash
BASEHARBOR_WORKSTATION_ENROLLMENT_ENABLED=true baha platform local serve
```

Der Weg `baha platform local up` und `baha access user invite` bleibt die dokumentierte
Workstation-Anmeldung; die OIDC-/PostgreSQL-Konfiguration hier ist ihre
Serverseite, kein zusätzlicher Schritt.

In diesem Dokumentationslauf nicht erneut ausgeführt und deshalb nur aus
Quelle und verlinkten Spezifikationen belegt: die Managed-Core-Standardsetzung
auf einem physischen Docker-/Podman-Rechner (LAN-Lauscher `:18443`, verwaltete
CA, OpenBao-Ausstellung), Connector-Ausgeh-Sitzungen auf einem echten
Knoten und der Console-Browserfluss. Ein Rechner mit voller Core-Installation
und einer Workstation-Registrierung muss einmal gegen diese Seite geprüft
werden; die Smoke-Karten 0427-168 und 0427-023 bleiben die Tracker.

## POST /api/v1/workstations/bootstrap

`POST /api/v1/workstations/bootstrap` gewährt hinter Operator-Authentifizierung
und Workstation-Registrierung einen Satz kurzlebiger Workstation-Bootstrap-
Anmeldeinformationen. Es ist ein separater Vertrag: Eine Anfrage erzeugt genau
einen einmaligen Bootstrap, und dieser wird beim Enroll genau einmal eingelöst.

### Endpunkt und Aktivierung

Die Route bedient der Production-Workstation-Registrierungs-Handler hinter der
Operator-Authentifizierungs- und Tenant-Middleware:

- Methode: Nur `POST`. Jede andere Methode liefert `405 Method Not Allowed`.
- Aktivierung: `BASEHARBOR_WORKSTATION_ENROLLMENT_ENABLED=true`. Der Start des
  Managed Cores setzt diese Aktivierungsvariable; ohne aktive Workstation-
  Registrierung ist die Route nicht registriert.
- Authentifizierung: ein authentifizierter Operator-Bearer-Token. Der Endpunkt
  ist nie anonym; TLS-, Bearer-OIDC-, Mitgliedschafts-, Tenant-Kontext-, RBAC-
  und Eigentumsprüfungen laufen durch, bevor die Anfrage den Handler erreicht.

Jede `/api/`-Anfrage durchläuft daher die Operator-Authentifizierungs-Ebene,
bevor das Routing läuft; der Bootstrap-Endpunkt selbst liegt hinter dieser
Ebene (siehe [Routen](#routen)).

### Operator-Grenzraum und Tenant-Selector

Der Handler leitet den Workstation-Scope aus dem authentifizierten Operator-
Tenant-Kontext ab, niemals aus dem Request-Body:

- Der Tenant stammt vom authentifizierten Operator-`tenancy`-Kontext
  (`scopeResolverFromContext`); dieser liest den geprüften Operator-Realm und
  lehnt eine fehlende oder nicht gebundene Anfrage ab (`ws.ErrDenied`).
- Das im Request übergebene `station`-Label ist ein angefragtes, neutrales Label, das syntaktisch gegen den Tenant-Scope validiert wird; ein nicht syntaktisch gültiges Label wird abgewiesen. Die Prüfung ist eine syntaktische Validierung gegen den Tenant, keine Eigentumsprüfung; sie setzt weder eine bestehende Station noch eine Installation voraus und behauptet sie auch nicht.

`installation_id` ist **KEIN** Tenant-Selector: Tenant/Scope werden aus dem
authentifizierten Operator-Kontext abgeleitet, und das übergebene `station`-Label
wird nur syntaktisch gegen diesen Tenant-Scope geprüft. Ein Aufrufer kann die
Installation durch Setzen des Feldes nicht wählen oder ändern.

### Request-Felder

```json
{
  "installation_id": "<tenant-uuid>",
  "station": "<station-label>",
  "certificate_ttl_seconds": 86400
}
```

| Feld | Zweck |
| --- | --- |
| `installation_id` | Vom Workstation-Client übergebenes Installations-Label; **kein** Selector. Die Installation wird aus dem authentifizierten Operator abgeleitet (siehe oben). |
| `station` | Angefragtes, neutrales Label. Syntaktisch gegen den Tenant-Scope validiert; ein nicht syntaktisch gültiges Label wird abgewiesen. Die Prüfung ist eine syntaktische Validierung gegen den Tenant, keine Eigentumsprüfung; sie setzt weder eine bestehende Station noch eine Installation voraus und behauptet sie auch nicht. |
| `certificate_ttl_seconds` | Angefragte Zertifikats-Lebensdauer in Sekunden. Positiv und auf fünf Jahre (`MaxCertificateTTL`) begrenzt; alles außerhalb des Fensters schlägt fehl. |

### Response

```json
{
  "bootstrap_id": "<token>|<nonce>",
  "token": "<one-use-token>",
  "nonce": "<one-use-nonce>",
  "expires_at": "2026-11-30T09:30:00Z",
  "certificate_ttl_seconds": 86400
}
```

| Feld | Bedeutung |
| --- | --- |
| `bootstrap_id` | Kompositum aus `token|nonce`, je Gewährung einzigartig. |
| `token` | Einmalige Bootstrap-Anmeldeinformation, beim Enroll vorzulegen. |
| `nonce` | Einmalige Bootstrap-Anmeldeinformation, beim Enroll vorzulegen. |
| `expires_at` | Wenn der einmalige Bootstrap abläuft (30 Sekunden nach der Gewährung). |
| `certificate_ttl_seconds` | Die gewährte Zertifikats-Lebensdauer, auf die fünfjährige Obergrenze begrenzt. |

Die Response enthält nur kurzlebige Bootstrap-Anmeldeinformationen. Sie liefert
kein Gerät-Zertifikat und keinen privaten Schlüssel; das signierte Blatt wird
erst beim `POST /api/v1/workstations/enroll` erzeugt, nach der Einlösung des
einmaligen Bootstrap.

### Einmal-Grant-Lebensdauer

Der einmalige Bootstrap-Grant läuft **30 Sekunden** nach der Gewährung ab. Eine
zweite Nutzung des einmaligen Bootstrap oder eine erneute Einlösung des Grants
nach dessen Ablauf schlägt fehl. Der Registrierungs-Speicher speichert die
Einlösung vor dem Erfolg, sodass parallele Enrollments desselben Bootstrap nicht
beide gelingen können.

### Status- und Fehlerverhalten

| Bedingung | Ergebnis |
| --- | --- |
| Nicht-`POST`-Methode | `405 Method Not Allowed` |
| Ungültiger oder nicht dekodierbarer JSON-Body | `400 Bad Request` |
| Scope-Auflösung schlägt fehl (fehlender/nicht gebundener Operator oder `station` nicht syntaktisch gültig) | `403 Forbidden` |
| Erzeugung des Grants schlägt fehl (Datenpersistenz der Instanz, ungültiger Scope, Außerfenster-TTL) | `403 Forbidden` |

Die Fehlerhülle ist die stabile JSON-Struktur:

```json
{ "code": "<error-code>", "message": "<client-safe message>" }
```

Nur client-sichere Meldungen; innere Ursachen (Datenbankfehler, geheimes Material,
Anbieterdetails) werden niemals serialisiert. Eine ungültige Anfrage oder
unbekannte Methode meldet die generische `invalid workstation enrollment request`.
Eine fehlgeschlagene einmalige Scope-Auflösung oder fehlgeschlagene Grant-Einlösung meldet den
Autorisierungsfehler. Dies unterscheidet sich von der Middleware-Authentifizierungs-
Ebene: Eine nicht authentifizierte Anfrage wird bei Bearer-OIDC-, Mitgliedschafts- und
RBAC-Prüfung mit der Operator-Authentifizierungs-`401`-Hülle abgewiesen, bevor
irgendein Registrierungs-Handler läuft, und nicht mit dem `403` des Endpunkts.

### Quellenbelegung

Alle oben stehenden Aussagen sind belegt gegen den Production-Workstation-
Registrierungs-Handler auf `develop` beim Commit `939dc6a9c`:

- Request-/Response-Felder und `bootstrap_id` = `token|nonce`:
  `internal/workstationenrollment/http/http.go:25-41` und
  `internal/workstationenrollment/http/production_handler.go:123-129`.
- Nur `POST` (405) und ungültiger Body (400):
  `internal/workstationenrollment/http/production_handler.go:102-110`.
- Scope aus authentifizierten Kontext abgeleitet, `installation_id` kein Selector:
  `internal/workstationenrollment/http/production_handler.go:111`,
  `:379-399`; `ws.ErrDenied` bei `internal/workstationenrollment/scope.go:50`.
- 30-Sekunden-Einmal-Grant-Lebensdauer:
  `internal/workstationenrollment/http/production_handler.go:116`,
  `internal/workstationenrollment/authority.go:86`; Einlösung im Speicher bei
  `internal/workstationenrollment/store.go:62-92`.
- Fünfjährige Zertifikats-Obergrenze (`MaxCertificateTTL`):
  `internal/serviceaccess/csr.go:21`, erzwungen bei
  `internal/workstationenrollment/authority.go:86`.
- Response enthält nur kurzlebige Anmeldeinformationen, kein Gerät-Zertifikat/privater Schlüssel:
  `internal/workstationenrollment/http/http.go:31-34`,
  `internal/workstationenrollment/http/production_handler.go:118-129`.
- JSON-Fehlerhülle, keine innere Ursache: `internal/apierror` (siehe
  [Authentifizierung und API-Fehler](../reference/authentication-and-api-errors.md)).

## Siehe auch

- [Spezifikation Laufzeit des Control Planes](../spec/control-plane-runtime.md)
- [Protected Machine HTTP v1](../spec/machine-http-v1.md)
- [Authentifizierung und API-Fehler](../reference/authentication-and-api-errors.md)
- [Unterstützte Operationen automatisieren](machine-operations.md)
