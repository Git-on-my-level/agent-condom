# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project uses semantic versioning once it reaches v1.

## [Unreleased]

### Added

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
