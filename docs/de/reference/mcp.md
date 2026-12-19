# MCP-Referenz

BaseHarbor bietet Coding-Agenten eine bewusst begrenzte MCP-Schnittstelle.

Den lokalen MCP-Server starten:

```bash
baha system mcp serve
```

Die verfügbaren Maschinenoperationen ermitteln:

```bash
baha system agent describe -o json
```

## Semantische Tools

Für `baseharbor.app.setup.register` und `baseharbor.app.setup.init` enthält `intent` die Felder
`Version`, `Name`, `Environment` und die Anforderungen der Anwendung. Lass
`ApplicationID` weg: BaseHarbor vergibt und speichert die ID bei autorisierter
Erstellung und gibt sie im Ergebnis zurück. `tools/list` liefert das vollständige
generierte Eingabeschema. Adoption überschreibt kein vorhandenes Repository-Intent.

Die aktuelle vollständige Registry wird durch Quelltests mit der tatsächlichen MCP-Discovery abgeglichen. Die folgende Tabelle stammt aus typisierten Operationsmetadaten; manuell gepflegte unvollständige Tool-Listen sind nicht verbindlich.

<!-- BEGIN GENERATED MCP REGISTRY -->

| Tool | Safety | Policy required | Approval required |
| --- | --- | --- | --- |
| `baseharbor.platform.destroy` | `destructive` | false | true |
| `baseharbor.system.release.check` | `read_only` | false | false |
| `baseharbor.platform.local.status` | `read_only` | false | false |
| `baseharbor.platform.local.doctor` | `read_only` | false | false |
| `baseharbor.platform.local.up` | `mutating` | false | false |
| `baseharbor.platform.local.down` | `mutating` | false | false |
| `baseharbor.platform.local.repair` | `mutating` | false | false |
| `baseharbor.platform.local.destroy` | `destructive` | false | true |
| `baseharbor.platform.secrets.status` | `read_only` | false | false |
| `baseharbor.platform.secrets.bootstrap` | `mutating` | false | false |
| `baseharbor.platform.secrets.unseal` | `mutating` | false | false |
| `baseharbor.platform.secrets.rotate` | `mutating` | false | false |
| `baseharbor.system.domain` | `mutating` | false | false |
| `baseharbor.system.credentials` | `mutating` | false | false |
| `baseharbor.app.data.env` | `read_only` | false | false |
| `baseharbor.env.destroy` | `destructive` | false | true |
| `baseharbor.app.data.services` | `read_only` | false | false |
| `baseharbor.app.connection.list` | `read_only` | false | false |
| `baseharbor.app.connection.add` | `mutating` | false | false |
| `baseharbor.app.connection.remove` | `mutating` | false | false |
| `baseharbor.access.whoami` | `read_only` | false | false |
| `baseharbor.platform.provider.author.init` | `mutating` | false | false |
| `baseharbor.platform.provider.author.test` | `read_only` | false | false |
| `baseharbor.app.source.list` | `read_only` | false | false |
| `baseharbor.app.versions` | `read_only` | false | false |
| `baseharbor.app.show` | `read_only` | false | false |
| `baseharbor.app.setup.register` | `mutating` | false | false |
| `baseharbor.app.setup.init` | `mutating` | false | false |
| `baseharbor.app.setup.configure` | `mutating` | false | false |
| `baseharbor.app.data.secrets.identity.rotate` | `mutating` | false | true |
| `baseharbor.app.data.secrets.identity.revoke` | `destructive` | false | true |
| `baseharbor.app.data.tls.update` | `mutating` | false | false |
| `baseharbor.system.trust.status` | `read_only` | false | false |
| `baseharbor.system.trust.export` | `mutating` | false | false |
| `baseharbor.system.trust.install` | `mutating` | false | true |
| `baseharbor.system.trust.uninstall` | `mutating` | false | true |
| `baseharbor.app.down` | `mutating` | false | true |
| `baseharbor.app.preflight` | `read_only` | false | false |
| `baseharbor.app.perses.status` | `read_only` | false | false |
| `baseharbor.app.perses.enable` | `mutating` | false | true |
| `baseharbor.app.perses.disable` | `mutating` | false | true |
| `baseharbor.app.perses.remove` | `destructive` | false | true |
| `baseharbor.app.data.secrets.list` | `read_only` | false | false |
| `baseharbor.app.data.secrets.set` | `mutating` | false | false |
| `baseharbor.app.data.secrets.delete` | `destructive` | false | true |
| `baseharbor.app.data.secrets.tls-set` | `mutating` | false | false |
| `baseharbor.platform.node.add` | `mutating` | false | false |
| `baseharbor.platform.node.connect` | `mutating` | false | true |
| `baseharbor.platform.node.list` | `read_only` | false | false |
| `baseharbor.platform.node.status` | `read_only` | false | false |
| `baseharbor.platform.node.disconnect` | `destructive` | false | true |
| `baseharbor.target.new` | `mutating` | false | false |
| `baseharbor.target.remove` | `mutating` | false | true |
| `baseharbor.platform.stack.list` | `read_only` | false | false |
| `baseharbor.platform.stack.show` | `read_only` | false | false |
| `baseharbor.platform.stack.new` | `mutating` | false | false |
| `baseharbor.app.source.init` | `mutating` | false | false |
| `baseharbor.app.source.map` | `mutating` | false | false |
| `baseharbor.target.current` | `read_only` | false | false |
| `baseharbor.target.list` | `read_only` | false | false |
| `baseharbor.platform.runtime.capabilities` | `read_only` | true | false |
| `baseharbor.platform.runtime.list` | `read_only` | true | false |
| `baseharbor.platform.runtime.inspect` | `read_only` | true | false |
| `baseharbor.platform.runtime.metrics` | `read_only` | true | false |
| `baseharbor.platform.runtime.start` | `mutating` | true | true |
| `baseharbor.platform.runtime.stop` | `mutating` | true | true |
| `baseharbor.platform.runtime.restart` | `mutating` | true | true |
| `baseharbor.app.list` | `read_only` | false | false |
| `baseharbor.app.setup.prune` | `destructive` | false | true |
| `baseharbor.app.setup.inspect` | `read_only` | false | false |
| `baseharbor.app.source.inventory` | `read_only` | false | false |
| `baseharbor.app.source.resolve` | `read_only` | false | false |
| `baseharbor.app.source.status` | `read_only` | false | false |
| `baseharbor.app.source.update` | `mutating` | false | false |
| `baseharbor.app.pull` | `mutating` | true | true |
| `baseharbor.app.setup.edit` | `mutating` | true | true |
| `baseharbor.app.footprint.show` | `read_only` | false | false |
| `baseharbor.app.setup.new` | `mutating` | false | false |
| `baseharbor.app.plan` | `read_only` | false | false |
| `baseharbor.app.up` | `mutating` | true | false |
| `baseharbor.app.status` | `read_only` | false | false |
| `baseharbor.app.doctor` | `read_only` | false | false |
| `baseharbor.app.observe` | `read_only` | false | false |
| `baseharbor.app.evidence` | `read_only` | false | false |
| `baseharbor.app.update` | `mutating` | true | false |
| `baseharbor.app.repair` | `mutating` | true | false |
| `baseharbor.app.data.backup` | `mutating` | false | false |
| `baseharbor.app.data.restore` | `mutating` | true | false |
| `baseharbor.app.setup.destroy` | `destructive` | true | true |
| `baseharbor.app.policy.check` | `read_only` | true | false |
| `baseharbor.platform.provider.list` | `read_only` | false | false |
| `baseharbor.platform.provider.show` | `read_only` | false | false |
| `baseharbor.platform.provider.verify` | `read_only` | false | false |
| `baseharbor.platform.provider.add` | `mutating` | true | false |
| `baseharbor.platform.provider.remove` | `destructive` | true | true |
| `baseharbor.platform.organization.inspect` | `read_only` | false | false |
| `baseharbor.platform.organization.check` | `read_only` | false | false |
| `baseharbor.platform.organization.set` | `mutating` | true | false |
| `baseharbor.platform.organization.update` | `mutating` | true | true |
| `baseharbor.app.policy.explain` | `read_only` | false | false |

