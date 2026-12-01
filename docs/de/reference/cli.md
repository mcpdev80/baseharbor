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

## App-Exec-Exit-Code-Vertrag

Der `baha app exec`-Exit-Code wird der Exit-Code des Kindes unverändert weitergegeben,
auch die reservierten Nutzungs-Codes `1` und `2`:

```text
baha app exec COMPONENT --cmd "exit 2"
```

Ein Kind can legal mit `1` (Laufzeitfehler) oder `2` (Nutzungsfehler) beenden, daher
ist der Prozess-Exit-Code allein kein Beweis für eine BaseHarbor-Fehlerklasse.
BaseHarbor-Aufruffehler lassen sich stattdessen an Hand seiner Diagnosen und
Kommandokontexte unterscheiden, nicht an einem eigenen Exit-Code. Der Fehler wird als
präsensor Laufzeitfehler und nicht als Nutzungsfehler encodiert, damit ein
abgelehntes Kindskommando nie als BaseHarbor-Nutzungsfehler durchgeht. Dies ist die
0428-322-Entscheidung (Hunt H-V45 F3); die BaseHarbor-Aufruffehler bleiben an Hand
ihrer Kommandokontexte und Diagnosen beschrieben.
