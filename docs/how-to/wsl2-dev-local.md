# WSL2 Dev Local Journey

This guide shows how to run BaseHarbor applications in a genuine WSL2 environment on Windows.

## Prerequisites

- Windows 10/11 with WSL2 support
- A registered WSL2 distribution (Ubuntu, Debian, etc.)
- Rootless Docker Engine with Compose V2 inside the WSL2 distribution
- Systemd enabled inside the WSL2 distribution

## Installation in WSL2

### 1. Install WSL2 and a distribution

Open PowerShell as Administrator:

```powershell
wsl --install
```

This installs WSL2 and Ubuntu by default. To install a specific distribution:

```powershell
wsl --list --online
wsl --install -d <DistributionName>
```

### 2. Enable systemd

Inside your WSL2 distribution, edit `/etc/wsl.conf`:

```bash
sudo nano /etc/wsl.conf
```

Add:

```ini
[boot]
systemd=true
```

Then restart WSL2 from PowerShell:

```powershell
wsl --terminate <DistributionName>
```

### 3. Install Rootless Docker Engine

If you use Docker Desktop elsewhere, choose a WSL2 distribution with Desktop integration disabled for this setup. Install Docker Engine with Compose V2 in the Linux distribution, then follow [Docker's rootless setup](https://docs.docker.com/engine/security/rootless/) to configure a daemon for your Linux user. Run the following in the WSL2 terminal as that user.

```bash
systemctl --user start docker.service
unset DOCKER_CONTEXT
export DOCKER_HOST="unix://${XDG_RUNTIME_DIR:?Start a WSL2 user session}/docker.sock"
socket="${DOCKER_HOST#unix://}"
test -S "$socket" && test -O "$socket" && test ! -L "$socket"
docker info --format '{{json .SecurityOptions}}'
docker compose version
```

The Docker security options must include `name=rootless`. Keep this socket selection in the same terminal when running BaseHarbor commands. If `systemctl --user` fails, verify [systemd and the user session in WSL2](https://learn.microsoft.com/en-us/windows/wsl/systemd) first.

The standard Docker Desktop WSL integration exposes a rootful daemon. A fresh BaseHarbor bootstrap refuses that daemon even when `docker info` works from WSL2. To connect from WSL2 to an existing Core, follow [workstation onboarding](remote-workstation.md).

### 4. Install BaseHarbor CLI

Inside your WSL2 terminal:

```bash
curl -fsSL https://raw.githubusercontent.com/mcpdev80/baseharbor/main/scripts/install.sh | bash
export PATH="$HOME/.local/bin:$PATH"
baha system version
```

## Check the runtime and start the local Core

Run `wsl --list --verbose` in PowerShell to verify the distribution is running as WSL version 2. Run the following in the same WSL2 session with the socket selection above.

```bash
baha platform local doctor --json
baha --no-input platform local up --yes
baha platform local doctor --json
```

Before starting Core, check that Doctor reports the selected socket as verified and Docker mode as `rootless`. On a fresh installation, Docker can be ready before Core is ready. For first tenant owner enrollment, follow the [Core setup guide](../cli/core.md).

### Resolve the development hostnames

Inside the WSL2 distribution, confirm that the default identity and example application names resolve to loopback:

```bash
getent ahostsv4 auth.baha.localhost
getent ahostsv4 myapp.baha.localhost
```

If the distro has no result for either name, use `sudoedit /etc/hosts` inside that distro to add only the missing names at `127.0.0.1`. For example, when both are missing:

```text
127.0.0.1 auth.baha.localhost myapp.baha.localhost
```

For the reference Demo, use `demo.baha.localhost` in place of `myapp.baha.localhost`. Verify resolution before enrolling the first tenant owner. Remove only the entries you added when you retire the local environment. For browser and curl trust, follow [managed local CA setup](../cli/security-trust.md).

## Run a Dev Local application

### Create a new application

```bash
mkdir -p ~/src/examples
baha app setup new myapp --directory ~/src/examples --stack go --http
cd ~/src/examples/myapp
```

### Plan and deploy

```bash
baha app plan
baha app up -e dev
baha app status
```

### Inspect the running containers

Use the same WSL2 terminal and keep the `DOCKER_HOST` from step 3. These commands show the selected rootless engine, its containers and the BaseHarbor binding:

```bash
docker info --format '{{json .SecurityOptions}}'
docker ps
docker compose ls
baha platform local doctor --json
```

Look for `name=rootless` in Docker and the same user-owned socket in Doctor. The Docker Desktop dashboard shows the Desktop daemon. It can stay empty while the separate Rootless Docker Engine in your WSL2 distribution is running BaseHarbor.

App cleanup leaves Core running. For a daemon dedicated to this walkthrough, `docker ps -a` will be empty after both the application and its local Core have been removed.

### Access the application

```bash
url="$(baha app open --print)"
curl -fsS "${url%/}/healthz"
```

## Remove only the application's resources

To remove only this application's resources and leave the rest of the Target untouched:

```bash
# Stop the runtime, preserving data for reactivation
baha app down myapp

# Permanently remove the application and its exclusively owned data
baha app setup destroy myapp --yes
```

Compare the footprint before and after: `baha app footprint show myapp` reports the application's owned resources; after removal the application footprint is gone while other applications and Target services remain untouched.

Note: `baha system cleanup` is a different, platform-level operation that removes this Target's owned workstation hosts and CA trust. It is not application cleanup and must not be used for this purpose.

## Windows mount points

Files in Windows drives are accessible from WSL2 under `/mnt/`:

- `C:` drive → `/mnt/c/`
- `D:` drive → `/mnt/d/`

BaseHarbor detects these mount points automatically. You can place your project files in Windows and access them from WSL2:

```bash
# From WSL2
cd /mnt/c/Users/YourName/projects/myapp
baha app up
```

**Note:** For better performance, keep project files inside the WSL2 filesystem (e.g., `~/projects/`) rather than on Windows mounts.

## Capacity and resource inspection

BaseHarbor has no dedicated capacity command. Capacity admission consumes the selected engine and its actual constraints, and the memory preflight runs as part of `baha app up`. Before a mutation, validate the application and inspect its footprint:

```bash
baha app preflight myapp
baha app footprint show myapp
```

`baha app footprint show` reads the authoritative Target-bound footprint without changing resources.

WSL2 has configurable resource limits. To adjust:

Create `%USERPROFILE%\.wslconfig` on Windows:

```ini
[wsl2]
memory=4GB
processors=2
```

Then restart WSL2:

```powershell
wsl --shutdown
```

## Troubleshooting

### WSL2 not detected

If BaseHarbor doesn't detect WSL2:

```bash
# Verify WSL2 kernel
cat /proc/version

# Should contain "microsoft-standard-WSL2" or "wsl2"
```

### Systemd not running

If systemd is not running:

```bash
# Check if systemd is enabled
ls /run/systemd/system

# If missing, enable in /etc/wsl.conf and restart WSL2
```

### Check the Docker socket

Compare the endpoint and mode reported by `baha platform local doctor --json` with the rootless socket from step 3. If it selected Docker Desktop or `/var/run/docker.sock`, check whether `DOCKER_CONTEXT` is set or an explicit Docker endpoint is configured on the Target. The [Docker Target documentation](../cli/targets.md) explains selection precedence.

## Limitations

- **Performance:** File I/O on Windows mounts (`/mnt/c/`) is slower than native WSL2 filesystem
- **Networking:** WSL2 uses NAT networking; port forwarding may be needed for external access
- **Systemd:** Some features require systemd, which must be explicitly enabled in newer WSL2 versions
- **Memory:** WSL2 has default memory limits; adjust `.wslconfig` for memory-intensive applications

## Verification Status

**WSL2 CI scope:** The release workflow imports a genuine WSL2 guest, starts an isolated Docker daemon, runs a container, and checks that Doctor identifies the same daemon. This covers the engine and host detection. Fresh rootless Core bootstrap and deployment of a demo require separate evidence. See [platform support](../reference/platform-support.md) for the current status.

The following aspects are documented but **unverified** in genuine WSL2 environments:

- **Real Windows/WSL2 Compose measurements:** Performance metrics and resource consumption in actual WSL2 environments have not been systematically measured. Users should benchmark their specific setup.
- **Capacity limits:** The `.wslconfig` memory/processor limits shown above are examples. Actual available capacity depends on your Windows host configuration and WSL2 settings.

For verified production use, test your specific WSL2 distribution and runtime combination before deployment.

## Next steps

- [Application needs](application-needs.md)
- [Targets](../cli/targets.md)
- [Environments](environments.md)
