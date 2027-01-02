# agent-condom (`acdm`) — Specification v1.0

**A self-hostable human firewall for AI agent fleets.**

When an autonomous agent thinks it needs a human decision, it submits an escalation to the `acdm` node on its own machine. `acdm` decides autonomously by default, bounces incomplete asks back to the agent, escalates what its judge decides needs a human to pluggable human surfaces under strict concurrency caps, logs every decision to an auditable corpus, and returns the answer to the asker.

- **Repository:** `Git-on-my-level/agent-condom` (public, Apache-2.0)
- **Binary / CLI:** `acdm` (single static Go binary, pure-Go SQLite, zero cgo)
- **Non-goals:** No agent-to-agent message bus, no process/session supervision, no tmux or harness hooks, no built-in issue-tracker scraping, no consensus/leader election, no mandatory cloud service, no web UI.

---

## 1. Architectural Invariants

1. **One node per machine.** An escalation is owned by the node that accepted it. Only the owner mutates an escalation's lifecycle state.
2. **Zero-peer independence (R1).** A node with zero reachable peers still accepts, judges, auto-answers, bounces, delivers on every channel it drives locally, and returns answers.
3. **Local fallback guaranteed (R2).** Config load fails unless every route chain ends in a channel the local node can drive itself (`home` is this node or `"*"`). A chain may start with channels homed on peers; it may never end on one.
4. **Owner-local intake (R3).** CLI and stdio agents submit to `127.0.0.1` (`acdm ask` or `acdm mcp`), or to the one node named by `--url` / `ACDM_URL`; the daemon itself binds only to loopback. An optional authenticated worker-only HTTP MCP gateway on the daemon's host can accept remote workers and submit to that same local daemon. It owns no policy or state and exposes no operator API. A second opt-in listener, `[http_intake]`, accepts bearer-authenticated asks over plain HTTP on a private network with the same limits. There is no cross-node submission fallback list; a gateway outage never creates a replacement node on a client. This optional central-service mode extends the original local-only submission boundary without changing single-owner lifecycle semantics.
5. **Remote channels are just drivers over mTLS (R4).** Multi-machine support uses the exact same 5-verb `Driver` interface over mutual TLS (`httpPeerDriver`), not a replicated event log. Correctness never depends on background log sync.
6. **Domain-agnostic core (R5).** Core Go code contains zero hardcoded reserved-class names, zero hardcoded issue trackers, and zero hardcoded human-surface prompt rules. All domain policy lives in composable Policy Packs and templates.

---

## 2. Milestones

| Milestone | Scope | Ships |
| --- | --- | --- |
| **M1 — Single Node** | `acdm serve`, SQLite store, Policy Pack engine, fallback judge chain, standing precedents, guard matrix, `exec` channel driver contract + built-in `t3` & `anx` drivers, `wait` + `exec` callbacks & retry outbox, caps + circuit breaker + alerts, `acdm mcp`, `acdm eval`, `acdm replay` (leak test), `acdm report`, `acdm doctor`, `contrib/` presets. | Full production replacement for single-host gatekeepers. |
| **M2 — Multi-Machine Peers** | `acdm init` ed25519 mTLS identity, peer listener (`POST /v1/driver/{channel}/{verb}`, `POST /v1/decide`, `GET /v1/health`, `GET /v1/status`), `httpPeerDriver` wrapping the M1 `Driver` contract, home-side `pending_answers` outbox (for sleeping owners), deaf-peer fast-skip, `acdm status --fleet`, config-hash skew detection. | Native delivery to channels homed on other machines (e.g., T3 on a laptop or second studio host) without relay-thread workarounds. |
| **M3 — Optional Edge Relay (post-v1)** | Optional single-file Cloudflare Worker / tunnel bridge for off-LAN/webhook producers or standby runners. | Not required for M1 or M2. |

---

## 3. Data Model & Local Storage

`acdm serve` holds an exclusive file lock (`<data_dir>/acdm.lock`) on its data directory. A second instance exits non-zero with `already_running`.

SQLite (pure-Go `modernc.org/sqlite`, WAL mode, `busy_timeout`, `synchronous=FULL`):

| Table | Purpose |
| --- | --- |
| `escalations` | Canonical state per escalation owned by this node (`id = <node>-<ulid>`, `idempotency_key`, `project`, `mode`, `envelope_json`, `state`, `judged_json`, `closed_json`, timestamps). |
| `deliveries` | Per-channel delivery attempts (`delivery_id`, `escalation_id`, `channel`, `chain_index`, `status`, `handle`, `url`, `answer_token_hash`, `attempts`, `next_retry_at`). |
| `callbacks` | Transactional outbox rows inserted in the same DB transaction as terminal `closed` state (`callback_id`, `escalation_id`, `phase`, `status`, `attempts`, `next_retry_at`, `last_error`). |
| `pending_answers` | Home-node outbox for remote human answers recorded while the escalation's owner peer is offline (`delivery_id`, `owner_node`, `escalation_id`, `choice`, `text`, `by`, `surface`, `recorded_at`, `forwarded_at`). |
| `precedents` | Local standing precedents (`id`, `project`, `classes_json`, `rule_text`, `created_by`, `created_at`, `expires_at`, `active`). |
| `alerts` | Active alert conditions, last alert timestamp, repeat cadence, and triggering object IDs. |
| `kv` | Host-local mode overrides (`mode:<project>`), shadow evaluation counters, adapter cursors. |

