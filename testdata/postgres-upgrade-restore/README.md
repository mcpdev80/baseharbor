# PostgreSQL upgrade-and-restore fixture repository

This directory is a small *existing* application repository fixture: a
Node-less, dependency-light Go HTTP service (stdlib `net/http` plus `pgx`)
with a PostgreSQL-backed entries API. It stands in for the "small existing
application repository" of the BaseHarbor PostgreSQL upgrade-and-restore
adoption and recovery walkthrough
(`docs/how-to/postgres-upgrade-restore.md`, card 0429-037). BaseHarbor adopts
the repository as it is: no application code is replaced, and the workload
consumes the BaseHarbor-managed SQL instance through the injected
`DATABASE_URL` binding.

The acceptance journey that consumes this fixture is
`TestPostgresUpgradeRestoreContractChangeRecoveryInCI` in
`cmd/baha/app_postgres_upgrade_restore_integration_test.go`. It runs on the
existing native `data-capabilities` acceptance route (one runtime per
job, no parallel CI) for the PostgreSQL versions the supported provider
realization actually serves. The journey test regenerates this module's
`go.mod`/`go.sum` offline with the exact `github.com/jackc/pgx/v5` version
pinned by the repository root `go.mod`, builds `workload-bin` from this
directory, and drives the real HTTP API from inside the workload container.

## Contract states

Both supported contract states use the same `services.sql.instances`
grammar and the same PostgreSQL provider realization; only the declared
contract changes:

1. **Baseline** (`baseharbor.yaml` as committed): one SQL instance `default`
   plus the `api` workload component.
2. **Supported contract change** (journey step, not committed): the same SQL
   capability with a second instance `reporting` added under
   `services.sql.instances`. The existing workload keeps consuming the
   preferred `default` instance through `DATABASE_URL`; no application code
   change is required.

A destructive contract change (for example, removing the SQL capability that
the running workload consumes) is the unsupported case: the journey proves
it is refused with a structured impact before any runtime mutation, and that
the running database and workload are untouched.

## Manual reproduction (isolated, synthetic data only)

From this directory, with a Docker/Podman-capable BaseHarbor installation:

```bash
# Build the workload binary offline from the repository root module context.
GOFLAGS=-mod=mod GOPROXY=off GOSUMDB=off CGO_ENABLED=0 \
  go build -o workload-bin .

baha app plan            # non-destructive inspection of the declared contract
baha app up              # apply the baseline contract
baha app status          # reported state
baha app data backup --password-file <file> --output <path>
baha app down            # destroy the running app
baha app data restore <backup> --password-file <file>
```

Only synthetic entries created by the journey/manual run are stored; the
fixture contains no real data and no credentials.