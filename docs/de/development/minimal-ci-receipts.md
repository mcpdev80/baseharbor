# Minimale CI-Receipts

Prüfbereite PRs führen die betroffenen Pflichtprüfungen gegen ihren Zielbranch aus. Der Pre-Release qualifiziert einen Release-Kandidaten und kann erfolgreiche Gates desselben Release-PRs übernehmen, sofern deren Eingaben weiterhin übereinstimmen. Release prüft die Qualifikation und veröffentlicht deren Artefakte.

## Wann Prüfungen laufen

Normale Branch-Pushes starten keine CI. Draft-PRs prüfen die Formatierung geänderter Go-Dateien, Modulmetadaten und geänderte CI-Zuordnungen je nach Änderung. Beim Markieren als prüfbereit laufen die ausgewählten Checks; weitere Pushes auf einen prüfbereiten PR wiederholen die betroffenen Prüfungen. Lokale Commits vor dem Push bündeln. Ein Merge nach `develop` schreibt die Receipt ohne doppelten Source-&-Quality-Lauf. Explizite Validierungsbranches und manuelle Validierung bleiben verfügbar.

Hosted CI findet gewöhnliche Go-Tests anhand der betroffenen Pakete. Änderungen, die ein natives Gate benötigen, erhalten die genaue Zuordnung im selben PR. Ungültige Quellidentitäten, Diffs, Pfade oder Katalogkonfigurationen blockieren die Prüfung.

## Commit-Vermerk

Nach einem autorisierten Merge nach `develop` schreibt `receipt-post-run.yml` genau eine kanonische JSON-Datei nach `baseharbor-plan`:

```json
{"commit":"<full merge commit SHA>","pull_request":123}
```

Der Pfad lautet `evidence/receipts/commits/<merge-commit-sha>.json`. Die beiden Felder bilden den vollständigen Vermerk: keine Run-IDs, Versuche, Joblisten, PASS-Daten, Manifeste, Freigaben oder kopierten Testausgaben. Der historische Verzeichnisname führt keine Evidence-Abhängigkeit ein. Eine Receipt protokolliert den Merge; sie ist keine zusätzliche Prüfung oder Release-Genehmigung.

## Veröffentlichung

Nur vertrauenswürdiger Code des Default-Branches erhält das Planning-Schreibtoken. Der Writer authentifiziert den gemergten PR und dessen tatsächlichen Commit in `develop` und veröffentlicht mit einem normalen Fast-Forward-Push. Er fragt niemals CI-Läufe, Jobs oder Gate-Artefakte ab. Zugangsdaten dürfen nicht in Ausgaben erscheinen.

Identische Wiederholungen sind unschädlich. Ein widersprüchlicher Vermerk oder fehlgeschlagener Push lässt die Veröffentlichung fehlschlagen; parallele Planning-Änderungen bleiben erhalten. Ein verpasstes Merge-Ereignis lässt sich über die bestehende Workflow-Eingabe `pr_number` auf `main` nachholen. Dabei läuft derselbe Writer ohne erneute CI-Prüfung.

## Test- und Release-Grenzen

Normale Prüfungen bleiben im Entwicklungsprozess verpflichtend. Das abschließende CI-Ergebnis verwendet die Jobergebnisse des aktuellen Workflows; fehlgeschlagene oder fehlende Pflichtarbeit muss blockieren und ein übersprungener Pflichtcheck darf nicht als Erfolg gelten. Quellidentität, unveränderliche Consumer-Pins, Runtime-Isolation, tatsächliche Testausführung und Bereinigung bleiben erforderlich.

Die Pflichtprüfungen folgen den Regeln des Zielbranches. Pre-Release-Qualifikation, Promotion, Tagging und Veröffentlichung folgen dem autorisierten Release-Auftrag.

Ältere Pilot-Receipts bleiben historische Daten.