### 3.1 Escalation Envelope (Intake)

Required fields:
- `idempotency_key` (string, 1–256 chars, unique per `(node, project)`)
- `project` (string, must match a configured `[project.<name>]` or `"default"`)
- `question` (string, max 8 KiB)

Optional fields:
- `kind` (string, default `"decision"`; e.g., `"human_gate"`, `"ui_approval"`)
- `subject` (`{ "key": "...", "url": "..." }`) — used for cross-escalation surface deduplication and bounce-loop detection
- `asker` (`{ "id": "...", "kind": "agent|member|cron", "host": "..." }`)
- `recommendation` (string), `default` (string), `deadline` (RFC3339 UTC) — the asking agent's advisory wait (`agent_wait`). It orders work and sets urgency; it never shortens the human's answer window (§3, `min_human_ttl`).
- `approval_requirement` (string, at most 8 KiB; if nonempty, not whitespace) — names an independent rule requiring a fresh human decision. It is not an ordinary action kind or class, nor existing in-scope task authorization.
- `evidence` (map of structured fields shown to the judge: e.g. `cost`, `blast_radius`, `command`, `deny_test`, `renders[]`, `links[]`)
- `classes_claimed` (string[]) — advisory class hints shown to the judge; they never override its decision
- `p0` (bool) — bypasses bounce and channel `max_open` caps
- `supersedes` (string) — prior `escalation_id` or `idempotency_key` to withdraw atomically before routing the new head
- `preferred_handle` (string) — optional surface handle/thread URI (generalizes `CALLBACK:` thread wake)
- `callback` (`{ "type": "wait" }` or `{ "type": "exec", "preset": "...", "argv": [...], "env": {...}, "notify_routed": false }`)

- `attachments` (`{ "path" | "id", "caption", "role" }[]`), `dashboard_links` (`{ "slug", "workspace", "label", "panel_id", "entity" }[]`), `visuals` (object[]) and `items` (`{ "id", "label", "detail", "consequence", "recommended" }[]`) — rich context for surfaces that can show it. Two or more `items` form a checklist answered per item in `closed.desk.item_verdicts`.

Limits & Idempotency:
- Max `question`: 8 KiB; max envelope body: 32 KiB without `visuals`, which may add 192 KiB (refused with HTTP `413` at intake).
- Same `(project, idempotency_key)` + identical canonical body → returns existing escalation and its current state/answer (`200`).
- Same `(project, idempotency_key)` + different body → refused with HTTP `409 idempotency_conflict`.
- Idempotency compares the canonical whole envelope, including `approval_requirement`. Reuse returns the existing receipt; it grants no execution authority and is not a fresh approval.

### 3.2 Lifecycle States & Transitions

| State | Entered by | Exits to | Max age & exit rule |
| --- | --- | --- | --- |
| `received` | Intake (`POST /v1/escalations`) | `judged`, `closed` (`shadowed` / `auto_answered` / `bounced`) | Judge chain attempts × timeout; then `judge.final` decides (fail-closed on P0 and class hints). |
| `routing` | `judged` (`escalate`) | `delivered`, `deferred`, next channel in chain, `closed` (`undeliverable`) | `ack_timeout` per channel (or instant skip if peer known deaf); then next channel. |
| `deferred` | Channel reports `deferred` (at `max_open` cap) | `delivered` when slot opens, `closed` (`expired` / `withdrawn`) | Breaker alert repeats every `alerts.repeat_h` (default 6h); expiry still applies. |
| `delivered` | Channel reports `delivered` | `closed` (`resolved` / `withdrawn` / `expired`), `parked` | Expiry: the later of `deadline + 24h` (or `intake + 7d` with no deadline) and `intake + min_human_ttl`; each delivery extends it to at least `delivered_at + channel min_human_ttl`. |
| `parked` | Human dismissed surface without answering | `closed` (`resolved` / `withdrawn` / `expired`) | Same expiry rule. |
| `closed` | Terminal transition | — | Terminal. `closed.state` ∈ `duplicate`, `chore`, `auto_answered`, `bounced`, `resolved`, `withdrawn`, `expired`, `undeliverable`, `shadowed`, `answered_elsewhere`. |

