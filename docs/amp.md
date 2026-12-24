# Amp

Amp connects to acdm as an **asker** over MCP, with the same three tools every
other client gets: `acdm_ask`, `acdm_status` and `acdm_withdraw`. Policy,
judging, state and human delivery stay in the Go daemon. Amp is not a
supported judge.

There are two ways to connect:

| | Local (stdio) | Hosted (Streamable HTTP) |
| --- | --- | --- |
| Command | `acdm mcp` | `acdm mcp serve` |
| Amp side | `amp mcp add` on the same machine | Remote MCP definition with a bearer token |
| Daemon | `acdm serve` on that machine | One `acdm serve` on a durable host |
| Use when | Amp runs where acdm is installed | Amp threads run elsewhere (other machines, orbs) |

Both talk to a running daemon. Neither starts one, and neither exposes the
inbox, `resolve`, rules, modes or any operator command. Answer tokens never
reach a worker.

## Decisions and existing authorization

Once MCP is connected, there is no per-thread enable step. The existing
daemon owns configuration, routes, durable idempotency, and standing rules.
This integration needs no WASM, Bun, or plugin runtime. The operator still
controls `off`, `shadow`, and `live` modes. New installs start in `shadow`,
which records judgments without deciding or delivering asks.

Do not ask again for work the human already authorized, including push,
deploy, or PR maintenance and the necessary iterations within that scope.
Authorization depends on the applicable human instructions, not an action
allowlist or a worker's claim. Ask when scope changes or an independent rule
requires a fresh human decision.

For that independent requirement, set the optional top-level envelope field
`approval_requirement` to the rule requiring fresh approval despite existing
task authorization. A nonempty value bypasses all judge hooks and requires a
human decision through the configured routes in live mode. AI judgments and
standing rules cannot waive it. `kind: "human_gate"`, `kind: "ui_approval"`,
and class hints alone do not bypass the judge. Keep Amp's permission controls
enabled.

MCP results include `human_response` and `action_performed`:

- `human_response: true` means an attributed resolved response was recorded.
  It includes denials. Read the decision, not just this flag.
- `action_performed` is always `false`. acdm records decisions, never executes
  the requested action.
- An auto-answer, external closure, shadow result, withdrawal, cancellation,
  dismissal, or unreachable daemon is not fresh human approval.

Mandatory approval resolution through a token, peer, or polled channel needs
nonblank `by` attribution. Token possession is a capability and `by` is an
attribution label, not verification of the human's actual identity. The front
door must obtain the actual human decision before recording it.

Reuse the same stable `idempotency_key` and identical envelope after a timeout
or duplicate signal, or use `acdm_status` with the returned ID. The daemon
returns the existing intake receipt and current state without a new human
ping. `acdm_ask` signals that reuse with `duplicate: true`. That receipt is
not fresh approval or single-use execution permission.
A changed body under the same key conflicts. Use a new key for a changed ask,
and `supersedes` if the old ask is no longer needed. Matching is exact after
canonicalization, not fuzzy duplicate detection.

## Local Amp: stdio MCP

Install acdm and run the daemon as in [onboarding](onboarding.md), then print
the Amp command:

```sh
acdm mcp config --client amp
```

It prints one command and changes nothing:

```sh
amp mcp add acdm -- /absolute/path/to/acdm mcp
```

When `ACDM_HOME` is set, the command also passes
`--env ACDM_HOME=/absolute/acdm-home`. The path is the binary you ran, so run
`acdm mcp config` from the install Amp should use, and rerun it after moving
or reinstalling acdm.

Running the printed command edits Amp's settings. Show your human the change
and the settings scope first (see `amp mcp add --help`), and do not overwrite
an existing `acdm` entry.

Amp then launches `acdm mcp` as a stdio server, which forwards to the local
daemon at `127.0.0.1:7465` (or the `listen_local` in `node.toml`). If the
daemon is down, asks fail; hold gated actions rather than asking the human
directly.

## Hosted Amp: Streamable HTTP MCP

`acdm mcp serve` is a worker-only HTTP MCP gateway in front of the same
loopback daemon. It opens no second store and loads no policy. Run it on the
daemon's host, behind an HTTPS reverse proxy on that same host.

```text
acdm mcp serve --origin HTTPS_ORIGIN --token-file FILE [--listen 127.0.0.1:PORT]
```

