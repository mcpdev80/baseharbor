# Unterstützte Operationen automatisieren

`baha app down` (auch `baha app down`) und `baseharbor.app.down` verwenden denselben aktuellen
Folgenplan. Prüfe betroffene Funktionen, Verbraucher und die Orte erhaltener
Owner-Dateien vor der Bestätigung. Unbekannte Folgen oder ein Ergebnis ohne
Alternative benötigen **Achtung** und zwei ausdrückliche Bestätigungen. MCP
übergibt `provider_change_consent` mit der angezeigten `plan_id`, `first` und
`second`; nichtinteraktive CLI-Aufrufe verwenden dasselbe begrenzte JSON-Objekt
über `BASEHARBOR_PROVIDER_CHANGE_CONSENT`. `--yes` ersetzt keine der beiden
Bestätigungen und erlaubt keine Datenlöschung. Stop erhält Intent, Bindings und
gemeinsame Provider für ein späteres `app up`. Das strukturierte
`provider_change_result` unterscheidet nachgewiesenen Runtime-/Recovery-Zustand
von weiterhin ungeprüften und teilweise ausgewiesenen Verbraucherfolgen.

`baha app setup destroy NAME --yes` und `baseharbor.app.setup.destroy` löschen exklusiv
app-eigene Daten und Zustand dauerhaft. Beide verlangen die aktuellen
Providerplan-Bestätigungen und eine separate Zustimmung zur Datenlöschung.
Gemeinsame oder unklar zugeordnete Daten bleiben erhalten und werden angezeigt.

`baha system agent describe -o json` und MCP `tools/list` zeigen tatsächliche IDs, Inputs, Sicherheit und Genehmigung. Dateireferenzen gelten auf dem Host, auf dem `baha system mcp serve` läuft. Bei unterstützten lokalen Workloads können CLI/stdio verifizierten lokalen Runtime-Zugriff ohne gesonderten OIDC-Login verwenden, auch in `test`/`prod`, wenn keine Operator-Policy oder Management-Nutzung OIDC verlangt. Remote-Zugriff, geschütztes HTTP, Tenant-Scope und ausdrücklich verwaltete Operationen behalten ihre Operator-Authentifizierung.

## Ändernde Operationen genehmigen

Jede MCP-Änderungsoperation mit Genehmigungspflicht folgt demselben expliziten Genehmigungslebenszyklus. Die generierte [MCP-Referenz](../reference/mcp.md) ist der maßgebliche Umfang: Ein Tool mit `Approval required: true` weist den Aufruf ab, solange die Anfrage nicht `approval=true` trägt.

1. **Anfrage.** Die Anfrage trägt ihre eigene Genehmigung; einen separaten Genehmigungsschritt vor dem Aufruf gibt es nicht. `baseharbor.app.pull` ohne `approval` wird abgewiesen, bevor überhaupt eine Quelle geprüft oder gezogen wird.
2. **Genehmigung.** Die Genehmigung gilt pro Aufruf. `approval=true` entscheidet über diese genaue Anfrage mit ihren angezeigten Folgen; BaseHarbor speichert keine Genehmigung, cachet keine Entscheidung und wiederholt nichts.
3. **Gültigkeit und Ablauf.** Eine Genehmigung gilt nur innerhalb ihrer eigenen Anfrage und läuft mit ihr ab: Eine spätere Anfrage erbt keine frühere Genehmigung, und es gibt kein Token, das ablaufen oder wiederverwendet werden könnte. Gebundene Bestätigungen behalten stattdessen ihre eigene Bindung: `provider_change_consent` ist an die angezeigte `plan_id` gebunden, ein geänderter Plan macht sie ungültig (`stale-impact-consent`); ein bestätigter Repository-Kandidat ist an seinen exakten Inhalts-Digest gebunden (`confirm_candidate`), geänderte Kandidaten-Bytes machen die Bestätigung ungültig.
4. **Durchsetzung.** Das Gate läuft serverseitig und fail-closed vor jeder Änderung: fehlendes oder falsches `approval` liefert den typisierten Fehler `approval_required` mit Remediation, und die Ausführung beginnt nicht. Ein Wiederholen ist eine neue Anfrage: Sie muss nach Review erneut `approval=true` tragen und wird sonst wieder abgewiesen.

## Intent erzeugen und lesen

```bash
baha --no-input app setup register orders --sql --json
baha --no-input app show orders --json
baha --no-input app list --json
```

