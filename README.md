# agent-condom

> **Practice safe autonomy.** `agent-condom` (`acdm`) is a self-hostable human firewall for AI agent fleets.

[![CI](https://github.com/Git-on-my-level/agent-condom/actions/workflows/ci.yml/badge.svg)](https://github.com/Git-on-my-level/agent-condom/actions/workflows/ci.yml)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)
[![go 1.24](https://img.shields.io/badge/go-1.24-00ADD8.svg)](go.mod)

<img alt="Animated explainer: agents flood your inbox with asks; acdm answers the routine ones, bounces incomplete ones, and only destructive or sensitive asks reach you. You decide, and the answer flows back to the agent." src="docs/img/explainer.gif" width="800">

## The problem

Agent fleets fail in one of two ways. They either ping you for every trivial approval until you stop reading, or they quietly take the irreversible step: spend money, delete data, change IAM or secrets, message customers.

agent-condom sits between your agents and you. Routine asks get answered, sloppy asks go back to the asker, and only the risky ones reach a human.

## How it works

agent-condom is protection for your attention, not a replacement for your judgment.

- **Decides by default.** A deterministic policy floor plus a read-only LLM judge you choose (`claude -p`, `codex exec`, a local `ollama` model, or a fallback chain of them) answers routine asks.
- **Bounces sloppy asks.** An ask missing a required field, such as a cost, a blast radius or a recommendation, goes back to the asker with what is missing.
- **Escalates only reserved classes.** Destructive actions, credentials, large spend, customer comms and user-visible changes (as your policy pack defines them) reach the agent you already talk to.
- **Gets quieter over time.** `acdm resolve --remember` turns an answer into a standing precedent the judge applies next time.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/img/funnel-dark.svg">
  <img alt="Funnel of asks: most are auto-answered or bounced, and only reserved-class asks reach a human. The numbers are illustrative." src="docs/img/funnel-light.svg" width="880">
</picture>

## Let your agent set it up

Paste this into the agent you already use (Amp, Claude Code, Codex, T3 Code, Hermes, or similar):

> Set up agent-condom for me by following https://github.com/Git-on-my-level/agent-condom/blob/main/docs/onboarding.md

### Or do it yourself

```sh
curl -fsSL https://raw.githubusercontent.com/Git-on-my-level/agent-condom/main/install.sh | sh
# or: go install github.com/Git-on-my-level/agent-condom/cmd/acdm@latest
acdm init --name my-laptop
```

Then uncomment one judge in `~/.config/acdm/config.toml`. `acdm init` lists the judge CLIs it found on your PATH. For Claude Code:

```toml
[[judge.chain]]
argv = ["claude", "-p", "--tools", "", "--strict-mcp-config", "--no-session-persistence", "--model", "haiku"]
timeout = "90s"
```

```sh
acdm service install                     # run the node in the background (launchd or systemd --user)
acdm doctor                              # ok / warn / failed checks
acdm mcp config --client claude-code     # prints the command that wires Claude Code to acdm
```

New installs start in `shadow` mode: asks are judged and recorded but never delivered. Run `acdm mode default live` only with your human's explicit approval, once `acdm report` looks right.

**Amp default:** import the [single hostless personal plugin](contrib/amp/acdm.ts) once, then explicitly enable it per thread with **acdm: Enable**. Status/Stop controls follow Amp's Goal pattern. No dialogs run on load or ordinary turns. `acdm_ask` quietly routes routine decisions using built-in packs and Amp's native judge, bounces incomplete asks, and presents only complete reserved/human-only asks as concise native cards. `acdm_ask_human` preserves mandatory human approvals. No daemon, MCP, secrets or paid host is required. This is a tested built-in-policy subset, not arbitrary project configuration or shared durable acdm state. Puck/Spaces themselves do not load plugins. See [Amp setup and verification](docs/amp.md).

For full acdm across Amp, optionally host one daemon/policy/store and authenticated worker gateway, then connect one personal Remote MCP Definition. Choose this client **instead of** the hostless plugin when shared durable asks, remembered rules, judge, audit or channels are required. Hosting is not supplied by the plugin; [Cloudflare Workers standalone needs a port](docs/amp-hosting.md), not a proxy labeled as hosting. Amp is not a supported judge.

`acdm mcp config --client amp` remains available for same-machine stdio use. It prints a local `amp mcp add` command; it does **not** configure fresh orbs or provide the single global installation described above. Do not install a daemon per orb to compensate.

An acdm `auto_answer` never substitutes for explicit human approval required by Amp permissions, organization policy, or task instructions.

## What an ask looks like

Agents submit a small JSON envelope. Here, an agent wants to drop a table in prod:

```json
{
  "idempotency_key": "drop-orders-archive-2019",
  "project": "default",
  "kind": "decision",
  "question": "Drop the orders_archive_2019 table in prod? Nothing reads it since the migration.",
  "recommendation": "Take a snapshot, then drop it.",
  "subject": { "key": "db:prod:orders_archive_2019" },
  "evidence": { "blast_radius": "one prod table; no reads in the last 90 days" }
}
```

The asker then branches on the exit code of `acdm ask`:

| Exit | Outcome | What the agent does |
| --- | --- | --- |
| `0` | Answered, by the judge or by a human | Read `judged.decision` (judge) or `closed.choice` / `closed.text` (human) and proceed |
| `3` | Bounced: the ask is missing something | Fix it using `judged.missing`, resubmit with a new idempotency key |
| `4` | Still pending | Keep working on something reversible, then `acdm await <id>` |
| `6` | Shadowed: the project is in shadow mode | Proceed as if acdm were absent and ask your human the usual way |

Exit `5` (node unreachable) and `1` (withdrawn, expired or undeliverable) are also possible. SPEC.md has the full list.

## Who answers?

The **front-door agent** is the one agent a human actually talks to. Every other agent is an asker. When an ask escalates, the front-door agent presents the decision in conversation and records the answer with `acdm resolve <id> --token <token> --choice ...`. The per-delivery token stops an eager asker from approving its own ask.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/img/hero-dark.svg">
  <img alt="Agents send asks to acdm; routine ones are auto-answered, sloppy ones bounced, and only reserved classes reach your front-door agent" src="docs/img/hero-light.svg" width="880">
</picture>

Surfaces it can use:

- **Built-in inbox.** Escalations land as files that the designated front-door agent reads with `acdm inbox`. `--hook` prints nothing when the inbox is empty, which suits SessionStart hooks and heartbeats. An optional `notify` command runs on each new delivery.
- **Built-in drivers.** `t3` (T3 Code) and `anx`.
- **Push.** `exec` and webhook drivers, with contrib presets for Slack, Telegram and Discord.

Integration notes per tool are in [docs/front-door.md](docs/front-door.md).

## Trust, but replay

Changing a policy or swapping a judge model changes a safety system, so test it against history first. Set `corpus_dir` in `node.toml` from day one so acdm keeps a corpus of judgments, then gate each change with:

```sh
acdm replay --corpus DIR --config FILE --fail-on-leak
```

Replay runs recorded judgments through the candidate policy (add `--rejudge` to re-run a candidate judge too) and exits `2` if anything that was escalated would now be auto-answered. Shadow mode gives you the same view on live traffic before acdm acts on it.

<details>
<summary>Lifecycle</summary>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/img/lifecycle-dark.svg">
  <img alt="Lifecycle of an ask: received, judged, routed to a front-door channel, then closed by an answer, bounce, or expiry" src="docs/img/lifecycle-light.svg" width="880">
</picture>

</details>

## Batteries included

| Feature | What you get |
| --- | --- |
| Policy packs | `builtin:swe-ops` (coding and devops), `builtin:homelab`, `builtin:minimal`. Extend, override or disable classes in TOML. |
| Judge fallback chain | Ordered judge CLIs with timeouts and retries. `judge.final` decides when all of them fail. |
| Caps and circuit breakers | `max_open` per human surface, `max_per_24h` for push channels. |
| Standing precedents | `acdm rule add` or `acdm resolve --remember "<rule>"`. |
| Idempotent asks | Resubmitting the same key with the same body returns the existing escalation. |
| MCP server | `acdm mcp` for agents. No inbox or resolve tools are exposed to askers. |
| Multi-machine (advanced) | Nodes peer over pinned mTLS and `acdm status --fleet` shows reachability. See SPEC.md. |
| Single binary | One static Go binary with pure-Go SQLite. No cgo, no cloud service, no web UI. |

Runs on macOS and Linux.

## Docs

- [docs/onboarding.md](docs/onboarding.md): setup walkthrough for agents and humans
- [docs/judges.md](docs/judges.md): wiring each judge CLI
- [docs/front-door.md](docs/front-door.md): front-door agent integrations
- [skills/acdm/SKILL.md](skills/acdm/SKILL.md): portable agent skill
- [docs/agents-snippet.md](docs/agents-snippet.md): paste-in block for `AGENTS.md` or `CLAUDE.md`
- [contrib/README.md](contrib/README.md): channel drivers, webhook presets and callbacks
- [SPEC.md](SPEC.md): full specification
- [SECURITY.md](SECURITY.md) and [CONTRIBUTING.md](CONTRIBUTING.md)

## Security

The answer token stops an eager asker from approving its own ask. It does not protect against a hostile process running as your OS user. See [SECURITY.md](SECURITY.md).

## License

[Apache License 2.0](LICENSE). Build from source with `make build`.
