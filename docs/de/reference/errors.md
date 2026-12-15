# Fehler und Ergebnisse

BaseHarbor verwendet typisierte Ergebnisse, damit Menschen und Agenten Fehlerursachen eindeutig unterscheiden können.

Das semantische Ergebnis eines Befehls bildet sich auf einen einzelnen stabilen Prozess-Exit-Code ab. Siehe [Process exit codes](cli.md#process-exit-codes) für die vollständige dokumentierte Menge (`0` Erfolg, `1` Laufzeitfehler, `2` Nutzungsfehler, `130` SIGINT oder normale Abbruchantwort nach dem ersten Signal, `143` SIGTERM-Eskalation sowie den child-status passthrough `1-255` von `baha app exec`). Ein erstes `SIGTERM` bricht den Befehl normalerweise ab und endet mit `130`; `143` gilt nur bei Eskalation nach zwei Sekunden oder einem zweiten `SIGTERM`.

Wichtige semantische Ergebnisse:

- `unsupported`: Eine Funktion wird vom aktuellen Provider oder Target nicht unterstützt.
- `unverifiable`: Der Zustand kann nicht zuverlässig überprüft werden.
- `denied`: Die Operation ist nicht autorisiert.
- `conflict`: Gewünschter und tatsächlicher Zustand stehen im Konflikt.
- Fremde Eigentümerschaft: Die Ressource gehört nicht zur ausgewählten Application.
- `degraded`: Die Funktion ist eingeschränkt verfügbar.
- Fehlgeschlagene Verifikation: Die angestrebte Änderung wurde nicht nachweisbar erreicht.

Fehlermeldungen müssen konkrete nächste Schritte ermöglichen und dürfen keine Secrets enthalten.

Maschinenschnittstellen liefern strukturierte Fehlerobjekte. Die menschenlesbare CLI-Ausgabe darf zusätzlichen Kontext anzeigen, aber die zugrunde liegende Semantik nicht verändern.

Siehe [Authentifizierung und API-Fehler](authentication-and-api-errors.md) sowie Fehlerbehebung in der CLI.

## Remediation-Klassen

Der aktuelle Classifier gibt für `remediation_class` einen dieser deklarierten Werte aus. Freitext-Anweisungen gehören in `next`, nie in die Klasse:

| Klasse | Bedeutung |
| --- | --- |
| `requires_developer_input` | Ein Entwickler muss Anwendungs-Eingaben liefern oder korrigieren (Konfiguration, Secret, Workload- oder Quellenauswahl). |
| `requires_operator_action` | Der Operator muss außerhalb der fehlgeschlagenen Kommandos auf diesem Host oder Target handeln (Runtime starten, Erreichbarkeit oder Kapazität beheben). |
| `requires_operator_approval` | Die Operation benötigt eine ausdrückliche Operator-Freigabe oder Bestätigung, bevor sie fortfahren darf. |
| `requires_host_capacity` | Dem Host fehlt die verifizierte Kapazität für die Mutation; Kapazität freigeben oder den Tight-Headroom-Fall ausdrücklich genehmigen. |
| `requires_runtime_provider_work` | Der gewählte Runtime-Provider hat diese Fähigkeit nicht implementiert; keine Operator-Aktion macht sie erfolgreich. |
| `operator_review` | Der Fehler kann nicht sicher automatisch erneut ausgeführt werden; ein Operator muss die angegebenen Quell-, Richtlinien-, Eigentums- oder Zustandsnachweise prüfen und das Problem vor einem erneuten Versuch beheben. Dazu zählen auch teilweise, mehrdeutige oder beschädigte Zustände. |

CLI- und MCP-Ablehnungen einer fehlenden Operator-Session tragen die kanonische `next`-Vokabel mit `baha access login -e ENV` für den gewählten Target/Environment. Provider-/Runtime-Zugangsdatenfehler behalten ihre bisherige `next`-Anleitung.
