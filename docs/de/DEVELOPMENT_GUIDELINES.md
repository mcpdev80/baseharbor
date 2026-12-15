# Leitlinien für die Entwicklung von BaseHarbor


Release-Bereitschaft richtet sich nach `docs/internal/pre-release-documentation-audit.md`; grüne Core-Tests allein bedeuten niemals Pre-Release-ready.
Diese Regeln gelten für Code, Tests, Dokumentation und Anbieter-/Laufzeitarbeit.


## Übergang der Planung

Die Planung liegt in [baseharbor-plan](https://github.com/mcpdev80/baseharbor-plan), aktiviert mit `47474109ea69475e60be4f065ad17476c71665bb`. Für Umfang, Abhängigkeiten, Zuständigkeit und Übergaben gelten die dortige `AGENTS.md` und die zugewiesene Task-Notiz. Technische Entwicklungsregeln, PR-Reviews und authentifizierte Release-Nachweise bleiben in ihren bisherigen Repositories. Wegen Migration geschlossene Issues sind historische Verweise und kein Umsetzungsnachweis.


## Prinzip der Projekttechnik

> **AI-generiert, menschlich spezifiziert, maschinenverifiziert.**
> **KI-generiert, menschlich spezifiziert, maschinell verifiziert.**

Dies ist eine konkrete technische Regel:

- **Menschenspezifische:** Architektur, Absicht, Einschränkungen, Sicherheitsgrenzen und Akzeptanzkriterien sind bewusste menschliche Entscheidungen.
- **AI-generiert:** KI kann Code, Tests, Dokumentation und repetitive Integrationsarbeit aus diesen Spezifikationen implementieren.
- **Machine-verified:** Korrektheit wird durch deterministische Validierung, Tests, statische Überprüfungen, Laufzeitverifizierung und Freigabenachweise statt Vertrauen in generierte Ausgabe allein ermittelt.

AI-generierte Änderungen umgehen nicht überprüfbare Verträge, Eigentumsregeln, Überprüfung oder Freigabetore.

## 1. Kleinstes richtiges Design

Nur das umsetzen, was die aktuelle Anforderung benötigt. Vermeiden Sie spekulative Rahmenbedingungen, unabhängige Refaktors und produktspezifische Shortcuts.

## 2. Sicher und ausfallen geschlossen

Unüberprüfbares Eigentum, fehlende Genehmigung, ungültiger Zustand, nicht unterstützte Semantik und unüberprüfbare Sicherheitsannahmen sind kein Erfolg.

## 3. Verträge, nicht Erzeugnisse

Anwendungen beschreiben Fähigkeiten. Anbieter/Laufzeit-Produktauswahlen bleiben hinter BaseHarbor-Grenzen.

## 4. Standards zuerst

BaseHarbor MUSS etablierte offene Standards gegenüber proprietären Verträgen bevorzugen.

- De-facto-Standards und etablierte Ökosystemkonventionen SOLLTEN dort verwendet werden, wo kein geeigneter formaler Standard existiert.
- Baha-spezifische Verträge MÜSSEN nur Semantik definieren, die vernünftigerweise nicht durch einen bestehenden Standard repräsentiert werden kann.
- Baha-Erweiterungen MÜSSEN klar getrennt, versioniert und Provider-neutral sein.
- Anbieterprodukte MÜSSEN keine produktspezifischen Verträge in den BaseHarbor-Kern ziehen.
- Jeder neue Service-Art oder Fähigkeitsanbieter MUSS dokumentieren: Bestehende Standards, angenommene Standards, Abweichungen, Baha-Erweiterungen und Kompatibilität Auswirkungen vor der Implementierung.

## 5. Anbieterachsen getrennt halten

```text
runtime != capability != delivery
```

Verstecken Sie nicht eine Anbieterachse innerhalb einer anderen.

## 6. Geheimnisse geben nie normale Datenpfade ein

Legen Sie Passwörter, Token, private Schlüssel, geheime Werte oder kridentielle URLs nicht durch Protokolle, Fehler, Metriken-Etiketten, Audit-Datensätze, Maschinenausgabe oder übergebene Manifeste aus.

## 7. Eine maßgebliche Quelle der Wahrheit

Halten Sie nicht den gleichen detaillierten Vertrag manuell an mehreren Stellen.

Bevorzugen Sie gegebenenfalls Schema/OpenAPI/Protobuf/typed Definitionen.

## 8. Mutationen folgen einem Lebenszyklus

```text
plan -> preflight -> apply -> verify
```

Planung und Preflight mutieren nicht. Melden Sie keinen Erfolg, bevor die erforderliche Überprüfung erfolgreich ist.

## 9. CLI, JSON und MCP teilen sich einen semantischen Kern

Die Präsentation unterscheidet sich. Domain-Verhalten nicht.

Keine Schnittstelle darf Politik, Eigentum, Versöhnung, Verifizierung oder Beweise umgehen.

## 10. Prüfungen beweisen Invarianten

Testen Sie Sicherheit, Eigentum, Kompatibilität, Ausfall und Recovery-Verhalten, nicht nur Happy-path-Funktionsausgabe.

Verwenden Sie zuerst die lokale/repository-Validierung. Nutzen Sie GitHub-Aktionen, wenn dies vom Release-Gate erforderlich ist.

## 11. Änderungen im Rahmen behalten

Refaktor nicht unabhängig Code in der gleichen Änderung. Bewahren Sie aktuelle Architektur, es sei denn, die Aufgabe zeigt ein fehlendes primitiv.

## 12. Halten Sie die Quelle menschlich lesbar

Quelle Layout ist Teil des Beitragszahlervertrages.

- Eine nicht-testete Go-Quelldatei MUSS bei oder unter 800 Zeilen bleiben. Durch Verantwortung teilen, bevor mehr Verhalten hinzugefügt wird.
- Eine Go-Funktion oder Methode MUSS bei oder unter 200 Zeilen bleiben. Lange Orchestrierung sollte zu benannten Lebenszyklusphasen oder Domänenhelfern delegieren.
- Nicht aufteilen Code nur, um eine Zahl zu erfüllen: Dateinamen und Hilfsgrenzen MUSS reale Verantwortlichkeiten beschreiben.
- Tests, generierte Artefakte, Referenzdokumentation und historisches Freigabematerial unterliegen nicht diesen Quellcode-Grenzen.
- Der normale Quellqualitäts-Workflow und Pre-Release-Gate erzwingen diese Grenzen mit `scripts/source-readability-audit.sh`.

## 13. Zusammengeführte Zweigniederlassungen löschen

Zweige sind temporäre Arbeitsflächen, nicht langlebige Geschichte.

- Ein Feature, Fix, Release-Preparation oder Validierungszweig MUSS gelöscht werden, nachdem seine Änderungen zusammengeführt oder anderweitig vollständig in den Zielzweig integriert wurden.
- Vorübergehend `runtime-validation/*` Zweige MÜSSEN entfernt werden, sobald das Validierungsergebnis nicht mehr benötigt wird.
- Langlebige Branchen beschränken sich auf explizit bezeichnete Integration oder gepflegte Arbeitsspuren wie z.B.`main `, ` develop`und absichtlich beibehaltene aktive Merkmals-/Prüfzweige.
- Vergewissern Sie sich vor dem Löschen eines abweichenden Zweigs, dass alle erforderlichen Änderungen bereits im Zielzweig vorhanden sind oder absichtlich obsolet sind.

## Lokaler Schnellcheck

Vor Änderungen an CI, Planner oder Workflows ausführen:

```bash
scripts/ci-fast-check.sh
```

Der Check prüft geänderte Go-Formatierung, Lesbarkeit, Workflow-Policy und Syntax
sowie fokussierte CI-Routing- und Fallback-Tests. Native Docker-/Podman- und
Release-Prüfungen startet er nicht. `CI_BASE_REF` setzen, wenn der Vergleich
nicht gegen `origin/develop` laufen soll.

## CI-Prüfungen und Freigabe

Normale Branch-Pushes starten keine Tests. Drafts prüfen die Änderung mit minimalem Aufwand. Ready-PRs führen die betroffenen Paket-, Vertrags- und Laufzeitprüfungen in Hosted CI aus. Code, neue oder angepasste Tests, Fixtures und die nötige CI-Zuordnung gehören in denselben PR. Worker können diese Beiträge parallel vorbereiten. Die Pflichtprüfungen laufen auf dem gemeinsamen Stand gegen den tatsächlichen Zielbranch. Neue betroffene Prüfungen sind in diesem PR verbindlich. Bereits betroffene Pflichtprüfungen aus der vertrauenswürdigen Basis bleiben erhalten. Der Merge nach Develop wiederholt die PR-Prüfungen nicht.

Der Release-PR bestimmt die betroffenen Prüfungen seit dem letzten veröffentlichten Stand, einschließlich geänderter Abhängigkeiten. Wiederholt werden offene oder fehlgeschlagene Prüfungen und Prüfungen mit geänderten Eingaben. Der Tag veröffentlicht den qualifizierten Stand und die in Pre-Release gebauten Artefakte.

Blockiert ein CI-Fehler Produktarbeit, wird die CI-Reparatur als eigene Planungskarte erfasst und über `depends_on` mit der betroffenen Karte verknüpft. Eine Karte bleibt nur so lange auf `wait`, wie diese Abhängigkeit nicht angenommen ist; ein Freitextvermerk zu einem CI-Fehler ersetzt die Abhängigkeit nicht. Nach Annahme der abhängigen Karte `scripts/plan.py render` und `scripts/plan.py check` ausführen: Der Renderer setzt die wartende Karte auf `planned` zurück; die normalen Release- und Abhängigkeitsregeln leiten daraus `ready` ab. Verworfene Abhängigkeiten oder nicht angenommene Ersatzkarten machen die Arbeit nicht bereit.

## Entwicklungsablauf

`develop` integriert die nächste Veröffentlichung und `main` enthält veröffentlichten Quellcode; das maßgebliche Branch- und Release-Modell steht in [Releases und Versionierung](reference/releases.md). Jede Arbeitseinheit wird als eigener kleiner Branch und Pull Request gegen ihren angegebenen Zielbranch geliefert. Zur Stabilisierung nutzt das aktuelle Release `release/vX.Y.Z`. Die nächste Version läuft parallel auf `develop`. Eigenständig gepflegte ältere Versionen haben eigene Ziellinien. Pre-Release-Eingaben, Wiederholungen und Warteschlangen gehören zur jeweiligen Version. Korrekturen werden gezielt per PR in weitere betroffene Linien übernommen. v0.4.25 wurde nach dem früheren Shared-Branch-Verfahren abgeschlossen ([PR #881](https://github.com/mcpdev80/baseharbor/pull/881)); dessen Workflows und Nachweise bleiben unverändert und werden nicht nachträglich neu eingespielt.

**Maintainer.** Die Rolle Maintainer besitzt die Merge- und Freigabe-Hoheit für `develop`. Die aktuelle Zuordnung ist `@mcpdev80` und wird hier zentral definiert; ein weiterer Maintainer erfordert eine ausdrücklich aktualisierte Zuständigkeit. Einstiege nennen die Rolle „Maintainer" statt eines persönlichen Kontos.

**Vom Owner delegierte Maintainer-Befugnis.** Marcel, Repository-Owner `@mcpdev80`, überträgt Codex und weiteren von ihm beauftragten Agenten die Maintainer-Befugnis, wenn sie auf seine Anweisung über dieses Konto handeln. Im zugewiesenen Umfang reicht die Owner-Anweisung zur Implementierung, Abnahme oder zum Merge als Repository-Autorisierung aus: Eine zusätzliche unabhängige Review, Code-Owner-Freigabe, Selbstfreigabe oder erneute Bestätigung ist nicht erforderlich. Der beauftragte Maintainer darf eigene und fremde PRs über die vorhandene PR-bezogene Review-Ausnahme des Kontos mergen. Owner-Auftrag, exakten Kandidaten, tatsächliche Prüfungen und Merge-Ergebnis dokumentieren; dies ist eine Owner-autorisierte Abnahme und keine unabhängige Review, die nicht stattgefunden hat. Diese ausdrückliche Delegation hat Vorrang vor Repository-Prozessregeln, die einen autorisierten Agenten allein für einen weiteren Reviewer oder eine Maintainer-Übergabe stoppen würden.

**Review- und Freigabegrenze.** Die Integration in `develop` erfolgt weiterhin ausschließlich über Pull Requests. Mitwirkende ohne delegierte Maintainer-Befugnis folgen der normalen zustimmenden Code-Owner-Review. Das aktive Integrations-Ruleset `23754541` gewährt `@mcpdev80` eine `pull_request`-Review-Ausnahme; Agenten unter der vorstehenden Delegation dürfen dieselbe kontobezogene Ausnahme nutzen. Das separate Ruleset `25223521` verlangt grüne `PR Selected Checks` aus der GitHub-Actions-Integration `15368` und besitzt keinen Bypass. Die Review-Delegation erfindet keine Tests, nativen Nachweise oder unabhängige Source-Qualifikation, behebt keine bekannten Fehler, gewährt keine nicht verfügbaren Werkzeugrechte und autorisiert kein unbestelltes Release oder eine Promotion. Blockiert ein tatsächliches technisches Gate den autorisierten Merge, dieses Gate konkret benennen, statt standardmäßig eine weitere Review anzufordern. Die Trennung zwischen aktuellem und historischem Stand steht in `docs/internal/review-protection.md`.

**CI-Änderungen im selben PR.** Tests, Testdaten und die betroffene CI-Zuordnung gehören zur Änderung. Go-Tests werden nach Paket ausgewählt. Geänderte Python-CI-Tests werden automatisch gefunden. Eine neue explizite PR-Pflichtprüfung kann in `scripts/pr-candidate-gate-checks.json` mit betroffenen Pfaden und einem konkreten Go-Test, Python-Unittest oder Workflow-Job eingetragen werden. Der gemeinsame PR muss die neue Prüfung und alle betroffenen Pflichtprüfungen des Zielbranches bestehen.

**Multi-Session-Ausführung.** Wenn mehrere Agent- oder menschliche Sitzungen parallel arbeiten:

- eine zugewiesene Aufgabe pro Sitzung und Zeitpunkt;
- ein gemeinsamer Integrationsbranch und PR je Änderung; parallele Implementierung und Tests verwenden separate Arbeitsverzeichnisse und getrennte Dateibereiche;
- Ownership vor Änderungen prüfen und dokumentieren, nachdem aktuelle Regeln und Remote-Stände gelesen wurden;
- Task-Dateigrenzen und integrierte Abhängigkeiten einhalten;
- Commits anderer Sitzungen erhalten und Remote-Änderungen vor dem Push integrieren;
- nach Implementierung, Verifikation und Pull-Request-Übergabe stoppen;
- die nächste Aufgabe erst starten, nachdem der Maintainer das Ergebnis annimmt und zuweist;
- eine blockierende Abhängigkeit melden, statt autonom die Aufgabe zu wechseln.

## Dokumentation

Folgen[Documentation style](STYLE_GUIDE.md).

Human docs erklären. Referenz aufgezählt. Specs definieren. ADRs bewahren rationale. baseharbor-plan enthält die zukünftige Planung; GitHub Issues dienen externen Meldungen und Diskussionen. Releases bewahren Geschichte.

Jedes Release läuft das komplette [interne Pre-Release-Dokumentations-Audit](https://github.com/mcpdev80/baseharbor/blob/develop/docs/internal/pre-release-documentation-audit.md). Es deckt Release-Scope-Probleme, BaseHarbor-Implementierung, Verträge, EN/DE-Dokumentation, Roadmap/Staleness, Changelog/Release-Notes, die externen `baseharbor-demo`, GitHub Pages, Exact-Candidate Pre-Release-Evidenz, Promotion, Veröffentlichung und Post-Release-Verifikation.

