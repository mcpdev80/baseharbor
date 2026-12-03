# CLI-Referenz

Die BaseHarbor CLI Referenz wird durch Befehlsverantwortung organisiert.

Verwenden Sie die kanonische[CLI documentation](../cli/index.md):

- [Core workflow](../cli/core.md)
- [Applications](../cli/applications.md)
- [Targets](../cli/targets.md)
- [Providers](../cli/providers.md)
- [Development](../cli/development.md)
- [Organization and policy](../cli/organization-policy.md)
- [Security and trust](../cli/security-trust.md)
- [Automation and agents](../cli/automation-agents.md)
- [Shell and UX](../cli/shell-ux.md)
- [Global options](../cli/global-options.md)

Befehlsspezifisch `--help` bleibt die maßgebliche Syntax, die durch die Implementierung erzeugt wird. Die Dokumentation erklärt Intent, Sicherheit, Kontextauflösung, Automatisierungsverhalten und gemeinsame Workflows rund um diese Syntax.

## Exit-Status-Vertrag von `baha app exec`

`baha app exec` gibt den Exit-Status des Workload-Befehls unverändert weiter,
auch `1` und `2`. `baha app shell` verwendet denselben geführten
Ausführungspfad und folgt demselben Vertrag.

| Exit-Status | Bedeutung |
| --- | --- |
| `0` | Erfolg |
| `1` | BaseHarbor-Laufzeitfehler oder Child-Exit `1` |
| `2` | BaseHarbor-Nutzungsfehler oder Child-Exit `2` |
| `130` / `143` | Child durch SIGINT / SIGTERM beendet |

Der numerische Status allein unterscheidet einen BaseHarbor-Aufruffehler nicht
von einem Child-Fehler, wenn sich ihre Codes überschneiden. BaseHarbor-Fehler
behalten Command-Kontext und Diagnose; Child-Fehler werden mit dem
Workload-Exit-Status präsentiert. Dieses Beispiel gibt `2` als Child-Status
zurück, statt ihn als BaseHarbor-Nutzungsfehler einzustufen (0428-322, Hunt
H-V45 F3):

```text
baha app exec COMPONENT --cmd "exit 2"
```
