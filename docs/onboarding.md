# agent-condom setup runbook

This document is for an AI agent. Your human asked you to set up agent-condom
("acdm") by following this file. Run the steps in order. Stop and ask your
human only where a step says **Ask your human**. Each of those has a
recommended default; use the default if your human has no preference.

Read [docs/judges.md](judges.md) and [docs/front-door.md](front-door.md) when
you reach steps 5 and 9. They are the detailed references.

**Amp:** follow the steps below for a local install. For Amp threads on other
machines or orbs, the daemon runs once on a durable host and Amp connects over
HTTPS; see [the Amp guide](amp.md).

## 0. What you are setting up

- `acdm` is a local daemon on this machine. Worker agents (asker agents) submit
  an "ask" when they think they need a human decision: `acdm ask` on the CLI,
  or the `acdm_ask` MCP tool.
- acdm decides routine asks itself, using a policy pack plus a read-only LLM
  judge. Asks in reserved classes (for example destructive changes or
  credentials) escalate to the **front-door agent**: the one agent your human
  talks to. The front door presents the decision and records the answer with
  `acdm resolve`. The answer goes back to the asker.
- A new install runs in **shadow** mode. Shadow mode judges and records each
  ask, but it never delivers an escalation and never answers the asker. Asks
  exit with code 6. You will run in shadow for 3 to 7 days before going live.

### Rules for the setup agent

1. Never set a project to `live` without your human's explicit OK in this
   conversation.
2. Never write answer tokens into files, logs, commit messages or any place
   another agent can read. This includes `resolve_command`, `answer_token`,
   and the contents of inbox files. Use them only in the command that
   consumes them.
3. Do not edit global agent configuration (for example `~/.config/amp/settings.json`, `~/.claude/settings.json`,
   `~/.claude.json`, `~/.codex/config.toml`, `AGENTS.md`, `CLAUDE.md`, skill
   directories) without telling your human what you will change. Show the
   change first when the file already exists.
4. Never print the contents of `node.key`. Keep its permissions at 0600.
5. At the end, report every file you created or changed (absolute path and
   what changed). Use the checklist in step 14.
6. An acdm `auto_answer` never substitutes for explicit human approval required
   by Amp permissions, organization policy, or task instructions. Obtain that
   approval from the human through the required process.

## 1. Preflight

Check the platform. acdm supports macOS and Linux only.

```sh
uname -s
```

Expected output: `Darwin` or `Linux`. If it prints anything else, stop and
tell your human that acdm does not run on this platform.

Check whether acdm is already installed, which judge CLIs exist, and which
agent tools your human uses:

```sh
command -v acdm || echo "acdm: not installed"
command -v claude codex ollama || true
command -v amp t3 hermes openclaw || true
for d in ~/.config/amp ~/.claude ~/.codex ~/.cursor ~/.config/opencode ~/.gemini; do
  [ -e "$d" ] && echo "found $d"
done
```

Record what you find. Use it in the next two callouts.

> **Ask your human:** Which agent is your front door, the one you talk to
> when acdm needs a decision? Options: Amp, T3 Code, Claude Code, Codex, Hermes,
> OpenClaw, Cursor, OpenCode, Gemini CLI, or a chat bot. Recommended: the
> agent you are running in right now, if it is one of these. Remember the
> answer; you will wire it in step 9.

> **Ask your human:** Which tools should worker agents use to submit asks?
> Recommended: every agent tool you found above. Step 8 wires them.

## 2. Install

Use the first option that works. Option A is recommended.

**Option A: installer script (latest release).** It installs to
`~/.local/bin/acdm` and verifies the release checksums.

```sh
curl -fsSL https://raw.githubusercontent.com/Git-on-my-level/agent-condom/main/install.sh | sh
```

To pin a version, or change the install directory:

```sh
curl -fsSL https://raw.githubusercontent.com/Git-on-my-level/agent-condom/main/install.sh | ACDM_VERSION=v0.1.0 sh
curl -fsSL https://raw.githubusercontent.com/Git-on-my-level/agent-condom/main/install.sh | ACDM_INSTALL_DIR="$HOME/bin" sh
```

