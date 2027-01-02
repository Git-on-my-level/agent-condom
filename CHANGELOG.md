# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project uses semantic versioning once it reaches v1.

## [Unreleased]

### Added

- An opt-in HTTP intake listener (`[http_intake]`) lets other hosts submit and follow asks
  with a bearer token: `POST /v1/ask`, `GET /v1/ask/{id}` and `GET /v1/health`. It exposes no
  operator or answer routes. `acdm ask`, `submit` and `await` use it when `ACDM_TOKEN` (or the
  variable named by `--token-env`) is set together with `--url` or `ACDM_URL`.
- Asks accept `attachments`, `dashboard_links`, `visuals` and checklist `items`, also through
  `acdm_ask`. ANX Desk receives all four and local images are uploaded first. A failed upload
  fails the delivery. Two or more items satisfy `require_options`.
- Desk answers keep per-item results in `closed.desk.item_verdicts`.

### Fixed

- Work that no agent can execute is no longer auto-answered. A judge can return
  `cannot_execute: true`, and classes accept `cannot_execute = true` (set on
  `human_only`). An `auto_answer` that contradicts either becomes `chore` or `escalate`.
- The default prompt and tool judge treat routine commands on a machine no agent
  can reach as human-only. Existing custom prompts need the same wording.
- Desk channels with `require_options` deliver hands-on work without bouncing it for options.
- A chore promoted to an escalation keeps its earlier guard reason.

### Changed

- `acdm replay` supports `--concurrency`, `--limit` and `--include-entries`. Rejudging reports progress on stderr.
- When more than 50 rules qualify, judge prompts prioritize cited IDs, reserve room for static and local rules and rank remaining rulings by relevance.

- Commands print one line of JSON by default, including `inbox`, `status`, `report`, `replay`,
  `doctor` and `version`. Pass `--text` for the previous readable output. `mode`, `withdraw`,
  `callback` and `rule expire` now confirm success. Pending and shadow guidance moved from
  stderr to `note` in the result.
- Errors are one JSON line on stderr (`code`, `message`, `retryable`, `write_sent`, `next`).
- `acdm report` lists the newest 20 auto-answers by ID and text; `--all` prints full records.
  `acdm doctor` lists only warnings and failures; `--all` adds passing checks.
- `acdm submit` is a deprecated alias for `acdm ask --no-wait`. It returns
  `"status":"admitted_pending","approved":false` instead of the escalation record. If the ask
  has already closed, it reports that result with the `acdm ask` exit codes.
- `acdm help <command>` and `<command> --help` print syntax and an example on stdout and exit 0.

- ANX Desk accepts `desk_url` and `workspace_id` with `ANX_DESK_TOKEN`. Existing
  `base_url` and `workspace` channels keep their token source. Polls return
  immediately in batches of 100. The recommendation appears only once.
- A Desk idempotency conflict advances to the next channel. A withdrawal
  conflict completes cleanup. Breaker alerts identify the capacity check and waiting asks.
- Optional top-level `approval_requirement` names an independent rule requiring
  a fresh human decision. In live mode it skips the judge, hooks, and verifier
  and routes a blocking escalation; off and shadow modes remain unchanged.
  Token, peer, and poll resolution require nonblank attribution for these asks.
  Attribution and answer tokens do not authenticate human identity.
- The existing MCP tools return `human_response` for resolved decisions with
  nonblank `By`, `Surface`, and `DeliveryID`, including denials, and always
  report `action_performed: false`. Repeated identical asks report
  `duplicate: true`. Canonical whole-body idempotency reuses the receipt; it
  grants neither execution authority nor fresh approval.
- The judge prompt respects existing in-scope task authorization without
  reconfirming it, while preserving independent approval requirements. Action
  kinds and class hints do not create an allowlist or mandatory approval.
- ANX write conflicts settle once. Breaker alerts identify the capacity check and waiting asks.
- `acdm withdraw ID --reason TEXT` records the reason in the receipt and daily JSON report.
- Guard overrides explain bounces and escalations and appear in replay.

- Except for an independent `approval_requirement`, the judge decides.
  Keyword regex detectors, `classes_claimed` and
  prerequisite (`requires` / `[prereq.*]`) checks are advisory hints in the
  prompt and no longer force escalations or bounces; configs that use them
  still load. A judge escalation with no class is no longer downgraded.
  Without a judge, P0 and any class hint fail closed to `escalate`.
- `builtin:swe-ops` drops its keyword detectors and prerequisite regexes and
  adds a `human_only` class.
- The envelope `deadline` is the agent's wait only. Escalations stay open for
  at least `min_human_ttl` (project, default `24h`), and ANX `--by` is at least
  `min_human_ttl` after delivery (channel, default `24h` for `anx`).
- Without `alerts.undeliverable_requeue`, a chain exhausted by transient
  failures retries with capped backoff until the escalation expires instead of
  closing `undeliverable`.
- ANX briefs strip `ASK <Name>` directives for any name.

### Removed

- Reopening auto-answers from the CLI or API and loading corrections into judge prompts.
  Remove correction sources from project configuration and custom prompts before upgrading.
- The third-person `human_action` draft guard and its `acdm report` counts.

### Added

