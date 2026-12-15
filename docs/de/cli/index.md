# Kommandozeile

`baha` ist die primäre menschliche Schnittstelle. Befehle sind nach Aufgabe geordnet und verwenden dieselbe Domänensemantik wie JSON, MCP und geschütztes HTTP.

Für den normalen Application-Ablauf: neue Anwendung mit `baha app setup new` oder bestehendes Repository mit `baha app setup init`, danach `baha app up`, `baha app status` und `baha app doctor`. `baha app down` stoppt im Repository die Application und außerhalb eines Repositorys die ausgewählte Control Plane.

## Bereiche

- [Core-Workflow](core.md)
- [Applications](applications.md)
- [Targets](targets.md)
- [Provider](providers.md)
- [Development und Workspaces](development.md)
- [Organisation und Policy](organization-policy.md)
- [Security und Trust](security-trust.md)
- [Automation und Agents](automation-agents.md)
- [Shell und Bedienung](shell-ux.md)
- [Globale Optionen](global-options.md)

Die [vollständige Befehlsreferenz (EN)](https://mcpdev80.github.io/baseharbor/cli/command-index/) dokumentiert die genaue aktuelle Oberfläche. Namen und Flags werden nicht übersetzt.


## Ergänzende Befehlsreferenz

Die folgenden unveränderten Beispiele und Bezeichner entsprechen der englischen Referenz.

```text
baha app setup new
baha app setup init
baha app up
baha app status
baha app doctor
baha app down
```
Die vollständige Installationslöschung zeigt die einzelnen App-Reset-Pläne im Gesamtplan. Zwei Bestätigungen und die separate Datenzustimmung gelten für genau diesen angezeigten Umfang. Vor jeder Ausführung wird der jeweilige Eigentümer erneut geprüft; geänderte Teilfolgen führen zu einem Fehler mit erhaltenem Retry-Zustand. Eine allgemeine Freigabe autorisiert keinen anderen App-Plan.
