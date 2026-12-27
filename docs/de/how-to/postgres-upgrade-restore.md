# Eine übernommene PostgreSQL-Application upgraden und wiederherstellen

Dieser Walkthrough zeigt, was mit vorhandenen PostgreSQL-Daten passiert, wenn sich der Contract einer laufenden Application zwischen zwei unterstützten Contract-Zuständen ändert. Er verwendet ein kleines existierendes Application-Repository, eine isolierte Dev-Application nur mit synthetischen Daten und die deterministische CLI — keinen AI-Agenten, keine Produktionsdaten.

Die unterstützten Contract-Zustände teilen eine PostgreSQL-Provider-Realisierung und dieselbe `services.sql.instances`-Grammatik. Nur der deklarierte Contract ändert sich: Die vorhandene Workload verwendet weiterhin ihre bevorzugte `default`-Instanz, und eine zweite Instanz wird ergänzt. Der Walkthrough beweist genau die geprobten Versionen, den Runtime und den Contract-Wechsel; er verspricht keine beliebige Migrationsunterstützung.

## Das existierende Repository ohne Code-Änderungen übernehmen

Die CI-Acceptance-Journey materialisiert ein kleines synthetisches existierendes Application-Repository — einen Go-HTTP-Service aus Stdlib `net/http` und dem im Repository gepinnten `pgx` samt Workload-Stack und App-Manifest — in einem isolierten temporären Verzeichnis und übernimmt es unverändert. BaseHarbor ersetzt den Applikationscode nie; die Workload verwendet die verwaltete SQL-Instanz über die injizierte `DATABASE_URL`-Bindung.

Prüfe vor dem ersten Apply den nicht mutierenden Plan:

```bash
baha app plan
```

Der Plan meldet die deklarierte SQL-Capability (`database.sql:default`) und endet mit `No changes were made.` Halte die erwartete Datenwirkung fest: Der Baseline-Apply erzeugt die Application-Datenbanken; vorhandene Daten bleiben unberührt, weil noch keine existieren. Der Recovery-Punkt ist die erste verifizierte Sicherung.

## Baseline und verifizierten Recovery-Punkt erzeugen

Apply die Baseline und erzeuge bekannte Datensätze über die eigene HTTP-API der Application:

```bash
baha app up
baha app status
```

Danach eine verifizierte Sicherung erzeugen. Das Archiv-Passwort getrennt vom Archiv bewahren:

```bash
baha --no-input app data backup \
  --password-file "$HOME/.config/upgrade-restore/backup-password" \
  --output ../upgrade-restore.baha-backup
baha app show
```

`baha app show` muss das Archiv unter `Last backup` melden. Ein Archiv ohne verifiziertes Sicherungsergebnis beweist keine Wiederherstellbarkeit.

## Einen unterstützten Contract-Wechsel anwenden

Eine zweite SQL-Instanz im selben Repository-Manifest ergänzen:

```yaml
services:
  sql:
    instances:
      default: {}
      reporting: {}
```

Prüfe den Wechsel vor dem Apply. Der Plan meldet die ergänzte Instanz (`database.sql:reporting`) und bleibt für vorhandene Daten nicht mutierend:

```bash
baha app plan
baha app up
```

Bekannte Datensemantik: Die vorhandene Workload verwendet weiterhin die bevorzugte `default`-Instanz über `DATABASE_URL`; die neue `reporting`-Datenbank startet leer und wird explizit verwendet, sobald die Application für ihre Nutzung angepasst wird. Kein Applikationscode-Wechsel und kein PostgreSQL-Server-Upgrade gehört zu diesem Contract-Wechsel — beide Contract-Zustände werden von derselben Provider-Realisierung bedient, die geprobte Hauptversion ändert sich also nicht.

Verifiziere Datensätze und echtes HTTP-Verhalten nach dem Wechsel:

```bash
baha app status
baha app show
```

Der gemeldete Status muss mit der tatsächlichen Workload übereinstimmen: Beide PostgreSQL-Instanzen melden ready, der Workload-Service meldet running, und ein vor dem Wechsel erzeugter bekannter Datensatz liest sich über die eigene API der Application mit seinem ursprünglichen Wert wieder.

## Nicht unterstützte Changes stoppen vor der Mutation

Das Entfernen der SQL-Capability, die eine laufende Workload verwendet, ist kein unterstützter Change. Wenn der Contract-Edit sie entfernt, wird der Apply mit einer strukturierten Approval-Forderung vor jeder Runtime-Mutation abgelehnt:

```bash
baha app up
```

Nichts ändert sich, bis ein Operator die angezeigte Zustimmung ausdrücklich erteilt. Datenbank, Workload und gemeldeter Status bleiben unberührt. Das ist die fail-closed-Grenze: Ein ungeprüfter oder destruktiver Contract-Wechsel kann vorhandene Daten nicht still mutieren.

## Restore statt Rollback

Rollback macht einen Contract-Wechsel rückgängig, wenn die Daten intakt sind; Restore stellt einen bekannten Recovery-Punkt wieder her, wenn Daten verloren oder beschädigt sind. Für den unterstützten additiven Change oben ist ein Rollback ein normaler Contract-Edit (`git revert` plus `baha app up`) und behält alle Daten. Stelle das Archiv wieder her, wenn du zum aufgezeichneten Recovery-Punkt zurückmusst:

```bash
baha app setup destroy --yes
baha app data restore ../upgrade-restore.baha-backup \
  --password-file "$HOME/.config/upgrade-restore/backup-password"
baha app show
```

Restore ist gegenüber dem Repository fail-closed: Das ausgewählte Repository-Manifest muss dem Desired-State des Backups entsprechen, also bringe zuerst das Repository zurück zum gesicherten Contract, bevor du restorest. Die Recovery-Instanz ist eine separate Application-Instanz, die aus dem Archiv neu aufgebaut wird.

Daten außerhalb des Recovery-Punkts ist alles, was nach der verifizierten Sicherung entstand: nach der Sicherung geschriebene Datensätze (einschließlich nach dem unterstützten Contract-Wechsel erzeugter Datensätze) und nach dem Backup ergänzte Datenbanken. Verifiziere das Ergebnis mit den aufgezeichneten Metadaten, dem gemeldeten Status und einem bekannten Geschäftsdatensatz über die eigene API der Application:

```bash
baha app show      # Last recovery: verification READY
baha app status
```

## Reproduzierbare Evidenz

Die Journey ist `TestPostgresUpgradeRestoreContractChangeRecoveryInCI` in `cmd/baha/app_postgres_upgrade_restore_integration_test.go`. Sie läuft auf der bestehenden nativen `data-capabilities`-Acceptance-Route — ein Runtime pro Job, keine parallele CI — mit `BASEHARBOR_POSTGRES_UPGRADE_RESTORE_ACCEPTANCE=1` und prüft Plan, Datensätze, HTTP-Verhalten, Ablehnung und Recovery wie oben beschrieben. Die Testdatei materialisiert das synthetische Fixture selbst in einem isolierten temporären Verzeichnis; das Repository enthält keinen Fixture-Baum, und die Journey speichert nur synthetische Datensätze — keine echten Daten und keine Zugangsdaten.

Siehe [Backup und Restore](backup-restore.md) für die allgemeine Backup-Grenze und die [Backup-und-Restore-Referenz](../reference/backup-and-restore.md) für das genaue Recovery-Verhalten.