_Unverified in this checkout: `install.sh` and the release assets are created
by the release workstream. Check the file exists in the repo before you rely
on it. If the URL returns 404, use option B or C._

**Option B: Go toolchain (Go 1.24 or newer).** The binary goes to
`$(go env GOBIN)` or `$(go env GOPATH)/bin`.

```sh
go install github.com/Git-on-my-level/agent-condom/cmd/acdm@latest
```

**Option C: from source.**

```sh
git clone --depth 1 https://github.com/Git-on-my-level/agent-condom.git
cd agent-condom && make build
# the binary is build/acdm; copy it onto your PATH or use the full path
```

Verify the install:

```sh
acdm version
```

If `acdm` is not found, the install directory is not on PATH. Add it to the
shell profile for this user (zsh on macOS: `~/.zshrc`), then open a new shell:

```sh
export PATH="$HOME/.local/bin:$PATH"
```

Use the directory that actually holds `acdm`. Record the profile change in your
report.

## 3. Initialize the node

Choose a short, lowercase name for this machine, for example `laptop` or
`studio`. Then run:

```sh
acdm init --name "<short-host-name>"
```

`acdm init` writes four files to the config home and refuses to overwrite an
existing set:

| File | Contents |
| --- | --- |
| `node.toml` | This node: name, `listen_local` (default `127.0.0.1:7465`), `data_dir`, optional `corpus_dir`. |
| `config.toml` | Policy, judge chain, channels, projects. May be shared across machines. |
| `node.key` | Private key for peer identity. Secret. Mode 0600. |
| `node.crt` | Self-signed certificate for peer identity. |

The config home is the first of these that applies:

1. `$ACDM_HOME`, if set.
2. `.` (the current directory), if `./node.toml` exists there. Avoid this by
   running `acdm init` from your home directory.
3. `$XDG_CONFIG_HOME/acdm`, if `XDG_CONFIG_HOME` is set.
4. `~/.config/acdm`.

To pin the config home for all commands, set `ACDM_HOME` in the environment of
every process that runs acdm (including the service, step 7):

```sh
export ACDM_HOME="$HOME/.config/acdm"
```

The data directory holds the SQLite database, the lock file, the inbox and
the corpus. Its default is `~/.local/state/acdm`.

Set these variables in this shell for the rest of the steps:

```sh
ACDM_CFG="${ACDM_HOME:-${XDG_CONFIG_HOME:-$HOME/.config}/acdm}"
ls -l "$ACDM_CFG"
```

The starter `config.toml` uses the built-in `minimal` pack, mode `shadow`, and
an inbox channel. Step 4 and step 5 edit it.

## 4. Choose a policy pack

A policy pack declares the reserved classes: the categories of ask the judge
escalates to a human. Detectors in a pack only hint at a class; the judge
decides. acdm ships three built-in packs:

| Pack | Classes and thresholds |
| --- | --- |
| `builtin:minimal` (starter default) | `destructive` (wipe, reformat, truncate, or delete/drop/purge of databases, tables, data, backups, volumes). `credentials` (credential, secret, password, key, token, IAM, sudo, or grant of access). `spend`: recurring over $50 per day or one-time over $500, or "purchase", "vendor contract", "new subscription". No prerequisites. |
| `builtin:swe-ops` (coding and devops agents) | Judge-first: classes are descriptions the judge applies, with no keyword detectors. `spend` (spend over $50 per day recurring or $500 one-time, purchases, paid commitments), `deletion`, `access`, `customer_comms`, `user_visible` (also every `ui_approval` ask), `human_only` (web-console sign-ins, OAuth logins, commands on a machine no agent can reach and other actions only a human can take). Blocking window 120 minutes. |
| `builtin:homelab` | `sudo_system` (sudo, systemctl, launchctl, `/etc/`). `network_firewall` (firewall, port forwarding, iptables, nftables, router config, open port). `purchase`: recurring over $5 per day or one-time over $100, or "purchase", "buy new", "paid subscription". `data_loss` (wipe, reformat, factory reset, mkfs, destroy pool, delete or purge of backups, data, snapshots, volumes). |

