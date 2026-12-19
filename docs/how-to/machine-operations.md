# Automate supported operations

`baha app down` and `baseharbor.app.down` share the current consequence plan.
Review affected functions, consumers and retained owner locations before
confirming. Unknown or alternative-less consequences require **Warning** and
two explicit acknowledgements. MCP supplies `provider_change_consent` with the
displayed `plan_id`, `first` and `second`; noninteractive CLI uses the same
bounded JSON object through `BASEHARBOR_PROVIDER_CHANGE_CONSENT`. `--yes` grants
neither stage nor data deletion. Stop retains desired intent, provider bindings
and shared providers for a later `app up`. The structured
`provider_change_result` distinguishes verified runtime/recovery ownership from
consumer effects that remain unverified and partial.

`baha app setup destroy NAME --yes` and `baseharbor.app.setup.destroy` permanently remove
exclusively app-owned data and state. They require the current provider-plan
acknowledgements and separate data-deletion consent. Shared or uncertain data is
preserved and reported.

Use `baha system agent describe -o json` and the MCP client's `tools/list` to inspect current operation IDs, required inputs, safety and approval. On supported local workloads, CLI/stdio can use verified local runtime access without a separate OIDC login, including `test`/`prod` when no operator policy or management consumer requires OIDC. Remote, protected HTTP, tenant-scoped and explicitly managed operation paths retain authenticated operator requirements. File references refer to the execution host where `baha system mcp serve` runs.

## Approve mutating operations

Every approval-gated MCP write follows one explicit approval lifecycle. The generated [MCP registry](../reference/mcp.md) is discovery metadata for safety and policy class, not one uniform `approval` switch: every write path defines its own exact confirmation contract, and the live tool input schema from `tools/list` is the per-tool authority. Two enforcement families cover the current MCP write paths, and both fail closed before any mutation:

- **Per-invocation approval flag.** These tools carry `approval` in the request itself and refuse it when it is missing or false: `baseharbor.app.pull`, `baseharbor.app.setup.destroy`, `baseharbor.app.data.secrets.delete`, `baseharbor.app.data.secrets.identity.rotate`, `baseharbor.app.data.secrets.identity.revoke`, `baseharbor.app.perses.enable`, `baseharbor.app.perses.disable`, `baseharbor.app.perses.remove`, `baseharbor.system.trust.install`, `baseharbor.system.trust.uninstall`, `baseharbor.platform.provider.remove`, `baseharbor.platform.organization.update`, `baseharbor.platform.destroy`, `baseharbor.platform.local.destroy`, `baseharbor.platform.node.connect` and `baseharbor.platform.node.disconnect`. There is no separate pre-call approval step; `baseharbor.app.pull` without `approval` is refused before any source is inspected or pulled.
- **Bound confirmations.** Lifecycle writes enforce their own explicit, bound confirmations instead of an `approval` flag. `baseharbor.env.destroy` previews the retirement plan and requires the exact `confirm_plan` digest that preview returned; permanent deletion additionally requires the separate `confirm_delete_data` consent. `baseharbor.app.up` carries `provider_change_consent` bound to the displayed `plan_id`, `confirm_candidate` bound to the exact repository candidate content digest, and `skip_memory_preflight` as explicit approval for TIGHT host-memory headroom. `baseharbor.app.update` requires an explicit recovery choice: `backup_password_file` for an encrypted pre-update recovery point, or `no_backup=true` to accept the risk. `baseharbor.app.setup.edit` applies only with the fresh provider-consequence consent from its matching propose phase.

1. **Request.** The request carries its own approval or confirmation; there is no separate pre-call approval step and no stored approval token.
2. **Approval.** Approval is per invocation. `approval=true` decides this exact request with its displayed consequences; BaseHarbor stores no approval, caches no decision and replays nothing. One approval authorizes exactly one dispatch.
3. **Validity and expiry.** An approval is valid only inside its own request and expires with it: a later request never inherits an earlier approval, and there is no token to expire or reuse. Bound confirmations keep their own binding instead: `provider_change_consent` is bound to the displayed `plan_id` and a changed plan invalidates it (`stale-impact-consent`); a confirmed repository candidate is bound to its exact content digest (`confirm_candidate`) and changed candidate bytes invalidate the confirmation; an `env.destroy` confirmation is bound to the exact previewed plan digest and a changed plan refuses.
4. **Enforcement.** The gate runs server-side, fail-closed, before any mutation: a missing or false `approval` returns the typed `approval_required` error with remediation, and a stale or mismatched bound confirmation refuses the same way (`baseharbor.env.destroy` previews the plan first and returns it without mutating; `baseharbor.app.update` reports cause `recovery_choice_required`); no execution starts in either case.
5. **Retry and ambiguous outcomes.** A retry is a new request: it must carry its own `approval=true` or confirmation again after review and is refused again if it does not. A confirmed failure before any effect follows the approval policy and may be resubmitted as a fresh reviewed request. When execution may have started but the outcome is unknown, do not re-dispatch under the same approval: reconcile the actual state with read operations such as `baseharbor.app.status`, `baseharbor.app.show` or `baseharbor.app.doctor`, or stop safely. BaseHarbor never dispatches a second execution under an earlier approval.

## Create and inspect an application

The CLI creates intent without starting containers:

```bash
baha --no-input app setup register orders --sql --json
baha --no-input app show orders --json
baha --no-input app list --json
```

Equivalent MCP calls use these names and arguments:

