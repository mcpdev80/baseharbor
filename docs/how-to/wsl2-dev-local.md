# WSL2 Dev Local Journey

This guide shows how to run BaseHarbor applications in a genuine WSL2 environment on Windows.

## Prerequisites

- Windows 10/11 with WSL2 support
- A registered WSL2 distribution (Ubuntu, Debian, etc.)
- Docker or Podman installed inside WSL2
- Systemd enabled in WSL2 (optional but recommended)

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

### 2. Enable systemd (recommended)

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
wsl --shutdown
```

### 3. Install a container runtime

**Option A: Docker inside WSL2**

```bash
curl -fsSL https://get.docker.com -o get-docker.sh
sudo sh get-docker.sh
sudo usermod -aG docker $USER
```

Log out and back in for group changes to take effect.

**Option B: Docker Desktop integration**

If you have Docker Desktop for Windows installed with WSL2 backend, Docker is automatically available inside WSL2. Verify:

```bash
docker --version
```

**Option C: Podman inside WSL2**

```bash
sudo apt-get update
sudo apt-get install -y podman
```

### 4. Install BaseHarbor CLI

Inside your WSL2 terminal:

```bash
curl -fsSL https://raw.githubusercontent.com/mcpdev80/baseharbor/main/scripts/install.sh | bash
export PATH="$HOME/.local/bin:$PATH"
baha system version
```

## Verify WSL2 environment

BaseHarbor automatically detects WSL2 environments. To verify detection:

```bash
# Check that WSL2 is detected
cat /proc/version | grep -i wsl

# Check systemd (if enabled)
ls /run/systemd/system

# Check Docker availability
docker info

# Or check Podman
podman info
```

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

### Access the application

```bash
url="$(baha app open --print)"
curl -sS "${url%/}/healthz"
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

### Docker not available

If Docker is not detected:

```bash
# Check Docker socket
ls -la /var/run/docker.sock

# Check DOCKER_HOST environment variable
echo $DOCKER_HOST

# For Docker Desktop integration, verify Windows Docker Desktop is running
```

### Permission denied

If you get permission errors with Docker:

```bash
# Add user to docker group
sudo usermod -aG docker $USER

# Log out and back in, or restart WSL2
```

## Limitations

- **Performance:** File I/O on Windows mounts (`/mnt/c/`) is slower than native WSL2 filesystem
- **Networking:** WSL2 uses NAT networking; port forwarding may be needed for external access
- **Systemd:** Some features require systemd, which must be explicitly enabled in newer WSL2 versions
- **Memory:** WSL2 has default memory limits; adjust `.wslconfig` for memory-intensive applications

## Verification Status

The following aspects are documented but **unverified** in genuine WSL2 environments:

- **Real Windows/WSL2 Compose measurements:** Performance metrics and resource consumption in actual WSL2 environments have not been systematically measured. Users should benchmark their specific setup.
- **WSL2 CI runtime:** No WSL2/Windows Actions runner is registered in this repository (the only self-hosted runner is the Linux `baha-k3s-runner-01`), and no compatible hosted image is proven for genuine WSL2 with a real engine. Per the v0.4.29 release rules this runtime lane stays explicitly **unverified**; a skipped job or a native Windows compile is never claimed as WSL2 proof. Focused tests bind the Dev-Local check to the real host (`internal/hostplatform/wsl2_devlocal_test.go`): off genuine WSL2 it must fail closed with typed diagnoses and never pass as WSL2, and the genuine WSL2 branch runs only under GOOS=linux with a real engine. Exclusive Dev-Local cleanup preserving foreign resources is covered by focused ownership tests (`cmd/baha/app_devlocal_cleanup_ownership_test.go`); the broad suite stays on Linux.
- **Capacity limits:** The `.wslconfig` memory/processor limits shown above are examples. Actual available capacity depends on your Windows host configuration and WSL2 settings.

For verified production use, test your specific WSL2 distribution and runtime combination before deployment.

## Next steps

- [Application needs](application-needs.md)
- [Targets](../cli/targets.md)
- [Environments](environments.md)