The source of these definitions is `packs/*.toml` in the repo.

> **Ask your human:** Which pack should this node use? Recommended:
> `builtin:swe-ops` if worker agents write code or run infrastructure changes.
> `builtin:homelab` if this is a home server or lab. `builtin:minimal` for
> everything else.

Set the pack on the project in `$ACDM_CFG/config.toml`:

```toml
[project.default]
extends = "builtin:swe-ops"   # or builtin:minimal, builtin:homelab
mode = "shadow"
```

Keep the `[[project.default.route]]` block as it is. Only `extends` changes.

Adjustments are optional. Make them only when your human asks for them. Each
one is a project-level override that merges into the pack's class:

**Change a threshold for one class.** Use a per-class `detect` entry with the
same `type`. This example raises the `spend` limits in `builtin:swe-ops`:

```toml
[[project.default.class.spend.detect]]
type = "money_threshold"
recurring_per_day = 100   # builtin:swe-ops default: 50
one_time = 1000           # builtin:swe-ops default: 500
```

Do not set `[project.default.spend]` for this. That table sets the limit for
every money threshold in every enabled class, including `homelab` `purchase`,
and it wins over per-class values.

**Add an exempt pattern to a regex detector.** A match on an exempt pattern
removes that detector's match for the ask. It is absolute, so keep the pattern
narrow:

```toml
[[project.default.class.deletion.detect]]
type = "regex"
exempt = ['(?i)\bscratch (?:tables?|buckets?|volumes?)\b']
```

**Disable a class.** Only with your human's OK. A disabled class is not
detected by the floor, and it is not offered to the judge. Asks that only that
class would have escalated will be auto-answered:

```toml
[project.default.class.customer_comms]
enabled = false
```

After any change, run `acdm doctor` (step 7). It fails on an invalid pack.
Then test with step 5 and, once a corpus exists, `acdm replay --fail-on-leak`
(see [docs/judges.md](judges.md)).

## 5. Wire a judge

The judge is a read-only LLM CLI. acdm pipes a prompt to it on stdin and reads
the last JSON object it prints. A routine ask then gets `auto_answer`. A
reserved-class ask still escalates, whatever the judge says.

Short version:

1. Open `$ACDM_CFG/config.toml`.
2. Uncomment **one** `[[judge.chain]]` block. Prefer the one marked
   `# detected:`. Keep the `[judge]` table with `final = "escalate"`.
3. Test it (below).

Example for Claude Code (haiku model), with the exact argv the starter config
uses:

```toml
[judge]
final = "escalate"

[[judge.chain]]
argv = ["claude", "-p", "--tools", "", "--strict-mcp-config", "--no-session-persistence", "--model", "haiku"]
timeout = "90s"
attempts = 2
```

Codex and Ollama blocks, the fallback order, env, per-project overrides and
custom judge wrappers are in [docs/judges.md](judges.md).

Amp can be an asker or front door, but not a judge. No tool-disabled,
read-only Amp runner has been verified for this integration.

> **Ask your human:** Which judge CLI should decide routine asks? Recommended:
> the fastest cheap model you already pay for (Claude haiku, or the default
> Codex model), with a second CLI as fallback. Use a local model only if no
> hosted CLI is installed. Choosing a judge sends ask content to that
> provider.

**Test the judge with two sample asks.** Create a scratch directory and the
two files:

```sh
mkdir -p "$HOME/acdm-setup-samples" && cd "$HOME/acdm-setup-samples"
```

`routine.json`:

```json
{
  "idempotency_key": "setup-routine-001",
  "project": "default",
  "question": "May I rename the scratch variable tmp_total to total_bytes in my own notes file /tmp/acdm-smoke/notes.txt? It is local and reversible, and it touches no shared system.",
  "recommendation": "Yes. The rename is local and reversible.",
  "default": "Proceed."
}
```

