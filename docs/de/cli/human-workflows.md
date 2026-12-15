# Menschliche CLI — v0.4.24

Die CLI ist **auf Aufgaben ausgerichtet**. Entwickler arbeiten überwiegend im aktuellen Application-Repository. Für Operatoren bleiben die expliziten Bereiche `app`, `target`, `provider`, `stack`, `config` und `mcp` erhalten. Der vollständige Entwicklerablauf steht unter [Lokal, remote und gemeinsam entwickeln](../how-to/local-remote-team-workflow.md).

## Häufige Aufgaben

| Ziel | Befehl |
| --- | --- |
| Neue Application oder anderes Objekt erstellen | `baha app setup new` |
| Application ohne Dialog generieren | `baha app setup new NAME --stack go` |
| Repository einrichten / übernehmen | `baha app setup init` |
| Application und benötigten Core starten | `baha app up` |
| Application stoppen, persistente Daten erhalten | `baha app down` |
| Zustand anzeigen | `baha app status` |
| Contract und erkannte Ressourcen prüfen | `baha app setup inspect` |
| Geplante Änderungen ansehen | `baha app plan` |
| Fehler diagnostizieren | `baha app doctor` |
| Verwaltete Applications auflisten | `baha app list` |
| Sichern / wiederherstellen | `baha app data backup` / `baha app data restore` |
| Application-eigene Laufzeit entfernen | `baha app setup destroy NAME --yes` |

`baha platform destroy` entfernt die gesamte BaseHarbor-Installation über alle konfigurierten Targets; `baha app setup destroy NAME` entfernt nur eine einzelne App. Der konkrete Plan sowie die Folgen- und Datenlöschungs-Bestätigungen werden angezeigt. `baha app down` löscht keine persistenten Application-Daten.

`baha --help` und `baha BEFEHL --help` zeigen zuerst typische Entwickleraufgaben; Spezialbefehle bleiben auffindbar.

## Targets anlegen

`baha target new` führt durch Name, Docker-/Podman-Runtime, Scope und Default-Auswahl. Der Dialog bietet `back` und `cancel` sowie eine abschließende Bestätigung. Für CI oder Remote-Targets dient `baha target new` mit explizitem Access-Provider und Referenz.

## Updates

`baha system update --check` prüft veröffentlichte BaseHarbor-Releases und vergleicht die installierten eigenen Core-Provider mit dem ausgewählten unveränderlichen Release-Katalog. JSON zeigt `core_plan` und gegebenenfalls `core_inspection_error`; unbekannte Inventare gelten nicht als unterstützt.

`baha system update --yes` aktualisiert BaseHarbor selbst und gleicht nur zugelassene Core-Provider-Änderungen nach geprüften Backup-, Ownership- und Recovery-Voraussetzungen ab. PostgreSQL-Major-Wechsel und nicht unterstützte HA-Transitions bleiben ausgeschlossen.

Für Source-/Git-Updates der Application dient `baha app update`. Das ist eine andere Operation als ein BaseHarbor-/Core-Update. Die [Core-Provider-Update-Spezifikation](../spec/core-provider-update-v1.md) beschreibt die genauen Zulassungs- und Recovery-Grenzen.

## Automation und Maschinenclients

Menschenlesbare Terminalausgaben sind keine stabile API. Verwende `-o json`, sofern unterstützt, oder die typisierten MCP-/HTTP-Operationen. Die [CLI/Machine-Coverage-Übersicht (EN)](https://mcpdev80.github.io/baseharbor/reference/cli-machine-coverage/) dokumentiert Semantik und Ausnahmen.


## Ergänzende Befehlsreferenz

Die folgenden unveränderten Beispiele und Bezeichner entsprechen der englischen Referenz.



Technische Bezeichner: `baha COMMAND --help`.