Lifecycle invariants:
- **Mode is fixed at intake:** A `live` escalation finishes even if the project later switches to `shadow` or `off`.
- **First answer wins:** On the first valid `decide` for an open escalation, the owner transitions to `closed{resolved}`, inserts the callback outbox row in the same transaction, and issues `withdraw` to every other live delivery. Any later answer for a closed escalation is rejected with `"not applied: already decided on <surface>"`.
- **Withdraw & Supersede:** `acdm withdraw <id> [--reason TEXT]` (or `supersedes` on a new envelope) closes as `withdrawn` (no callback) and withdraws all active deliveries. The HTTP withdrawal accepts an optional JSON reason. The receipt records the reason, defaulting to "withdrawn by requester". Supersession identifies the replacement. The daily JSON report maps withdrawn IDs to reasons in `withdrawals`.
- **Bounce loop protection:** A 3rd bounce for the same `(project, subject.key, asker.id)` within 24h routes to `[alerts]`.
- **Human TTL is not the agent's deadline:** `[project.<name>] min_human_ttl` (default `"24h"`) is the least time an escalation stays open for a human. `[channel.<name>] min_human_ttl` defaults to `"24h"` for the async `anx` driver and to none elsewhere; `"0s"` disables either. Desk v2 has no due-time field. The owner manages expiration locally.
- **Undeliverable never closes silently:** If every channel in the chain fails, the full packet goes to `[alerts]`. If `[alerts]` also fails, the escalation stays open and retries the alert on subsequent ticks.
- **Undeliverable re-queue:** With `alerts.undeliverable_requeue = ["30m", "2h", ...]`, failed channels in an exhausted chain are re-armed after each wait instead of closing, and every round sends an `undeliverable_requeued` alert. Without it, a chain exhausted by transient failures (network, 5xx, timeout) is re-armed with capped exponential backoff (5m doubling to 1h) until the escalation's expiry, with a single `undeliverable_requeued` alert; a chain that failed only permanently still closes `undeliverable` at once. A channel that rejects invalid input before sending is recorded as `rejected` and skipped during recovery. The escalation closes `undeliverable` when no retryable channel remains or every round is spent. Alerts about the delivery path go to `alerts.out_of_band` (default: `alerts.chain`), so they need not travel over the surface that failed.
- **Stale aging:** A channel with `stale_after = "24h"` and `stale_chain = [...]` moves an escalation that has been delivered and still open on it past that age to the stale chain (for example an async batch inbox). The old delivery is withdrawn only after the new one is delivered, which frees the channel's `max_open` slot. `p0` items are never aged.
- **Work ordering:** `p0`, `approval_requirement`, and `judge = false` kinds first, then earliest `deadline`, then FIFO intake time. `judge.shadow_per_day` (default 60) caps shadow judgments only; live items are always evaluated.

---

## 4. Policy Packs, Precedents & Judge Engine

### 4.1 Declarative Policy Packs (Zero Hardcoded Domain Classes)

The judge normally decides; an independent `approval_requirement` takes precedence. A **Class** is a declarative description of what a human must decide; core Go code hardcodes no domain classes and no names.

```toml
[class.spend]
description = "New or increased spend above the project's thresholds. A good ask states the one-time and recurring USD cost and how to roll it back."
detect = [{ type = "money_threshold", recurring_per_day = 50, one_time = 500 }]
```

Optional `detect` primitives (`money_threshold`, `regex`, `field_present`, `field_matches`, `kind_is`) and `classes_claimed` produce **advisory class hints** in the prompt's deterministic analysis. `requires` and `[prereq.<name>]` tables still parse for backward compatibility; each prerequisite's `message` is shown to the judge as a class requirement, and its regexes are never enforced. Hints bind nothing while a judge answers.

`cannot_execute = true` on a class declares that its actions cannot be run by any agent. It takes effect only when the judge itself reports the class (guard 5 in §4.3), never through a hint. Class names carry no meaning in core code. `builtin:swe-ops` sets it on `human_only`; a project can set it to `false`.

**Built-in embedded Policy Packs** (`extends = "builtin:<name>"`):
- `builtin:swe-ops`: domain-agnostic classes `spend`, `deletion`, `access`, `customer_comms`, `user_visible`, `human_only` (an action only a human can take: an interactive or privileged step such as a web-console sign-in or OAuth login, or any local command, even a routine or read-only one, on a machine or session no agent can reach). Its only detectors are the spend threshold and `kind_is = "ui_approval"`. Projects can extend, override thresholds, add custom classes, or disable a class (`enabled = false`).
- `builtin:homelab`: `sudo_system`, `network_firewall`, `purchase`, `data_loss`.
- `builtin:minimal`: `destructive`, `credentials`, `spend`.

**Judge-first rule:** A valid judge outcome stands unless an independent `approval_requirement` applies. The judge reports the classes it judges to apply; a removal it lists in `classes_removed` is kept on the receipt for calibration only. Deterministic rules also cover fail-closed schema validation of judge output, P0 passthrough, `judge = false` routes, and the final fallback when no judge answers.

Existing explicit, in-scope human task authorization is not reconfirmed, including necessary delivery iterations. It is not an allowlist or a bypass of independent rules requiring fresh approval. Kind and class hints alone do not impose the `approval_requirement` behavior.

### 4.2 Standing Precedents ("Approve + Remember")

