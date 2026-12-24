# Front-door procedure

The front-door agent is the one agent the human talks to directly (for example a chat agent, a coding agent session, or a bot). It presents escalations and records the human's answers. Other agents never do this; they only ask.

An ask with nonempty `approval_requirement` names an independent rule requiring a fresh human decision despite existing task authorization. All judge hooks are bypassed, and neither AI nor a standing rule can waive the requirement. Token possession is a resolution capability. `by` is attribution, not verified human identity. Mandatory token, peer, and polled resolutions require nonblank attribution. Obtain the actual human decision before recording it.

Escalations reach the front door through local inbox channels. The built-in `inbox` channel writes one file per escalation, `<dir>/<handle>.json` (directory 0700, file 0600). Other drivers may deliver to a chat surface instead. This page covers the inbox path; the driver contract is in `contrib/README.md`.

## Procedure

1. **Check the inbox.** Run `acdm inbox`. Do this at session start, on each turn where the human writes, and on any heartbeat you run. In a hook, use `acdm inbox --hook`: it prints nothing when empty, and otherwise a token-free summary; then run `acdm inbox` for the packets and resolve commands.
2. **Read each item.** Use `acdm inbox --json` when you need fields for each item, and the human-readable output for display. Items are listed oldest first.
3. **Present it.** Tell the human, in plain words:
   - the exact scope of the requested action (`topic` and `question`),
   - why it reached them (`classes`, `urgency`),
   - your recommendation (`recommendation`), the consequence, and what happens if they do not answer (`default`),
   - the link (`subject_url`), if any.
   Do not read out the token. Do not paste the `packet` verbatim unless the human asks for the details.
4. **Ask once, clearly.** One item, one question, with the options in words. Do not present a bare menu when you have a recommendation. Wait for the actual human decision. Never infer approval from a recommendation, default, decline, dismissal, withdrawal, cancellation, silence, shadow result, or unreachable service.
5. **Record the answer.** Run the item's `resolve_command` with exactly one of `--choice "<choice>"` or `--text "<text>"`, and nonblank `--by "<human's name>"`. Record a denial as a denial, not approval:

   ```bash
   acdm resolve <escalation_id> --token <token> --text "Approve. Snapshot first, keep it 30 days, then drop." --by "Alex"
   ```

   The `<escalation_id>` and `--token` come from the item's `resolve_command`, which is already shell-quoted. Append your flags to it; do not retype the token.
6. **Confirm.** Tell the human the answer was recorded, and that the asker will be told. Re-run `acdm inbox` to confirm the item is gone (closed items are removed on the next inbox run).
7. **Offer a rule when one is stated.** If the human states a general rule ("always snapshot before a production drop"), offer to store it:

   ```bash
   acdm resolve <escalation_id> --token <token> --text "..." --by "Alex" --remember "Snapshot before any production table drop" --remember-days 90
   ```

   `--remember-days` needs `--remember`. Store a rule only when the human agrees. A rule can apply to future ordinary asks of that kind; it does not change this one or waive an independent requirement for fresh approval.

## Inbox item fields

`acdm inbox --json` prints an array. Each item is the file contents:

| Field | Type | Meaning |
| --- | --- | --- |
| `handle` | string | File name stem. Same as `delivery_id`. |
| `channel` | string | Inbox channel name that delivered it (for example `inbox`). |
| `delivery_id` | string | Delivery identifier. |
| `escalation_id` | string | Escalation to resolve (`<node>-<ulid>`). |
| `delivered_at` | string | RFC3339 time of delivery. |
| `kind` | string | `escalation` (needs a decision) or `notice` (information only). Not the envelope `kind`. |
| `topic` | string | Short title. |
| `question` | string | The question as asked. |
| `recommendation` | string | The asker's (or judge's) recommendation. |
| `default` | string | What happens if no one answers. |
| `classes` | string[] | Reserved classes that caused the escalation (for example `spend`, `deletion`). |
| `urgency` | string | `blocking` or `async`. |
| `subject_url` | string | Link to the work item, if one was given. |
| `packet` | string | Rendered markdown packet for the item. |
| `resolve_command` | string | Command prefix with escalation id and token. Empty for notices. |

## Notices

A notice is information with no decision attached. It has `kind: "notice"` and an empty `resolve_command`. Notices are hidden by default. Use `acdm inbox --all` to show them. Notices older than 7 days are deleted on the next inbox run. Tell the human about a notice if it matters; do not run a resolve command for it.

## Pruning

`acdm inbox` asks the node about each escalation. It deletes the item file when the escalation is closed (answered elsewhere, withdrawn, expired, and so on). If the node is unreachable, it shows every item and prints `acdm node unreachable; showing items without pruning` on stderr. In that case, treat the list as possibly stale.

## Optional notify

An inbox channel can set `notify` (an argv list). acdm runs it after each new delivery, with the rendered packet on stdin. It runs on a best-effort basis: a failure is logged and the delivery still succeeds, and it times out after 10 seconds. A notify command may be how the human is paged. It does not replace the inbox check.

## Example turn

Agent (after `acdm inbox`): "One decision is waiting. Payments service wants to drop the `legacy_ledger` table in production. It is 2.3 TB and no one has read it in 30 days. Migration 0412 is blocked on this. I recommend approving after a snapshot; rolling back means restoring that snapshot, about 40 minutes. If you do not answer, it stays on hold. Approve, hold, or something else?"

Human: "Approve, but take the snapshot first and keep it 30 days."

Agent runs the item's resolve command with the answer:

```bash
acdm resolve payments-svc-01J9Z... --token <token from the item> --text "Approve. Snapshot first, keep the snapshot 30 days, then drop." --by "Alex"
```

Agent: "Recorded. The payments asker will get your answer. I will check the inbox again on the next turn."

The agent does not repeat the token or the command in the reply.

## Resolve failures

`acdm resolve` exits 1 and prints the error on stderr when it fails. Handle each case:

| Error | Cause | Action |
| --- | --- | --- |
| `invalid answer token` (HTTP 403) | The token does not match the escalation's current delivery, or the delivery is unknown. | Do not guess or retry with other tokens, and do not read tokens from other files. Run `acdm inbox` again. If the item is still listed and the same error returns, tell the human the answer could not be recorded and that the ask is still open. |
| `not applied: already decided on <surface>` or `not applied: already <state>` (conflict) | The first answer already won, or the ask has closed. | Tell the human it was already answered (the message says where). Do not re-submit an answer. Run `acdm inbox` to clear the item. |
| `local acdm node unreachable` | The node is not running or not reachable. | Keep the item. Retry once later. Tell the human the answer is not recorded yet and offer to try again. Operators can start the node with `acdm serve` or `acdm service install`. |
| `--remember-days requires --remember ...` | Usage error. | Fix the flags. |
| `resolve requires --token or ACDM_ANSWER_TOKEN` | The resolve command had no token. | Use the item's full `resolve_command`. Do not look for tokens elsewhere. |

If the human's answer cannot be recorded, do not tell the asker anything. The escalation stays open until it expires, is withdrawn, or is answered.

## Privacy rules

- Tokens and resolve commands stay in your session. Do not post them to a shared channel, a ticket, a shared document, or a file another agent reads.
- Do not store the token in memory or notes.
- Show the human the question and the options, not the packet's internal fields, unless they ask.
