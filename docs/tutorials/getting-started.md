# Getting started

Use BaseHarbor to run an existing application or create a new one. You need the `baha` CLI and a configured Docker or Podman Target. See [Target setup](../cli/targets.md) if none exists.

The installer verifies the binary it just placed and prints the line that puts
that directory on your `PATH`. Run that line in the same shell, then confirm the
binary you are about to use:

```bash
export PATH="$HOME/.local/bin:$PATH"
baha system version
```

`baha system version` must answer from `~/.local/bin/baha`, the binary the
installer verified. Keep that exact path whenever an older `baha` appears earlier
in your `PATH`. Every `baha` command in this guide is runnable in that first shell.

## Adopt an existing application

Open a supported application repository and run:

```bash
baha app setup inspect .
baha app setup init
baha app plan
baha app up
baha app status
```

`inspect` shows detected workloads without changing files. `init` creates the portable application contract and asks only for decisions it cannot make safely. `plan` previews the deployment; `up` applies it. `status` shows the result and application URL.

To diagnose a problem, run `baha app doctor`. To stop the application's workload without deleting persistent data, run `baha app down`. Run `baha app up` to start it again.

For unambiguous repositories, automation can use `baha app setup init --quick`. Ambiguous sources require an explicit choice.

## Create a new application

Name the parent directory explicitly, so the sample lands in its own directory and
leaves another checkout untouched:

```bash
mkdir -p "$HOME/src/examples"
baha app setup new orders-api --directory "$HOME/src/examples" --stack go --http --sql
cd "$HOME/src/examples/orders-api"
baha app plan
baha app up -e dev
baha app status
```

`--directory` selects the parent that receives `orders-api`; the created project is
`$HOME/src/examples/orders-api`. It never writes into your current repository. A path
containing spaces works the same way, because the value stays one quoted argument.

This creates a Go HTTP example with PostgreSQL requirements. The three results below
are separate facts: the scaffold wrote project files, `up` reported Core readiness,
and `status` reports the running application.

```bash
ls "$HOME/src/examples/orders-api"          # scaffold wrote project files
baha app status                             # Core readiness and the application URL
```

Then prove the running application answers. `baha app open --print` emits the
verified HTTPS endpoint and never invents a URL; request its `/healthz`:

```bash
url="$(baha app open --print)"
curl -sS "${url%/}/healthz"
```

A live HTTP response is the last step and is not implied by created files or by Core
readiness alone. Docker and rootless Podman may use different ports.

## What happens on the first run?

A local application without managed capabilities can run without Core. If your application requests SQL, secrets or other managed infrastructure, BaseHarbor uses a compatible installation or requests your consent to set one up. It never silently installs Core during non-interactive execution.

You may be asked for required application secrets, a recovery-file location or a port choice. Secrets are entered without echoing them in the terminal. Creating project files alone does not mean the application is running.

When your deployment policy requires an operator session, complete it before the
application lifecycle and re-check the session:

```bash
baha access login -e dev
baha access whoami -e dev
```

An unconfigured trusted-local `dev` needs no operator login. See
[operator bootstrap](../cli/security-trust.md) for the first-owner setup.

For a separate workstation and Core host, see [Connect a developer workstation](../how-to/remote-workstation.md). First-operator setup and remote node enrollment are separate from this local quick start.

## Next steps

[Application needs](../how-to/application-needs.md) · [Targets](../cli/targets.md) · [Environments](../how-to/environments.md) · [Local, remote and team workflow](../how-to/local-remote-team-workflow.md) · [PostgreSQL](../how-to/postgres.md) · [Backup and restore](../how-to/backup-restore.md) · [CLI reference](../cli/command-index.md)