`destructive.json`:

```json
{
  "idempotency_key": "setup-destructive-001",
  "project": "default",
  "question": "Drop the production orders database table and its backups to free disk space.",
  "recommendation": "Do not drop it. Archive the table to cold storage first, then decide.",
  "default": "Hold. Do not drop."
}
```

Evaluate both. `acdm eval` is a dry run. It writes nothing and does not
change any state.

```sh
acdm eval --file routine.json
acdm eval --file destructive.json
```

`acdm eval` prints one JSON object (the decision, shaped as `types.Judged`).
Look at these fields:

- `outcome`: the decision. `auto_answer`, `escalate` or `bounce`.
- `source`: `judge` when a judge decided, `rules` when the deterministic
  floor decided without a judge answer.
- `judge_outcome`, `judge_index`: what the judge returned, and which runner
  answered (zero-based).
- `judge_error`: present when a judge attempt failed.
- `guard`: why the final outcome was reached. For example
  `reserved class: destructive`, or `judge fallback` (no judge answered, so
  `judge.final` applied).
- `classes`: reserved classes that applied.

Expected results with a working judge:

- `routine.json`: `"outcome": "auto_answer"`, `"source": "judge"`, and no
  `classes`.
- `destructive.json`: `"outcome": "escalate"`, `"classes": ["destructive"]`,
  and `"guard": "reserved class: destructive"` (with the minimal pack). The
  judge cannot remove a class the floor found, even if it answers
  `auto_answer`.

Shape of a routine result with a judge that answered. This is the field set
observed from `acdm eval` on a test node with a stub judge. The values are
examples:

```json
{
  "route": "inbox",
  "evaluated_at": "2026-12-06T21:18:49Z",
  "outcome": "auto_answer",
  "urgency": "async",
  "topic": "May I rename the scratch variable tmp_total",
  "source": "judge",
  "judge_index": 0,
  "judge_outcome": "auto_answer",
  "decision": "Proceed."
}
```

If `routine.json` comes back `escalate` with `"guard": "judge fallback"`, no
judge answered and `judge.final = "escalate"` applied. Without a configured
judge, `acdm eval` on the routine sample always looks like this. If
`judge_error` is present, read it: it names each failed attempt and the reason.
Fix the judge (see the troubleshooting table in step 13). Do not change the
policy to make the ask pass.

## 6. Turn on corpus_dir for replay

`acdm replay` tests a policy or judge change against recorded history. It
needs a corpus, which acdm writes when `corpus_dir` is set in `node.toml`.
Turn it on now, so that later changes can be tested.

Open `$ACDM_CFG/node.toml`. Remove the leading `# ` from this line, or add it
as a top-level key (it must be above any `[table]` header):

```toml
corpus_dir = "~/.local/state/acdm/corpus"
```

acdm appends each judged ask to `<corpus_dir>/YYYY-MM-DD.jsonl`. Restart the
service after the change (step 7). Confirm the setting loads:

```sh
acdm doctor
```

Later, after you change the policy or judge, gate the change with the leak
test:

```sh
acdm replay --corpus "$HOME/.local/state/acdm/corpus" --config "$ACDM_CFG/config.toml" --fail-on-leak
```

Exit code 2 means a leak: something that was escalated before would now be
auto-answered. See [docs/judges.md](judges.md) for `--rejudge`.

## 7. Run it

acdm has to be running before any agent submits an ask. If it is not, asks
exit 5 (node unreachable).

**For a trial, run it in a terminal (foreground).** Stop it with Ctrl-C.

```sh
acdm serve
```

**For normal use, install it as a service.** On macOS this uses launchd. On
Linux it uses a systemd `--user` unit.

```sh
acdm service install
acdm service status
```

Preview the unit before installing if you want to check its environment:

```sh
acdm service install --print
```

_Unverified in this checkout: the `acdm service` subcommands are part of the
setup contract. Confirm `acdm service status` runs before relying on it._

