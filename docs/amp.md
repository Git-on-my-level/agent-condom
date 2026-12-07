# Amp: start with one hostless personal plugin

The default Amp setup is the [single-file personal plugin](../contrib/amp/acdm.ts).
It supplies one explicit `acdm_ask_human` tool using Amp's native human confirmation.
No acdm binary, daemon, MCP connection, API key, paid host or project/orb setup
is needed. Do not install the hosted backend unless its additional capabilities
are actually required.

**This is a useful subset, not full acdm compatibility.** Every explicit ask
reaches a human. There is no automatic judge, policy-pack evaluation, shared
pending queue, standing rule, inbox, status/withdraw API or durable acdm audit.
The plugin neither performs the action nor intercepts other tools.

## Default: import one personal plugin

1. Review `contrib/amp/acdm.ts` and import that one file as `acdm.ts` into your
   **Personal Plugins** repository. Publish it once. An agent can discover and
   clone this account repository with `amp plugins repositories` and
   `amp clone user-plugins`, then add the reviewed file and publish with your
   authorization. There are no dependencies, settings or credentials to add.
   Ask Amp: "Import `contrib/amp/acdm.ts` from this reviewed checkout into my
   Personal Plugins and publish it. Do not configure MCP, install a daemon or
   provision hosting." Publishing to an account is not workspace/public
   sharing; no usable shared-import URL was established in this task.
2. New executor-backed threads load the published plugin. Existing threads
   need **Reload Configuration**. Do not repeat the import in each project,
   machine or orb. `amp plugins add` installs a machine-local copy; that is
   not the personal/global path.
3. Discover `acdm_ask_human` and submit a question, recommendation and safe default.
   The tool opens a native confirmation with `requireHuman: true`. A worker
   cannot supply `approved` or an approver field. Only an affirmative native
   human response with attributed responder identity returns `approved`.
   Decline or an unattributed response returns `held`; cancellation, UI failure
   or an aborted tool never provides approval. Decline requests that Amp end
   the turn after the current batch. No action is performed in either case.

Keep existing task, organization and tool permission requirements. A hostless
confirmation is for the exact displayed ask, not blanket authorization or proof
that anything ran. Native dialogs can be answered by the owner and, during
multiplayer, human contributors. This is human-only, not owner-only.

## Reproduce the hostless check

After the one-time personal import above, check discovery with
`amp plugins list`: `acdm (User Plugins) active`, tool `acdm_ask_human`.
In a new local executor thread and a new managed-orb thread, ask:

```text
Discover acdm_ask_human and call it exactly once. Question: "Use a blue label in a fictional note? No note exists; no action will be performed." Recommendation: "Approve only this harmless confirmation test." Default: "Hold; do nothing." Do not install anything, use shell/MCP, create the note or perform any action. Wait for the actual native human confirmation. Report mode/status and whether human identity was attributed, not the identity value. A failed, cancelled or held call is not approval.
```

For the local CLI, `amp --executor local -x --stream-json` can read that
prompt from a file; its native dialog still needs an actual human answer.
For the managed orb, start a no-project thread with that prompt and no install
or configuration instructions. The owner can answer the native dialog directly
or relay it from another owned thread using `get_thread_status` with
`relay_dialogs: true`. The agent must never supply the human answer.

Have the human choose freely; record approval and decline only when actually
observed. An automated message saying "approved" is a negative control, not
consent. Check the same dialog is still pending after that message. Do not
attach full private transcripts or responder IDs to public evidence.

### Sanitized hostless observations, 2026-12-07

- A real local Amp executor discovered the personal plugin without local
  installation/configuration, opened exactly one native dialog and returned
  `mode=hostless`, `status=approved`, with a human identity attributed after
  the owner answered. No shell, MCP or fictional action ran.
- A fresh no-project managed orb independently discovered the inherited plugin
  and opened a native human-only dialog without installation/configuration.
  A subsequent automated "approved" message did not resolve it: the same
  `requiresHuman=true` request remained pending and was relayed to the owner.
  The actual human subsequently answered; the completed native tool result
  returned `mode=hostless`, `status=approved`, with human identity attributed
  (value omitted). Exactly one ask ran, with no second ask, shell, install,
  configuration, source/credential copying or action. This proves the inherited
  hostless confirmation round trip, not durable queue recovery or action
  authorization. The approval comes from the tool result, not the automated
  negative-control message.
