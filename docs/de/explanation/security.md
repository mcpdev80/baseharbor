# Sicherheit

BaseHarbor behandelt Sicherheit als Verhalten, nicht als Etikett.

Die wichtigsten Regeln:

- bei Unsicherheit sicher abbrechen;
- minimale notwendige Rechte;
- Besitz explizit prüfen;
- keine Geheimnisse in normalen Ausgaben;
- generierte Zugangsdaten bleiben geschützter Zustand;
- keine Mutation ohne Plan und Vorprüfung;
- Erfolg erst nach Verifikation.

Die Entwicklungsumgebung darf bequem sein, aber weder Isolation noch Besitzprüfung oder Geheimnissicherheit abschalten.

Normative Sicherheitsregeln stehen in den englischen [Sicherheitsinvarianten](https://mcpdev80.github.io/baseharbor/spec/security-invariants/).

## Administrationsgrenze bei gemeinsam genutzten Datenbanken

Gemeinsam genutzte Infrastruktur bedeutet niemals gemeinsam genutzte Zugangsdaten.

Beim gemeinsam genutzten PostgreSQL-Provider ist `baseharbor_admin` ausschließlich eine interne Zugangsdaten-Identität der Steuerungsebene. Workloads erhalten nur ihre eigene App-Rolle, ihr eigenes Passwort und ihre eigene Datenbankbindung. Provider-Administrationszugangsdaten erscheinen weder in Anwendungsbindungen noch in Umgebungsverträgen, Status, Doctor, Nachweisen oder normalen Diagnosen.

Destruktive Operationen werden aus der Registrierung und dem geschützten Provider-Zustand autorisiert und schlagen bei unklarem Besitz fehl. Vor dem Löschen muss BaseHarbor nachweisen, dass Datenbank und Rolle exakt zur registrierten Kombination aus Anwendung, Umgebung und SQL-Instanz gehören.

## Offenlegung und Angriffsflächen

Loopback- und interne Netzwerke sind Verteidigung in der Tiefe, keine Authentifizierung. Das folgende Inventar dokumentiert die tatsächlichen Bind- und Besitzgrenzen aus dem aktuellen Stand der Quelle. Die anwendungsbezogene Autorisierung und Eingabevalidierung verbleiben bei der Anwendung.

| Fläche | Tatsächlicher Bind und Besitz | Quelle |
| --- | --- | --- |
| Verwaltete HTTP-Exposition | `public`-Routen binden `0.0.0.0` auf dem veröffentlichten Port, `internal`-Routen binden `127.0.0.1`; BaseHarbor besitzt die Bind-Wahl, die Angebotsautorisierung liegt bei Anwendung/Anbieter, Host-Firewall und Upstream-Schutz beim Betreiber | `internal/exposure/caddy.go`, `choosePublishedPort` |
| Core-API / Machine HTTP | Der Standard-Listener bindet `127.0.0.1:8443`; Klartext wird mit `426`, eine TLS-Anfrage ohne verifizierte Operator-Identität mit `401`, verweigerte Selektoren oder Operationen mit `403` abgewiesen | `internal/controlplaneruntime/server.go`, [Protected Machine HTTP v1](../spec/machine-http-v1.md) |
| Operator-Login / OIDC | Der Login-Callback bindet Loopback `127.0.0.1` auf einem ephemeren oder festen Port; Zugangsdaten geraten weder in URLs noch in Redirects; der verwaltete Issuer ist Keycloak mit einem nativen Loopback-HTTPS-Listener | `internal/operatorauth/login.go`, [Inventar des Dienstzugriffs](../spec/service-access-inventory.md) |
| MCP | Nur lokaler stdio-Server (`baha system mcp serve`); kein Netzwerk-Listener, keine generische Shell-, Docker-, Compose- oder Podman-Ausführung | [MCP-Referenz](../reference/mcp.md) |
| Console | Browser-Client aus einem separaten Repository, der den Core-TLS-Verwaltungs-Listener nutzt; er hat keinen eigenen öffentlichen Listener | Console-Main-Architektur |
| Connector | Der Connector startet ausgehende Sitzungen; der optionale Core-Listener erfordert TLS 1.3, Mutual TLS und eine aktive Core-SPIFFE-Identität, mit begrenzter Handshake-Gleichzeitigkeit und Kapazität pro Bereich | `internal/controlplaneruntime/connector_transport.go`, `internal/targetsession/pool.go` |
| Verwaltete Dienste | Datenbanken, Cache, Identität und Observability-Endpunkte binden Provider-Netzwerke plus Host-Loopback; Verwaltungs-UIs sind standardmäßig eingeschränkt und nicht öffentlich | [Inventar des Dienstzugriffs](../spec/service-access-inventory.md) |
| Runtime-Executor | Nur ein intern komponiertes Netzwerk ohne auf dem Host veröffentlichten Port, Mutual TLS, schreibgeschütztes Root-Dateisystem und entfernte Fähigkeiten | `internal/runtimeexecutor/compose.go` |
| Entwicklungsgateway | Bindet Loopback `127.0.0.1`; Direct-IP-Verwaltungs-Listener existieren nur mit expliziter Non-Loopback-IPv4-Konfiguration | `internal/devgateway/gateway.go`, `internal/devgateway/gateway_ip_access.go` |
| Anbieter/Administration | `baseharbor_admin` und Container-Admin-Zugangsdaten des Objektspeichers sind geschützter Anbieter-Zustand; Admin-UIs behalten eigene Zugriffsrichtlinien und erscheinen niemals als Anwendungsbindungen | Inventar des Dienstzugriffs und die oben genannte Grenze der gemeinsamen Datenbank |

## Bedrohungs-, Steuerungs- und Besitzer-Matrix

| Fläche | Bedrohung | Steuerung und Besitzer | Nachweis | Grenze |
| --- | --- | --- | --- | --- |
| Öffentliche Exposition | Unbefugte oder missbräuchliche Anfragen an veröffentlichte Routen | Verifizierte Operator- und selektorbezogene Autorisierung auf Verwaltungs-Routen (BaseHarbor); die Anwendungsautorisierung liegt bei der Anwendung; Host-Firewall und Upstream-Schutz beim Betreiber | Fokussierte Machine-HTTP-Tests für `426`, `401` und `403`; Expose-Bind-Verhalten in `internal/exposure/caddy_test.go` | Das Gateway ist kein WAF und beansprucht keinen volumetrischen Schutz |
| Core-API | Unauthentifizierte oder zu mächtige Zugriffe | Mutual TLS, verifizierte Operator-Identität und effektive Policy-Prüfungen (BaseHarbor) | Protected Machine HTTP v1-Vertrag und fokussierte Handler-Tests | Der Standard-Bind ist Loopback; Nicht-Loopback-Exposition ist eine Betreiberentscheidung mit Host-/Firewall-Verantwortung |
| Login / OIDC | Zugangsdaten-Phishing und Redirect-Diebstahl | Nur Loopback-Callback, keine Zugangsdaten in URLs oder Redirects, fremde Browser-Origin werden abgewiesen (BaseHarbor) | Fokussierte Source- und echte Browser-Prüfungen der Operator- und Terminal-Grenze | Die vollständige Integration bleibt nicht qualifiziert; Teilnachweise sind keine Freigabe |
| MCP / lokale CLI | Missbrauch durch lokale Agenten | Nur stdio lokaler Prozess, typisierte semantische Tools, Genehmigung für destruktive Operationen erforderlich (BaseHarbor) | Generiertes MCP-Registrierverzeichnis und Genehmigungslaufzeit-Tests | Lokale Prozessgrenze; es gibt keine Netzwerkfläche, die geschützt werden müsste |
| Connector | Gefälschte Knoten oder Man-in-the-Middle | TLS 1.3, Mutual TLS, SPIFFE-Core-Identität, Live-Trust-Prüfungen, begrenzte Handshake-Gleichzeitigkeit und Kapazität pro Bereich (BaseHarbor) | Fokussierte Ziel-Sitzungstests | Kapazitätsgrenzen sind Sitzungssteuerungen, kein volumetrischer DDoS-Schutz |
| Dienstzugriff | Anonymer Zugriff oder stille Degradierung | Natives TLS plus Zugangsdaten, wo Anbieter sie unterstützen; begründete TLS-Proxy nur für nachgewiesene Funktionen wie feste Endpunkte und Zugriffsschutz (Anbieter/BaseHarbor) | Inventar des Dienstzugriffs und fokussierte Anbieter-Tests | Loopback- und interne Netzwerke sind Verteidigung in der Tiefe, keine Authentifizierung; Proxy werden nicht ohne Ersatz entfernt |
| Anbieter/Administration | Versehentliche öffentliche Administration | Geschützter Anbieter-Zustand, registrierungs- bzw. zustandsgetriebene destruktive Operationen, keine Admin-Zugangsdaten in Bindungen, Status oder Diagnosen (BaseHarbor) | Die oben genannte Grenze der gemeinsamen Datenbank und fokussierte Shared-Provider-Tests | Anbieter-Admin-Zugriff darf niemals zu einem öffentlichen Listener werden |
| Uplink und Netzwerk | Volumetrischer DDoS | Upstream-Schutz durch Hoster, ISP, Scrubbing oder CDN gemäß Protokoll (Betreiber/Hoster) | Die unten dokumentierte Verantwortlichkeitsgrenze | BaseHarbor kann lokal gesättigte Upstream-Bandbreite nicht reparieren |

## Upstream-DDoS-Grenze

BaseHarbor erzwingt hostlokale Steuerungen: Bind-Wahlen, TLS/mTLS, verifizierte Identitäten, Timeouts und begrenzte Sitzungskapazität. Diese schützen keinen gesättigten Pfad zum Target.

- Großvolumetrischer DDoS muss vor dem eigenen Uplink des Targets abgeschottet werden (Hoster, ISP, Scrubbing oder CDN, je nach Protokoll). Das ist eine Betreiber-/Hoster-Verantwortung; ein externer Anbieter ist nicht vorgeschrieben.
- Caddy- und HAProxy-Gateways sind nicht automatisch ein WAF oder vollständiger DDoS-Schutz. Zusätzliche Komponenten oder Module erfordern konkreten Bedarf, verifizierte Wartbarkeit und klare Besitzverhältnisse.
- BaseHarbor behauptet niemals eine WAF- oder DDoS-Garantie. Es werden keine echten DDoS-, Produktions- oder externen Lasttests durchgeführt; wo Verifikation nötig ist, werden nur begrenzte, lokale, wegwerfbare negative Fälle verwendet.

## Geschützte HTTP- und Terminal-Sitzungen

Browser und Console verwenden einen fest gebundenen HTTPS-Endpunkt und den
verifizierten Operator. Credentials gehören weder in URLs noch in Redirects.
Ein fremder Browser-Origin wird vor der Operation abgewiesen. Auch in `dev`
bleibt ein angemeldeter Operator als eigener Actor erhalten; lokales CLI-Arbeiten
benötigt weiterhin keinen Pflicht-Login.

Der interaktive Container-Terminalpfad prüft Ressourcenbesitz und Umgebung,
bevor er den ausgewählten Runtime-Transport öffnet. Input und Resize verwenden
eine fortlaufende Sequenz; nach einem unklaren Schreibfehler darf Input nicht
automatisch wiederholt werden. Verbindungen enden spätestens nach fünf Minuten
oder beim früheren Token-Ablauf. Ein neuer Token verlängert keine bestehende
Terminal-Sitzung. Sofortiger Gruppenwiderruf ist damit noch nicht zugesichert.

Die vollständige v0.4.23-Integration wird noch qualifiziert. Fokussierte Source-
und echte Browser-Prüfungen belegen bereits Actor-Isolation, PTY-Input/Resize/Exit,
Log-Follow und physischen Verbindungsabbruch. Diese Teilnachweise sind keine
Freigabe des vollständigen Setup-/Application-/Rotationsablaufs. Die normative
[HTTP-Spezifikation](https://mcpdev80.github.io/baseharbor/spec/machine-http-v1/)
beschreibt Protokoll, Grenzen und sicheren nächsten Schritt.