<!-- END GENERATED MCP REGISTRY -->

`baseharbor.target.current` liefert das wirksame Target und den aus dem Repository aufgelösten Application-/Environment-Kontext. Ein optionaler Target-Selektor ist zulässig; die Semantik entspricht `baha target -o json`.

Diese Tools führen BaseHarbor-Lifecycle-Operationen aus und sind keine Wrapper um CLI-Befehle.

`baseharbor.app.up` bedeutet semantische Konvergenz statt einer vollständigen Abbildung aller menschenlesbaren CLI-Aliase.

`baseharbor.app.evidence` ist lesend und liefert dasselbe deterministische Evidence-Bundle wie `baha app evidence -o json`, einschließlich Recovery-Beiträgen und begrenzter Audit-Historie.

`baseharbor.app.setup.destroy` ist destruktiv und verlangt eine ausdrückliche Zustimmung.

Backup und Restore akzeptieren einen lokalen Passwortdateipfad, der nur dem Eigentümer zugänglich ist. Klartextpasswörter werden nicht als MCP-Argumente entgegengenommen.

## Operator-Autorisierung

MCP definiert kein eigenes RBAC-Modell. Jedes mutierende oder destruktive Tool durchläuft vor Änderungen dieselbe BaseHarbor-Machine-Operator-Autorisierungsgrenze.