- `acdm mine` reads the local SQLite database alongside a running node and
  reports weekly usage, decision latency, delivery retries and active alerts.
- `acdm ask --template` prints a valid envelope; `acdm ask --no-wait` returns on admission.
- `--url` and `ACDM_URL` select the node for commands that call its API.

- `[judge.verify_auto_answer]`: optional second-opinion command that can
  upgrade an auto-answer to `escalate` (fail-open by default, `fail_closed`).
- `[judge] shadow_audit_rate` / `shadow_audit_cmd`: deterministic sampling of
  live auto-answers into `shadow-audit.jsonl`.

- `alerts.undeliverable_requeue`: re-arm an exhausted delivery chain with
  bounded backoff (one `undeliverable_requeued` alert per round) before the
  escalation closes `undeliverable`; `alerts.out_of_band` carries alerts about
  the delivery path itself.
- Channel `stale_after` / `stale_chain`: escalations left open on a capped
  channel move to an async surface after the limit, freeing the slot.
- `acdm resolve` records the answered decision as a 14-day context precedent by
  default, scoped to the escalation's classes (classless escalations record
  none); pass `--no-remember` to skip it or `--remember TEXT` to word it.
- Unstamped builds report `dev+<commit>` from Go's VCS build info, and
  `make install` stamps the version like `make build`.

- Built-in `inbox` channel driver, the default human surface. Escalations are
  written as JSON files in a private directory; `acdm inbox` lists open items
  (`--json`, `--hook` for SessionStart/UserPromptSubmit hooks, `--all` for
  notices). An optional `notify` command runs after each new delivery.
- `acdm init` judge suggestions: the starter config lists judge CLIs detected
  on `PATH` (claude, codex, ollama) as commented-out chain entries, starts in
  `shadow` mode, and prints numbered next steps.
- Config home resolution: `$ACDM_HOME`, then `./node.toml` if present, then
  `$XDG_CONFIG_HOME/acdm`, then `~/.config/acdm`.
- `acdm mcp config [--client amp|claude-code|codex|cursor|opencode|gemini|json]`
  prints the install command or snippet for each agent client.
- Amp MCP support: `acdm mcp config --client amp` prints the local stdio
  `amp mcp add` command, and the front-door docs cover Amp's `AGENTS.md`.
  Amp is not a supported judge.
- `acdm mcp serve --origin HTTPS_ORIGIN --token-file FILE [--listen ADDR]`:
  an optional worker-only Streamable HTTP MCP gateway on the daemon's host,
  for remote Amp threads. Bearer-token auth, loopback listener behind a
  same-host HTTPS proxy, no inbox, resolve or operator tools. See `docs/amp.md`.
- `acdm service install|uninstall|status [--print]` runs the daemon under
  launchd (macOS) or `systemd --user` (Linux).
- `acdm doctor` warns when no judge chain is configured, since every ask
  without a reserved class then escalates.
- `acdm ask` and `acdm await` accept `--wait DURATION` (and `--wait=DURATION`);
  the default is 25s.
- Exit code `6` (shadowed) for `ask` and `await`: acdm is in shadow mode and
  recorded its decision without acting on it.
- Release workflow (`.github/workflows/release.yml`) that builds darwin and
  linux binaries for arm64 and amd64 on `v*` tags and publishes them with
  `SHA256SUMS`.
- `install.sh`, a checksum-verifying installer for the release binaries.
- `make release-dist`, `make install` and `make clean`; `make build` now injects
  the version.
- Onboarding guide (`docs/onboarding.md`), judge and front-door integration
  docs, and a portable agent skill in `skills/acdm/`.
- `SECURITY.md` (reporting process and threat model), `CONTRIBUTING.md`, and
  README diagrams.

### Changed

- MCP tools are renamed to `acdm_ask`, `acdm_status` and `acdm_withdraw`. The
  `gatekeeper_*` names still work when called but are no longer listed.

### Fixed

- Long ANX choices show a preview of their own text instead of a generic
  placeholder. Answers to both new and already-open asks retain the full terms.
- Wait a minute after a failed inbox read before polling that channel again.
- ANX asks omit agent instructions and answer tokens. Details show extra
  evidence and long choices without repeating text already in the situation.
- Invalid ANX requests refused before sending advance to the next channel
  without retrying the same invalid input.
- Stop retrying ANX withdrawals when the remote ask is already resolved.
- Bounce third-person `human_action` auto-answer drafts or escalate them under
  the existing routing thresholds. Report daily and seven-day guard counts.

- The default judge estimates missing cloud and vendor costs to classify spend.
  Requests missing configured evidence for a judge-added class bounce to the
  asker, including repeated submissions and asks marked `human_gate`.

## Earlier history

Pre-release development, not published as tagged releases:

- Pinned mTLS peer protocol between nodes, with ed25519 node identities and
  `[[node]]` configuration, `acdm status --fleet`.
- Single-node runtime integrated: daemon lifecycle, local API, CLI, MCP
  server, and replay leak testing (`acdm replay --fail-on-leak`).
- Channel drivers, routing, and contrib presets.
- SQLite store and single-node lifecycle engine.
- Policy packs (`builtin:minimal`, `builtin:swe-ops`, `builtin:homelab`),
  standing precedents, and the judge chain.
