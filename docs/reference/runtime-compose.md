# Local control-plane runtime

BaseHarbor's current operational control plane is local-first and owned by the effective Target. The v0.4.21 reference realization is member-redundant inside one runtime host: PostgreSQL and OpenBao use provider-native HA, while host-failure tolerance remains explicitly unsupported on single-host Docker/Podman.

## Services

`baha platform local up` materializes the BaseHarbor runtime definition and starts:

- PostgreSQL 18 as a three-member Patroni/Spilo cluster with etcd coordination and a stable HAProxy endpoint;
- OpenBao 2.7.x as three HA members backed by PostgreSQL HA and a stable HAProxy API/UI endpoint.

Only the stable logical endpoints bind to loopback by default; member identities remain runtime-internal.

Docker executes the generated runtime through Docker Compose. Podman consumes the same Compose-based runtime model, renders native Quadlet units, and manages them through rootless `systemd --user`. BaseHarbor does not require `podman-compose` for the Podman lifecycle.

The managed control-plane containers are hardened runtime components rather than privileged bootstrap helpers. PostgreSQL and OpenBao run with explicit non-root identities, read-only root filesystems, all Linux capabilities dropped and `no-new-privileges`. Only the paths that must remain writable are exposed as dedicated volumes or tmpfs mounts.

OpenBao 2.7 starts directly on its final storage model: a dedicated `openbao` database and least-privilege `openbao` login inside the existing BaseHarbor PostgreSQL control-plane provider. No separate Raft lifecycle and no compatibility path for unreleased `storage.file` state are retained.

The initial control-plane bootstrap is TLS-only. BaseHarbor creates short-lived bootstrap trust for PostgreSQL and OpenBao, provisions the dedicated OpenBao database/user during first PostgreSQL initialization, and starts OpenBao with PostgreSQL `verify-full`. After OpenBao PKI is ready, BaseHarbor rotates both control-plane services onto managed PKI material.

OpenBao terminates HTTPS natively. OpenBao 2.7 `tls_auto_reload` is enabled for listener certificate rotation; PostgreSQL certificate rotation is reconciled independently because PostgreSQL copies its private key into an owner-only tmpfs path at process start.

Credential-bearing files are owner-only. Generated PostgreSQL credentials, the dedicated OpenBao storage credential and selected ports are preserved across subsequent starts.

## Commands

```bash
baha platform local up
baha platform local status
baha platform local doctor
baha platform local down
```

`baha platform local status` reports actual readiness, not only whether containers are alive.

## OpenBao lifecycle

OpenBao does not run with a static development root token.

```bash
baha platform secrets status
baha platform secrets bootstrap --recovery-file /secure/off-host/openbao-recovery.json
baha platform secrets status
```

Bootstrap initializes the shared Shamir seal state, unseals all OpenBao HA members, enables the `baseharbor/` KV v2 mount and AppRole auth, creates and verifies the restricted BaseHarbor manager identity, then revokes the initial root token.

After a restart, the normal path is simply:

```bash
baha platform local up
baha platform secrets status
```

`baha platform local up` uses the recovery-file path persisted for the effective Target. The recovery material remains operator-held outside normal BaseHarbor state. `baha platform local up --recovery-file PATH` remains the explicit override when the file was moved or a custom location should be used.

Automatic KMS/HSM/transit unseal is a future deployment profile. The current local HA realization still requires operator-held recovery material after member/process restarts that leave OpenBao sealed.

## Scope

The current control plane provides member/process continuity and rolling maintenance within one runtime host. It does **not** claim runtime-host failure tolerance, public network exposure, Kubernetes deployment or KMS/HSM automatic unseal. Those remain separate deployment/architecture concerns.