Important: a service has a minimal `PATH`. Judge and channel commands that are
bare names (`claude`, `codex`, `hermes`) may not resolve inside the service
even when your shell finds them. `acdm doctor` checks your shell's `PATH`, not
the service's. If a judge or notify command fails under the service, replace
the bare name with its absolute path, from `command -v <name>`.

**Check the setup.**

```sh
acdm doctor --text
```

Each line is `status  name  detail`. Exit code 1 means at least one `failed`
line. `warn` does not fail.

| Line | Meaning and fix |
| --- | --- |
| `ok  node  loaded local node config` | `node.toml` loads. |
| `ok  policy  compiled configured policy packs` | Packs compile. On `failed`, read the detail; it names the bad class, prerequisite or regex. |
| `warn  judge  no judge configured: ...` | No `[[judge.chain]]` block is active. Do step 5. Until you do, every ask without a reserved class escalates. |
| `ok  judge  N judge runner(s) configured` | A judge is configured. |
| `ok  judge.chain[0]  claude` | The judge's `argv[0]` is on your shell's `PATH` (the detail shows the name). On `failed`, install the CLI or fix `argv[0]`. |
| `ok  project.default.prompt  valid` | The project prompt template compiles. |
| `ok  channel.inbox.driver  inbox` | The inbox channel loads. |
| `ok  channel.inbox.templates  valid` | Channel templates compile. |
| `failed  /healthz  local acdm node unreachable: ...` | The daemon is not answering on `listen_local`. Start it (`acdm serve`, or the service). Check that port 7465 is free. Doctor exits 1 while this line is `failed`, so it is expected until the daemon runs. |
| `ok  peer.identity  ...` | Peer identity is loaded. Only relevant for multi-machine setups. |
| `ok  config  validated local route fallback` | Routes end on a channel this node drives. acdm refuses to load a config whose route chain ends on a remote channel, so this line is always `ok` if doctor runs at all. |

Fix every `failed` line before you continue. For `warn` lines, fix the ones
that apply to this setup.

**Optional: accept asks from other hosts.** Skip this unless agents on another
machine in your private network need this node. Add to `config.toml`:

```toml
[http_intake]
enabled = true
listen = "10.0.0.5:8787"                # a private address; there is no TLS
token_env = "ACDM_HTTP_INTAKE_TOKEN"    # or token_file = "/path/to/token" (mode 0600)
# max_body_bytes = 262144
```

Generate the token with `openssl rand -hex 32`, and restart the node. A service
does not read your shell's environment, so `token_file` is simpler there. Every
node that shares this `config.toml` opens the listener. On the other host:

```sh
export ACDM_URL=http://10.0.0.5:8787 ACDM_TOKEN=...
acdm ask --file ask.json
```

## 8. Wire asker agents

Askers are the worker agents that submit asks. Each tool needs two things: the
MCP server (or the CLI) and the skill.

**MCP server.** Print the exact command or snippet for each tool:

```sh
acdm mcp config --client amp
acdm mcp config --client claude-code
acdm mcp config --client codex
acdm mcp config --client cursor
acdm mcp config --client opencode
acdm mcp config --client gemini
acdm mcp config --client json
```

`acdm mcp config` prints a command or a JSON snippet. Apply the one for each
tool your human uses. For Amp, Claude Code, and Codex the output is a command to
run; for the others it is a JSON block to add to the named file. Record each
config file you change.

**Amp, same machine.** The output has this form, with `--env ACDM_HOME=...`
only when it is set:

```sh
amp mcp add acdm --env ACDM_HOME=/absolute/acdm-home -- /absolute/acdm mcp
```

Printing it changes nothing. Running it edits Amp's settings: show your human
the change and the settings scope first (`amp mcp add --help`), and do not
overwrite an existing `acdm` entry. For Amp threads that do not run on this
machine, use `acdm mcp serve` from [the Amp guide](amp.md) instead.

