<h1 align="center">BaseHarbor</h1>

<h2 align="center">One application contract. Replaceable infrastructure.</h2>

<p align="center">
  <a href="https://github.com/mcpdev80/baseharbor/releases">
    <img src="https://img.shields.io/github/v/release/mcpdev80/baseharbor?display_name=tag&sort=date" alt="GitHub Release">
  </a>
  <a href="https://mcpdev80.github.io/baseharbor/">
    <img src="https://img.shields.io/badge/docs-GitHub%20Pages-0068E9" alt="GitHub Pages">
  </a>
  <a href="https://github.com/mcpdev80/baseharbor-demo">
    <img src="https://img.shields.io/badge/demo-baseharbor--demo-6f42c1" alt="BaseHarbor Demo App">
  </a>
  <a href="CONTRIBUTING.md">
    <img src="https://img.shields.io/badge/contributing-welcome-2ea44f" alt="Contributing">
  </a>
  <a href="LICENSE">
    <img src="https://img.shields.io/github/license/mcpdev80/baseharbor" alt="License">
  </a>
</p>

## The problem

You want to build an app. First, you have to configure databases, networking,
secrets, TLS, login, backups and monitoring.

BaseHarbor is a CLI that provisions, connects and verifies the infrastructure
your app needs — on your own machines, using standard protocols and libraries.

## If you know Terraform, you already understand BaseHarbor

Terraform describes infrastructure resources. BaseHarbor describes
**application needs**: SQL, cache, secrets, storage, login or HTTPS.

Declare the needs, review the plan, apply it and verify the result.
Provider choices live in Target bindings, keeping application intent portable.

```yaml
version: 1
app:
  name: my-app
  environment: dev
services:
  sql: true
```

## What you get

- **Start or adopt an app** — use existing repositories and normal ecosystem tooling.
- **Only the services you need** — selected capabilities plus genuine dependencies.
- **Connected services** — databases, cache, messaging, storage, secrets, identity and observability.
- **Protected access** — TLS, scoped credentials and explicit trust boundaries.
- **Verified lifecycle** — plan, apply, inspect, stop, recover and remove with ownership checks and concrete consequences.
- **Your infrastructure** — Docker and rootless Podman (Quadlet).
- **Standard application interfaces** — database drivers, S3, OIDC and OTLP; no BaseHarbor SDK.

## A CLI first — agent-ready if you want it

BaseHarbor works deterministically without AI. Use it directly, or let an agent
use the same structured operations through JSON and MCP.

```bash
baha app setup init
baha app up
baha app status
```


## Install

The installer verifies the binary it just placed. If your first shell does not
know the install directory yet, it prints the one line that adds it:

```bash
curl -fsSL https://raw.githubusercontent.com/mcpdev80/baseharbor/main/scripts/install.sh | bash
export PATH="$HOME/.local/bin:$PATH"
baha system version
```

`baha system version` answers from `~/.local/bin/baha`, the binary the installer
verified. Use that exact path instead whenever an older `baha` appears earlier in
your `PATH`. A custom install directory works the same way: set
`BASEHARBOR_INSTALL_DIR` before the installer and export that directory.

## Learn more

[Getting started](https://mcpdev80.github.io/baseharbor/tutorials/getting-started/) ·
[What's new in v0.4.27](docs/releases/v0.4.27.md) ·
[Documentation](https://mcpdev80.github.io/baseharbor/) ·
[Releases](https://github.com/mcpdev80/baseharbor/releases)

## Project status

BaseHarbor is pre-v1. Published versions and installation binaries are available
in the [GitHub releases](https://github.com/mcpdev80/baseharbor/releases).
Docker and Podman runtimes are implemented; Kubernetes and OpenShift runtimes
are planned. See the documentation for supported paths and current limits.

## License

Apache License 2.0. See [LICENSE](LICENSE).
# Test
