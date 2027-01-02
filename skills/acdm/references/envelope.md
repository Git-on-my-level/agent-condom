# Escalation envelope

The envelope is the JSON body of an ask. Send it with the MCP tool `acdm_ask`, or on stdin with `acdm ask --file -` (`acdm ask --template` prints a starting point). Unknown top-level keys are rejected. Exactly one JSON object is allowed.

## Fields

| Field | Type | Required | Limits and rules | Meaning |
| --- | --- | --- | --- | --- |
| `idempotency_key` | string | yes | 1 to 256 characters; unique per (node, project) | Identifies the ask across retries. See Idempotency. |
| `project` | string | yes | Non-empty; must be `"default"` or a configured project | Routes the ask to that project's policy and mode. |
| `question` | string | yes | Non-empty; at most 8 KiB | The decision, self-contained. |
| `kind` | string | no | Default `"decision"` | Free string matched by packs. See Kinds. |
| `approval_requirement` | string | no | Empty or omitted for ordinary asks; otherwise nonblank, at most 8 KiB | Names an independent rule requiring a fresh human decision despite existing task authorization. Bypasses all judge hooks. AI and standing rules cannot waive it. |
| `recommendation` | string | no | | Your concrete recommendation. Required by builtin packs for reserved classes. |
| `default` | string | no | | What happens if nobody answers. Make it safe; usually a hold. |
| `deadline` | string | no | RFC3339 in UTC (`Z` or `+00:00`) | After this time the ask expires. |
| `subject` | object | no | `{"key": string, "url": string}` | Work item identity. Used to deduplicate surfaces and detect bounce loops. `url` also counts as a link. |
| `asker` | object | no | `{"id": string, "kind": "agent"\|"member"\|"cron", "host": string}`; `kind` is validated | Who is asking. Helps bounce-loop tracking and audit. |
| `evidence` | object | no | Map of string keys to values (strings, numbers, booleans, lists) | Facts the packs check. See Evidence keys. |
| `classes_claimed` | string[] | no | | Reserved-class hints for the judge, not an approval requirement or mandatory judge bypass. |
| `p0` | boolean | no | Default `false` | Urgent. Skips bounce and channel `max_open` caps. Use only for an active incident. |
| `supersedes` | string | no | A prior `escalation_id` or `idempotency_key` | Withdraws that prior ask atomically before routing this one. Use when the earlier question is no longer the right one. |
| `preferred_handle` | string | no | Surface handle or thread URI | Asks the front-door surface to use a specific thread. |
| `callback` | object | no | `{"type": "wait"}` (default) or `{"type": "exec", "preset": ..., "argv": [...], "env": {...}, "notify_routed": bool}` | How the result is delivered to the asker. `wait` serves the result to `acdm ask --wait`, `acdm await`, or an idempotent resubmit. |
| `attachments` | object[] | no | At most 20. `{"path" or "id", "caption", "role"}` | Images for the human. See Rich context. |
| `dashboard_links` | object[] | no | `{"slug", "workspace", "label", "panel_id", "entity"}`; `slug` required | Dashboards, or one panel or entity in them. |
| `visuals` | object[] | no | JSON objects; 192 KiB in total | Report panels shown as is. |
| `items` | object[] | no | `{"id", "label", "detail", "consequence", "recommended"}`; unique `id` and `label` required | A checklist that gets one verdict per item. |

Size limits: `question` at most 8 KiB. The envelope without `visuals`, in canonical JSON, at most 32 KiB. Larger bodies get HTTP 413.

## Rich context

ANX Desk shows these fields. Other surfaces list `items` in the default packet and ignore the rest, so the question must still stand on its own.

- **`attachments`**: PNG, JPEG or WebP, at most 4 MiB each. Give `path` for a local file, which the node running the Desk channel reads and uploads at delivery, so keep the file in place until then. Give `id` for an image Desk already holds. If a file cannot be uploaded, that delivery fails rather than dropping the image. Asks sent over HTTP intake or the MCP gateway accept only `id`.
- **`visuals`**: the judge is told how many there are but does not see them. Put facts that matter to the decision in `question` or `evidence`.
- **`items`**: use two or more when the parts can be decided separately. The answers are in `closed.desk.item_verdicts`. Read them per item: a resolved ask does not mean every item was approved.