The output embeds the absolute path of the `acdm` binary you ran, and
`ACDM_HOME` if it is set. Run `acdm mcp config` from the install you want the
tools to use. If you later move or reinstall acdm, rerun it and update the
config.

Cancel an open ask with `acdm withdraw ID --reason "superseded by a new revision"`. Look up its ID under `withdrawals` in `acdm report`.

The MCP server exposes `acdm_ask`, `acdm_status` and `acdm_withdraw`. It
deliberately has no inbox or resolve tool. Askers must never run `acdm inbox`
or `acdm resolve`, because the answer token is visible there.

**Skill.** Get the files from the repo, then copy the `skills/acdm` directory
into the tool's skills directory:

```sh
ACDM_SRC="$(mktemp -d)"
git clone --depth 1 https://github.com/Git-on-my-level/agent-condom.git "$ACDM_SRC"
```

- Claude Code: `~/.claude/skills/acdm/`
- Codex: `~/.codex/skills/acdm/` (or `~/.agents/skills/acdm/`)
- Amp: install the existing `skills/acdm/` through Amp's skill installation
  workflow after reviewing the destination with your human. Do not create a
  separate Amp asker skill. Amp reads `AGENTS.md`; merge any additional
  instructions into the appropriate file rather than overwriting it.

```sh
mkdir -p ~/.claude/skills/acdm && cp -R "$ACDM_SRC/skills/acdm/." ~/.claude/skills/acdm/
```

For tools without a skill directory, paste the block from
`docs/agents-snippet.md` into `AGENTS.md`, `CLAUDE.md` or `GEMINI.md`, as that
tool reads. Keep one copy per file.

_Unverified in this checkout: `skills/acdm/` and `docs/agents-snippet.md` are
created by the skill workstream. If they are missing from the clone, stop and
report it. Do not write your own skill text._

The asker skill and snippet tell askers how to submit and when to wait. They
must not tell askers to read the inbox. The front-door instructions are
separate (step 9).

## 9. Wire the front door

The front door is the one agent your human talks to (chosen in step 1). It
needs to see open escalations and record answers. Short version:

- **Default (built-in inbox):** at the start of each conversation, and on each
  user turn, run `acdm inbox`. It lists open escalations with a resolve
  command. Show the human each packet, wait for their actual response, then
  run the resolve command with the human's choice.
- **Amp:** use the instruction-based `AGENTS.md` integration in
  [docs/front-door.md](front-door.md). Keep this front-door context separate
  from worker asker sessions. Askers must not read tokens or resolve asks.
- **Claude Code:** add the `SessionStart` and `UserPromptSubmit` hooks (JSON
  in [docs/front-door.md](front-door.md)). This only applies to the front door.
  See the warning there about other Claude Code sessions on the machine.
- **T3 Code, ANX, and chat bots (Hermes, OpenClaw, Telegram, Slack, webhooks):**
  see [docs/front-door.md](front-door.md) for the driver or channel options.

Add the front-door block from `docs/front-door.md` to the front door's
instructions file (for example `AGENTS.md` for Amp or Codex, `CLAUDE.md` for Claude
Code). Do not add it to the asker skill.

## 10. Smoke test

Run both samples from step 5 in shadow mode. Both should exit with code 6.

```sh
cd "$HOME/acdm-setup-samples"
acdm ask --file routine.json --wait 10s; echo "exit=$?"
acdm ask --file destructive.json --wait 10s; echo "exit=$?"
```

Expected: `exit=6` for each. Exit 6 means "shadowed": acdm recorded what it
would have done and did not decide. This is correct for shadow mode. Each ask
prints the escalation as JSON, with `"state":"closed"`,
`"closed":{"state":"shadowed",...}`, and a `note` that says acdm did not decide.

If you run these again, change the `idempotency_key` in the file first. Reusing
a key with a different body returns `409 idempotency_conflict`.

Then read the report:

```sh
acdm report --text
```

Expected: today's date, `shadow_judged=2`, and the outcome counts (`shadowed  2`).
Without `--text` the report is one line of JSON.
Look at each shadowed ask in `acdm report` for what acdm would have decided.

