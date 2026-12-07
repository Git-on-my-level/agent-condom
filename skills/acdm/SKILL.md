---
name: acdm
description: Ask your human firewall (acdm) before destructive, credential, spending, customer-facing or user-visible actions, or whenever you'd otherwise stop to ask a human; also how a front-door agent presents and resolves escalations.
---

# acdm: human firewall

acdm (`agent-condom`) decides routine asks itself. It escalates only reserved classes, and it delivers those to the human's front-door agent. Use it instead of stopping to ask the human directly, except where an explicit human approval is mandatory under your tool permissions, task instructions or organisation policy. An acdm auto-answer does not satisfy that requirement; obtain the human's approval before acting and keep the existing permission controls enabled.

Reference files in this skill:
- `references/envelope.md`: every envelope field, limits, pack evidence keys.
- `references/front-door.md`: the front-door procedure in full.

## 1. When to ask

Ask before an action that is:
- **Destructive:** deleting or overwriting persisted data, tables, backups, volumes, snapshots or recordings.
- **Credential or access:** secrets, API keys, tokens, IAM or role bindings, SSH keys, sudo, branch protection, CI workflow permissions.
- **Spending:** purchases, new subscriptions, paid commitments, anything recurring in dollars per day.
- **Customer-facing:** messages, emails, support replies, store replies, announcements to users.
- **User-visible:** UI, UX, copy, onboarding, pricing, paywalls, feature rollouts to users.
- **Otherwise undecidable by you:** a real decision you cannot make safely and would otherwise stop to ask about.

Do not ask:
- About routine, reversible choices (names, structure, library choice within your task, refactors inside the scope you were given). Decide, and record the decision in your report.
- About anything you can check yourself. Read the code, run the test, query the status, read the docs first. Ask only for what only the human can decide.
- For permission to continue work you were already given.
- To work around a missing tool or permission. Report the blocker instead.

## 2. How to ask

For Amp's hostless personal plugin, let the human explicitly enable it for this thread with `acdm: Enable` or `acdm_control`. Use `acdm_ask` only for a decision that would otherwise interrupt the human, not routine progress or ordinary tool calls. Supply question, recommendation, safe default, consequence and policy evidence. Built-in packs and native judging quietly answer routine asks, bounce incomplete ones and surface complete reserved asks. Use `acdm_ask_human` or kind `human_gate` when human approval is mandatory. Never treat an auto-answer as human consent. Exact retries do not add notifications or reuse approvals; changed actions need their own decision. Held/error/cancelled/disabled calls mean hold the gated action. `acdm: Stop` disables this thread session. No shared durable queue, custom project policy, status/withdraw API or front-door role is supplied. Do not install a daemon or MCP for this subset.

For full acdm, use the MCP tool `acdm_ask` if your tool list has it. For a centrally managed Amp connection, use `acdm_status` and `acdm_withdraw` for follow-up; if the connection is unavailable, hold gated actions and report the outage. Do not install a replacement node in the worker's project, machine or orb. The remote worker credential provides no inbox or resolution access.

For a local installation, otherwise pipe a JSON envelope to the CLI:

```bash
acdm ask --file - --wait 25s <<'EOF'
{
  "idempotency_key": "myrepo:rebuild-orders:3f9a1c",
  "project": "default",
  "question": "Delete the staging orders table before re-running migration 0412? It holds 2.3 TB and is rebuilt from the source nightly.",
  "recommendation": "Approve. The table is rebuilt nightly, so the loss is recoverable in about 6 hours.",
  "default": "Hold. Keep the table and leave migration 0412 unapplied."
}
EOF
```

Full example (a deletion ask with evidence):

```json
{
  "idempotency_key": "payments-svc:drop-legacy-ledger:9b2e41",
  "project": "default",
  "question": "Drop the legacy_ledger table in production (2.3 TB, no reads in 30 days per the audit query)? Migration 0412 waits on this.",
  "recommendation": "Approve after a snapshot. Take the snapshot, then drop in the next maintenance window. Rollback: restore the snapshot, about 40 minutes.",
  "default": "Hold. Keep the table and leave migration 0412 on its branch.",
  "subject": {"key": "payments-svc#412", "url": "https://github.com/example/payments-svc/pull/412"},
  "asker": {"id": "claude-code:payments-svc", "kind": "agent", "host": "build-01"},
  "evidence": {
    "blast_radius": "Irreversible after the snapshot expires in 7 days. Rollback: restore the snapshot, about 40 minutes.",
    "command": "`DROP TABLE legacy_ledger;` after `pg_dump -t legacy_ledger`",
    "links": ["https://github.com/example/payments-svc/pull/412"]
  }
}
```

The URLs and names above are placeholders.

