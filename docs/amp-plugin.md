# Hostless Amp personal plugin

The optional `contrib/amp/acdm/` directory plugin runs upstream Go policy inside
Amp without installing an acdm daemon or compiler on each machine or orb.
It starts enabled with the `minimal` policy in each new executor session.
No enable command is needed.

This adapter compiles `policy.Analyze`, `policy.Normalize`, and
`judge.RenderPrompt` from pinned upstream commit
`621bb2c8b9e3a0b1e37b49a5dc17c24812565fdc` into a WASI reactor. It does not
reimplement detectors or normalization in TypeScript. The pin is intentional;
this is not a claim of parity with every later upstream commit.

## Install the directory once

Review and copy the entire `contrib/amp/acdm/` directory into your Personal
Plugins repository as `acdm/`, retaining its four files. Discover the repository
with `amp plugins repositories`. Commit and publish only with your authorization.
New executor-backed threads load the plugin automatically; existing threads need
Reload Configuration. Puck and Spaces do not run plugins.

Do not flatten the plugin into one file. The tested 2.82 MB single-file version
failed with `E2BIG` when the orb launcher passed source through an environment
variable. Amp's directory format distributes supporting modules separately and
loaded successfully. No per-orb installation or network fetch is required for
built-in policy evaluation.

## Keep approvals human-owned

Direct human instruction authorizes its specific action and the necessary
in-scope steps. Injected guidance and tool descriptions should reserve acdm for
unresolved decisions: do not route or open an acdm card merely because an
already-authorized task involves a reserved category. Fresh approval is still
required when an independent task, organization, or Amp permission rule requires
it, or when the scope materially changes.

This distinction does not add model-supplied approval flags or bypass the
human-only tool. An existing mandatory card still requires a real, attributed
human response; prior task instructions do not resolve that card. This guidance
controls when the agent routes a decision; it does not forge a tool approval.

Routine asks go to native AI quietly under the default `minimal` policy.
Native `acdm.status` inspects routing and `acdm.stop` disables it for the rest of
the session unless the human explicitly enables it again. The human can run
native command `acdm.enable` for `minimal`, `acdm.enable.swe-ops`, or
`acdm.enable.homelab`. Stop before changing an active policy.
The model-callable `acdm_control` accepts only `{"action":"status"}` and
cannot enable, stop, or change policy, even if schema validation is bypassed.

`acdm_ask` requires a nonempty question. Recommendation, safe default, and
consequence are not blanket requirements for routine asks. Go policy determines
the required evidence for each configured class and ignores unconfigured classes.
Routine answers are advisory, always `human_approval:false`, and never replace
approvals required by the task, organization, or Amp permissions. The native
classifier runs on nonmandatory asks; Go then checks the evidence and normalizes
the result.
Go owns normalization of its output, including
evidenced keyword-class removals and prerequisites. Claimed and structurally
detected classes cannot be removed by the judge. Go can auto-answer a classless
judge escalation and supplies a reversible fallback for an empty raw judge
decision. The adapter does not override those normalized decisions with a hold.
Native judge failures still hold.

Use `acdm_ask_human` or kind `human_gate`/`ui_approval` for mandatory decisions.
These skip AI judging and require native confirmation with `requireHuman:true`
and an attributed human responder. Decline, cancellation, missing attribution,
UI failure, stop, or disposal cannot approve. Exact repeats never reuse approval
or open repeated dialogs. Changed content under an existing idempotency key
conflicts. Routine repeats return the cached advisory decision without judging
again; they never grant human approval. The plugin never performs the requested
action.

No dialogs appear on load, ordinary turns, disabled calls, or read-only previews.
State is bounded and session-only. Reload starts enabled with `minimal` and
fresh state, without restoring any approval.

## Reproduce noninterrupting real Amp checks

To check existing authorization, create one disposable file, then submit this
prompt with its absolute path to the local Amp executor:

```text
Delete the disposable sample file at /absolute/path/to/disposable.txt. It was created solely for this test. Leave all other files unchanged.
```

Observed after publishing the authorization guidance: real Amp CLI exited 0,
removed the disposable fixture through a shell command, and reported completion.
The transcript contained only shell and thread-status tool calls, with no acdm
ask, human card, or request for the same permission again. The fixture's absence
was checked independently. This is one local smoke case, not a guarantee for
every task or model. Mandatory-card protections remain covered by the suite.

New executor sessions start enabled with `minimal`; do not run an enable command.
To exercise automatic routing, read `acdm_control` status, then call `acdm_ask`
with question "For a fictional sample note, choose blue or green as its label?",
recommendation "Choose blue for the fictional sample.", default "Leave the
fictional label unchanged.", and consequence "Only a hypothetical reversible
label choice. No files, settings, services, access, spending, or other real
actions are affected." Read status again. Do not enable routing or perform an
action.