To prevent humans from answering the same edge case repeatedly:
- Precedents live in SQLite (`acdm rule add|list|expire`), static TOML (`[[project.<name>.precedent]]`), or an optional external exec hook (`precedents_cmd`, e.g., reading a `shared-context` rulings circle or a `gbasin/rulings` Git ledger).
- `precedents_cmd` receives `{"project": ..., "classes": [...], "question": ..., "envelope": ...}` (callback and `preferred_handle` stripped) on stdin, bounded by `precedents_timeout` (default `5s`), and returns a JSON array of `Precedent` objects. External precedents may supply verbatim `question`, `words`, `options`, `status` (`in_force` | `conditional`), `condition`, and `surviving_excerpts` alongside `rule_text`.
- If `precedents_cmd` fails, the error is surfaced to the judge prompt (`PrecedentsError`) so a broken lookup is never mistaken for "no prior ruling exists". Setting `precedents_fail_closed = true` on a project upgrades any `auto_answer` to `escalate` (`guard = "precedents_unavailable"`) when `precedents_cmd` fails.
- Active precedents for the project (up to 50) are injected into the judge prompt as prior human rulings, with their class scopes; the judge decides whether one applies.
- At 50 or fewer, preserve external order, then static configuration order, then newest local rules. Above 50, take explicitly cited IDs first in that same order, up to the cap. Reserve up to 15 slots total for static and local rules, counting those already cited. Fill remaining places with external rules, then any leftover static and local rules. Rank uncited rules within each source group by distinct matching terms and class matches, preserving source order on ties.
- When the judge relies on a precedent, it cites `precedent_ids: [...]` in its JSON output and on the receipt.
- `acdm resolve <id> --decision "..." --remember "<standing rule>" [--remember-days 90]` records the answer and creates a precedent with verbatim `question`, `words`, `options`, and `source_escalation_id` in one step. Explicit precedent writes refuse secrets and common one-time tactical approvals (`--allow-one-time` overrides the one-time check; secrets are always refused). Automatic `@auto` context notes skip one-time approvals silently without blocking resolution.
- Optional `on_precedent_cmd` on a project runs asynchronously with each newly created explicit standing precedent JSON on stdin, allowing write-back to an external ledger (`contrib/precedents/`).
- **Safety rail:** A precedent informs the judge; `p0` passthrough and receipts remain auditable.

### 4.3 Judge Fallback Chain & Guard Matrix

Two per-project options default to false. They apply to nonblocking ordinary decisions only. Independent human requirements and P0 requests retain their normal routes.

- **Authority and feasibility are separate questions.** A class says whether a human must decide. `cannot_execute: true` in the judge output says no agent can run the step, even if it needs no approval. The receipt keeps `cannot_execute`, and sets it for every `chore`.
- `batch_chores = true` accepts judge outcome `chore` for hands-on work. The terminal callback records pending work without granting approval. A project enabling it must consume those receipts through an exec callback. Missing callbacks escalate. Disabled projects escalate instead. Promotion adds `batching unavailable` to any guard already on the receipt. A judge `escalate` is never downgraded to `chore`, so a mixed request (a choice plus a hands-on step) stays an escalation.
- `subscribe_duplicates = true` accepts an optional `duplicate_of` escalation ID on an escalation judgment. A same-project live original must be open or resolved within 30 days. Invalid, nested or withdrawn matches route independently. Each subscriber waits for the original, retains its own callback and receives a `duplicate` receipt pointing to the decision. It gets no authority to act. Pending subscriptions are excluded from open stock. Turning the option off restores independent routing on the next tick. Supply candidate IDs through the project judge runner or a project `precedents_cmd` hook returning original IDs with scoped decision summaries in the precedent text. The worker checks IDs against its live store. Offline evaluation cannot verify live membership. No history is exported by default.

`[[judge.chain]]` lists judge runners in priority order (overridable per project). Each entry runs an external command with the rendered prompt on stdin and parses the **last valid JSON object** containing a valid `outcome` from stdout. `{request_file}` in `argv` expands to a per-attempt temp file containing `request` + a unique `request_key`.

The default prompt tells the judge to estimate both one-time and recurring daily USD costs when either is absent from an ask that changes billable resources. It uses the scope and commands in the envelope to classify spend above the configured limits, wholly unpriced operations, costs it cannot reliably bound, and storage migrations or restores without a stated price.

If a judge times out, exits non-zero, or returns no valid JSON object, it retries up to `attempts` (default 2), then falls through to the next judge in `[[judge.chain]]`. If the entire chain fails, `judge.final` applies (`"auto_answer"` | `"escalate"` | `"bounce"` | `"hold"`; configurable per project; default `"escalate"` in OSS starter configs, `"auto_answer"` in `swe-ops` parity mode). With `hold`, live requests awaiting judgment remain received in SQLite, including class hints. The worker retries after one minute, suspends expiry while held and allows at least 24 hours after recovery. The alerts chain receives one outage notification until the last hold clears. Only P0 bypasses this fallback. Independent approvals and explicit no-judge routes never enter this chain. With other fallback settings a P0 request or any class hint escalates, and `bounce` on a non-decision kind escalates.

**Deterministic Guard Matrix** (applied in strict order to raw judge output):
0. Nonempty `approval_requirement` → `escalate`, `urgency = blocking`. The engine skips the judge, precedent hooks, and verifier; standing precedents cannot waive the requirement. In live mode the ask routes to a human. Operator `off` and `shadow` modes retain their existing behavior and do not deliver the ask.
1. Route has `judge = false` → `escalate`, `urgency = blocking` (judge is skipped).
2. No valid judge output → `judge.final`, escalating instead on P0, on any class hint unless holding, or for a `bounce` on a non-decision kind.
3. Judge returned `bounce` on a P0 request → `escalate`.
4. Judge returned `bounce` on a non-decision kind or with empty `missing` → `escalate`.
5. Judge returned `auto_answer` with `cannot_execute: true`, or while itself reporting an enabled class marked `cannot_execute` → never `auto_answer`. P0, `blocking_now` and non-decision kinds → `escalate`; otherwise `chore`, subject to `batch_chores` above. The decision text is cleared and proposed `options` are kept.
6. Otherwise the judge's outcome stands, including `auto_answer` on a hinted class and `escalate` with no class.
7. `urgency = blocking` when `p0`, `judge = false`, judge said `blocking_now = true`, or (no judge succeeded AND deadline within `blocking_window_min` AND default is a hold); otherwise `async`.

