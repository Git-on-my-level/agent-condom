# Security Policy

## Supported versions

Only the latest published release receives security fixes. Pre-release
`main` builds are best-effort. Upgrade with `install.sh` or
`go install github.com/Git-on-my-level/agent-condom/cmd/acdm@latest`.

## Reporting a vulnerability

Please report privately through GitHub's private vulnerability reporting:

https://github.com/Git-on-my-level/agent-condom/security/advisories/new

(or the **Security** tab of the repository, then **Report a vulnerability**).

Do not open a public issue for a suspected vulnerability. Include the acdm
version (`acdm version`), your OS, the steps to reproduce, and the impact you
expect. We aim to acknowledge reports within a few working days.

## Scope and threat model

acdm is a human firewall for agents. Worker agents submit asks, a policy floor
and a judge decide routine asks, and only reserved classes reach a human. Its
security properties are narrower than a sandbox, so read this section before
relying on it.

- **Hostless Amp subset.** The optional personal plugin is a cooperative
  explicit-ask router, not universal interception. It is off until enabled
  for the thread, uses snapshots of built-in packs, and quietly judges routine
  asks through Amp's native AI. Auto-answers are advisory, never human consent.
  Reserved and explicit human-only decisions use `requireHuman`; only an affirmative
  response with attributed human identity approves the exact ask. Contributors
  can answer in multiplayer, so it is not owner-only. No action runs, and
  caller fields, transcript markers, local caches and cancellation never
  establish approval. Exact pending repeats do not add dialogs; completed
  approval is never returned to a retry. Changed idempotent content conflicts.
  Stop, cancellation, disposal and judge/UI errors cannot produce approval.
  Every complete `acdm_ask` packet goes to Amp's native classifier (human-only
  asks do not); do not include secrets. As in Go, the classifier can clear a
  keyword-only reserved class only by quoting request evidence; claimed and
  structurally detected classes stay. It has no backend, persistent shared queue, arbitrary project policy
  or remembered authority. Existing mandatory approvals still apply; the result
  is not a transferable authorization token. State resets on executor reload.
- **Local API.** The daemon binds to loopback (`127.0.0.1`) for the local API.
  It is not meant to be exposed on a network interface.
- **Optional remote workers.** `acdm mcp serve` is a separate worker-only
  listener, also bound to loopback. Publish only its `/mcp` endpoint through a
  trusted same-host HTTPS proxy, never the local operator API. It requires a
  bearer token of at least 32 bytes from a private regular file. Generate a
  random credential; length alone does not provide entropy. The token identifies
  one trusted single-owner worker pool, not individual agents: pool members can
  inspect/cancel known pool asks and supersede asks in configured projects.
  Callbacks and remote preferred handles cannot select code or human surfaces.
  It provides no inbox, resolution, policy, mode or administrative tools.
  Rotate the file and restart the gateway to revoke the old credential, then
  update the copied credential in Amp. Do not log Authorization headers; put
  per-account rate limits and access logs without credentials at the HTTPS
  proxy. The gateway bounds bodies and concurrency but is not a public
  multi-tenant service or an adversarial-worker sandbox.
- **Answer tokens.** Each escalation delivery gets a 256-bit answer token. The
  token stops an eager asker agent from approving its own ask. It is **not** a
  defence against a hostile process running as the same OS user: such a process
  can read the SQLite database and inbox files directly, and therefore can read
  tokens and resolve asks. Treat the local user account as the trust boundary.
- **Judges should be read-only.** Judge CLIs receive the ask on stdin and must
  not have tools or write access. The starter judge argv for claude disables
  tools, and the one for codex uses a read-only sandbox. Keep judges configured
  that way when you add or edit them.
- **Peers.** Multi-node traffic uses pinned mutual TLS with ed25519 node
  identities. A peer is trusted only if its certificate matches the pin in
  your configuration. Pins are not discovered automatically.
- **Config is code.** Exec drivers, callbacks and judge chains run commands
  with the daemon's privileges. Treat `config.toml` and `node.toml` as code:
  review changes to them, keep them writable only by you, and do not load
  config from untrusted sources.
- **Secrets.** Node keys (`node.key`) and the database hold sensitive material.
  acdm writes them with restrictive permissions; keep the config home and data
  directory out of shared or synced folders.

Issues that need a hostile process already running as your user are generally
out of scope, but reports that show acdm weakening a boundary it documents are
in scope.