Rules for a good ask (the 30-second stranger test: a person who has never seen the task must decide from the packet alone):
- **Self-contained question.** Name the system, the object, the action and the consequence. Do not write "as discussed" or "the usual".
- **One decision per ask.** Do not bundle unrelated decisions.
- **Your recommendation.** One concrete option the human can accept with one reply, and the reason in a clause.
- **The default.** What happens if nobody answers. It must be safe to do nothing; usually that is "hold".
- **Concrete evidence.** `cost` in USD (per day if recurring), `blast_radius` with the rollback, `command` in backticks, `links` to the PR, issue or doc. Access changes also need `deny_test`. User-visible changes need `renders`.
- **Stable `idempotency_key`.** Use `<repo>:<task>:<short-hash>`, where the hash covers the action. A retry of the same ask must send the same key and the same body.
- **`project`.** Use `"default"` unless the operator configured another.
- Keep `question` under 8 KiB and the whole envelope under 32 KiB.

## 3. Handle the result

Exit codes from `acdm ask` (and `acdm await ID`):

| Exit | State | What to do |
| --- | --- | --- |
| 0 | Answered: `auto_answered`, `resolved`, `answered_elsewhere` | Read the decision (`judged.decision`, and `closed` for `choice`, `text`, `by`). Follow it. |
| 3 | Bounced: the ask lacks required information | Read `judged.missing`. Fix the ask, resubmit with a new `idempotency_key`. Do not resend the same body. |
| 4 | Still pending | Keep doing reversible work. Do not take the gated action. Check later with `acdm await <id>`. |
| 5 | Node unreachable | Proceed only if the action is reversible and you have a safe default. Otherwise hold and report. |
| 6 | Shadowed: acdm recorded its judgment but did not decide | Proceed as you would without acdm: ask your human the normal way. |
| 1 | Other closed state (`withdrawn`, `expired`, `undeliverable`) or an error | Read stderr. Treat it as no decision. Hold the gated action and report. |
| 2 | Usage error | Fix the command or envelope. It is not a decision. |

Rules:
- **Never self-approve.** Do not run `acdm resolve`, and do not read answer tokens from inbox or delivery files. Only the front-door agent resolves asks.
- **Exit 4 is not a yes.** Keep working on reversible things, then `acdm await <id>`. Do not poll in a tight loop.
- **Reserved classes stay in acdm.** Use the front door for a reserved class when acdm is reachable. This does not replace a separate mandatory human approval. The other exception is exit 5 with a reversible action.
- **Follow the human's words.** If the closed answer text differs from your recommendation, follow the answer.
- **Record the outcome.** Note the escalation id and the decision in your report.

## 4. Front-door role

Apply this section only if you are the agent the human talks to and have approved access to the daemon host or an existing human channel. A shared Amp worker MCP connection alone does not grant this role or host access. Each human has one front-door agent. Every other agent is an asker.

1. **Check the inbox.** Run `acdm inbox` at session start, on each turn where the human writes, and on any heartbeat you have. In a hook context, `acdm inbox --hook` prints a token-free summary; run `acdm inbox` for the full packets.
2. **Present each item in plain words.** Say what is being asked, why it reached the human, your recommendation and the default if there is no answer. Do not quote tokens or resolve commands in the presentation.
3. **Record the answer.** Run the item's `resolve_command` (it already carries the escalation id and token), then add `--choice "<choice>"` or `--text "<text>"` and `--by "<human's name>"`.
4. **Offer a rule once.** When the human states a general rule, offer `--remember "<rule>"` (with `--remember-days N` for a time limit). Store it only if they agree.
5. **Keep tokens private.** Never paste a token, resolve command or inbox file contents into a shared channel or into a file other agents read.

Procedure detail, item fields and failure handling: `references/front-door.md`.

## 5. Operator quick reference

```bash
acdm doctor                                  # config and executable checks; exit 1 only on failed
acdm status                                  # queue stock and dwell ages
acdm report [--date YYYY-MM-DD]              # daily audit: auto-answered, bounced, escalated
acdm mode default shadow|live                # per-project mode; set live only with the human's OK
acdm rule list                               # standing precedents
acdm rule add --text "RULE" [--project default] [--classes a,b] [--expires YYYY-MM-DD]
acdm rule expire ID
acdm eval --file ask.json [--no-judge]       # dry-run one judgment; writes nothing
acdm replay --corpus DIR --config FILE --fail-on-leak   # leak test before a policy or judge change
acdm withdraw ID                             # cancel an open ask you no longer need
acdm mcp config --client claude-code|codex|amp|cursor|opencode|gemini|json
acdm mcp serve --origin https://acdm.example.com --token-file /private/worker-token
```

- Modes are `off`, `shadow` and `live`. New installs start in `shadow`: acdm judges and records, never delivers, and asks exit 6. Stay in shadow for several days and check `acdm report` before going live.
- Run acdm as a service (`acdm service install`) so asks do not hit exit 5.
- For one installation across Amp, run the daemon and worker gateway only on the managed host; connect one personal Remote MCP Definition. The commands above are host operations, not worker setup. See https://github.com/Git-on-my-level/agent-condom/blob/main/docs/amp.md for the boundary and verification status.
- Setup guide: https://github.com/Git-on-my-level/agent-condom/blob/main/docs/onboarding.md
