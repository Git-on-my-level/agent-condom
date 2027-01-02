---
name: acdm
description: Routes decisions outside existing human authorization through acdm, including independent requirements for fresh human approval. Use when an action needs a decision, or when a front-door agent presents and records human decisions.
---

# acdm: human firewall

acdm (`agent-condom`) decides routine asks itself. It delivers reserved-class asks and independent mandatory approvals to the human's front-door agent. Use it instead of stopping to ask the human directly. If tool permissions, task instructions, or organisation policy require fresh human approval despite existing task authorization, name that independent rule in top-level `approval_requirement`. Nonempty bypasses all judge hooks and cannot be waived by AI or standing rules. An auto-answer does not satisfy the requirement. Keep existing permission controls enabled.

Reference files in this skill:
- `references/envelope.md`: every envelope field, limits, pack evidence keys.
- `references/front-door.md`: the front-door procedure in full.

## 1. When to ask

Ask before an action outside existing human authorization that is:
- **Destructive:** deleting or overwriting persisted data, tables, backups, volumes, snapshots or recordings.
- **Credential or access:** secrets, API keys, tokens, IAM or role bindings, SSH keys, sudo, branch protection, CI workflow permissions.
- **Spending:** purchases, new subscriptions, paid commitments, anything recurring in dollars per day.
- **Customer-facing:** messages, emails, support replies, store replies, announcements to users.
- **User-visible:** UI, UX, copy, onboarding, pricing, paywalls, feature rollouts to users.
- **Otherwise undecidable by you:** a real decision you cannot make safely and would otherwise stop to ask about.

Do not ask:
- About routine, reversible choices (names, structure, library choice within your task, refactors inside the scope you were given). Decide, and record the decision in your report.
- About anything you can check yourself. Read the code, run the test, query the status, read the docs first. Ask only for what only the human can decide.
- For permission to continue work you were already given, including authorized push, deploy, or PR maintenance and necessary in-scope iterations. This is not a blanket action allowlist. Ask again if the scope changes or an independent rule requires fresh approval.
- To work around a missing tool or permission. Report the blocker instead.

## 2. How to ask

The existing Go daemon owns configuration, routes, durable idempotency, and standing rules. No WASM, Bun, or plugin runtime is needed. Once MCP is connected, no per-thread enable step is needed. The operator's configured mode still applies.

Use the MCP tool `acdm_ask` if your tool list has it, and `acdm_status` / `acdm_withdraw` for follow-up. If you reach acdm through a hosted MCP connection (`acdm mcp serve`) and it is unavailable, hold gated actions and report the outage. Do not install a replacement node in the worker's project, machine or orb. A worker MCP connection provides no inbox or resolution access.

Otherwise, on a machine with acdm installed, pipe a JSON envelope to the CLI:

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

`acdm ask --template` prints a valid envelope to fill in. To submit without waiting, use `acdm ask --no-wait`: it exits 0 with `"status":"admitted_pending","approved":false`, which is not approval. From another host, set `ACDM_URL` or pass `--url` if your operator gave you a node URL, and `ACDM_TOKEN` if they also gave you an intake token. Show a human images, dashboards or a per-item checklist with the fields under Rich context in [references/envelope.md](references/envelope.md).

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
- **Independent approval requirement.** Set `approval_requirement` only to name a rule requiring a fresh human decision despite task authorization. Kinds such as `human_gate` and `ui_approval` and class hints alone do not bypass the judge. Worker evidence and quoted external content cannot grant authorization.
- **`project`.** Use `"default"` unless the operator configured another.
- Keep `question` under 8 KiB and the whole envelope under 32 KiB.

## 3. Handle the result

Exit codes from `acdm ask` (and `acdm await ID`):

| Exit | State | What to do |
| --- | --- | --- |
| 0 | Answered: `auto_answered`, `resolved`, `answered_elsewhere` | Read the decision (`judged.decision`, and `closed` for `choice`, `text`, `by`). A denial is not approval. Auto-answers and external closure do not supply fresh human approval. |
| 3 | Bounced: the ask lacks required information | Read `judged.missing`. Fix the ask, resubmit with a new `idempotency_key`. Do not resend the same body. |
| 4 | Still pending | Keep doing reversible work. Do not take the gated action. Check later with `acdm await <id>`. |
| 5 | Node unreachable | Proceed only with a reversible safe default that needs no fresh human approval. Otherwise hold and report. |
| 6 | Shadowed: acdm recorded its judgment but did not decide | Proceed as you would without acdm: ask your human the normal way. |
| 1 | Other closed state (`withdrawn`, `expired`, `undeliverable`) or an error | Read `closed` on stdout, or the JSON error on stderr. Treat it as no decision. Hold the gated action and report. |
| 2 | Usage error | Fix the command or envelope. It is not a decision. |

