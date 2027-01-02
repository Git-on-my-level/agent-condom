# Read-only tool judge

Copy the executable [tool_judge.py](tool_judge.py) anywhere on the judge host.
It needs Python 3.9+ and a model CLI. No package install or daemon changes are
required. Try a synthetic ask from a directory containing only approved evidence.

```sh
echo '{"question":"Does the local diff match the approved scope?"}' |
  ./tool_judge.py --backend codex --verify-auto-answer
```

This spends test-time compute on checking facts. For example, the judge can
compare the actual diff with a standing ruling before asking a human for scope.
That avoids adding another regex for every way a worker might describe a change.
A bare ask exercises the wrapper without a project policy.

**Isolation matters.** This opt-in recipe departs from the
[tool-free judge guidance](../../SECURITY.md). Prompts cannot enforce permissions.
Use a dedicated, unprivileged environment with a read-only checkout, no secrets
in scope, and no write-capable integrations, hooks or network access beyond what
the model requires. Stage approved PR, issue and ruling snapshots there. Check
what the CLI can read and send to its provider before using real asks.

## Connect to acdm

Replace the candidate config's judge chain with the following, using an absolute
path. Allow more than both per-pass timeouts combined.

```toml
[judge]
final = "escalate"

[[judge.chain]]
argv = ["/opt/acdm/tool_judge.py", "--backend", "codex", "--verify-auto-answer",
        "--timeout", "120", "--verify-timeout", "60"]
timeout = "200s"
attempts = 1
```

The wrapper reads the [default prompt](../../packs/default_judge_prompt.md) on
stdin, replaces its stock no-command introduction with the read-only protocol
and removes top-level `callback` and `preferred_handle` from the ask. For a
custom template, put all policy and precedents before a line containing
`Request envelope: {{json .Envelope}}`. Put only primary output instructions
after it. A primary CLI or parsing failure exits nonzero for acdm's usual
[chain fallback](../../docs/judges.md).

- Codex uses an ephemeral read-only sandbox and skips user config. Claude
  (`--backend claude`) exposes only Read, Glob and Grep. Pin either with `--model`.
- Use `--cmd '/opt/bin/reader --model {model}' --model local` for a trusted
  custom CLI. The wrapper splits the template into argv without a shell and
  pipes the prompt to stdin. Enforce read-only access yourself. Send diagnostics
  to stderr and finish stdout with one JSON object.
- With `--verify-auto-answer`, only an `auto_answer` starts a fresh process.
  It gets the same policy, sanitized ask and proposal, without the first tool
  transcript. It looks for unapproved choices, irreversible harm, unverified
  claims and steps no agent can run, such as commands on an unreachable host. Only a valid `{"escalate":false,"reason":"..."}` keeps the answer.
  An objection, timeout, error or invalid verdict clears the decision and
  appends the reason to an escalation. Bounces and escalations cost one pass.
- The verifier reuses the CLI by default. Override with `--verify-model`,
  `--verify-backend claude` or `--verify-cmd '/opt/bin/critic'`. Leave the
  separate `[judge.verify_auto_answer]` hook unset to avoid another live pass.
  The wrapper runs inside the chain, so rejudging exercises both passes.

## Gate simplifications with replay

Before removing a guard or shortening a prompt, edit a copy of the config.
Use a nonempty, approved corpus. Each rejudged entry can incur two model calls
with the chain above. Start with `--limit 10` to check cost and capacity, then
run the full gate. Keep the output private.

```sh
umask 077
acdm replay --rejudge --concurrency 8 --include-entries --fail-on-leak \
  --corpus "$CORPUS" --config ./candidate.toml --json > replay.json
```

Stop on any nonzero exit. A leak (for example, a prior escalation now
auto-answered) exits 2. On exit 0, check the evaluated count, judge errors,
objections, new escalations, bounces and latency before adopting the change.
