# Fehler und Ergebnisse

BaseHarbor verwendet typisierte Ergebnisse, damit Menschen und Agenten Fehlerursachen eindeutig unterscheiden können.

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

Das Maschinenfehler-Feld `remediation_class` ist auf diese deklarierte Enum beschränkt. Freitext-Anweisungen gehören in `next`, nie in die Klasse:

| Klasse | Bedeutung |
| --- | --- |
| `requires_developer_input` | Ein Entwickler muss Anwendungs-Eingaben liefern oder korrigieren (Konfiguration, Secret, Workload- oder Quellenauswahl). |
| `requires_operator_action` | Der Operator muss außerhalb der fehlgeschlagenen Kommandos auf diesem Host oder Target handeln (Runtime starten, Erreichbarkeit oder Kapazität beheben). |
| `requires_operator_approval` | Die Operation benötigt eine ausdrückliche Operator-Freigabe oder Bestätigung, bevor sie fortfahren darf. |
| `requires_host_capacity` | Dem Host fehlt die verifizierte Kapazität für die Mutation; Kapazität freigeben oder den Tight-Headroom-Fall ausdrücklich genehmigen. |
| `requires_runtime_provider_work` | Der gewählte Runtime-Provider hat diese Fähigkeit nicht implementiert; keine Operator-Aktion macht sie erfolgreich. |
| `operator_review` | Das Ergebnis ist teilweiser, mehrdeutiger oder beschädigter Zustand; ein Operator muss die konkreten Nachweise vor einem erneuten Versuch prüfen. |

CLI- und MCP-Ablehnungen einer fehlenden Operator-Session tragen die kanonische `next`-Vokabel mit `baha login -e ENV` für den gewählten Target/Environment. Provider-Zugangsdatenfehler behalten ihre providerspezifische Anleitung.
