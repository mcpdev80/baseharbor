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

## `baha app exec` — Vertragswerk zur Durchreichung des Exit-Status

`baha app exec` führt einen Befehl in einem Workload-Dienst aus und reicht den
Exit-Status des Kindes unverändert durch. Weil ein Kind den Reservierungscode
BaseHarbors ausdrücklich annehmen kann, reicht der Prozess-Status allein nicht
mehr aus, um eine Fehlerklasse zu beweisen:

- `0` — Erfolg.
- `1` — Laufzeitfehler oder ein Kind, das `1` beendet hat.
- `2` — Nutzungsfehler oder ein Kind, das `2` beendet hat.
- `130` / `143` — SIGINT / SIGTERM des Kindes.

Ein BaseHarbor-Aufruffehler (fehlende Komponente, ungültige Argumente,
Authorisierungsverweigerung) bleibt an seinem Befehlskontext und seinen
Diagnosen erkennbar und nicht an dem Exit-Code des Kindes. Der Kindes-Status
wird als präsentiierter Laufzeitfehler, nicht als Nutzungsfehler verpackt,
sodass ein Kind, das `1` oder `2` beendet, nicht als BaseHarbor-Nutzungsfehler
berichtet wird. `baha app shell` läuft über denselben geführten Ausführungspfad
und folgt diesem Vertrag ebenfalls.
