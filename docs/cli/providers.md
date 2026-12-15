# Provider commands

The provider area covers provider authoring and provider lifecycle concepts.

## Provider authoring

Provider extensions implement versioned BaseHarbor contracts rather than embedding product names into Application Intent.

## Capability provider model

The bundled reference providers cover:

- PostgreSQL — `database.sql`;
- Valkey — `cache.key-value` and `database.key-value` as distinct logical contracts;
- MongoDB — `database.document`;
- RabbitMQ — queue, pub/sub and stream messaging;
- SeaweedFS — `object-storage.s3`;
- OpenBao — secrets;
- Keycloak — OIDC identity;
- observability reference providers.

## External / BYO providers

Existing infrastructure can be registered/referenced without transferring ownership to BaseHarbor.

External provider removal removes the BaseHarbor binding/reference and must not destroy foreign infrastructure.

See [External / BYO providers](../how-to/external-providers.md).

## Example: scaffold and test a provider extension

From a directory with no `company-sql-provider` folder:

```bash
baha platform provider author init company/sql --path ./company-sql-provider
baha platform provider author test ./company-sql-provider -o json
```

The first command writes a provider descriptor and reference implementation skeleton. Inspect the generated contract and implement its operations before treating the provider as production-ready. `baha platform provider author test` runs the descriptor/contract checks; it does not prove that an arbitrary external database is reachable or authorized.

For an existing service registration, use `baha platform provider list`, `baha platform provider show company-db` and `baha platform provider verify company-db` after registering it as described in [External / BYO providers](../how-to/external-providers.md).

```bash
baha platform provider list
baha platform provider show company-db
baha platform provider verify company-db
```

Removing an external registration reviews one aggregate plan across persisted Targets, including Targets absent from current configuration. `--yes` approves the command only. Affected or unknown consumer outcomes require two explicit acknowledgements of the aggregate plan; JSON/MCP/HTTP use `provider_change_consent`. CLI automation supplies the same object through `BASEHARBOR_PROVIDER_CHANGE_CONSENT`. Foreign infrastructure, credentials and running workload configuration are unchanged. Verified binding removal is reported separately; unknown access, expiry, renewal and recovery remain partial, without a promised replacement.
