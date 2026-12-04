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

Der `baha`-Prozess beendet sich mit einem einzelnen ganzzahligen Status, der das Ergebnis für Shells, Pipelines und Automatisierung codiert. Die Menge der Exit-Codes ist ein stabiler Public-Contract: die dokumentierte Menge und das Verhalten in `internal/cli/cli.go` (`ExitCode`) und `cmd/baha/main.go` sind zusammengesperrt und durch einen Go-Contract-Test sowie eine Documentation-Audit-Zeile verifiziert.

| Code | Bedeutung | Herkunft |
| --- | --- | --- |
| `0` | Erfolg | `ExitCode(nil)` gibt `0` zurück (`internal/cli/cli.go:116-119`) |
| `1` | Laufzeitfehler oder Kind-Exit `1` von `baha app exec` | Unklassifizierter Befehlsfehler läuft auf `1` aus (`internal/cli/cli.go:128`); der Kind-Status von app exec wird durchgereicht |
| `2` | Nutzungsfehler oder Kind-Exit `2` von `baha app exec` | `*UsageError` wird `2` zugeordnet (`internal/cli/cli.go:120-123`); der Kind-Status von app exec wird durchgereicht |
| `130` | Unterbrochen (`SIGINT`) oder Kind-Status `130` von `baha app exec` | `context.Canceled` wird zu 130 (`internal/cli/cli.go:167-172`); main behandelt den Abbruch unter `cmd/baha/main.go:61-63` und registriert/weiterleitet das Signal unter `cmd/baha/main.go:85-107`; der Kind-Status von app exec wird durchgereicht |
| `143` | Beendet (`SIGTERM`) oder Kind-Status `143` von `baha app exec` | `syscall.SIGTERM` wird zu 143 (`internal/cli/cli.go:140-154`); main registriert und verarbeitet es unter `cmd/baha/main.go:85-107`; der Kind-Status von app exec wird durchgereicht |

Child-Status-Passthrough: `baha app exec` gibt den Status eines Child-Prozesses unverändert weiter. `internal/cli.WithExitCode` trägt einen expliziten OS-Status im Bereich `1-255` durch den Befehlsbaum als `*ExitCodeError`, und `ExitCode` gibt diesen Status zurück (`internal/cli/cli.go:102-127`). Statuses außerhalb `1-255` (inklusive `0` und `>255`) werden von `WithExitCode` abgelehnt und fallen auf den Laufzeitfehler-Code `1` zurück.

Wenn sich ein Kind-Status mit einem BaseHarbor-Status überschneidet, unterscheidet der numerische Code allein nicht die Quelle; Command-Kontext und Diagnose tun es.

Wie der Code gewählt wird: `main` führt den Befehlsbaum aus und ruft beim Fehler `cli.ResolveProcessExitCode(err)` auf (`cmd/baha/main.go:61-70`). Ein `context.Canceled` aus einer Unterbrechung wird `130` (dies umgeht `cli.ExitCode`, das einen reinen `context.Canceled` auf den Laufzeitfehler-Code `1` bildet); ein `*UsageError` wird `2`; ein mit `WithExitCode` markierter Fehler wird sein getragener Status; alles andere läuft über `cli.ExitCode(err)` auf `1` zurück. Die zwei Signale, die der laufende Handler registriert (`os.Interrupt`, `syscall.SIGTERM`), löst `cli.ResolveSignalExitCode` zu `130`/`143` auf (`cmd/baha/main.go:85-107`); der Helper delegiert an `cli.SignalExitCode`. Kind-Exits mit diesen Zahlen sind durchgereichte Statuswerte, keine Signalzuordnungen. Siehe die [outcome classes](errors.md), wie das semantische Ergebnis auf diese Codes abbildet.

### `baha app exec` und `baha app shell`

`baha app exec` gibt den Exit-Status des Workload-Befehls unverändert weiter, auch `1` und `2`. `baha app shell` verwendet denselben geführten Ausführungspfad und folgt demselben Vertrag. Der numerische Status allein unterscheidet einen BaseHarbor-Aufruffehler nicht von einem Child-Fehler, wenn sich ihre Codes überschneiden. BaseHarbor-Aufruffehler behalten Command-Kontext und Diagnose; Child-Fehler werden mit dem Workload-Exit-Status präsentiert. Dieses Beispiel gibt `2` als Child-Status zurück, statt ihn als BaseHarbor-Nutzungsfehler einzustufen (0428-322, Hunt H-V45 F3):

```text
baha app exec COMPONENT --cmd "exit 2"
```
