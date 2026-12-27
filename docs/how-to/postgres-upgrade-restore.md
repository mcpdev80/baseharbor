# Upgrade an adopted PostgreSQL application and restore it

This walkthrough shows what happens to existing PostgreSQL data when the contract of a running application changes between two supported contract states. It uses a small existing application repository, an isolated development app with synthetic data only, and the deterministic CLI — no AI agent, no production data.

The supported contract states share one PostgreSQL provider realization and the same `services.sql.instances` grammar. Only the declared contract changes: the existing workload keeps consuming its preferred `default` instance, and a second instance is added. The walkthrough proves exactly the exercised versions, runtime and contract change; it does not promise arbitrary migration support.

## Adopt the existing repository without code changes

The CI acceptance journey materializes a small synthetic existing-application repository — a Go HTTP service built from stdlib `net/http` and the repository-pinned `pgx`, with its workload stack and app manifest — in an isolated temporary directory and adopts it as it is. BaseHarbor never replaces the application code; the workload consumes the managed SQL instance through the injected `DATABASE_URL` binding.

Inspect the non-mutating plan before the first apply:

```bash
baha app plan
```

The plan reports the declared SQL capability (`database.sql:default`) and ends with `No changes were made.` Record the expected data impact: the baseline apply creates the application databases; existing data is untouched because none exists yet. The recovery point will be the first verified backup.

## Create a baseline and a verified recovery point

Apply the baseline and create known records through the application's own HTTP API:

```bash
baha app up
baha app status
```

Then take a verified backup. Keep the archive password separately from the archive:

```bash
baha --no-input app data backup \
  --password-file "$HOME/.config/upgrade-restore/backup-password" \
  --output ../upgrade-restore.baha-backup
baha app show
```

`baha app show` must report the archive under `Last backup`. An archive without a verified backup result is not proof of recoverability.

## Apply one supported contract change

Add a second SQL instance to the same repository manifest:

```yaml
services:
  sql:
    instances:
      default: {}
      reporting: {}
```

Inspect the change before applying it. The plan reports the added instance (`database.sql:reporting`) and remains non-mutating for existing data:

```bash
baha app plan
baha app up
```

Known data semantics: the existing workload keeps consuming the preferred `default` instance through `DATABASE_URL`; the new `reporting` database starts empty and is consumed explicitly once the application is changed to use it. No application code change and no PostgreSQL server upgrade is part of this contract change — both contract states are served by the same provider realization, so the exercised major version does not change.

Verify records and real HTTP behavior after the change:

```bash
baha app status
baha app show
```

The reported status must agree with the actual workload: both PostgreSQL instances report ready, the workload service reports running, and a known record created before the change reads back through the application's own API with its original value.

## Unsupported changes stop before mutation

Removing the SQL capability that a running workload consumes is not a supported change. When the contract edit removes it, the apply is refused with a structured approval challenge before any runtime mutation:

```bash
baha app up
```

Nothing changes until an operator explicitly grants the shown consent. The database, the workload and the reported status stay untouched. This is the fail-closed boundary: an unverified or destructive contract change cannot silently mutate existing data.

## Restore instead of roll back

Roll back reverts a contract change when the data is intact; restore rebuilds a known recovery point when data is lost or corrupted. For the supported additive change above, rolling back is a normal contract edit (`git revert` plus `baha app up`) and keeps all data. Restore the backup when you must return to the recorded recovery point:

```bash
baha app setup destroy --yes
baha app data restore ../upgrade-restore.baha-backup \
  --password-file "$HOME/.config/upgrade-restore/backup-password"
baha app show
```

Restore is fail-closed against the repository: the selected repository manifest must match the backup's desired state, so return the repository to the backed-up contract before restoring. The recovery instance is a separate application instance rebuilt from the archive.

Data outside the recovery point is anything created after the verified backup: records written after the backup (including records created after the supported contract change) and databases added after the backup. Verify the result with the recorded metadata, the reported status and a known business record through the application's own API:

```bash
baha app show      # Last recovery: verification READY
baha app status
```

## Reproducible evidence

The journey is `TestPostgresUpgradeRestoreContractChangeRecoveryInCI` in `cmd/baha/app_postgres_upgrade_restore_integration_test.go`. It runs on the existing native `data-capabilities` acceptance route — one runtime per job, no parallel CI — with `BASEHARBOR_POSTGRES_UPGRADE_RESTORE_ACCEPTANCE=1`, and asserts the plan, the records, the HTTP behavior, the refusal and the recovery described above. The test materializes the synthetic fixture itself in an isolated temporary directory; the repository carries no fixture tree, and the journey stores only synthetic entries — no real data and no credentials.

See [Backup and restore](backup-restore.md) for the general backup boundary and the [Backup and restore reference](../reference/backup-and-restore.md) for exact recovery behavior.