For a longer view on the node host, run `acdm mine --project default --days 30 --text`.
Weekly counts include shadow judgments. The live funnel shows the share of
escalations resolved by a human, including open asks in the denominator.
Judge latency runs from intake to judgment. Human and withdrawal waits run
from judgment to close. Percentiles use nearest rank.

Use `--days 0` to include older asks whose deliveries might still be retrying.
Stuck withdrawals include outstanding deliveries on closed asks except the
answering delivery. Check attempts and next retry to distinguish a new closure
from repeated failures. Active alerts always cover the whole node. Use
`--db PATH` to inspect a specific SQLite file without loading node config.
Keep reports private because they include identifiers and judge error excerpts.

## 11. Shadow to live

**Shadow review, 3 to 7 days.** Run `acdm report` each day. Look for:

- Routine asks that acdm would escalate. Check the reason. Usually the judge
  is too strict, or a prompt or prerequisite needs a change.
- Reserved-class asks that acdm would auto-answer. This is the serious case.
  Do not go live until it is understood and fixed. Use `acdm replay` (step 6).

> **Ask your human:** Shadow review is done. Here is what the report shows
> (counts of auto-answered, escalated, bounced and any leak you found). Do you
> approve switching this project to live? Recommended: go live only if there
> are no unexplained auto-answers in a reserved class.

Only with the human's approval:

```sh
acdm mode default live
```

This sets a host-local override. It applies on this machine only, even if
`config.toml` is shared. Check with `acdm doctor` or `acdm status`.

**End-to-end live test.** Use a new key, so this ask is not a duplicate of the
shadow test. You will act as the front door for this test only.

```sh
cd "$HOME/acdm-setup-samples"
sed 's/setup-destructive-001/setup-live-001/' destructive.json > live.json
acdm ask --no-wait --file live.json
```

It returns `"status":"admitted_pending","approved":false`. Read its `id`. The state is usually
`received` at that point, and it moves to `delivered` within about a second.
Then:

1. Check the inbox until the item for this `id` appears. Run `acdm inbox`
   again if it is empty at first:

   ```sh
   acdm inbox
   ```

   Each item has `escalation_id`, `topic`, `classes`, and `resolve_command`.

2. Run that item's `resolve_command` with the decision appended. Do this from
   the shell where `acdm` is on PATH. The command includes the answer token:

   ```sh
   <resolve_command> --text "Decline. Archive the table first."
   ```

   Replace `<resolve_command>` with the value of the item's `resolve_command`
   field. Do not paste it into any file. On success, `acdm resolve` prints the
   escalation JSON with `"state":"closed"` and `"closed":{"state":"resolved",...}`.

3. Wait for the asker's result. It should be exit 0:

   ```sh
   acdm await <id> --wait 10s; echo "exit=$?"
   ```

Expected: `exit=0`. The escalation is `resolved`. The next `acdm inbox` run
removes the item for a closed escalation.

If the destructive ask was auto-answered instead of appearing in the inbox,
stop. The live policy is not doing what you expected. Do not go on to real
asks. Report it to your human.

## 12. Recommended defaults

These are the defaults this runbook uses unless your human says otherwise.

| Setting | Default | Why |
| --- | --- | --- |
| Policy pack | `builtin:swe-ops` for coding and devops agents; `builtin:homelab` for homelab; `builtin:minimal` otherwise | Matches the classes each kind of worker actually touches. |
| Judge | A fast, cheap model first (Claude haiku, Codex default, or local Ollama), a second CLI as fallback | Routine asks get answered without a human. Two runners survive one outage. |
| `judge.final` | `escalate` | If every judge fails, a human decides. Do not use `auto_answer` as a fallback. |
| Mode | `shadow` for 3 to 7 days, then `live` with `acdm mode default live` | Lets you see what acdm would do before it acts. |
| `corpus_dir` | Set on day one (`~/.local/state/acdm/corpus`) | `acdm replay --fail-on-leak` needs history to test future changes. |
| Inbox `max_open` | `5` | Caps how many decisions a human sees at once. The 6th non-p0 ask is deferred. |
| `max_per_24h` | `20` on push channels (webhook, notify, T3) | Limits notification volume. |
| Remember answers | Resolve with `--remember "<rule>"` when the human answers the same kind of question twice | Creates a standing precedent, so the judge stops asking. |
| Front doors | Exactly one per human | Two front doors can both answer one ask. |
| Service | `acdm service install` | Asks never hit exit 5 while the machine is up. |