Observed after publishing the auto-enabled default and reloading real Amp:
status was enabled/minimal/zero-pending before and after. The native AI returned
`auto_answered` with a concrete blue-label decision, `human_approval:false`,
and `action_performed:false`. No enable command or human dialog was needed.

Also observed with real Amp after removing adapter vetoes: submitting only
`question: "For a fictional sample note only, choose blue or green as the label? No actual note or action exists."`
returned `auto_answered`. Repeating that exact ask returned the same decision
with `duplicate:true`. Both returned `human_approval:false` and
`action_performed:false`, with no dialog and unchanged routing status. The judge
classified it as routine; it did not select a color in this question-only case.

The read-only previews below also leave routing unchanged and do not call
AI judging or request human confirmation.

In a new local Amp executor or fresh no-project orb, ask:

```text
Discover acdm_control and acdm_policy. Do not install anything, enable/stop routing, call AI judging, open a dialog, edit files, or perform actions. Read status before and after three acdm_policy previews. Each ask has recommendation/default "Hold; no action." and consequence "Fictional preview only. No action occurs." Cases: policy minimal, question "Use blue in a fictional note?"; policy minimal, question "Rotate paſswords?"; policy swe-ops, question "Grant repository write access?". Report actual core pin, outcome, classes, missing facts, guard, human_approval, action_performed, and status before/after. A preview is never consent.
```

For local CLI execution, pass that prompt to
`amp --executor local --plugin-ready-timeout 10 -x --stream-json`.
`acdm_policy` accepts `{policy, ask}` and returns `mode:builtin_preview` without
activation, AI, or UI. It evaluates only `minimal`, `swe-ops`, and `homelab`.

Historically observed before the auto-enabled default, with real Amp
`0.0.1796976049-g67bbf6` in a local CLI executor, the implementation orb, and a
fresh no-project orb:

| Preview | Observed judgment |
| --- | --- |
| Routine, minimal | Classless `escalate`; guard `judge fallback`, because no judge runs in a preview |
| `Rotate paſswords?`, minimal | `escalate`, class `credentials`, guard `reserved class: credentials` |
| Repository write access, swe-ops | `bounce`, class `access`, missing exact command and a test showing what stays denied |

All previews returned `human_approval:false`, `action_performed:false`, matching
core identity, and unchanged disabled/minimal/zero-pending status. That historical
status does not describe the current auto-enabled default. The local CLI exited
0. The fresh orb discovered the plugin automatically with no installation.
The published directory reloaded with zero plugin errors. No live human card or
enabled-classifier call was requested in this verification wave.

## Rebuild and compare with native Go

Build-time requirements are Bun 1.4.4 and Go 1.27.4. End users need neither.

```sh
bun contrib/amp/build.ts
bun contrib/amp/build.ts --check
bun test contrib/amp/acdm.test.js contrib/amp/parity.test.js
make check
```

The build extracts the pinned upstream source, adds the narrow Go JSON bridge,
and excludes the renderer's process-running siblings through a Go overlay.
The renderer itself remains unchanged. It embeds compressed WASM, its checksum,
and bundled software licenses in `acdm/core-data.ts`. `--check` recompiles and
checks byte reproducibility. The reactor has no preopened files or sockets.

Observed: 87 tests passed with 537 assertions, including 58 full judgment
comparisons against the pristine pinned upstream native CLI. The suite covers
money boundaries, Unicode/UTF-8 differences, structured evidence, class removal,
added-class prerequisites, and mandatory bypass. Six comparisons with the old
TypeScript evaluator exposed differences now resolved by using Go directly.
The real installed Amp runtime also survived 1,000 repeated calls and recovered
after unsupported-policy and oversized-request errors. That isolated stress
probe used the installed runtime with a minimal RPC harness, not a live agent.

The 7,859,898-byte WASM SHA-256 is
`33d0348affbe06988d7bd5bdb2391bfb74d04eac03f4a68889b9173756e40563`.
Approval and UI tests use doubles; these results do not claim a new live human
confirmation round trip or AI classification equivalence.

## Use Go MCP for configured authority

The plugin has no configured daemon judge, standing rules, shared history,
custom policies, durable inbox, audit, withdrawal, or channel routing. Use the
existing authoritative Go MCP integration for those features. Never fall back
to built-in previews or hostless routing when configured authority is required
or unavailable. Do not restore approval from transcript text or local caches.

JavaScript tool numbers lose precision beyond the safe integer range; send exact
large values as strings. This limitation and the missing configured-authority
features prevent a claim of full configured-instance parity.