- Entwicklung verwendet ausdrücklich `trusted-local` als Akteurssemantik.
- Verwaltete Umgebungen verlangen eine gültige konfigurierte, authentifizierte Operator-Identität und lehnen fehlende oder ungültige Identitäten ab.
- Die Autorisierungsentscheidung erhält Maschinen-Sicherheitsmetadaten: `read_only`, `mutating`, `destructive`, Policy- und Freigabeanforderungen.
- Autorisierungs- und Audit-Metadaten enthalten niemals Bearer-/Refresh-Tokens, private Schlüssel oder vergleichbares Credential-Material.

## Regeln

- MCP verwendet denselben semantischen Lifecycle wie CLI/JSON.
- Dieses Release bietet MCP lokal über stdio.
- MCP bietet keine generische Shell.
- MCP erlaubt keine uneingeschränkte Docker-, Compose-, Podman- oder provider-native Ausführung.
- Operationen deklarieren lesende, mutierende oder destruktive Sicherheitssemantik.
- Autorisierung, Policy, Eigentümerschaft, Preflight, Reconciliation, Verifikation und geschützte Bindings bleiben verbindlich.
- Maschinenoperationen fragen nicht interaktiv nach Eingaben; ungelöste Entscheidungen erzeugen typisierte handlungsfähige Ergebnisse.
- Ausgaben sind secret-sicher.
- Runtime-spezifische Realisierungsdetails werden nicht zu MCP-Semantik.

Die maßgebliche Operations- und Sicherheitsdefinition ist der versionierte Machine Contract aus `baha system agent describe -o json` und der typisierten Maschinen-Registry.

## Client-Berechtigungen

Ein sicherer Standard erlaubt Inspektion und Planung, während jedes mutierende Lifecycle-Tool eine ausdrückliche Client-Freigabe verlangt.

Manche Clients wandeln den Servernamen `baha` und MCP-Toolpunkte in durch Unterstriche getrennte Berechtigungsschlüssel um. Beispiel:

```json
{
  "permission": {
    "baha_*": "ask",
    "baha_baseharbor_target_current": "allow",
    "baha_baseharbor_app_status": "allow",
    "baha_baseharbor_app_source_resolve": "allow",
    "baha_baseharbor_app_source_status": "allow",
    "baha_baseharbor_app_setup_inspect": "allow",
    "baha_baseharbor_app_plan": "allow",
    "baha_baseharbor_app_doctor": "allow",
    "baha_baseharbor_app_observe": "allow",
    "baha_baseharbor_app_evidence": "allow",
    "baha_baseharbor_app_policy_check": "allow",
    "baha_baseharbor_app_policy_explain": "allow"
  }
}
```

Die genaue Schreibweise ist clientspezifisch. Die Sicherheitsregel ist verbindlich: Lesen, Planen und Verifizieren können automatisch erlaubt sein. `baseharbor.app.up`, `baseharbor.app.update`, `baseharbor.app.source.update`, `baseharbor.app.repair`, `baseharbor.app.data.backup`, `baseharbor.app.data.restore` und `baseharbor.app.setup.destroy` bleiben freigabepflichtig.

`baseharbor.app.setup.inspect` ist lesend, kann aber Repository-Pfade oder Git-URLs untersuchen. Umgebungen mit strengen Informationsgrenzen können deshalb `ask` verlangen, auch wenn kein Zustand verändert wird.

Für `baseharbor.app.setup.destroy` ist zusätzlich die ausdrückliche destruktive BaseHarbor-Freigabe erforderlich. Eine Client-Berechtigung allein reicht nicht aus.

## Lifecycle-Timeouts

Mutierende Lifecycle-Operationen können länger als eine typische MCP-Anfrage dauern, insbesondere beim Laden oder Bauen von Images, bei Provider-Readiness und bei Backup/Restore.

Ein sehr kurzer Client-Timeout von 30 Sekunden ist ungeeignet. Für echte Application-Arbeit mindestens 180 Sekunden verwenden; als allgemeiner Ausgangspunkt sind 300 Sekunden empfohlen.

Beispiel:

```json
{
  "mcp": {
    "baha": {
      "timeout": 300000
    }
  }
}
```