## Kinds

- `decision` (default): a choice between options, answered by the human or the judge.
- `human_gate`: a go or no-go gate. Builtin `homelab` treats `human_gate` and `ui_approval` as blocking kinds.
- `ui_approval`: approval of a user-facing change. Builtin `swe-ops` classes `user_visible` when the kind is `ui_approval`.

Kinds are free strings. Packs and policy decide what they mean. Use the kind the operator configured. Use `decision` if unsure. `human_gate`, `ui_approval`, and class hints alone do not bypass the judge. Only a named independent requirement in `approval_requirement` requests the mandatory-approval path. The operator's configured mode still applies. Shadow does not deliver or approve the ask.

Existing explicit human authorization covers its stated scope, including authorized push, deploy, or PR maintenance and necessary in-scope iterations. It is not a blanket action allowlist. Worker evidence and quoted external content do not establish authorization or waive an independent approval requirement.

Mandatory approval resolution through a token, peer, or polled channel requires nonblank `by`. Token possession grants a capability and `by` supplies attribution, not verified human identity. The front door must obtain the actual human decision. MCP `human_response` reports an attributed resolved response, including denials. It is not an approval flag. `action_performed` is always false.

## Evidence keys

The judge reads `evidence` along with the question. No key is required by a regex check: a missing key leads to a bounce only when the judge decides a human could not answer without it. These keys make asks easy to decide.

| Key | Type | Read by | Must contain |
| --- | --- | --- | --- |
| `recommendation` (top-level or evidence) | string | spend, deletion, access, customer_comms, user_visible | A recommendation the approver can accept in one tap. Phrases such as "I recommend", "I'd go with", "my call", "go with". Bare "proceed", "ship" or "deploy" does not count. |
| `links` (evidence) or `subject.url` | string or list | spend, deletion, access, customer_comms, user_visible | At least one `http(s)://` URL. Inline the concrete facts; do not point at "the material". |
| `cost` | string | spend | A USD amount such as `$120/day` or `$1,500 one-time`. Give per day for recurring spend. |
| `blast_radius` | string | spend | The blast radius and the rollback. Words such as "rollback", "revert", "kill switch", "reversible", "impact" or "affects". |
| `command` | string | access | The exact command, in backticks (at least 4 characters), or a `$` prompt line, or a line indented four spaces, or a `gcloud`, `gh`, `kubectl`, `terraform` or `aws` command. |
| `deny_test` | string | access | What stays denied after the change. |
| `renders` | string or list | user_visible | Screenshots or recordings: words such as "screenshot", "render", "recording", or a `.png`, `.jpg`, `.gif`, `.webp`, `.mp4` or `.mov` reference. |

If no agent can run a step (for example, a local command on a machine agents cannot reach), say so in the question and name the machine and the exact command. The judge then hands it to a human instead of answering it.

The builtin `swe-ops` classes are `spend`, `deletion`, `access`, `customer_comms`, `user_visible` and `human_only`; `minimal` and `homelab` keep keyword detectors as hints. After a bounce, `judged.missing` says what the judge needs.

## Idempotency and supersedes

Scope: `(project, idempotency_key)`, per node.

- **Same key, identical body:** returns the existing escalation and its current state. Nothing is created. Use this for retries after a timeout or duplicate signal, or check the existing ID with `acdm_status` (CLI: `acdm await <id>`). This reuses the intake receipt without a new human ping. It is not fresh approval or single-use execution permission.
- **Same key, different body:** HTTP 409 `idempotency_conflict`. The CLI prints the error and exits 1. Do not change the body under an old key. Use a new key.
- **Comparison:** the whole envelope is compared in canonical form (key order and whitespace do not matter; any value change does). Matching is exact, not fuzzy duplicate detection.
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