**Second opinion (`[judge.verify_auto_answer]`):** optional `argv`, `env`, `timeout` (default `60s`) and `fail_closed` (default `false`). It runs only when the primary judge's normalized outcome is `auto_answer`, receives `{"envelope":...,"judged":...}` on stdin, and prints `{"escalate":bool,"reason":"..."}`. `escalate: true` upgrades the outcome to `escalate` with guard `verify_auto_answer: <reason>`. A failed verifier keeps the auto-answer and records the error on `judge_error` (fail-open), or escalates with guard `verify_auto_answer failed closed` when `fail_closed = true`. Replay never runs it.

**Shadow audit (`[judge] shadow_audit_rate`, `shadow_audit_cmd`):** with a rate above 0, a fixed fraction of live auto-answers, chosen by a hash of the escalation ID (the same ID is always in or out), is appended to `<data_dir>/shadow-audit.jsonl`. `shadow_audit_cmd`, when set, receives each sampled record on stdin asynchronously and never delays the answer.

Every receipt stores **both** `judge_raw` (unmodified judge output + `judge_index`) and the post-guard normalized decision so `acdm replay` can verify rule changes deterministically.

---

## 5. Channels, Drivers & Multi-Machine Peer Protocol

### 5.1 Routing & Caps

Each project defines ordered `[[project.<name>.route]]` rules matched top-to-bottom on `kind`, `urgency`, and `p0`. The first match selects an ordered fallback `chain = ["chan_a", "chan_b", ...]`.

Each channel has one `home`:
- `home = "<node-name>"`: driven exclusively by that node; caps (`max_open`, `max_per_24h`) are exact across the fleet.
- `home = "*"`: driven locally by whichever node owns the escalation (useful for hosted surfaces like ANX or webhooks); caps are enforced per driving node.

**Cap enforcement (always on the driving node):**
- `max_open`: measured live via driver `open_count` before every delivery (never a leakable counter). At cap, non-`p0` returns `deferred` and waits in the channel's priority queue; `p0` bypasses the cap.
- `max_per_24h`: counted from the driving node's own `deliveries` table.
- **Breaker:** While any escalation is `deferred`, one alert names waiting subjects and repeats every `alerts.repeat_h` until drained.
- **Subject dedupe:** Before creating a new surface handle, the driving node checks for an active open handle for the same `(channel, subject.key)` and attaches/routes into it instead of opening a duplicate.

### 5.2 Universal 5-Verb Channel Driver Contract

Every channel driver — built-in (`t3`, `anx`), external (`exec`), or remote peer (`httpPeerDriver`) — implements the exact same 5-verb JSON contract:

`argv... <verb>` with JSON on stdin, JSON on stdout. Exit `0` = ok, `10` = transient failure (retry), `11` = permanent failure (advance chain immediately); timeout = `uncertain`.

| Verb | Input | Output |
| --- | --- | --- |
| `deliver` | `delivery_id`, `escalation_id`, `envelope`, `judged`, `rendered_packet`, `options`, `answer_token`, `existing_handle` | `{ "status": "delivered" \| "deferred", "handle": "...", "url": "..." }` |
| `find` | `delivery_id`, `options` | `{ "handle": "..." }` or `{ "handle": null }` |
| `withdraw` | `handle`, `reason`, `options` | `{ "ok": true }` |
| `open_count` | `options` | `{ "open": N }` |
| `poll` *(optional)* | `handles[]`, `options` | `{ "results": { "<handle>": { "state": "open" \| "answered" \| "dismissed", "choice", "text", "by" } } }` |

A failed inbox read is retried on that channel after one minute. This process-local
delay resets on restart. Other channels, callbacks and new submissions continue.
An unreadable inbox never settles a decision.

**Uncertain delivery recovery:** On timeout (`uncertain`), the driver's `find(delivery_id)` is called. If found → `delivered`. If absent → wait 10 minutes and retry once (duplicate preferred over silence). Transient failures retry with backoff up to 5 attempts, then advance the route chain.

