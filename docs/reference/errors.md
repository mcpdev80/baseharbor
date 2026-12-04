# Errors and outcomes

BaseHarbor uses typed outcomes so humans and agents can distinguish different failure classes.

Important semantic outcomes include:

- unsupported;
- unverifiable;
- denied / not authorized;
- conflict;
- foreign ownership;
- degraded;
- failed verification.

Errors should be actionable and secret-safe.

Machine interfaces return structured error envelopes. Human CLI rendering may add context, but it must not change the underlying semantic result.

## Remediation classes

The current classifier emits one of these declared values for `remediation_class`. Free-sentence guidance belongs in `next`, never in the class:

| Class | Meaning |
| --- | --- |
| `requires_developer_input` | A developer must supply or correct application input (configuration, secret, workload or source selection). |
| `requires_operator_action` | The operator must act on this host or Target outside the failed command (start a runtime, fix reachability or capacity). |
| `requires_operator_approval` | The operation needs an explicit operator approval or acknowledgement before it may proceed. |
| `requires_host_capacity` | The host lacks the verified capacity the mutation requires; free capacity or approve the tight-headroom case. |
| `requires_runtime_provider_work` | The selected runtime provider has not implemented this capability; no operator action makes it succeed. |
| `operator_review` | The error cannot be safely retried automatically; an operator must review the indicated source, policy, ownership or state evidence and resolve the issue before retrying. This includes partial, ambiguous or damaged state. |

CLI and MCP operator-session denials carry the canonical `next` vocabulary naming `baha login -e ENV` for the selected Target/environment. Provider/runtime credential errors retain their existing `next` guidance.
