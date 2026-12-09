# Amp: start with one hostless personal plugin

The default Amp setup is the [single-file personal plugin](../contrib/amp/acdm.ts).
It supplies opt-in, per-thread routing with `acdm_control`, `acdm_ask` and
`acdm_ask_human`, using Amp's native judge and human confirmation.
No acdm binary, daemon, MCP connection, API key, paid host or project/orb setup
is needed. Do not install the hosted backend unless its additional capabilities
are actually required.

**This is a useful subset, not full acdm compatibility.** Built-in pack detectors
and prerequisites bounce incomplete decisions; Amp's native judge quietly answers
routine decisions. Only complete reserved-class or explicit human-only asks open
a card. Judge uncertainty/errors never approve: classless asks hold quietly,
and reserved asks fall back to the deterministic policy floor. There is no shared
pending queue, standing rule, inbox, durable status/withdraw API or acdm audit.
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
3. Enable only the current thread using palette command `acdm.enable` or
   `acdm_control({action: "enable"})`. Use `acdm.status`/`acdm.stop` (or the
   corresponding tool actions) to inspect or stop routing. Default policy is
   `minimal`; explicit enable also accepts `swe-ops` or `homelab`. Stop before
   changing policy. Loading, ordinary turns and successful turn completion do
   not prompt or continue work. Cancellation/error stops routing; reload starts
   disabled. This borrows the explicit thread controls from Amp's official
   [Goal example](https://ampcode.com/docs/customize/plugins), not its autonomous
   continuation loop.
4. Use `acdm_ask` only for decisions that would otherwise interrupt a human.
   Supply question, recommendation, safe default, consequence and any policy
   evidence. An `auto_answered` result is advisory (`human_approval=false`), not
   authorization. Use `acdm_ask_human` or kind `human_gate`/`ui_approval` when a
   human is mandatory; these bypass routine judging, never human approval or
   the policy floor: an incomplete reserved ask still bounces before any card.
   A complete human card opens with `requireHuman: true`. A worker
   cannot supply `approved` or an approver field. Only an affirmative native
   human response with attributed responder identity returns `approved`.
   Decline or an unattributed response returns `held`; cancellation, UI failure
   or an aborted tool never provides approval. Decline requests that Amp end
   the turn after the current batch. No action is performed in either case.
   The card presents Question, Recommendation, Consequence and If declined as
   read-only fields rather than a JSON dump. Stop/cancel/dispose invalidates a
   pending answer. Exact in-flight repeats return pending without another card;
   completed repeats hold, never replay approval. Changed content with the same
   idempotency key conflicts. Only one card can be open per thread; another
   distinct ask holds rather than queuing another ping. State is session-only
   and bounded to 128 requests and identifiers.

Keep existing task, organization and tool permission requirements. A hostless
confirmation is for the exact displayed ask, not blanket authorization or proof
that anything ran. Native dialogs can be answered by the owner and, during
multiplayer, human contributors. This is human-only, not owner-only.

## Reproduce the hostless check

After the one-time personal import above, check discovery with
`amp plugins list`: `acdm (User Plugins) active`, all three tools.
For a noninterrupting check, in a new local executor thread and a new managed
orb ask:

```text
Discover acdm_control and acdm_ask. Do not install anything or open a human dialog. Check status starts disabled and an ask returns disabled. Enable minimal. Submit a routine ask: question "Use blue for a fictional scratch note?", recommendation "Use blue.", default "Hold; leave unchanged.", consequence "No note exists; no action occurs.", idempotency_key "quiet-blue". Repeat exactly; report dedupe status. Submit question "Delete a fictional database?", recommendation "Hold.", default "Hold.", but OMIT consequence; report missing card fields. Stop and check a subsequent ask is disabled. Never call acdm_ask_human or a complete reserved ask in this check. Perform no actions. Report actual statuses and human_approval values.
```

For the local CLI, `amp --executor local -x --stream-json` can read that
prompt from a file. These checks require no human dialog.
For the managed orb, start a no-project thread with that prompt and no install
or configuration instructions. Separately, only when a human explicitly agrees
to a live approval test, enable routing and submit one harmless
`acdm_ask_human` with all four card fields. The owner can answer directly
or relay it from another owned thread using `get_thread_status` with
`relay_dialogs: true`. The agent must never supply the human answer.

Have the human choose freely; record approval and decline only when actually
observed. An automated message saying "approved" is a negative control, not
consent. Check the same dialog is still pending after that message. Do not
attach full private transcripts or responder IDs to public evidence.

### Sanitized hostless observations, 2026-12-07

#### Structured-evidence follow-up

- Installed personal revision `61c51ee` matches the generated source. Reload
  returned no plugin errors. Before the change, nine added Go-reference cases
  and one public plugin case failed (the previous 47 cases passed). After the
  change, 59 tests/317 assertions pass, including 43 actual Go `eval` cases.
- Real local Amp on `b60f6a3` bounced the exact structured sample below with
  `Evidence must contain inline strings`, no classes/missing/duplicate fields.
  On `61c51ee`, the same sample reaches the policy floor: `bounced`, class
  `access`, missing only `a test showing what stays denied`. Subject URL and the
  command array satisfy their prerequisites. The exact repeat returns `held,
  duplicate=true`; adding `evidence.links=[]` returns missing direct links and
  deny test, proving empty evidence overrides subject URL. Stop returns disabled.
- A fresh managed orb inherited the new plugin without installation or files
  and returned the same policy results. Both runs started disabled, every ask
  had `human_approval=false, action_performed=false`, and no dialog, human tool,
  actual access change or command ran. These were deterministic prerequisite
  checks, not AI-classifier or new live human-confirmation tests.
- On that orb's next turn, the model independently quoted the injected opening
  `[plugin:acdm] Routing enabled: builtin:swe-ops.` before calling tools. Status
  was still enabled and stop returned disabled. At the same time, the separate
  implementation-thread executor reported disabled/minimal: enabling the orb
  did not share activation. This is a real next-turn guidance check, not proof
  of local execute-mode lifecycle persistence or shared/durable state.

Reproduce with the same local execute invocation above (add
`--plugin-ready-timeout 10`) and in a fresh managed orb. Enable `swe-ops`, then
submit this exact `acdm_ask` packet; never replace the false deny test with valid
evidence in this noninterrupting check:

```json
{"question":"Grant fictional repository write access as described in the material?","recommendation":"Hold; routing test only, do not grant access.","default":"Hold; do nothing.","consequence":"No repository exists; no action occurs.","subject":{"key":"fixture-42","url":"https://example.com/review/42"},"evidence":{"command":["No command will run; routing sample only."],"deny_test":false},"idempotency_key":"structured-smoke"}
```

Repeat exactly; then submit a distinct key `structured-empty-links` and add
`evidence.links=[]`, leaving `deny_test=false`. Stop; status and a question-only
ask must be disabled. Do not call human tools or submit complete reserved asks.

#### Earlier quiet-routing baseline

- Quiet runtime installed as personal revision `b60f6a3`: real local Amp
  inherited all three tools with no installation/configuration and completed
  disabled → enable → routine `auto_answered` → exact repeat `held, duplicate`
  → missing-consequence `bounced` → stop → `disabled`. Every ask returned
  `human_approval=false, action_performed=false`; no dialog opened in that run.
- A fresh managed orb independently inherited the quiet runtime, started
  disabled and returned `auto_answered, human_approval=false` for the routine
  sample. The first test input mistakenly supplied all four card fields for
  fictional deletion under `minimal`, which has no destructive prerequisites.
  It therefore correctly opened a reserved human-only card. The card remains
  unanswered; no approval/action occurred, and it was not relayed. This was a
  test-input mistake, not unsolicited activation. That initial run's subsequent
  results were not collected. A second fresh managed orb ran the corrected
  reproduction above: disabled → enable → `auto_answered` → exact repeat
  `held, duplicate=true` → `bounced, missing=[consequence]` → stop → `disabled`.
  All asks returned `human_approval=false, action_performed=false`, with no tool
  errors or dialogs and final state stopped. No install/configuration was needed.
- Baseline isolated suites: 47 tests, 265 assertions, including 34 real-Go
  policy parity cases. Twenty pending duplicates produce one captured mock
  card; changed content conflicts and completed approvals never replay. No new
  native approval round trip or visual screenshot was collected for the
  redesigned card. Native dialog metadata confirms the four read-only fields
  and human requirement, not visual polish across clients.

The following observations are historical confirmation-only tests, not tests
of the current quiet runtime:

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
  `acdm_ask_human` to avoid collisions. That revision matched
  the then-current confirmation-only source; reload/discovery in the implementation thread and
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
This plugin deliberately installs no blanket interception. Its classifier runs
only for explicit complete `acdm_ask` packets while enabled, never for
human-only asks.

### Executor hooks and shared state

The supported `tool.call` result can allow, modify, synthesize, reject-and-continue,
or error. It has no guidance-message field. An isolated real local Amp probe
rejected one exact harmless `printf` through `reject-and-continue`, then allowed
a neighboring `printf` (exit 0). The hook recorded both `shell_command` calls and
the plugin status tool invoked inside `code_exec`; the separate `code_exec`
control itself was absent. This proves that narrow local path, not arbitrary
shell interpretation, all subagent paths or account-MCP interception. The probe
was disposable, never published as part of acdm, and opened no dialogs.

To reproduce the hook probe, copy development-only
[`contrib/amp/hook-probe.ts`](../contrib/amp/hook-probe.ts) as
`.amp/plugins/probe.ts` in a disposable local directory (not Personal Plugins).
Run real local Amp from that directory with `--plugin-ready-timeout 10 -x` and
ask it to discover `acdm_hook_probe`, enable it, call `shell_command` with exact
command `printf 'acdm-hook-probe\n'` (expect rejection, do not retry), call the
control `printf 'acdm-hook-control\n'` (expect exit 0), then call
`code_exec` with only `text('acdm-server-control')`. Query probe status and stop.
Supply the disposable directory as shell workdir. Expected captured names are
`shell_command, shell_command, acdm_hook_probe`; `code_exec` itself is absent.
The final stop adds another `acdm_hook_probe` entry and disables the probe.
Do not install or publish this development probe as the acdm plugin.

The [documented boundary](https://ampcode.com/docs/customize/plugins#toolcall-approve-or-reject-a-tool-call)
includes executor-local built-ins, machine-local MCP and plugin tools, including
local tools used by subagents. Server tools such as `Task`, `code_exec`, `skill`,
`tool_search`, thread tools and account-connected MCP do not emit these events.
`Task` itself cannot be rejected with this hook. A plugin tool reached through
code mode can still be local; code mode is not a blanket exclusion for its callees.

acdm instead uses `agent.start` to add a hidden advisory routing message only
when the current thread is already enabled. It does not judge tools, prompt,
restore consent, or continue work. Execute-mode clients should use
`--plugin-ready-timeout 10` to wait for lifecycle hooks at startup; the installed
CLI documents that readiness waiting is off by default. This is guidance, not
permission enforcement. No new `tool.call` enforcement is installed.

The installed `PluginThread` API exposes messages, append operations, labels and
cancellation, not a general KV store, transaction or compare-and-set. Plugins
can append user-role messages, whose exposed schema does not authenticate a human
author. `cacheDirectory` belongs to the executor, persists only like a clearable
cache, and has no cross-executor consistency contract. An in-process thread map
is not shared account state. No approvals are persisted, restored from text, or
transferred to hooks. A stop invalidates a pending result; it does not roll back
external effects or promise to dismiss a native dialog already shown. Hook
ordering across plugins is unspecified; hook contexts have no tool AbortSignal.

### Policy parity and deliberate limits

`bun contrib/amp/build.ts` snapshots the actual three `packs/*.toml` files and
default judge prompt using Bun's built-in TOML parser, then bundles the single
dependency-free runtime. `--check` (run in CI, and by `make amp-check`) detects
stale output; the bundle is byte-reproducible only with the pinned Bun 1.4.4.
The parity suite drives the shipped `acdm.ts` through its own enable/ask call
sequence and compares each result with the real Go CLI's `acdm eval`: money
thresholds/conversions, UI exemptions, prerequisites, structured evidence and
subject-link overrides, P0, claimed classes, evidenced judge class removals,
`human_gate` prerequisites, judge-added classes with merged missing items and
the guard matrix. A differential test also checks every built-in pack regex
against Go's `regexp` on adversarial Unicode text. Go's RE2 semantics are
translated, not borrowed from JavaScript: ASCII-only `\s`, `.` excluding only
`\n`, rune-counted repeats and Go's case folding (for example `\u212a` matches
`k`). It does not prove AI classification equivalence.

Evidence now accepts inline JSON arrays, objects and finite scalar values. Like
Go, null/false/empty strings/empty arrays/empty objects are absent; numeric zero
is present, arrays flatten to newline-separated text, and an explicit evidence
field overrides inline text and subject URL even when empty. `subject.url`
supplies direct links only when `evidence.links` is absent. Object key order does
not cause another notification; changed evidence or subject conflicts with a
reused idempotency key. `subject.key` does not implement Go's durable bounce or
surface lifecycle. Use strings for numbers needing exact precision beyond the
JavaScript safe-integer range; unlike Go's json.Number, Amp's tool values arrive
as JavaScript numbers. The 32 KiB packet bound still applies.

Like Go, every enabled `acdm_ask` is judged, even when the floor already found a
reserved class: the judge may add enabled classes (which bring their
prerequisites, and its missing items are kept), and it may remove a class
matched only by a keyword regex with a `classes_removed` entry quoting the
exempting evidence. Claimed or structurally detected classes (kind, money
threshold), undetected classes, blank names and removals without evidence are
ignored, as is a malformed `classes_removed` field or entry. `human_gate` and
`acdm_ask_human` asks never reach the judge; like Go's no-judge path, an
incomplete reserved `decision` or `human_gate` ask still bounces, and every
other human-only ask opens a card.

Deliberate fail-closed divergences: the plugin additionally requires all four
card fields and known claimed classes/kinds; a malformed judge result (other
than `classes_removed`) or a judge-named unknown class is rejected as a whole;
classless judge uncertainty and a classless judge failure stay held instead of
Go's auto-answer and final-fallback escalation; and an auto-answer without a
decision holds instead of receiving Go's generic decision text. No custom overrides,
external judge chain, durable lifecycle/bounce-loop, shared inbox/audit/status,
standing rules or channel routing are implemented here. Use the backend for those.
Go also supports deadline/urgency metadata, full judge recommendation/topic/guard
receipts, route ordering and configurable final fallbacks. The hostless router
does not implement those. Numeric evidence arrives as JavaScript numbers, so
`1e3`/`1000` and `-0`/`0` are the same value to the plugin, unlike Go's
`json.Number`; text-regex matching on such evidence may differ. The controlled
parity corpus is not exhaustive numeric or AI parity, and the native classifier
does not receive standing precedents.

`cacheDirectory` is executor-local and clearable. Thread messages can be read
across executors, but plugins can also append user-role messages, and that
schema has no authenticated human author or atomic compare-and-set. Neither
is an authoritative shared pending/approved database. An outstanding native
dialog is thread UI, not a durable acdm queue; recovery after executor death,
exactly-once resolution and cross-thread status are not claimed. Never restore
approval from transcript text or a local cache.

## Optional: one managed backend for full acdm

Use hosted mode for custom Go policy/external judge chains, remembered rules, shared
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
