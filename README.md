# agent-condom (`acdm`)

**A self-hostable human firewall for AI agent fleets.**

Autonomous agents either spam humans with trivial approvals or silently take irreversible actions (spend, data deletion, IAM/secrets, customer messaging, user-visible UX). `agent-condom` sits between your agents and your human surfaces:

- **Decides by default** using a fresh read-only LLM judge (configurable fallback chain) + deterministic policy floor.
- **Bounces sloppy asks** automatically before they ever reach you (30-Second Stranger Test + class prerequisites).
- **Escalates only reserved classes** to pluggable human surfaces (T3 Code, ANX, Slack/Telegram/bots via `exec`/webhook) with live concurrency caps and circuit breakers.
- **Gets quieter over time** via standing precedents (`acdm rule` / `acdm resolve --remember`).
- **Ships a built-in leak test (`acdm replay`)** to verify policy changes or cheaper judge models against real history with 0% false auto-answers.
- **Zero-cloud & multi-machine ready:** single static Go binary (`acdm`), pure-Go SQLite, and remote channels over mTLS using the exact same 5-verb driver interface (no replicated log, no split-brain).

> **Status:** Design & specification finalized ([SPEC.md](SPEC.md)); v1 implementation starting now.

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