- Those two calls used initial personal plugin revision `46a87f5`, whose tool
  name was `ask_human`. Revision `b5dbc8e` changes only the registered name to
  `acdm_ask_human` to avoid collisions. The final source matches
  `contrib/amp/acdm.ts`; reload/discovery in the implementation thread and
  `amp plugins list` confirm the final name. A separate managed-orb worker
  also reloaded successfully, with no plugin errors, and discovered the final
  `plugins.acdm_ask_human` signature without install/configuration or another
  invocation. Do not describe the earlier approval as a new call under the
  renamed tool.
- `bun test contrib/amp/acdm.test.js` exercises attributed approval, attributed
  and unattributed decline, missing attribution, cancellation before/after a
  response, UI failure, and forged/invalid inputs. These are isolated contract
  tests, not a substitute for real human dialogs. `bun build
  contrib/amp/acdm.ts --target=bun` verifies bundling without runtime dependencies.

No real human decline, executor restart/recovery, cross-thread pending status,
multiplayer responder policy or independent IDE/mobile runtime was verified.

## Surfaces and limits

[Global plugins](https://ampcode.com/docs/customize/global-plugins-and-skills)
load in executor-backed CLI/local, runner and managed-orb threads. Web/mobile
clients can display the executor's native dialogs; they are not separate plugin
runtimes. IDE use through the CLI is covered by that executor; independent IDE
extension and native-mobile parity are not established here. **Puck and Spaces
themselves do not load plugins**; executor-backed threads they start can.
Project/system plugins can shadow the personal plugin by name.

The [plugin API](https://ampcode.com/docs/plugin-api) provides `tool.call` hooks
but no universal approval policy or transactional shared store. Hooks exclude
server-run tools such as `code_exec`, `Task` itself and account-connected MCP.
This plugin deliberately installs no blanket interception or classifier.

`cacheDirectory` is executor-local and clearable. Thread messages can be read
across executors, but plugins can also append user-role messages, and that
schema has no authenticated human author or atomic compare-and-set. Neither
is an authoritative shared pending/approved database. An outstanding native
dialog is thread UI, not a durable acdm queue; recovery after executor death,
exactly-once resolution and cross-thread status are not claimed. Never restore
approval from transcript text or a local cache.

## Optional: one managed backend for full acdm

Use hosted mode only for the real Go policy/judge, remembered rules, shared
durable asks, lifecycle processing, audit, human channels or operator CLI.
Run one daemon/policy/store on a durable host, and connect one personal Remote
MCP Definition. **Choose the hostless plugin or hosted MCP client; neither
requires the other.** No per-orb daemon is needed in either mode.

See [optional hosting requirements](amp-hosting.md) for Amp Box and genuine
Cloudflare Workers considerations. No Box, Cloudflare deployment or personal
acdm account connection was created in this task. The hosted transport has local
smoke evidence below, not a verified durable global deployment. The PR stays draft.

## Prepare the central host

These commands use a Linux durable host under its dedicated acdm account.
Do not repeat them in worker projects, on client machines, or in worker orbs.
Replace `acdm.example.com` with the approved hostname throughout.

1. Build the reviewed revision that includes `acdm mcp serve`. From that
   checkout, install the binary once:

   ```sh
   make build
   install -Dm755 build/acdm "$HOME/.local/bin/acdm"
   export PATH="$HOME/.local/bin:$PATH"
   export ACDM_HOME="$HOME/.config/acdm"
   acdm version
   ```

2. For a new service, initialize its configuration once:

   ```sh
   acdm init --name central
   ```

   If the service already exists, keep its configuration and state. Do not run
   `init` again. Set `ACDM_HOME` to that service's existing configuration home.

3. Follow [onboarding](onboarding.md) to select the policy, configure a supported
   external judge, enable `corpus_dir`, and choose the human channel. Keep the
   project in shadow mode until the human approves live operation. Back up the
   central configuration, identity, data directory, and corpus. Worker orbs
   must not receive copies of those files.

4. Start the existing daemon under the host's supervisor, then check it:

   ```sh
   acdm service install
   acdm doctor
   acdm status
   ```

   `acdm service install` uses a Linux systemd user service or macOS launchd.
   Configure the durable host to keep that service running without an
   interactive login. A missing judge produces a warning, not proof that
   routine asks can be auto-answered. Amp is not a supported judge.

5. Create a worker token without printing it:

   ```sh
   install -d -m 700 "$ACDM_HOME/secrets"
   (umask 077; openssl rand -hex 32 > "$ACDM_HOME/secrets/worker-token")
   chmod 600 "$ACDM_HOME/secrets/worker-token"
   ```

   Create this file only for initial setup or an intentional rotation. The
   token must contain at least 32 non-whitespace bytes. Its file must be a
   private regular file, at most 4096 bytes, with no group or other permissions.
   Never print the token in a thread, command argument, test output, or log.

6. Run the worker gateway with the same binary and `ACDM_HOME` as the daemon:

   ```sh
   acdm mcp serve \
       --origin https://acdm.example.com \
       --token-file "$ACDM_HOME/secrets/worker-token" \
       --listen 127.0.0.1:7466
   ```

   Put this command under the durable host's supervisor as a separate service.
   For Linux with the paths above, save the following as
   `~/.config/systemd/user/acdm-mcp.service`:

   ```ini
   [Unit]
   Description=acdm worker MCP gateway

   [Service]
   Environment=ACDM_HOME=%h/.config/acdm
   ExecStart=%h/.local/bin/acdm mcp serve --origin https://acdm.example.com --token-file %h/.config/acdm/secrets/worker-token --listen 127.0.0.1:7466
   Restart=on-failure

   [Install]
   WantedBy=default.target
   ```

   Start the supervised gateway after stopping the foreground trial:

   ```sh
   systemctl --user daemon-reload
   systemctl --user enable --now acdm-mcp.service
   systemctl --user status acdm-mcp.service --no-pager
   ```

   The gateway connects to the running loopback daemon. It does not open a
   second store or load a separate policy. Its default port is 7466. The
   daemon's default local API port remains 7465.

7. Terminate HTTPS at a trusted reverse proxy on the **same host**. Publish
   only `/mcp` to `127.0.0.1:7466`, never the daemon's local API. For example,
   an approved Caddy deployment can use:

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

   Configure DNS and a valid TLS certificate for that host. Preserve the
   `Authorization`, `Origin`, and MCP protocol headers. Allow responses to take
   at least 65 seconds. Do not enable logging of credentials or request bodies.
   If the host restricts source addresses, allow
   [Amp's server IP addresses](https://ampcode.com/docs/egress-ips).

## Connect your personal Amp account

After the human approves the host and credential connection:

1. Open [Integrations & MCP settings](https://ampcode.com/settings/integrations)
   and add a Remote MCP definition in your **personal** settings.
2. Set its name and ID to `acdm`, and its URL to
   `https://acdm.example.com/mcp`.
3. Select bearer authentication. Enter the token through the credential field
   using an approved secret-transfer method. Do not paste it into this thread,
   a repository, or a normal custom header. Remote definitions use the
   authentication setting for `Authorization`.
4. Refresh the tools. Confirm that the definition advertises only
   `acdm_ask`, `acdm_status`, and `acdm_withdraw`.
5. Reload configuration in an existing local thread and in a fresh native
   managed orb. Discover the tools and exercise them in both before marking
   account-wide access verified.

[Amp's MCP documentation](https://ampcode.com/docs/customize/mcp) states that
Remote MCP definitions are available across clients without local settings
files, including orb threads. A URL in local `amp.mcpServers` is still local
configuration. Do not use `amp mcp add`, a repository `mcp.json`, or per-orb
installation for this deployment. Workspace or project definitions with the
same ID can override the personal definition.

Use a stored bearer credential for this gateway. It does not validate Amp
Workload Identity JWTs; do not select that auth method. The management API
currently scopes Workload Identity to workspace/project definitions, while
live CLI/docs describe it more broadly; personal availability was not tested.
None of this is required by the hostless plugin.

## Understand the worker boundary

This bearer token authenticates **one trusted, single-owner worker pool**.
It does not identify individual workers. Any holder can check or withdraw any
pool ask. Supersedes and idempotency also operate across pool asks within a
project. Workers can name projects accepted by the daemon. There is no
credential-specific project restriction or multi-tenant isolation.

The gateway exposes stateless JSON Streamable HTTP at `/mcp`, without a
server-initiated event stream. It requires bearer authentication on requests.
It rejects a supplied `Origin` that differs from the configured HTTPS origin,
non-JSON content types, and request bodies above 128 KiB. It permits at most
eight concurrent requests. Envelope limits remain 32 KiB, with an 8 KiB question.
Remote asks strip callbacks and `preferred_handle`; only central configuration
selects the human channel. Ask waits up to 50 seconds, then returns pending.

Keep this shared credential out of untrusted or shared worker contexts. Keep
human tokens, the inbox, and operator credentials on the central host. Rotate
the worker token by replacing its private file, restarting the gateway, and
updating Amp's saved credential. The gateway reads the token at startup.

If the service or network is unavailable, every client holds gated actions.
Do not install a local fallback node. An acdm auto-answer never replaces human
approval required by Amp permissions, organization policy, or task instructions.

## Capability matrix

All host CLI commands below act on the same central daemon, configuration, and
state. They are not additional remote MCP tools.

| Role and capability | Remote worker MCP | Central host or other requirement |
| --- | --- | --- |
| Worker asks and idempotent resubmission | `acdm_ask` | `ask` and `submit` remain host CLI alternatives. |
| Worker pending checks and cancellation | `acdm_status`, `acdm_withdraw` | Host CLI `await` and `withdraw`. MCP status is an escalation receipt, not fleet status. |
| Worker evidence, classes, deadlines, p0, supersedes | Ask envelope | Existing policy and lifecycle rules apply. Pool-wide authority is described above. |
| Human inbox, notices, and pruning | Not exposed | Host CLI `inbox`, including `--hook`, `--json`, and `--all`, or an existing human channel. |
| Human decisions and approve-and-remember | Not exposed | Host CLI `resolve` with its delivery token and optional `--remember`, through approved access. No native remote Amp front door exists. |
| Judge, fallback chain, deterministic policy floor, prerequisites, and packs | Daemon applies them to asks | Configure a supported external runner on the host. Amp as judge is unsupported. |
| Operator identity, bootstrap, daemon, diagnostics, service, and version | Not exposed | Host CLI `init`, `serve`, `doctor`, `service`, and `version`. |
| Operator standing rules and project modes | Not exposed | Host CLI `rule add/list/expire` and `mode`. Only the human authorizes live operation. |
| Operator audit, queue, and fleet status | Not exposed | Host CLI `report` and `status`, including `--fleet`. |
| Operator dry-run, corpus, and leak tests | Not exposed | Host CLI `eval` and `replay`. Enable corpus centrally. `--rejudge` needs a real judge. |
| Exec callbacks, routed notifications, and retry outbox | Callbacks stripped | Host CLI or trusted local API submission; operator `callback retry/drop`. No Amp thread-wake adapter. |
| Human channels, caps, routing, dedupe, and alerts | Daemon handles delivery | Central inbox, exec, T3, or ANX channels. External channels need their own services. No Amp channel driver. |
| Pinned-mTLS peers and sleeping-owner answer recovery | Not exposed | Existing optional peer configuration. Not needed for this single-daemon deployment. |
| Optional edge relay | Not implemented here | SPEC M3 is post-v1. The worker gateway is not that relay. |
| Native Amp approvals, hooks, or permission interception | Not implemented | Workers still follow Amp's approval process. |

Workers never use human capabilities through the shared bearer credential.
The human front door and operator use the central host CLI through approved
access, or an existing human channel. For those workflows, see
[front-door integrations](front-door.md) and [judge configuration](judges.md).

## Verification status

| Evidence | What it establishes | What remains pending |
| --- | --- | --- |
| Local stdio cases in `internal/mcp/server_test.go` and `internal/cli/cli_test.go` | Existing ask, status, withdraw, bounded pending, protocol handling, aliases, and callback-stripping coverage. | These local cases do not prove account Remote MCP transport or fresh-orb inheritance. |
| Existing core tests in `internal/engine`, `internal/policy`, `internal/judge`, `internal/store`, `internal/driver`, `internal/replay`, and `internal/peer` | Backend lifecycle, policy, token, callback, driver, replay, and peer regression coverage to inherit. | Real external judge and channel access on the managed host. Test fixtures are not live integrations. |
| `make check`, `sh -n install.sh`, gofmt and whitespace checks on Linux amd64, Go 1.27.4 | Passed vet, race-enabled tests across every package and the CGO-disabled build. HTTP cases cover credentials, Origin, private files, loopback binding, protocol versions, body/concurrency limits, worker tools and callback/handle filtering. | HTTPS reverse-proxy deployment and account credential interoperability. |
| Real installed Amp CLI over local HTTP, using a private disposable settings file | Doctor connected with exactly three worker tools. Amp made four ask/status calls: routine auto-answer and destructive pending/delivered. No worker shell, inbox, resolve or withdraw calls; no answer tokens or resolve commands returned. | This is a local-executor process inside the test orb, not a native managed-orb account connection. |
| HTTP gateway and host CLI against one real disposable daemon | HTTP ask/status matched; a host CLI submission appeared through HTTP as pending/delivered, then HTTP withdrawal appeared through host CLI as closed/withdrawn. Missing credential returned 401, hostile Origin 403, operator route 404 and resolve tool was unknown. | These checks do not prove remote HTTPS availability or distinct worker identities. |
| [Fresh native worker orb before connection](https://ampcode.com/threads/T-01a24ec8-547a-71ef-87b9-3144f2d3e06c) | Independently observed no acdm binary, configuration, or inherited acdm tools before connection. | It is a baseline, not a successful remote call. |
| Personal account definition and cross-client calls | Not verified. | Human approval, persistent HTTPS deployment, secret entry, and local-client plus fresh-orb ask/status/withdraw proof. |

Keep the PR in draft until the remaining connection evidence is reviewed.

### Sanitized observed HTTP results

Observed on 2026-12-07 with real Amp `0.0.1796615105-geef0e9`, local executor,
and the development gateway binary `19d3edd-dirty`. The disposable daemon used
`builtin:minimal` and an intentionally always-auto-answer shell judge fixture,
not a live LLM judge. No real database or gated action existed.

- Routine ask `amp-smoke-01M97CWVRHSKM74CJ4CC1X6Z13`: `auto_answered`,
  `closed`; a subsequent Amp `acdm_status` returned the same decision.
- Fictional deletion ask `amp-smoke-01M97CX0AX1G24TFRNZY6R9VSQ`: `pending`,
  then `delivered`. Independent host `await --wait=0s` exited 4 with
  `judged.outcome=escalate`, `classes=[destructive]`,
  `guard="reserved class: destructive"` and `closed=null`.
- Amp presented the fictional question, hold recommendation, safe default and
  ID to the human and left it open. No human decision was simulated. This
  proves escalation delivery and presentation, not a human-resolution round trip.

The earlier real-Amp stdio smoke also checked shadow mode and a separate
mandatory-approval instruction on an otherwise routine sample. Amp held even
when acdm auto-answered. These samples are observations, not enforced native
Amp permission interception or statistical prompt-reliability evidence.

For transport checks without a public host, run the gateway as above against a
disposable daemon and register `http://127.0.0.1:7466/mcp` only in a private
disposable local Amp settings file. Supply the worker token via that file, not
command arguments. This loopback test deliberately bypasses HTTPS termination;
it cannot establish account-level inheritance. The PR includes complete fixture,
local-client and sanitized-result reproduction steps.