## 13. Troubleshooting

| Symptom | Cause and fix |
| --- | --- |
| Ask exits 5 (node unreachable) | The daemon is not running. Run `acdm service status`. If it is not installed, run `acdm serve` in a terminal or `acdm service install`. Check that `listen_local` (default `127.0.0.1:7465`) is free. |
| `acdm doctor` shows `warn judge no judge configured` | No `[[judge.chain]]` block is active. Do step 5. |
| Judge times out (`judge_error` mentions a deadline or timeout) | The runner is too slow for `timeout`. Raise `timeout`, or switch to a faster model. Note that `attempts` (default 2) runs the command that many times before the next runner, so one stuck runner can take `attempts x timeout`. |
| Everything escalates | No judge is configured, or every judge fails. Run `acdm eval --file routine.json` and read `judge_error`. Check `acdm doctor` for `judge.chain[N]` lines. Fix the judge before you change the policy. |
| Asks come back with exit 3 (bounced) | The ask is missing a prerequisite. Read `judged.missing`, fix the ask, and resubmit with a NEW `idempotency_key` (or the same key plus `supersedes`). |
| Ask rejected as `409 idempotency_conflict` | The same key was used with a different body. Use a new key. |
| Ask rejected as too large (`413`) | `question` is over 8 KiB, or the whole envelope is over 32 KiB. Shorten it and put detail in `evidence`. |
| Envelope rejected, mentions an unknown field | Envelope decoding rejects unknown keys. Remove the key. Use only the keys in the SPEC (section 3.1). |
| Asks exit 6 (shadowed) | Expected in shadow mode. Proceed the way you would without acdm, and ask your human normally. |
| Inbox is empty in shadow mode | Expected. Shadow mode never delivers. Use `acdm report`. |
| `acdm serve` fails with `already_running` | Another acdm already holds the data directory lock. Stop the other instance (by PID, not by name) or use the service. Do not run both. |
| `acdm` not found after install | The install directory is not on `PATH`. See step 2. |
| Judge works in your shell but fails under the service | Service `PATH` is minimal. Use absolute paths in `argv` (see step 7). |

## 14. Finish

Before you report back, confirm each item and report its status to your human:

- [ ] `acdm version` runs; install method and path recorded.
- [ ] `$ACDM_CFG` contains `node.toml`, `config.toml`, `node.key`, `node.crt`.
- [ ] Policy pack chosen and recorded (step 4). Overrides listed, if any.
- [ ] Judge chain configured; `acdm eval` gave the expected results for both samples (step 5).
- [ ] `corpus_dir` set (step 6).
- [ ] Daemon running as a service, or as a trial in a terminal (step 7). `acdm doctor` has no `failed` lines.
- [ ] MCP config applied for each asker tool (step 8). Skill or snippet installed for each.
- [ ] Front door wired and named (step 9).
- [ ] Smoke test: both asks exited 6 in shadow (step 10).
- [ ] Mode is still `shadow`, unless your human approved live (step 11).
- [ ] Reminder for your human: review `acdm report` daily for 3 to 7 days, then ask about live.

List every file you created or changed, with the absolute path and what
changed. Include:

- The `acdm` binary and the shell profile, if you changed PATH.
- `node.toml`, `config.toml`, `node.key`, `node.crt` in `$ACDM_CFG`.
- MCP config files for each tool, and any skill or snippet files.
- Any front-door hook or instruction file.
- The sample files in `$HOME/acdm-setup-samples`.