Seit v0.4.15.1 läuft eine bereits akzeptierte mutierende Konvergenz unabhängig vom Abbruch der Client-Anfrage weiter, um halbfertige Mutationen durch Client-Timeouts zu verhindern. BaseHarbor begrenzt sie weiterhin auf eine eigene Lifecycle-Deadline von 30 Minuten. Ein längerer Client-Timeout bleibt sinnvoll, damit der Aufrufer das verifizierte Ergebnis statt einer späteren Statusabfrage erhält.

Sicherheitsmodell:

```text
understand / plan / verify
        ↓
mutation requires approval
        ↓
destruction requires explicit BaseHarbor approval too
```

## Development- und Workspace-Tools

`baseharbor.app.setup.new` ist die semantische Greenfield-Erzeugung. Sie verwendet denselben Application Contract, Stack Profile, Development Plan und dasselbe Adaptermodell wie die CLI, ohne eine generische Shell anzubieten.

Die Ausgabe enthält `validation_scope: repository_capability_evidence` und `build_verified: false`. Ein erfolgreich inspiziertes Repository beweist weder den Build noch die Runtime-Bereitschaft.

`baseharbor.app.source.resolve` löst lesend die kanonischen Component-/Source-Identitäten anhand der lokalen XDG-Workspace-Zuordnung auf.

`baseharbor.app.source.status` zeigt denselben Git-Zustand je Repository wie die CLI. Optionales Fetch aktualisiert nur die Remote-Tracking-Daten; es verändert keine ausgecheckten Commits.

`baseharbor.app.source.update` verwendet dieselbe abgesicherte native Git-Logik wie `baha app source update`: Nur saubere, nicht divergierte Branches mit konfiguriertem Upstream dürfen Fast-Forward ausführen. MCP umgeht weder Dirty-, Diverged-, Detached- noch Missing-Upstream-Sperren. `check=true` prüft nur den geplanten Ablauf.

## CLI-Abdeckung

Die [CLI-/Maschinen-Matrix](cli-machine-coverage.md) erfasst sämtliche unterstützten sichtbaren Befehle. Unklassifizierte neue Befehle führen zum Fehler im generierten Inventory-Test. Host-, Interaktiv- und Transportausnahmen werden mit Begründung und sicheren Alternativen erfasst. `baseharbor.app.source.init` und `baseharbor.app.source.map` akzeptieren typisierte Eingaben und nutzen dieselben Operationen wie die nicht interaktiven CLI-/JSON-Pfade.

## Typisierte Operationsbeispiele

Die [Rezepte für Maschinenoperationen](../how-to/machine-operations.md) beschreiben Application-Erzeugung, Workspace-Mapping, geschützte Secrets, Trust-Freigaben und Provider-Conformance. Verbindliche Eingaben und erforderliche Felder stammen aus dem tatsächlichen MCP-`tools/list`-Schema. CLI-JSON und MCP verwenden gemeinsame Operationen; rohe Zugangsdaten und beliebige Runtime-Kommandos bleiben ausgeschlossen.

## Explizite Verfügbarkeit der Control Plane

`baseharbor.platform.local.up` richtet den verpflichtenden SQL-/Secrets-/Identity-Core ohne Application-Repository ein. `machine_role` wählt mit `development` oder `deployment` passende Vorgaben; `ha` ist ein Boolean mit Standard `false`. Weitere Eingaben sind Target, Ports und ein geschützter Recovery-Dateipfad. Der Lifecycle wählt bei neuen Targets die Standardtopologie und verweigert unvereinbare HA-Wünsche, wenn bereits ein Single-Server-Zustand besteht. `baseharbor.platform.local.status` meldet tatsächliche Mitglieder und Verfügbarkeit; Einzelserverbetrieb verspricht keinen Failover.

```json
{"name":"baseharbor.platform.local.up","arguments":{"target":"local","ha":false}}
```

## Node- und Trust-Werkzeuge

Die typisierten Node-Operationen `baseharbor.platform.node.add`, `baseharbor.platform.node.connect`, `baseharbor.platform.node.list`, `baseharbor.platform.node.status` und `baseharbor.platform.node.disconnect` bilden denselben sicheren Enrollment- und Lifecycle-Vertrag wie die CLI ab. Enrollment-Geheimnisse werden nicht als MCP-Ergebnis zurückgegeben; `baseharbor.platform.node.add` liefert ausschließlich den Pfad zur owner-only Enrollment-Datei. `baseharbor.platform.node.connect` und `baseharbor.platform.node.disconnect` benötigen ausdrückliche Freigabe.

`baseharbor.system.trust.uninstall` entfernt ausschließlich von BaseHarbor verwaltetes Host-Trust-Material und bewahrt fremde Zertifikate auf.