Das erzeugt Intent, keine Container. MCP `baseharbor.app.setup.register` erhält typisierten `intent` ohne `ApplicationID`: BaseHarbor vergibt und speichert die Identität bei autorisierter Erstellung und liefert sie im Ergebnis. Client-seitig gesetzte IDs werden vor Änderungen abgewiesen. Discovery ist maßgeblich für die Property-Namen des Authoring-Schemas. Bestehender Intent wird nicht überschrieben.

Repository-Adoption verwendet `app init` beziehungsweise MCP `baseharbor.app.setup.init`. Deployment-Inputs werden explizit konfiguriert; fehlende oder mehrdeutige Werte erzeugen Fehler statt Prompts. Quick Init bewahrt eine vorhandene Contract-Identität; Änderungen der Source bedeuten keine automatische Übernahme neuer Capabilities.

## Secrets geschützt liefern

Die Eingabedatei außerhalb von Git vorbereiten und schützen:

```json
{
  "name": "baseharbor.app.setup.register",
  "arguments": {
    "intent": {
      "Version": 1,
      "Name": "orders",
      "Environment": "dev",
      "Services": {"SQL": true}
    }
  }
}
```

MCP `baseharbor.app.data.secrets.set` erhält `key` und `file`, keinen Klartextwert. Lesen erfolgt nach Autorisierung und Scope-Prüfung. Löschen benötigt ausdrückliches `approval`. Env-/Connection-Ergebnisse maskieren Credentials, auch unbekannte Provider-Felder.

## Trust und Lifecycle

`baseharbor.system.trust.status` und `baseharbor.system.trust.export` verwenden öffentliche CA-Daten. `baseharbor.system.trust.install` verändert den Ausführungshost und benötigt Genehmigung. Private Issuer-Schlüssel verlassen den Provider nicht.

Control-Plane-Up, Status, Doctor, Repair und Stop verwenden dieselben Core-Semantiken. Bootstrap-/Unseal-/Rotationspfade erhalten geschützte Recovery-Dateireferenzen statt Keys oder Tokens. Destruktion ist separat: aktiver Application-Besitz und der gesamte Scope werden geprüft, bevor eigene Ressourcen entfernt werden.

Für genaue MCP-Payloads, Workspace-Mapping und weitere Recipes: [kanonische Maschinenoperationen (EN)](https://mcpdev80.github.io/baseharbor/how-to/machine-operations/).


## Weitere technische Beispiele

```bash
git clone https://github.com/mcpdev80/baseharbor-demo.git
cd baseharbor-demo
git checkout b2b2a91cb8a78aa180abd8ca90f61b3b42cd5d63
baha app setup inspect .
baha --no-input app setup init --quick --json
baha app preflight --json
```

```bash
baha --no-input app source init \
  --source backend=https://github.com/acme/api.git \
  --component api=backend -o json
baha --no-input app source map backend "$HOME/src/api" -o json
baha --no-input app source list -o json
```

```bash
chmod 600 /secure/orders-api-token
baha --no-input app data secrets set API_TOKEN --file /secure/orders-api-token --json
baha --no-input app data secrets list --json
```

```bash
baha --no-input system trust status --json
baha --no-input system trust export --output /tmp/baseharbor-public-ca.pem --json
baha --no-input system trust install --yes --json
```

```go
report := provider.RunFull(ctx, target)
if err := provider.WriteJSON(os.Stdout, report); err != nil {
    os.Exit(2)
}
os.Exit(provider.ExitCode(report))
```


Technische Kennungen: `test`, `prod`, `baseharbor.app.show`, `{"name":"orders"}`, `baha app setup init orders --sql --json`, `repository`, `baseharbor.app.setup.configure`, `hostname`, `tls_mode`, `certificate_directory`, `demo-app`, `exposure.http`, `baha app setup init`, `baseharbor.yaml`, `baseharbor.app.source.init`, `sources`, `components`, `baseharbor.app.source.map`, `path`, `{"key":"API_TOKEN","file":"/secure/orders-api-token"}`, `baseharbor.app.data.secrets.delete`, `{"key":"API_TOKEN","approval":true}`, `baseharbor.app.data.secrets.tls-set`, `certificate_file`, `private_key_file`, `baseharbor.app.data.env`, `baseharbor.app.data.services`, `approval=true`, `baseharbor.platform.local.up`, `postgres_port`, `openbao_port`, `recovery_file`, `baseharbor.platform.local.status`, `baseharbor.platform.local.doctor`, `baseharbor.platform.local.repair`, `baseharbor.platform.local.down`, `baseharbor.platform.secrets.bootstrap`, `baseharbor.platform.secrets.unseal`, `baseharbor.platform.secrets.rotate`, `baseharbor.platform.secrets.status`, `baseharbor.platform.local.destroy`, `baseharbor.platform.destroy`.
