# Dev Local on Apple Silicon

Use the native arm64 BaseHarbor CLI with Docker Desktop or a rootless Podman Machine on the same Mac. The engine runs Linux workloads in its own VM.

## Prepare the workspace

Install the native CLI from the [release downloads](https://github.com/mcpdev80/baseharbor/releases/tag/v0.4.29). Verify the Darwin arm64 archive against the published checksums. Install [Go](https://go.dev/doc/install) for the local lifecycle lock probe and [ORAS](https://oras.land/docs/installation/) for runtime image verification. Keep both tools on `PATH`.

Create a dedicated directory for the project, BaseHarbor state, and recovery files. Use the same state directory every time you manage this installation.

```bash
dev_root="$HOME/baseharbor-dev"
mkdir -p "$dev_root"
chmod 700 "$dev_root"
export BASEHARBOR_STATE_DIR="$dev_root/state"
baha system version
```

Clone or create your application under that directory. Use a separate state directory if you switch between engines.

## Docker Desktop

Install and open the signed Docker Desktop app, including its Docker CLI and Compose plugin. In **Settings → Resources**, set a disk usage limit and apply your changes. In **File sharing**, share the dedicated workspace. Remove any share that contains the Docker Desktop socket directory, including a share of your entire home directory. Keep shares needed by other workloads only if they exclude the socket directory. [Docker Desktop settings](https://docs.docker.com/desktop/settings-and-maintenance/settings/)

In the same macOS terminal, select the per-user Docker Desktop socket and check that Docker Desktop answers.

```bash
unset DOCKER_CONTEXT
export DOCKER_HOST="unix://$HOME/.docker/run/docker.sock"
docker info --format '{{.OperatingSystem}}'
docker compose version
baha platform local doctor --json
```

Before first start, Doctor should show a verified Docker endpoint. The daemon reports rootful mode inside Docker Desktop's Linux VM. BaseHarbor verifies this exact local VM and its user-owned socket before it accepts first start.

## Podman Machine

Use a rootless AppleHV Machine with the workspace mounted at the same path inside the guest. The example uses an 8 GiB VM. Adjust its CPU, memory, and disk for the applications you plan to run. [Podman Machine setup](https://docs.podman.io/en/latest/markdown/podman-machine-init.1.html)

```bash
unset CONTAINER_HOST CONTAINER_CONNECTION
podman machine init --provider applehv --rootful=false --memory 8192 \
  --disk-size 50 --volume "$dev_root:$dev_root" baha-dev
podman machine start baha-dev
podman system connection default baha-dev
podman info --format '{{.Host.Security.Rootless}}'
baha target new podman-local --runtime-provider podman \
  --access local-podman --reference local --default
baha platform local doctor --json
```

Use the Machine's rootless connection, which reports `true`. For an existing Machine, verify that it mounts the workspace and select its rootless connection before registering the BaseHarbor Target.

## Start Core and run a project

```bash
baha platform local up --yes
baha platform local doctor --json
baha system trust export --output ./baseharbor-dev-ca.pem
```

Wait for Core to report ready. Verify that the development hostnames resolve to loopback. Inspect the exported CA and trust it manually in your user keychain before using the browser sign-in. For individual terminal requests, use `curl --cacert ./baseharbor-dev-ca.pem`. [Local development trust](../cli/security-trust.md)

```bash
baha access tenant init -e dev
baha access whoami
```

Enroll the first operator using **Managed/shared Keycloak** and complete browser sign-in. Follow the [Core workflow](../cli/core.md) for tenant setup.

For a new repository, follow the [first application guide](../tutorials/getting-started.md). In an existing repository, inspect it with `baha app setup inspect .`, then use `baha app setup init`, `baha app plan`, and `baha app up`. Verify readiness with `baha app doctor` and use `baha app open --print` to see the development HTTPS URL.

Use `baha app setup destroy NAME` to retire one application. Use `baha platform destroy` to retire the dedicated installation after reviewing the affected Targets and data. For Podman, stop the Machine after BaseHarbor cleanup.
