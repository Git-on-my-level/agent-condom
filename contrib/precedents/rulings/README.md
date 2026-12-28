# `gbasin/rulings` Git ledger bridge for `agent-condom`

Connects `acdm` to a local [gbasin/rulings](https://github.com/gbasin/rulings)
Git repository of verbatim human rulings.

- **`read`** runs `rulings search` against the ask's question and fetches each
  matching `in force` / `conditional` ruling with `rulings show`. Search
  failures exit non-zero so `acdm` never mistakes a broken lookup for *"no
  ruling exists"*.
- **`write`** records explicit standing precedents created via `acdm resolve
  --remember` or `acdm rule add` into the Git ledger using `rulings record -`.

## Wiring in `config.toml`

```toml
[project.default]
precedents_cmd = [
  "./contrib/precedents/rulings/rulings_bridge.py",
  "--repo", "/path/to/decisions",
  "read",
]
precedents_timeout = "20s"
precedents_fail_closed = true
on_precedent_cmd = [
  "./contrib/precedents/rulings/rulings_bridge.py",
  "--repo", "/path/to/decisions",
  "write",
]
```

Pass `--no-push` after `write` for a local-only Git ledger without an `origin`
remote.