```json
{
  "name": "baseharbor.app.setup.register",
  "arguments": {
    "intent": {
      "Version": 1,
      "Name": "orders",
      "Environment": "dev",
      "Services": {"SQL": true}
    }
  }
}
```

Omit `ApplicationID`: BaseHarbor generates and persists the identity during authorized creation and returns it in the result. Client-supplied IDs are rejected before mutation. Discovery shows the exact authoring schema property names. Inspect the result with `baseharbor.app.show`, arguments `{"name":"orders"}`. Creation never replaces existing intent.

For a repository, use deterministic `baha app setup init orders --sql --json`, or `baseharbor.app.setup.init` with `repository` and complete `intent`. Existing repository deployment inputs use `baseharbor.app.setup.configure` with explicit `hostname`, `tls_mode` and, for existing TLS, `certificate_directory`; ambiguous or missing inputs produce errors rather than prompts.

## Adopt and validate detected HTTPS exposure

For the reference demo:

```bash
git clone https://github.com/mcpdev80/baseharbor-demo.git
cd baseharbor-demo
git checkout b2b2a91cb8a78aa180abd8ca90f61b3b42cd5d63
baha app setup inspect .
baha --no-input app setup init --quick --json
baha app preflight --json
```

Quick init includes the detected `demo-app` HTTPS exposure on container port 8080. If a labeled workload has multiple target ports, adoption stops before writing; select an explicit exposure contract. Preflight also checks runtime availability and workload security, so it requires a usable selected runtime for a full pass.

Running quick init again reports the existing manifest without changing its stable identity or accepting newly detected capabilities. Review repository evolution and edit the existing `exposure.http` entries explicitly; `baha app setup init` configures deployment inputs after the contract exists.

## Map a multi-repository workspace

Inside the repository with `baseharbor.yaml` and an `api` component:

```bash
baha --no-input app source init \
  --source backend=https://github.com/acme/api.git \
  --component api=backend -o json
baha --no-input app source map backend "$HOME/src/api" -o json
baha --no-input app source list -o json
```

MCP `baseharbor.app.source.init` accepts typed `sources` and `components`; `baseharbor.app.source.map` accepts `source` and `path`. Local checkout paths stay in local workspace state, separate from portable source identity. The checkout must exist; replace the illustrative Git URL and path with your repository.

## Set a protected secret

Apply a repository application with managed secrets first. Create the protected input file with an operator-owned secret manager or secure editor, then restrict its permissions:

```bash
chmod 600 /secure/orders-api-token
baha --no-input app data secrets set API_TOKEN --file /secure/orders-api-token --json
baha --no-input app data secrets list --json
```

MCP `baseharbor.app.data.secrets.set` uses `{"key":"API_TOKEN","file":"/secure/orders-api-token"}` in the current repository. It reads the protected regular file after authorization and secret-scope validation. Results contain metadata only. Delete through `baseharbor.app.data.secrets.delete` with `{"key":"API_TOKEN","approval":true}` after reviewing the intended deletion. TLS material uses `baseharbor.app.data.secrets.tls-set` with `certificate_file` and protected `private_key_file`.

`baseharbor.app.data.env` always masks credentials, including unknown provider fields. `baseharbor.app.data.services` returns host/port/database/username metadata without passwords or credential-bearing URIs. Interactive database clients remain operator-local.

## Review and install public host trust

Once the managed-local issuer is ready:

```bash
baha --no-input system trust status --json
baha --no-input system trust export --output /tmp/baseharbor-public-ca.pem --json
baha --no-input system trust install --yes --json
```

MCP `baseharbor.system.trust.status` inspects public CA trust, `baseharbor.system.trust.export` writes a new public CA file, and `baseharbor.system.trust.install` requires `approval=true`. Installation affects the MCP execution host. External/operator-owned PKI is never claimed or installed as BaseHarbor-owned trust. No private issuer keys leave the provider.

## Operate the control plane

`baseharbor.platform.local.up` accepts explicit `postgres_port`, `openbao_port` and protected `recovery_file`. It retains host memory and port preflight. Inspect with `baseharbor.platform.local.status` and `baseharbor.platform.local.doctor`; reconverge existing configuration through `baseharbor.platform.local.repair`; stop owned resources through `baseharbor.platform.local.down` without deleting persistent data.

`baseharbor.platform.secrets.bootstrap`, `baseharbor.platform.secrets.unseal` and `baseharbor.platform.secrets.rotate` use a protected recovery-file reference, never a key/token in tool arguments. `baseharbor.platform.secrets.status` reports initialization, seal and manager readiness only.

Destruction is separate: `baseharbor.platform.local.destroy` requires explicit approval and refuses active application-owned bindings. `baseharbor.platform.destroy` authorizes every discovered registered deployment before any cleanup and requires explicit approval; it preserves external application source/data. Review the full intended scope before invoking it.

## Test an external provider

Pin the public module version or immutable tested source commit in your own Go module. Implement the isolated hooks documented by the [public conformance profile](../spec/provider-conformance-v1.md), then run:

```go
report := provider.RunFull(ctx, target)
if err := provider.WriteJSON(os.Stdout, report); err != nil {
    os.Exit(2)
}
os.Exit(provider.ExitCode(report))
```

The full suite checks lifecycle, drift, outage, malformed binding, verification failure, recovery and ownership-safe destroy. Missing fixture hooks fail the suite. A conformance pass does not mean the publisher is trusted: [artifact verification and trust policy](../spec/extension-artifact-trust-v1.md) remain independent results.
