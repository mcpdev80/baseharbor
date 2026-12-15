# Select a deployment environment

An environment selects policy, placement and protected deployment state. It does not change SQL intent into a product choice.

## Inspect the selected environment

`baha env show` resolves and reports the durable identity of the selected environment. It reads the selected environment (from `BASEHARBOR_ENVIRONMENT`) and does not accept a positional argument:

```bash
baha env show
baha env show -o json
```

## Inspect development before starting it

Inside the `orders-api` repository from [Getting started](../tutorials/getting-started.md):

```bash
baha app plan -e dev
baha app up -e dev
baha app status -e dev
baha app doctor -e dev
```

A configured runtime Target is required for deployment. Confirm the reported application, environment and Target before relying on its URLs or data.

## Compare test policy without deploying

```bash
baha app plan -e test
baha app policy check -e test
baha app policy explain -e test
```

Use this to discover a missing provider, authorization requirement or policy restriction before a test deployment. A successful `dev` deployment does not prove that `test` or `prod` is permitted or configured.

| Environment | Typical purpose |
| --- | --- |
| `dev` | Secure local development |
| `test` | Production-like validation |
| `prod` | Restrictive, auditable operation |

Select a separate Target explicitly when needed, for example `baha --target docker-dev plan -e test`. Creating an environment is not a substitute for configuring the Target and its providers. See the [Manifest reference](../reference/manifest.md) for environment intent.

## Inspect and delete an environment

`baha env destroy NAME` retires the selected environment's deployments before removing the environment's identity. It has two data scopes:

- `--keep-data` (the default) stops each selected deployment while retaining its persistent data, recovery material and deployment owners;
- `--delete-data` permanently destroys the selected deployments and requires a separate, explicit data-deletion consent.

The command distinguishes the data scope from the final confirmation. `--confirm-delete-data` supplies the separate consent that `--delete-data` needs; `--yes` confirms the deployment removal but does not substitute for data-deletion consent, so `baha env destroy NAME --delete-data --yes` still fails without `--confirm-delete-data`. Deployments in other environments, the shared services they belong to and node hosts are preserved.

```bash
baha env destroy NAME --keep-data
baha env destroy NAME --delete-data --confirm-delete-data --yes
```

`baha app setup destroy NAME` is a different operation: it removes one application and its exclusively owned data from whatever environment it runs in. `baha platform destroy` is installation-wide and removes the entire BaseHarbor installation across all configured Targets, not a single environment.
