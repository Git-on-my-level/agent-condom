# Front door

A front door is the one agent a human talks to who also answers for acdm. Each
human has exactly one. Worker agents are askers. They submit asks, and they
never see answer tokens.

The front door does three things:

1. Learns about open escalations (`acdm inbox`, or a channel's own surface).
2. Presents each decision to its human, with the exact scope, recommendation,
   consequence, default, and classes. It does not decide for the human.
3. Records the human's answer with `acdm resolve`, using the escalation's
   `resolve_command`. The answer then goes back to the asker.

The answer token is what makes step 3 work, and it is also the thing to protect.
The front door sees the token. Askers must not. The MCP server has no inbox or
resolve tool, for that reason.

When an ask names an `approval_requirement`, an independent rule requires a
fresh human decision despite existing task authorization. All judge hooks
are bypassed. A standing rule cannot waive the requirement. Obtain the actual
human decision and record nonblank `--by` attribution. Token, peer, and polled
resolutions require that attribution for mandatory approvals. Token possession
is a capability, and `by` is an attribution label, not verified human identity.
Never infer approval from a denial, dismissal, withdrawal, cancellation,
silence, shadow result, or unreachable service.

Read [docs/onboarding.md](onboarding.md) step 9 first. Then choose the section
below that matches your front door.

## Built-in inbox (default)

The inbox channel writes one file per escalation into a local directory:
`<data_dir>/inbox/<channel name>/<delivery_id>.json`. With the starter config,
that is `~/.local/state/acdm/inbox/inbox/`. The directory is created with mode
0700 and the files with mode 0600.

Each file holds `topic`, `question`, `recommendation`, `default`, `classes`,
`urgency`, `subject_url`, `packet` (the rendered text, including the resolve
command), and `resolve_command`.

The front door reads it with:

```sh
acdm inbox              # human-readable blocks, one per open escalation
acdm inbox --json       # JSON array of the same items
acdm inbox --hook       # prints nothing when empty; otherwise a token-free summary
acdm inbox --all        # also includes notices (informational, no resolve command)
```

`acdm inbox` also deletes files whose escalation has closed. It asks the daemon
for each escalation's state. If the daemon is unreachable, it lists every item
and says so on stderr, and it deletes nothing.

**When to check.** Pick the trigger that your front door supports:

- At the start of each conversation.
- On each new user message.
- On a heartbeat or cron, for front doors that do not get user turns (for
  example, a chat bot). Run `acdm inbox --hook` on the schedule. When it prints
  anything, run `acdm inbox` and present each packet to your human with your
  chat tool.

`acdm inbox --hook` output, when something is open, looks like this. It never
includes answer tokens or resolve commands, because hook output can land in
sessions that are not the front door:

```text
acdm: 1 open escalation(s) need your human's decision.
- <topic> (<escalation-id>, <urgency>)
If you are your human's front-door agent, run `acdm inbox` for each packet and its resolve command, present them, and resolve with the human's answer. Otherwise ignore this; never resolve your own asks.
```

The `resolve_command` in each item begins with `acdm`. The front door's shell
must find the binary on `PATH`. It must also use the same `ACDM_HOME` as the
daemon, if the daemon uses a non-default one.

**Answering.** For each item, after the human decides, run its
`resolve_command` and add the decision:

```sh
<resolve_command> --choice "<the human's choice>" --by "<human's name>"
<resolve_command> --text "<the human's decision in their words>" --by "<human's name>"
```

Add `--remember "<rule>"` (and optionally `--remember-days N`) only when the
human asks for a standing rule. `acdm resolve` then creates a precedent the
judge can apply next time. It cannot replace a fresh decision required by
`approval_requirement`.

When the escalation is resolved, the asker's `acdm ask --wait` or
`acdm await` returns exit 0.

## Claude Code

Claude Code runs the inbox check through hooks. `acdm inbox --hook` prints
nothing when nothing is open. When something is open, it prints a short,
token-free summary that Claude Code adds to the model's context, which prompts
the front door to run `acdm inbox` for the full packets. This covers the
`SessionStart` and `UserPromptSubmit` events.

Add this to the front door's settings file. For a single-user setup, that is
`~/.claude/settings.json`. If the file already has a `hooks` key, merge the two
event lists rather than overwriting the file:

```json
{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"acdm inbox --hook"}]}],"UserPromptSubmit":[{"hooks":[{"type":"command","command":"acdm inbox --hook"}]}]}}
```

Pretty-printed, the same content is:

```json
{
  "hooks": {
    "SessionStart": [
      { "hooks": [ { "type": "command", "command": "acdm inbox --hook" } ] }
    ],
    "UserPromptSubmit": [
      { "hooks": [ { "type": "command", "command": "acdm inbox --hook" } ] }
    ]
  }
}
```

> **Prefer a project-scoped hook.** A hook in `~/.claude/settings.json` runs
> in worker sessions too. The hook output carries no tokens, but it still
> nudges every session about open escalations. If worker agents on this
> machine run Claude Code under the same account, do one of these instead:
>
> - Put the same `hooks` block in a project settings file, `.claude/settings.json`,
>   in the directory where the front door runs. Only sessions started there load it.
> - Run the front door with its own Claude Code configuration directory
>   (`CLAUDE_CONFIG_DIR`, if your Claude Code version supports it), and put the
>   hooks in that directory's `settings.json`.
>
> Either way, the skill tells asker agents never to run `acdm inbox` or
> `acdm resolve` for their own asks.

Add the front-door instruction block (below) to the front door's `CLAUDE.md`.

## Amp, Codex, Cursor, OpenCode and Gemini CLI

These tools take instructions rather than hooks, in this setup. Add the
front-door block to the tool's instruction file, and keep it out of the asker
skill:

- Amp: `AGENTS.md`
- Codex: `AGENTS.md`
- Cursor: its rules or `AGENTS.md`
- OpenCode: `AGENTS.md`
- Gemini CLI: `GEMINI.md`

Merge the block into existing instructions after showing the human the change.
For Amp, use a dedicated front-door context and an `AGENTS.md` scoped to that
context, not a global or shared worker instruction file. Worker asker sessions
use the existing acdm asker skill and must never read inbox tokens or resolve
their own asks. This is an instruction-based inbox integration, not an Amp
hook or judge runner.

A [hosted Amp connection](amp.md#hosted-amp-streamable-http-mcp) via
`acdm mcp serve` does not provide inbox or resolution access. Run this
front-door procedure only with approved access to the central host or an
existing human channel. Do not
install another daemon in a front-door orb or share human tokens with the
worker pool to compensate for missing remote human tools.

Front-door block:

```markdown
## acdm front door

You are this human's acdm front door. Worker agents submit asks to acdm. You
present the escalations that reach your human, and you record the answers.

- At the start of each conversation, and at each new user message, run `acdm inbox`.
- For each open escalation, show the human the exact scope, recommendation,
  consequence, default, and classes. Include any independent approval
  requirement. Do not decide for the human.
- Wait for the human's actual response before resolving. A recommendation,
  default, silence, or acdm `auto_answer` is not that response. Never infer
  approval from a decline, dismissal, withdrawal, cancellation, shadow result,
  or unreachable service.
- After the human responds, run that item's `resolve_command`, adding
  `--choice "<choice>"` or `--text "<decision>"` with the human's words and
  nonblank `--by "<human's name>"`. Attribution does not verify identity. Add
  `--remember "<rule>"` only if the human asks for a standing rule.
- Never show a `resolve_command`, an answer token, or an inbox file's contents
  to anyone except your human, and never write them to a shared channel or a file
  another agent reads.
- Never resolve an ask you filed yourself.
- An acdm `auto_answer` never substitutes for explicit human approval required
  by Amp permissions, organization policy, or task instructions. Obtain that
  approval from the human through the required process.
- Do not change the acdm configuration or its mode without the human's approval.
```

## T3 Code

The built-in `t3` driver delivers each escalation as a new thread in a T3
project, or into an existing thread for the same subject. The human answers in
that thread. The agent in that thread runs `acdm resolve`.

Channel config, with options from `internal/driver/t3.go`:

```toml
[channel.decisions]
driver = "t3"
home = "*"                 # driven by whichever node owns the escalation
max_open = 5
max_per_24h = 20
ack_timeout = "60s"        # timeout for each t3 CLI call; adjust if t3 is slow

[channel.decisions.options]
project = "/absolute/path/to/decisions-project"   # T3 project ID or path; default "."
title_prefix = "[DECIDE]"  # counts open threads for max_open; keep title_template starting with this
sends_per_handle_24h = 20  # default 20 when unset
# base_dir = "/path/to/t3/userdata"                # explicit T3 data dir (optional)
# provider = "<provider-instance>"                 # placeholder: from your T3 settings
# model = "<model-slug>"                           # placeholder: from your T3 settings
# title_template = "[DECIDE] {{.Topic}} ({{.Key}})"  # the default
# packet_template = '''...'''                      # Go template; see below

[channel.decisions.options.kind.review]
provider = "<provider-instance>"   # placeholder
model = "<model-slug>"             # placeholder
```

Then route to it, with the inbox as the local fallback:

```toml
[[project.default.route]]
chain = ["decisions", "inbox"]
```

Options and behavior, from the driver:

- `project`: T3 project ID or path. Threads are listed for this project only.
- `base_dir`: the T3 data directory, passed as `--base-dir`. Optional.
- `title_template`: a Go template for new thread titles. Default
  `[DECIDE] {{.Topic}} ({{.Key}})`.
- `title_prefix`: `max_open` counts open threads whose titles start with this.
  Default `[DECIDE]`. If you change `title_template`, keep it starting with
  this prefix, or the cap will not count your threads.
- `sends_per_handle_24h`: how many packets one thread can receive per 24 hours.
  Default 20. The count is kept in a ledger file. Its path is `ledger_path`, or
  `<state_dir>/t3-sends.jsonl` when a state directory is configured. Without one,
  the count is kept in memory and resets when the daemon restarts.
- `provider`, `model`: used for new threads. The `kind.<name>` table overrides
  them for escalations of that kind. The table key is the envelope's `kind`
  (default `decision`).
- `packet_template`: a Go template for the packet text. It can use `.Envelope`,
  `.Judged`, `.Topic`, `.Key`, `.SubjectURL`, `.Recommendation` and
  `.ResolveCommand`. A ready-made UI review template is in
  `contrib/templates/swe-ui-review.md`. Set it as a TOML multi-line string, on
  the project or in the channel options.

**Routing to a specific thread.** An asker can set `preferred_handle` on its
ask to a T3 thread ID or link. The driver uses that thread if it is open. The
thread must be on this host.

**Who reads the thread.** The packet includes the resolve command with the
answer token. Anyone who can read the thread can read the token. Use a T3
project that only your human and the front-door agent use. Do not point the
decisions channel at a project where worker agents work.

**Which agent answers.** The agent in the thread must be the front door. A
worker in the same thread could otherwise resolve its own ask.

## ANX

The built-in `anx` driver files each escalation as an ANX ask. The human answers
in ANX. acdm polls ANX for the answer, matching strictly by ask ID, and then
records it. The front door does not run `acdm resolve` for ANX asks.

```toml
[channel.anx]
driver = "anx"
home = "*"
max_open = 5
ack_timeout = "60s"       # timeout for each anx CLI call

[channel.anx.options]
workspace = "<anx-workspace>"   # placeholder: the ANX workspace to file asks in
identity = "<anx-identity>"     # placeholder: the ANX identity to file as
# subject_ref = "..."           # optional reference attached to each ask
```

```toml
[[project.default.route]]
chain = ["anx", "inbox"]
```

Options and behavior, from the driver:

- `workspace` and `identity` select the ANX account the asks are filed under.
  The driver passes them to `anx` as `--workspace` and `--as`.
- An envelope's `subject_ref`, `evidence.subject_ref` or `subject.key` beginning
  with `card:` takes precedence over the channel's optional `subject_ref`.
  Omit the channel default for standalone asks. ANX selects the card when
  no reference is supplied.
- Supply an external identifier as `subject_key`, `external_ref` or
  `subject.key`, for example `github:pr:owner/repo#119` or `multica:SCA-123`.
  acdm stores it as JSON in the collapsed details until the CLI supports
  `--subject-key`. The ask ID and delivery marker still identify the delivery.
- The driver also reads labelled lines in the question, `evidence.body`
  and `evidence.details`. It recognizes Context or Situation, Impact or
  Stakes, Recommendation or I recommend, Why or Rationale, Alternatives,
  If no answer, PR, Issue and Review links. For a gate without a recommendation
  it offers approval of the requested action and a hold. Include
  `ci_summary`, `review_summary` and `blast_radius` in evidence when known.
- Evidence fields that shape the ANX ask: `situation` (the text shown as the
  situation; default is the question), `details` (extra human context for the
  collapsed details block), `impact`, `recommendation_why`,
  `alternatives` (a list of button labels, up to five, excluding the
  recommendation and the default), and `review_links` (a list of
  `{"label": "...", "url": "..."}`). The envelope's `subject.url` is added as a
  review link.
- The envelope's `default` becomes the ANX "if no answer" choice. `p0` sets
  priority p0. `deadline` sets the ANX due time.
- `max_open` counts every open ask in that workspace and identity, not only
  acdm's asks. Use a dedicated identity if other asks share it.

**No agent packets or answer tokens.** ANX collects answers directly via
structured fields, ignores `packet_template`, and never includes resolve
commands or answer tokens in the ask details. Operational alert notices are
still included when ANX is used as an alert channel.

### Optional two-way sync

Add one setting to the existing ANX channel options and restart acdm.

```toml
[channel.anx.options]
sync_external = true
```

Use a local channel with a dedicated ANX identity. The daemon needs the
authenticated `gh` and/or `multica` CLI on PATH for the linked systems.

- ANX answers close the matched delivery and enqueue the existing exec
  callback in one transaction. An explicit exec callback owns notification.
  Without one, sync posts the answer on the originating Multica issue and
  mentions its assigned agent. Supply a Multica key or
  `evidence.multica_issue_id` (issue identifier or UUID). The delivery ID
  is the comment's idempotency key, including after a restart.
- About every two minutes acdm checks active deliveries for a merged or
  closed PR or a terminal Multica issue. Use a GitHub PR key, `subject.url`
  or `evidence.pr_url`. A merge request can also supply one unambiguous PR
  review link. acdm verifies the current proposal and delivery marker before
  calling `anx reply <thread> "<evidence>" --resolve`. The local result is
  `answered_elsewhere`. External closure never supplies a human approval.
- Remove `sync_external` or set it to false and restart to stop new sync
  work. Already queued callbacks retain their retry policy. To revisit a
  resolved conversation use ANX's reopen action.

### Optional standing wake webhook

Polling works without a webhook. For immediate wakes, publish only
`POST /v1/anx/wake` on a public HTTPS endpoint on port 443. Proxy this
single route to the loopback listener, set its upstream Host to
`127.0.0.1:7465` (or your local port), and preserve the raw body and ANX
headers. Keep all other acdm routes private.

```sh
anx --workspace "$workspace" --as "$identity" wake webhook set "$https_url" --label acdm
anx --workspace "$workspace" --as "$identity" wake webhook list
```

The first command returns the signing secret once. Supply it privately as
`ACDM_ANX_WAKE_SECRET` in the daemon environment and restart. Without it the
route is disabled. acdm verifies the timestamp and HMAC, coalesces wakes,
and fetches answers from ANX. The webhook payload cannot answer an ask.
To disable, remove the standing subscription with `anx wake webhook remove
<subscription-id>` in the same scope, unset the variable and restart.

## Chat-bot front doors

A chat bot (Hermes, OpenClaw, Telegram, Slack, Grok) can be the front door when
the human talks to it. Use the inbox channel with `notify`. For each new
delivery, acdm runs the `notify` command and passes the rendered packet on
stdin. The bot sends that packet to the human. When the human replies, the bot
runs `acdm inbox` and `acdm resolve`.

`notify` is best effort: it has a 10-second timeout, and a failure is logged.
The delivery still succeeds, and the inbox file is still written.

```toml
[channel.inbox]
driver = "inbox"
home = "*"
max_open = 5
max_per_24h = 20

[channel.inbox.options]
notify = ["<absolute path to the send command>", "<its arguments>"]
```

Use absolute paths in `notify`. The daemon's `PATH` may not include the bot's
tools (step 7 of onboarding).

**Hermes.** `hermes send` is in the installed Hermes CLI. Its help shows that
the message comes from stdin with `--file -`, the target is `--to`, and
`--quiet` suppresses stdout. The target format is `platform` (home channel),
`platform:chat_id`, or `platform:#channel-name`. List the targets your gateway
has with `hermes send --list`:

```toml
[channel.inbox.options]
notify = ["/absolute/path/to/hermes", "send", "--to", "telegram:<your-chat-id>", "--file", "-", "--quiet"]
```

Replace `telegram:<your-chat-id>` with a target from `hermes send --list`. Use a
direct message to your human.

**OpenClaw, Telegram, Slack and other bots.** Use the bot's own send command:

```toml
[channel.inbox.options]
notify = ["<absolute path to your bot's send command>", "<its arguments>"]
```

The bot's agent must also run `acdm inbox --json` and `acdm resolve`, so it
needs the `acdm` binary and the same OS user as the daemon.

**Privacy.** The notify text includes the resolve command and its answer token.
Send it only to a private chat with your human. A group chat or team channel
shows the token to everyone in it.

**Webhook (push-only).** `contrib/drivers/webhook-channel.sh` is an `exec`
channel. It posts each packet to a webhook URL for Slack, Telegram, Discord or
generic JSON. It is push-only. It reports zero open items, so `max_open` does not
limit it. Use `max_per_24h` instead. A human's reply goes to the front-door
agent, which must be able to get the answer token. That is one reason to keep
the webhook in a private chat.

```toml
[channel.webhook]
driver = "exec"
home = "*"
argv = ["/absolute/path/to/agent-condom/contrib/drivers/webhook-channel.sh"]
ack_timeout = "15s"
max_per_24h = 20

[channel.webhook.options]
format = "slack"          # slack | telegram | discord | json
# url = "https://..."     # or set ACDM_WEBHOOK_URL in the daemon's environment
# chat_id = "..."         # telegram only
```

The script needs `curl` and `jq`. It sends `rendered_packet` as the message
text. That packet includes the resolve command, and so the answer token, when
the delivery has one. Post only to a private destination.

## Security notes

- **Answer tokens.** Each delivery gets a random 256-bit answer token. acdm
  stores only its hash. `acdm resolve` needs the token. Keeping tokens away
  from askers prevents good-faith workers from resolving their own asks.
  Token possession grants resolution capability, not proof of human consent.
- **Same-user limit.** The token does not protect against a hostile process
  running as your OS user. Such a process can read the SQLite database and the
  inbox files. The protection is against worker agents that act in good faith
  but act too quickly. It is not a boundary against malicious code.
- **Keep the inbox private.** The inbox directory is created with mode 0700 and
  its files with mode 0600. Do not point a channel's `dir` option at a shared or
  synced folder. Do not let other users read the data directory.
- **Askers never get tokens.** Do not give worker agents the inbox, the
  `resolve` command, or the notify or webhook destination. The MCP server has
  no inbox or resolve tool, and the asker skill must not describe them.
- **Logs and transcripts.** `acdm inbox --json` and the inbox files contain
  tokens. Do not paste them into logs, tickets, commits or chats that other
  agents read.
- **One front door per human.** Two front doors can both answer one ask. Keep
  exactly one wired to each human's inbox.
