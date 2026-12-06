# Escalation envelope

The envelope is the JSON body of an ask. Send it with the MCP tool `acdm_ask`, or on stdin with `acdm ask --file -` (also `acdm submit`). Unknown top-level keys are rejected. Exactly one JSON object is allowed.

## Fields

| Field | Type | Required | Limits and rules | Meaning |
| --- | --- | --- | --- | --- |
| `idempotency_key` | string | yes | 1 to 256 characters; unique per (node, project) | Identifies the ask across retries. See Idempotency. |
| `project` | string | yes | Non-empty; must be `"default"` or a configured project | Routes the ask to that project's policy and mode. |
| `question` | string | yes | Non-empty; at most 8 KiB | The decision, self-contained. |
| `kind` | string | no | Default `"decision"` | Free string matched by packs. See Kinds. |
| `recommendation` | string | no | | Your concrete recommendation. Required by builtin packs for reserved classes. |
| `default` | string | no | | What happens if nobody answers. Make it safe; usually a hold. |
| `deadline` | string | no | RFC3339 in UTC (`Z` or `+00:00`) | After this time the ask expires. |
| `subject` | object | no | `{"key": string, "url": string}` | Work item identity. Used to deduplicate surfaces and detect bounce loops. `url` also counts as a link. |
| `asker` | object | no | `{"id": string, "kind": "agent"\|"member"\|"cron", "host": string}`; `kind` is validated | Who is asking. Helps bounce-loop tracking and audit. |
| `evidence` | object | no | Map of string keys to values (strings, numbers, booleans, lists) | Facts the packs check. See Evidence keys. |
| `classes_claimed` | string[] | no | | Hints that can only add reserved classes; they never remove one the floor detected. |
| `p0` | boolean | no | Default `false` | Urgent. Skips bounce and channel `max_open` caps. Use only for an active incident. |
| `supersedes` | string | no | A prior `escalation_id` or `idempotency_key` | Withdraws that prior ask atomically before routing this one. Use when the earlier question is no longer the right one. |
| `preferred_handle` | string | no | Surface handle or thread URI | Asks the front-door surface to use a specific thread. |
| `callback` | object | no | `{"type": "wait"}` (default) or `{"type": "exec", "preset": ..., "argv": [...], "env": {...}, "notify_routed": bool}` | How the result is delivered to the asker. `wait` serves the result to `acdm ask --wait`, `acdm await`, or an idempotent resubmit. |

Size limits: `question` at most 8 KiB. The whole envelope, in canonical JSON, at most 32 KiB. Larger bodies get HTTP 413.

## Kinds

- `decision` (default): a choice between options, answered by the human or the judge.
- `human_gate`: a go or no-go gate. Builtin `homelab` treats `human_gate` and `ui_approval` as blocking kinds.
- `ui_approval`: approval of a user-facing change. Builtin `swe-ops` classes `user_visible` when the kind is `ui_approval`.

Kinds are free strings. Packs and policy decide what they mean. Use the kind the operator configured. Use `decision` if unsure.

## Evidence keys

Builtin packs read these keys from `evidence`. Custom keys are kept, but the builtin packs do not check them.

Prerequisites look in `evidence` first. `recommendation` falls back to the top-level field, and `links` falls back to `subject.url`.

