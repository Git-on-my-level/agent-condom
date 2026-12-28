# `shared-context` rulings ledger for `agent-condom`

Store standing human rulings in a locked [shared-context](https://github.com/Git-on-my-level/shared-context)
circle so local laptops, servers, and cloud agents all share one immutable,
access-controlled decision ledger over HTTP MCP and `ctx`.

## Why this layout

- **Immutable body, mutable lifecycle:** `rulings` is insert-only (verbatim
  `words`, exact `question`, `options_json`, provenance `source_ref`, and
  `assurance` 1–3). Status changes (`in_force`, `conditional`, `superseded`,
  `withdrawn`, `held`, `earlier_version`) are appended to `ruling_events`.
- **Non-binding leans stay isolated:** `proposals` is a separate table so
  binding queries against `v_binding_rulings` never confuse a hedge or draft
  with a ruling.
- **Real access control:** Disable `allow_agent_ddl` after seeding `schema.sql`.
  Give worker agents read-only tokens (or publish `v_binding_rulings` as a
  read-only `projection` into project circles). Give only `acdm` / your trusted
  recorder a write token.
- **Fast judge hot path:** `rulings_bridge.py read` keeps a local cache synced
  via `ctx changes --since-head` and fails loud when the hub is unreachable
  with no fresh cache.

## Setup

1. Create a `rulings` circle in your `shared-context` workspace and apply
   [schema.sql](schema.sql):

   ```sh
   ctx commit rulings --workspace my-ws --file contrib/precedents/shared-context/schema.sql \
     --message "Initialize standing rulings ledger"
   ```

2. Lock the schema (`allow_agent_ddl = false`) on the circle header in the
   `shared-context` web UI (or via `PATCH /api/circles/rulings`), and optionally
   publish `v_binding_rulings` as a read-only projection into your project circles.

3. Wire `acdm` in `config.toml`:

   ```toml
   [project.default]
   precedents_cmd = [
     "./contrib/precedents/shared-context/rulings_bridge.py",
     "--workspace", "my-ws",
     "--circle", "rulings",
     "read",
     "--cache", "~/.local/state/acdm/rulings-cache.json",
   ]
   precedents_timeout = "15s"
   precedents_fail_closed = true
   on_precedent_cmd = [
     "./contrib/precedents/shared-context/rulings_bridge.py",
     "--workspace", "my-ws",
     "--circle", "rulings",
     "write",
   ]
   ```

4. Run the integrity check periodically or in CI:

   ```sh
   ./contrib/precedents/shared-context/rulings_bridge.py --workspace my-ws --circle rulings audit
   ```
