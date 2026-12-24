# Paste-in block for agent instruction files

For tools without skill support, paste the block below into `AGENTS.md`, `CLAUDE.md`, `GEMINI.md` or a `.cursor/rules` file. The full guide is `skills/acdm/SKILL.md`.

```markdown
## Human firewall (acdm)

Before an action outside existing human authorization that is destructive, changes credentials or access, spends money, sends a customer-facing message, or changes something user-visible, ask acdm instead of stopping to ask a human. Do not ask about routine, reversible choices or anything you can check yourself. Do not ask again for already authorized push, deploy, or PR maintenance, including necessary in-scope iterations. These are not blanket permissions.

- Ask with the `acdm_ask` MCP tool if you have it. Otherwise run `acdm ask --file - --wait 25s` and send a JSON envelope on stdin.
- Envelope: `idempotency_key` (stable per task, `repo:task:hash`), `project` ("default"), a self-contained `question`, your `recommendation`, a safe `default`, and `evidence` (`cost`, `blast_radius`, `command`, `links`).
- If an independent rule requires fresh human approval despite task authorization, name it in top-level `approval_requirement`. Nonempty bypasses all judge hooks and cannot be waived by AI or standing rules. Kinds such as `human_gate` or `ui_approval` and class hints alone do not bypass. Keep tool permission controls enabled.
- Reuse the same key and identical body after a timeout or duplicate signal. Use `acdm_status` with the returned ID, or `acdm await <id>` in the CLI. A changed body under the same key conflicts. Reusing an intake receipt is not fresh approval or single-use execution permission.
- Exit 0: read the decision in `judged.decision` or `closed`. A resolved denial is not approval, and `answered_elsewhere` is not fresh human approval.
- MCP `human_response` means an attributed resolved response, including denials, not verified human identity. `action_performed` is always false. acdm never executes the action.
- Exit 3 (bounced): fix what `judged.missing` lists and resubmit with a new `idempotency_key`.
- Exit 4 (pending): keep doing reversible work and check later with `acdm await <id>`. Do not take the gated action meanwhile.
- Exit 5 (unreachable): proceed only with a reversible default that needs no fresh human approval. Otherwise hold and report.
- Exit 6 (shadow): acdm did not decide. Ask your human the normal way.
- Exit 1 or 2: read stdout (`closed`) and the JSON error on stderr. Treat it as no decision.
- Never resolve your own asks or read answer tokens.
- Only in a dedicated front-door context with approved host or human-channel access, run `acdm inbox` at session start and each human turn. Present the exact scope, recommendation, consequence, and default. Obtain the actual human decision, then run its `resolve_command` with `--choice` or `--text` and nonblank `--by`. Token possession and attribution do not verify identity. Never infer approval from a decline, dismissal, withdrawal, cancellation, silence, shadow, or an outage. A worker MCP connection grants no inbox or resolve access.
```