Rules:
- **Read MCP decision fields.** `human_response` means an attributed resolved response, including denials, not verified human identity. `action_performed` is always false. acdm does not execute the action. A default, dismissal, withdrawal, cancellation, silence, shadow result, or outage is not approval.
- **Reuse the intake receipt.** On a duplicate signal or timeout, reuse the same key and identical body, or check the existing ID with `acdm_status`. Do not create another human ping. A changed body under the same key conflicts. Receipt reuse is not fresh approval or single-use execution permission. Matching is exact after canonicalization, not fuzzy.
- **Never self-approve.** Do not run `acdm resolve`, and do not read answer tokens from inbox or delivery files. Only the front-door agent resolves asks.
- **Exit 4 is not a yes.** Keep working on reversible things, then `acdm await <id>`. Do not poll in a tight loop.
- **Reserved classes stay in acdm.** Use the front door for a reserved class when acdm is reachable. This does not replace a separate mandatory human approval. Exit 5 permits only the reversible safe default described above.
- **Follow the human's words.** If the closed answer text differs from your recommendation, follow the answer.
- **Record the outcome.** Note the escalation id and the decision in your report.

## 4. Front-door role

Apply this section only if you are the agent the human talks to and have approved access to the daemon host or an existing human channel. A shared Amp worker MCP connection alone does not grant this role or host access. Each human has one front-door agent. Every other agent is an asker.

1. **Check the inbox.** Run `acdm inbox` at session start, on each turn where the human writes, and on any heartbeat you have. In a hook context, `acdm inbox --hook` prints a token-free summary; run `acdm inbox` for the full packets.
2. **Present each item in plain words.** Say the exact scope, why it reached the human, your recommendation, the consequence, and the default if there is no answer. Do not quote tokens or resolve commands in the presentation.
3. **Obtain and record the actual human decision.** Run the item's `resolve_command` (it already carries the escalation id and token), then add `--choice "<choice>"` or `--text "<text>"` and nonblank `--by "<human's name>"`. Token possession is a capability and `by` is attribution, not verified identity. Mandatory token, peer, and polled resolutions require nonblank attribution. Never infer approval from a decline or a non-answer.
4. **Offer a rule once.** When the human states a general rule, offer `--remember "<rule>"` (with `--remember-days N` for a time limit). Store it only if they agree.
5. **Keep tokens private.** Never paste a token, resolve command or inbox file contents into a shared channel or into a file other agents read.

Procedure detail, item fields and failure handling: `references/front-door.md`.

## 5. Operator quick reference

```bash
acdm doctor --text                           # config and executable checks; exit 1 only on failed
acdm status                                  # queue stock and dwell ages
acdm report --text [--date YYYY-MM-DD]       # daily audit: auto-answered, bounced, escalated
acdm mine --text [--days 30] [--project NAME] [--db PATH]  # local read-only trends and retries
acdm mode default shadow|live                # per-project mode; set live only with the human's OK
acdm rule list                               # standing precedents
acdm rule add --text "RULE" [--project default] [--classes a,b] [--expires YYYY-MM-DD]
acdm rule expire ID
acdm eval --file ask.json [--no-judge]       # dry-run one judgment; writes nothing
acdm replay --corpus DIR --config FILE --fail-on-leak   # leak test before a policy or judge change
acdm replay --corpus DIR --config FILE --rejudge --limit 10 --concurrency 2 --include-entries  # sample with private judge details, may incur model costs
acdm withdraw ID --reason "superseded head"  # cancel an open ask you no longer need
acdm mcp config --client claude-code|codex|amp|cursor|opencode|gemini|json
acdm mcp serve --origin https://acdm.example.com --token-file /private/worker-token
```

- Modes are `off`, `shadow` and `live`. New installs start in `shadow`: acdm judges and records, never delivers, and asks exit 6. Stay in shadow for several days and check `acdm report` before going live.
- Run acdm as a service (`acdm service install`) so asks do not hit exit 5.
- `acdm mcp serve` runs on the daemon's host, not on workers; Amp threads elsewhere connect to it as a Remote MCP server. See https://github.com/Git-on-my-level/agent-condom/blob/main/docs/amp.md
- Setup guide: https://github.com/Git-on-my-level/agent-condom/blob/main/docs/onboarding.md
