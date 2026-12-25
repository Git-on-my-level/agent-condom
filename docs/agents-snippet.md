# Paste-in block for agent instruction files

For tools without skill support, paste the block below into `AGENTS.md`, `CLAUDE.md`, `GEMINI.md` or a `.cursor/rules` file. The full guide is `skills/acdm/SKILL.md`.

```markdown
## Human firewall (acdm)

Before a destructive, credential or access change, a spend, a customer-facing message, or a user-visible change, ask acdm instead of stopping to ask a human. Do not ask about routine, reversible choices or anything you can check yourself.

- Ask with the `acdm_ask` MCP tool if you have it. Otherwise run `acdm ask --file - --wait 25s` and send a JSON envelope on stdin.
- Envelope: `idempotency_key` (stable per task, `repo:task:hash`), `project` ("default"), a self-contained `question`, your `recommendation`, a safe `default`, and `evidence` (`cost`, `blast_radius`, `command`, `links`).
- Exit 0: follow the decision in `judged.decision` or `closed`.
- Exit 3 (bounced): fix what `judged.missing` lists and resubmit with a new `idempotency_key`.
- Exit 4 (pending): keep doing reversible work and check later with `acdm await <id>`. Do not take the gated action meanwhile.
- Exit 5 (unreachable): proceed only with a reversible default. Otherwise hold and report.
- Exit 6 (shadow): acdm did not decide. Ask your human the normal way.
- Exit 1 or 2: read stdout (`closed`) and the JSON error on stderr. Treat it as no decision.
- Never resolve your own asks or read answer tokens.
- If your human talks to you directly, run `acdm inbox` at session start and each turn. Present each item in plain words with its recommendation, then run its `resolve_command` with `--choice` or `--text` and `--by`.
```