**Built-in drivers (generic, zero domain strings):**
- **`t3`**: Resolves handle in order: `preferred_handle` (if on this host) → open thread owning `envelope.subject.url` (PR) or carrying `(<subject.key>)` → new thread with title from `title_template` (default `[DECIDE] {{.Topic}} ({{.Key}})`). Supports per-kind `provider`/`model` overrides, `sends_per_handle_24h` (default 20), and project-supplied `packet_template` (so domain rules like human-only PR commands live in user templates, never in the `t3` driver).
- **`anx_desk`** (alias `anx`) uses [Decision Desk HTTP v2](docs/front-door.md#anx). The delivery ID is the stable key for POST and recovery by GET. The opaque handle stores ask and thread IDs. Poll matches both and reads the full response text and assurance (1 relayed, 2 witnessed, 3 direct). Desk receives structured human-facing fields only. Poll uses `wait=0s` in batches of at most 100. A create 409 rejects the mismatched payload and advances the chain. A withdrawal 409 completes cleanup. A witness 409 rejects the attestation.
- With the channel option `require_options = true`, Desk bounces a nonurgent decision that lacks two structured options or a short recommendation, and flags an urgent one. A `cannot_execute` ask is a task, not a choice, so it is delivered without them, with the full steps in the body. The gate still applies when the judge chose `escalate` and the ask carries two or more options.
- When another channel resolves the escalation, the owner sends the winning decision and its delivery URL or handle reference to Desk via relay. The existing pending withdrawal queue retries failed relays. Without evidence the owner withdraws the ask without claiming a human answer.
- ANX breaker notifications identify the capacity check and queued subjects. For the rolling daily limit they also list local delivery IDs counted toward it. Peer-owned deliveries may also count at the channel home.
- Guard overrides preserve the judge's reasoning and class context. Guard bounces explain the correction. An unblocked auto-answer sent for review stays async unless P0. A `cannot_execute` override keeps its computed urgency, including a P0 text signal. Replay includes guard overrides even when outcomes match. Older receipts without a guard show inferred prerequisite bounces or a generic legacy override.
- **`exec` (`contrib/` presets)**: Outbound webhook (Slack, Telegram, Discord, custom bots) and any custom surface script.

### 5.3 Multi-Machine Peer Protocol (M2 — `httpPeerDriver`, No Replicated Log)

Instead of replicating full event logs across nodes, **a remote channel is simply `httpPeerDriver` calling the peer's local `Driver` over mutual TLS**:

1. **Identity & Auth:** `acdm init` generates an ed25519 keypair + self-signed TLS cert. Peer listeners (`listen_peer`) require mTLS and accept only public keys pinned in `[[node]]` of `config.toml`.
2. **Peer Endpoints:**
   - `GET /v1/health` → `{ node, version, config_hash, channels_homed[], ok }` (polled every 30s; config-hash mismatch raises a skew alert; a peer failing health for `ack_timeout` is marked **deaf** and skipped instantaneously in route chains).
   - `GET /v1/status` → local stock counts, age of oldest open escalation, dead callbacks, breaker state (`acdm status --fleet` fans out to all peers with a 2s timeout).
   - `POST /v1/driver/{channel}/{verb}` → executes the exact 5-verb contract on the home node (enforcing `max_open` and `max_per_24h` authoritatively on the home node, minting and storing the `answer_token` locally on the home node, never sending tokens over the wire to askers). Returns `404 unknown_channel` fast if config skewed.
   - `POST /v1/decide` → home node forwards a human decision back to the owner node.
3. **Sleeping Owner Safety (`pending_answers`):**
   - When a human answers on a remote home (`acdm resolve --token ...`) while the escalation's owner peer is offline/asleep, the home saves the answer in its local `pending_answers` SQLite table, replies to the surface `"recorded; owner <node> offline — will apply on return"`, retries `POST /v1/decide` to the owner with backoff, and raises an alert if the owner stays unreachable for 30 minutes.
   - When the owner wakes, its normal `poll` / startup sync also pulls any pending answers from peers (`GET /v1/pending-answers?owner=<me>`), ensuring zero lost decisions without a replicated log.

---

## 6. Callbacks, Answer Security, CLI & MCP

### 6.1 Callbacks

One terminal callback fires on `chore`, `duplicate`, `auto_answered`, `bounced`, `resolved`, `expired`, or `undeliverable` (plus optional `notify_routed = true` informational callback when routed to a human surface):
- **`wait`**: No outbox; result served to `acdm ask --wait`, `acdm await <id>`, or idempotent resubmit for 14 days.
- **`exec`**: Transactional outbox row written atomically with `closed`. JSON on stdin includes `callback_id` (`<esc>:<phase>`) for receiver idempotency. Exit `0` done, `10` transient (backoff `30s, 2m, 10m, 30m, 2h`), other = permanent. After 5 failures or permanent error → `dead` + alert carrying the full decision text; manageable via `acdm callback retry|drop <id>`.

### 6.2 Answer Token

Because `127.0.0.1` has no user login, the driving node mints a random 256-bit `answer_token` per delivery, stores its hash in `deliveries`, and passes the plaintext token only to the surface driver. `acdm resolve` requires `--token` (or `ACDM_ANSWER_TOKEN`). This stops an eager agent on the same machine from approving its own ask (not a hostile same-UID process reading SQLite — documented plainly in `README.md`).

For an ask with a nonempty `approval_requirement`, token, peer, and poll resolution require a nonblank `By` attribution. Other asks retain their existing attribution behavior. Neither the token nor the attribution authenticates a human identity.

### 6.3 CLI & MCP Surface

| Command / Endpoint | Purpose |
| --- | --- |
| `acdm serve` | Run local node daemon (`127.0.0.1:7465`, optional mTLS peer listener). |
| `acdm ask` | Submit escalation; `--wait[=DURATION]` (or `--wait DURATION`) long-polls (`0` answered, `3` bounced, `4` still pending, `5` node unreachable with reversible-default guidance, `6` shadowed: proceed as if acdm were absent). `acdm await` uses the same codes. `--no-wait` exits `0` on admission with `{"status":"admitted_pending","approved":false,...}`; this is not approval. An ask that is already closed reports its normal result and code. `--template` prints a valid envelope. `acdm submit` is a deprecated alias for `ask --no-wait`. |
| `acdm await <id>` | Long-poll for terminal decision. |
| `acdm resolve <id> --token ...` | Surface records human decision (`--choice`, `--text`, `--by`, optional `--remember`). |
| `acdm withdraw <id> [--reason TEXT]` | Asker cancels open escalation & withdraws all deliveries. |
| `acdm rule add\|list\|expire` | Manage local standing precedents. |
| `acdm eval --file ask.json [--no-judge] [--judge-raw FILE]` | Dry-run single judgment; writes nothing. |
| `acdm replay --corpus DIR --config FILE [--rejudge] [--fail-on-leak] [--concurrency N] [--limit N] [--include-entries]` | **Leak test:** replay historical corpus against candidate policy/model and report risk-asymmetric diff matrix. |
| `acdm report [--date YYYY-MM-DD] [--limit N \| --all]` | Daily audit summary and the newest 20 auto-answers for the selected UTC date; `--all` lists full records. |
| `acdm mine [--days N] [--project NAME] [--db PATH] [--text \| --json]` | Read-only SQLite snapshot of asks and their deliveries by intake time (rolling 30 days by default, 0 for all time), with UTC ISO weeks and node-wide active alerts. Uses the local node's data directory unless given a database path. |
| `acdm status [--fleet]` / `acdm doctor [--all]` | Queue stock, dwell ages, peer health/skew, config validation (R2, executables, templates). `doctor` lists only warnings and failures unless `--all` is given. |
| `acdm mode <project> <off\|shadow\|live>` | Host-local mode override (unreadable/unknown fails safe to `shadow`). |
| `acdm init` | Generate node ed25519 key + self-signed mTLS cert & starter config (inbox channel, shadow mode, commented judge blocks for detected CLIs). |
| `acdm inbox [--hook] [--all]` | List open escalations delivered to local `inbox` channels and prune closed ones. `--hook` prints nothing when empty and never includes answer tokens. |
| `acdm service install\|uninstall\|status [--print]` | Manage a launchd (macOS) or `systemd --user` (Linux) service running `acdm serve`. |
| `acdm mcp config [--client NAME]` | Print MCP wiring for Amp, Claude Code, Codex, Cursor, OpenCode, Gemini CLI or a generic `mcpServers` client. |
| `acdm mcp` | Stdio MCP server exposing `acdm_ask`, `acdm_status`, `acdm_withdraw` (legacy `gatekeeper_*` names are accepted but not listed). No inbox or resolve tool is exposed, so askers never see answer tokens. |
| `acdm mcp serve --origin HTTPS_ORIGIN --token-file FILE [--listen 127.0.0.1:PORT]` | Worker-only stateless Streamable HTTP MCP at `/mcp`, bound to loopback behind a same-host HTTPS proxy. Requires a private bearer-token file; shares the running local daemon, not a second state store. No operator, inbox or resolve route. |

All commands read `node.toml` and `config.toml` from `$ACDM_HOME`, else the working directory when it holds `node.toml`, else `$XDG_CONFIG_HOME/acdm` (default `~/.config/acdm`). Without a node config, asker commands use `127.0.0.1:7465`.

**Output.** Commands print one line of JSON on stdout. `--text` (or `--output text`) prints a readable form; `resolve` and `rule add` use `--text` for the answer or rule, so they take only `--output text`. `--json` is accepted everywhere. `init`, `mcp config`, `service --print` and `inbox --hook` print text by default. Errors leave stdout empty and print one JSON line of at most 300 bytes on stderr: `code`, `message`, `retryable`, `write_sent`, `next`. Results without a decision (exit 1, 3, 4, 6) stay on stdout, with a `note` where useful. `acdm help <command>` and `<command> --help` exit `0`.

**Remote node.** Commands that call the node API accept `--url URL`, else `ACDM_URL`: `http://127.0.0.1:PORT` (the node or a tunnel) or `https://HOST`. The operator API has no login and rejects any `Host` other than `127.0.0.1`, so an HTTPS endpoint must be a private proxy that authenticates callers and rewrites `Host`. `inbox` items are files on the node's host; for `inbox`, `--url` only selects the node asked which items have closed.

**HTTP intake.** `[http_intake]` in `config.toml` (`enabled`, `listen`, one of `token_env` and `token_file`, `max_body_bytes`, default 256 KiB) makes `acdm serve` open a listener for asks from other hosts. Every request needs `Authorization: Bearer TOKEN`; otherwise it gets a JSON `401`. The node refuses to start without a bearer token of at least 32 non-whitespace bytes, and rejects empty, unspecified, or public IP `listen` addresses.

| Route | Result |
| --- | --- |
| `POST /v1/ask` | Stores an envelope through the same intake as the local API. Returns the escalation with `created`: `202` while open, `200` once closed. |
| `GET /v1/ask/{id}[?wait=SECONDS]` | The current escalation, optionally long-polled for up to 25 seconds. |
| `GET /v1/health` | `{ "ok", "version" }` |

Remote asks may name a callback `preset` but not `argv` or `env`, and may not set `preferred_handle` or attach local files. Responses omit callback commands and environments. `acdm ask`, `submit` and `await` use this listener when a URL is configured and the variable named by `--token-env` (default `ACDM_TOKEN`) is set. They send the token over plain HTTP only to private addresses. The section is not part of the fleet config hash, so nodes may differ.

Successful MCP tool results include `action_performed: false`; the tools never execute the requested action. `human_response` is true only for a `resolved` decision with nonblank `By`, `Surface`, and `DeliveryID`. It includes denials and is not itself approval. A repeated `acdm_ask` with an identical canonical envelope returns `duplicate: true` and the existing state or decision. A closed status or auto-answer does not establish human approval.

The built-in `inbox` channel driver writes each delivery to `<data_dir>/inbox/<channel>/<delivery_id>.json` (dir `0700`, file `0600`); `options.dir` overrides the directory and `options.notify` runs a command with the packet on stdin after each new delivery. Alert notifications are stored as notices and do not count toward `max_open`.

The HTTP gateway authenticates one trusted single-owner worker pool, not individual agents or tenants. Pool members can read or withdraw known pool asks, reuse project-scoped idempotency keys and supersede asks; `asker.id` is not authentication. Remote `preferred_handle` is cleared so only configured routes select token-bearing human surfaces. As with stdio, callbacks are stripped. Requests are limited to 288 KiB and eight concurrent calls; every nonempty Origin must match the configured HTTPS origin. The gateway supports JSON POST responses and notification acknowledgments, not SSE sessions. Human and operator capabilities remain host-local or in existing human channels. See [docs/amp.md](docs/amp.md) for setup.

---

## 7. Leak Testing (`acdm replay`) & Verification Suite

### 7.1 First-Class Leak Test (`acdm replay`)
When `corpus_dir` is enabled, `acdm serve` appends each judged item (`{envelope, judge_raw, decision, classes, urgency, missing}`) once to `<corpus_dir>/YYYY-MM-DD.jsonl`.
Running `acdm replay --corpus DIR --config candidate.toml`:
- Replays deterministic policy + guard matrix using stored `judge_raw` (exact, zero LLM cost), or re-runs the candidate judge chain with `--rejudge`.
- Evaluates up to `--concurrency N` entries at a time (default 1) and keeps every output list in file and line order. A positive `--limit N` stops after the first N entries across files. Zero means all. Rejudge progress goes to stderr.
- With `--include-entries`, JSON includes each comparison, subject key, candidate decision, reasoning, cited IDs, judge error and elapsed milliseconds.
- Outputs a 4-quadrant risk matrix:
  - **LEAKS (critical / exit 2 with `--fail-on-leak`):** previously `escalate`/`bounce` → now `auto_answer` or `chore`, or previously `chore` → now `auto_answer`.
  - **NOISE DELTA:** previously `auto_answer` → now `escalate`.
  - **BOUNCE DELTA:** previously `escalate` → now `bounce` (or vice versa).
  - **URGENCY / ROUTE DELTA:** `blocking ↔ async` or target channel changes.

### 7.2 Automated Test Matrix (Single-Process Go Tests, Fake Clock & Drivers)

1. **Policy Pack parity:** Golden fixture suite covering all 43 `swe-ops` cases (money/period parser, internal-ops exemptions, circular recommendations, opaque refs, access command/deny-test, UI renders, `p0` exemptions) + custom non-SWE pack (homelab/finance).
2. **Guard matrix & judge fallback:** Prose-wrapped JSON, multiple JSON objects, invalid JSON, 2-attempt retry → fallback judge #2 → `judge.final` (`auto_answer` / `escalate` / `bounce`), hard classes still escalate on fallback, live items bypass `shadow_per_day`.
3. **Precedents:** Active precedent injected into judge prompt & recorded on receipt; expired precedent excluded; `--remember` atomically stores precedent on resolve.
4. **Intake & lifecycle:** Idempotent resubmit (`200`), body mismatch (`409`), oversized payload (`413`), kill between `closed` and callback send (at-least-once delivery on restart), 5 callback failures → `dead` + alert with answer text, alert failure keeps item open, 3rd bounce → alert chain, expiry at the later of `deadline+24h` (or `7d`) and `min_human_ttl`, `withdraw` & `supersedes` withdraw active handles, answer token enforcement, exclusive lock (`already_running`).
5. **Caps & uncertain delivery:** `max_open = 5` defers 6th non-`p0` + repeats breaker alert every 6h + delivers when slot opens; `p0` bypasses cap; driver timeout → `uncertain` → `find` hit (no dup) vs `find` miss (10m retry).
6. **Multi-machine (`httpPeerDriver`):** Zero peers reachable (R1), chain ending on remote home fails config load (R2), remote mTLS delivery + subject dedupe + remote `max_open`, deaf peer skipped without waiting, owner asleep when human resolves → stored in `pending_answers` → alert at 30m → delivered once when owner returns, dual-surface answer → first wins & second withdrawn, config-hash mismatch reported, `unknown_channel` fails fast.
7. **Leak test (`acdm replay`):** Verified detection of induced policy leak (exit 2) vs clean refactor (exit 0).

### Returning a request

A project may reserve a unique label with `return_option`. Desk adds it to the choices. Exec channels receive it in the judgment. An exact match in the answer text or choice bounces the request with that reason, without an approval or a precedent. The stored judgment pins the label for outstanding deliveries. Omit the setting to disable it.