| Key | Type | Read by | Must contain |
| --- | --- | --- | --- |
| `recommendation` (top-level or evidence) | string | spend, deletion, access, customer_comms, user_visible | A recommendation the approver can accept in one tap. Phrases such as "I recommend", "I'd go with", "my call", "go with". Bare "proceed", "ship" or "deploy" does not count. |
| `links` (evidence) or `subject.url` | string or list | spend, deletion, access, customer_comms, user_visible | At least one `http(s)://` URL. Inline the concrete facts; do not point at "the material". |
| `cost` | string | spend | A USD amount such as `$120/day` or `$1,500 one-time`. Give per day for recurring spend. |
| `blast_radius` | string | spend | The blast radius and the rollback. Words such as "rollback", "revert", "kill switch", "reversible", "impact" or "affects". |
| `command` | string | access | The exact command, in backticks (at least 4 characters), or a `$` prompt line, or a line indented four spaces, or a `gcloud`, `gh`, `kubectl`, `terraform` or `aws` command. |
| `deny_test` | string | access | Evidence that what should stay denied stays denied: "denied", "stays denied", "403", "negative test", "cannot read". |
| `renders` | string or list | user_visible | Screenshots or recordings: words such as "screenshot", "render", "recording", or a `.png`, `.jpg`, `.gif`, `.webp`, `.mp4` or `.mov` reference. |

Pack classes and their requirements in the builtin packs:

| Pack | Class | Detects | Requires |
| --- | --- | --- | --- |
| `minimal` | `destructive`, `credentials`, `spend` | Keyword and amount patterns | Nothing extra |
| `swe-ops` | `spend` | Money thresholds (over $50/day recurring or $500 one-time), purchases, commitments | `recommendation`, `links`, `cost`, `blast_radius` |
| `swe-ops` | `deletion` | Delete, purge, drop or wipe on data, tables, backups, records | `recommendation`, `links` |
| `swe-ops` | `access` | IAM, credentials, secrets, keys, tokens, sudo, workflow files, branch protection | `recommendation`, `links`, `command`, `deny_test` |
| `swe-ops` | `customer_comms` | Messages or notices to customers, users, the community | `recommendation`, `links` |
| `swe-ops` | `user_visible` | UI, UX, onboarding, paywall, pricing, rollout to users | `recommendation`, `links`, `renders` |
| `homelab` | `sudo_system`, `network_firewall`, `purchase`, `data_loss` | sudo or service changes, firewall or port changes, purchases, destructive data ops | Nothing extra |

Prerequisite messages tell you what is missing. Read them in `judged.missing` after a bounce.

## Idempotency and supersedes

Scope: `(project, idempotency_key)`, per node.

- **Same key, identical body:** returns the existing escalation and its current state. Nothing is created. Use this for retries after a timeout.
- **Same key, different body:** HTTP 409 `idempotency_conflict`. The CLI prints the error and exits 1. Do not change the body under an old key. Use a new key.
- **Comparison:** the whole envelope is compared in canonical form (key order and whitespace do not matter; any value change does).
- **Bounced asks:** a bounced ask is closed. Resubmit with a new `idempotency_key`.
- **`supersedes`:** names a prior `escalation_id` or `idempotency_key`. The prior ask is withdrawn (closed as `withdrawn`, no callback) and its deliveries are withdrawn, in the same step that routes the new ask.

## Example

```json
{
  "idempotency_key": "payments-svc:drop-legacy-ledger:9b2e41",
  "project": "default",
  "kind": "decision",
  "question": "Drop the legacy_ledger table in production (2.3 TB, no reads in 30 days per the audit query)? Migration 0412 waits on this.",
  "recommendation": "Approve after a snapshot. Take the snapshot, then drop in the next maintenance window. Rollback: restore the snapshot, about 40 minutes.",
  "default": "Hold. Keep the table and leave migration 0412 on its branch.",
  "subject": {"key": "payments-svc#412", "url": "https://github.com/example/payments-svc/pull/412"},
  "asker": {"id": "claude-code:payments-svc", "kind": "agent", "host": "build-01"},
  "deadline": "2027-01-10T18:00:00Z",
  "evidence": {
    "blast_radius": "Irreversible after the snapshot expires in 7 days. Rollback: restore the snapshot, about 40 minutes.",
    "command": "`DROP TABLE legacy_ledger;` after `pg_dump -t legacy_ledger`",
    "links": ["https://github.com/example/payments-svc/pull/412"]
  }
}
```

The names, URLs and dates are placeholders.
