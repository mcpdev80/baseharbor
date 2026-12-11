# Lane handoff: safe seat release after completed work

Card 0428-354 (`t-20261129-handoff-seat-release`) adds the handoff boundary that
releases a worker's execution slot after completed work is durably handed over,
while review and Hosted CI continue independently. The mechanism is
coordination tooling; it is not part of the product application surface.

## Entry point

The real `baha` binary exposes one hidden machine entry:

```text
baha --baseharbor-lane-handoff [END_FILE]      # END_FILE omitted: read stdin
BASEHARBOR_LANE_STATE_DIR=<coordinator lane state directory>
```

It runs in the worker worktree (the current directory), reads one END packet,
validates it against the real worktree and lane state, and prints the canonical
receipt JSON on stdout. Exit codes: `0` completed or idempotent repeat, `1`
fail-closed rejection or state failure, `2` usage or configuration error. Like
the other hidden machine entry (`--baseharbor-hosts-write`) it is intentionally
absent from the user command surface, help, docs nav and MCP.

## END packet

Schema `baseharbor.lane-handoff-end/v1`; every field is required and strictly
typed (unknown fields, trailing data and malformed values are rejected):

| Field | Contract |
| --- | --- |
| `job_id` | bounded, whitespace-free dispatcher job identity |
| `card_id` | published card shape `NNNN-NNN` |
| `branch` | the full `refs/heads/...` branch of the candidate work |
| `candidate_sha` | exact 40-character lowercase commit SHA |
| `session_id` | one bounded session identity (missing or ambiguous fails closed) |
| `followup.pull_request` | PR number when one exists |
| `followup.reason` | explicit reason when no PR exists |
| `followup.evidence` | required evidence reference |
| `followup.monitor` | required monitor reference |

## Lane state directory

Coordinator-owned, outside every handed-off worktree (writing state inside the
worktree would dirty the work being verified):

```text
slots/     <slot-id>.json   held or released execution slot records
receipts/  <card>--<sha>.json   one durable receipt per handed-off identity
rejected/  <card>--<sha>--<code>--<nanoseconds>.json   rejected attempts
```

Slot records (`baseharbor.lane-handoff-slot/v1`) are provisioned by the
coordinator before dispatch and carry card and session identity. The handoff
resolves exactly one held slot for the presented card+session identity; a
released slot completes a handoff only idempotently with a matching receipt.

## Guarantees

- The receipt preserves the job/card identity, the full `refs/heads/...`
  branch, the exact candidate SHA and the session ID, plus the follow-up data
  verbatim.
- The execution slot is released exactly once (held → released transition);
  review and Hosted CI are never waited for and never retain the slot.
- Missing or invalid END data, dirty work, branch/SHA mismatch and missing or
  ambiguous session identity fail closed: the worktree is never mutated, the
  slot stays held, and a durable rejection record identifies the attempt and
  retains its follow-up data.
- Repeating a valid handoff is idempotent: the same identity and receipt are
  retained and the slot is not released again. Injected state failures (for
  example an unwritable state subdirectory) retain work and slot so the retry
  completes the retained handoff without rewriting its receipt.

## Qualification

The integrated runner in `cmd/baha/lane_handoff_subprocess_test.go` builds the
real `baha` CLI and drives the entry as a child process through the successful
full handoff, every fail-closed case, idempotent repeats, injected failures
with retained work and slot, and review/Hosted-CI independence. The domain
unit tests live in `internal/shared/lane_handoff_test.go`. Per card 0428-354
this is qualification evidence for the candidate only: the hosted Release
Source Preflight on the exact candidate SHA supplements it, and neither
expands repository-wide required gates.
