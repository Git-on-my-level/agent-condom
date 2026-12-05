# agent-condom (`acdm`)

**A self-hostable human firewall for AI agent fleets.**

Autonomous agents either spam humans with trivial approvals or silently take irreversible actions (spend, data deletion, IAM/secrets, customer messaging, user-visible UX). `agent-condom` sits between your agents and your human surfaces:

- **Decides by default** using a fresh read-only LLM judge (configurable fallback chain) + deterministic policy floor.
- **Bounces sloppy asks** automatically before they ever reach you (30-Second Stranger Test + class prerequisites).
- **Escalates only reserved classes** to pluggable human surfaces (T3 Code, ANX, Slack/Telegram/bots via `exec`/webhook) with live concurrency caps and circuit breakers.
- **Gets quieter over time** via standing precedents (`acdm rule` / `acdm resolve --remember`).
- **Ships a built-in leak test (`acdm replay`)** to verify policy changes or cheaper judge models against real history with 0% false auto-answers.
- **Self-hosted:** a single static Go binary (`acdm`) and pure-Go SQLite. Remote channels over mTLS are planned for M2.

## Run a local node

Run `make build` and then `acdm init --name node` in the directory where
you plan to run the daemon. Set the starter channel's `argv` in
`config.toml`, then run `acdm serve` and check it with `acdm doctor`.
The starter project uses shadow mode. Run `acdm mode default live` to
enable delivery after checking your configuration.

To record judgments for replay, set `corpus_dir` in `node.toml` to a
directory used only by this node. Replay compares the first channel in
the selected policy route. Delivery fallback is tracked separately in
the node's SQLite state.

## Architecture

See [SPEC.md](SPEC.md) for the complete specification covering:
- Node invariants (R1–R5) and SQLite state machine
- Composable TOML Policy Packs (`builtin:swe-ops`, `builtin:homelab`, `builtin:minimal`)
- Judge fallback chain & deterministic guard matrix
- Universal 5-verb channel driver contract + `httpPeerDriver` (mTLS multi-machine)
- Standing precedents & `acdm replay` leak testing
- CLI (`acdm`) and MCP (`acdm mcp`) interfaces

## License

[Apache License 2.0](LICENSE).
