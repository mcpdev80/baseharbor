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

## Process exit codes

Der Prozessstatus von `baha` ist ein öffentlicher Vertrag, der gegen `internal/cli` und diese Dokumentation geprüft wird.

| Code | Bedeutung | Herkunft |
| --- | --- | --- |
| `0` | Erfolg | `ExitCode(nil)` (`internal/cli/cli.go:116-119`) |
| `1` | Laufzeitfehler; ein Kind kann auch `1` zurückgeben | Fallback (`internal/cli/cli.go:128`) |
| `2` | Nutzungsfehler; ein Kind kann auch `2` zurückgeben | `*UsageError` (`internal/cli/cli.go:120-123`) |
| `130` | Unterbrochen (`SIGINT`) oder normale Abbruchantwort nach dem ersten Signal | Abbruch: `internal/cli/cli.go:149-164`; main: `cmd/baha/main.go:61-63`; Signalhandler: `cmd/baha/main.go:85-107` |
| `143` | `SIGTERM`-Eskalation | Signalzuordnung: `internal/cli/cli.go:140-154`; Karenzzeit und zweites Signal: `cmd/baha/main.go:85-107` |

Das erste `SIGINT` oder `SIGTERM` bricht den Befehl über den Context ab. Gibt der Befehl daraufhin `context.Canceled` zurück, ordnet `main` das Ergebnis dem Code `130` zu; ein erstes `SIGTERM` endet daher normalerweise mit `130`. `143` gilt für eine `SIGTERM`-Eskalation: wenn der Befehl nach zwei Sekunden noch läuft oder vorher ein zweites `SIGTERM` eintrifft. Ein zweites `SIGINT` verwendet seine eigene Zuordnung `130`. `WithExitCode` gibt Kind-Status `1-255` unverändert weiter; Werte außerhalb dieses Bereichs werden abgelehnt und auf `1` abgebildet (`internal/cli/cli.go:104-128`). Nutzungs- und Laufzeitfehler verwenden `ExitCode` (`cmd/baha/main.go:61-70`). Kind-Status und BaseHarbor-Code können sich überschneiden; Diagnose und Ausgabe unterscheiden sie. Siehe [Fehlerklassen](errors.md).

### `baha app exec` und `baha app shell`

`baha app exec` gibt den Workload-Status unverändert weiter, auch `1` und `2`; `baha app shell` verwendet denselben Pfad. Ein Child-Exit `2` bleibt durch Ausgabe und Diagnose von einem CLI-Nutzungsfehler unterscheidbar (0428-322):

```text
baha app exec COMPONENT --cmd "exit 2"
```