| Flag | Meaning |
| --- | --- |
| `--origin` | Required. External HTTPS origin, e.g. `https://acdm.example.com`. No path, query or credentials. |
| `--token-file` | Required. Private regular file holding the bearer token. |
| `--listen` | Loopback listener for the proxy. Must be `127.0.0.1:PORT`; default `127.0.0.1:7466`. |

Startup fails, without printing the token, unless:

- the token file is a regular file with no group or other permissions
  (`0600` or stricter) and at most 4096 bytes;
- the token, after trimming surrounding whitespace, is at least 32 bytes with
  no internal whitespace;
- the origin uses `https`.

### Set up the host

1. Install acdm, run `acdm init`, and run the daemon under a supervisor
   (`acdm service install`) as in [onboarding](onboarding.md). Configure the
   judge and human channel there.
2. Create the token without printing it (using your `ACDM_HOME` or the default
   config home from [onboarding](onboarding.md)):

   ```sh
   ACDM_CFG="${ACDM_HOME:-${XDG_CONFIG_HOME:-$HOME/.config}/acdm}"
   install -d -m 700 "$ACDM_CFG/secrets"
   (umask 077; openssl rand -hex 32 > "$ACDM_CFG/secrets/worker-token")
   ```

3. Run the gateway with the same binary and `ACDM_HOME` (if set) as the daemon,
   under the host's supervisor as a separate service:

   ```sh
   acdm mcp serve \
       --origin https://acdm.example.com \
       --token-file "$ACDM_CFG/secrets/worker-token"
   ```

4. Terminate HTTPS at a reverse proxy on the same host and publish only
   `/mcp`. Never publish the daemon's local API (port 7465). For Caddy:

   ```caddyfile
   acdm.example.com {
       handle /mcp {
           reverse_proxy 127.0.0.1:7466
       }
       handle {
           respond 404
       }
   }
   ```

   Pass through `Authorization`, `Origin` and `MCP-Protocol-Version`. Allow
   responses of at least 65 seconds (an ask waits up to 50 seconds before
   returning pending). Do not log `Authorization` headers or request bodies.
   Put rate limits and access logs at the proxy.

### Connect Amp

Add a Remote MCP definition in Amp's settings with URL
`https://acdm.example.com/mcp` and bearer authentication, entering the token
through Amp's credential field rather than a chat, repository or plain header.
Refresh the tools and confirm it lists exactly `acdm_ask`, `acdm_status` and
`acdm_withdraw`. Do not also run `amp mcp add` or install a daemon in each
project or orb.

### What the gateway does

- Serves stateless Streamable HTTP at `/mcp`: `POST` with
  `Content-Type: application/json` only, JSON responses (no SSE, no sessions).
  Notifications get `202 Accepted`. Other paths are `404`, other methods `405`.
- Checks the bearer token in constant time before anything else (`401`
  otherwise), then rejects any non-empty `Origin` that differs from `--origin`
  (`403`).
- Accepts `MCP-Protocol-Version` `2024-11-05`, `2025-03-26` or `2025-06-18`,
  or none.
- Limits bodies to 128 KiB (`413`) and eight concurrent requests (`429` with
  `Retry-After: 1`).
- Uses the same dispatcher as stdio: callbacks are stripped from asks, and
  remote asks also lose `preferred_handle`, so only the host's configured
  routes pick a human surface.

### Security boundary

The token authenticates **one trusted, single-owner worker pool**, not
individual agents or tenants. Any holder can check or withdraw any pool ask,
reuse idempotency keys and supersede asks in projects the daemon accepts.
`asker.id` is not authentication. Keep the token out of untrusted or shared
contexts.

The gateway bounds bodies and concurrency but is not a public multi-tenant
service or a sandbox against hostile workers. To rotate the token, replace the
file, restart the gateway (it reads the token only at startup), and update
the credential saved in Amp.

## Front door

Amp can also be the front door, the session that shows escalations to the
human and resolves them. That runs `acdm inbox` and `acdm resolve` on the
daemon's host, so it needs a local install or approved access to the host;
neither MCP connection provides it. See [front-door.md](front-door.md).

An acdm `auto_answer` never replaces a human approval that Amp permissions,
organisation policy or task instructions require.
