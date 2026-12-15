# Organisation und Policy

Organisationskonfiguration liefert Unternehmens-Defaults, ohne Application Intent umzuschreiben. Sie kann Targets, Stack Profiles, Provider, BYO-Dienste, Trust-Material und Policy-Referenzen bereitstellen. Git-/OCI-Quellen werden auf unveränderliche Identitäten aufgelöst.

## Konfiguration prüfen

Für ein vom Plattformteam bereitgestelltes gültiges Organisationsartefakt:

```text
baha app policy check
baha app policy explain
```

Das Verzeichnis enthält eine Organisationskonfiguration, keinen Application-Vertrag.

Im Application-Repository die Zielumgebung prüfen:

```bash
baha platform organization set --source local \
  --location "$HOME/company/baseharbor-config" --environment dev
baha platform organization show --environment dev -o json
baha platform organization check
```

`check` bewertet den aufgelösten Kontext; `explain` zeigt die maßgebliche Regel. Fehlende Provider oder abgelehnte Anforderungen müssen vor Apply korrigiert werden. Überschreibbare Defaults ersetzen keine verbindliche Policy.

Weiter: [Konzept](../explanation/organization-configuration.md), [exakte Befehle (EN)](https://mcpdev80.github.io/baseharbor/cli/organization-policy/).


## Ergänzende Befehlsreferenz

Die folgenden unveränderten Beispiele und Bezeichner entsprechen der englischen Referenz.

```bash
baha app policy check -e test
baha app policy explain -e test
```



Technische Bezeichner: `baha config ...`, `baseharbor.yaml`.
