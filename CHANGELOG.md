# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project uses semantic versioning once it reaches v1.

## [Unreleased]

### Added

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
- Amp MCP asker setup and instruction-based `AGENTS.md` front-door integration,
  with explicit config scope review and human approval boundaries. Amp is not
  a supported judge.
- Default hostless Amp personal plugin with Goal-style per-thread Enable/Status/
  Stop, quiet native judging, built-in policy routing, incomplete-ask bounce,
  concise human-only decision cards and pending-notification deduplication.
  No daemon, credentials or MCP. This subset does not claim arbitrary project
  policy, shared durable asks or universal tool interception.
  Full acdm hosting remains optional; see `docs/amp.md` and `docs/amp-hosting.md`.
- Hostless Amp structured JSON evidence and subject URL prerequisite fallback,
  matching Go's presence/override semantics with deep-key-order deduplication.
  Enabled threads receive quiet advisory turn guidance, never tool interception
  or restored approval authority.
- Optional authenticated `acdm mcp serve` worker gateway for one centrally
  hosted daemon and one account-level Amp Remote MCP Definition. Workers need
  no per-client acdm installation; human/operator capabilities stay separate.
  See `docs/amp.md` for role coverage, verification evidence and hosting limits.
- Hostless Amp policy now matches current Go: evidenced judge class removals,
  `human_gate` prerequisite bounces, judge-added class prerequisites with merged
  missing items, Go TrimSpace semantics, and RE2-equivalent regex matching
  (ASCII `\s`, rune-counted repeats, Go case folding, 28-byte period window),
  with a differential regex test against Go. Every enabled `acdm_ask` is now
  judged, as in Go; human-only asks still never reach the judge. Ask text can no
  longer corrupt the judge prompt through `$&`-style replacement patterns.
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
