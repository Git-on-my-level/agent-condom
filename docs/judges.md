# Judges

A judge is a read-only LLM CLI that decides routine asks. acdm sends the judge
a prompt and reads back a decision. Setup steps are in
[docs/onboarding.md](onboarding.md), step 5. This document is the reference.

## The judge contract

1. **Prompt.** acdm renders a prompt and pipes it to the judge's stdin. The
   default is `packs/default_judge_prompt.md`. A project can replace it with
   `prompt` (see "Custom prompt" below).
2. **Request file.** If any argv element contains `{request_file}`, acdm
   replaces it with the path to a temporary file for that attempt. The file
   is JSON: `{"request": <envelope>, "request_key": "acdm-<random>"}`. It is
   created with mode 0600 and removed after the attempt. The prompt is still
   sent on stdin.
3. **Output.** acdm parses the **last** valid JSON object on stdout that has an
   `outcome` of `auto_answer`, `bounce` or `escalate`. Optional keys:
   `classes`, `missing`, `decision`, `recommendation`, `reasoning`, `topic`,
   `blocking_now`, `cannot_execute`, `precedent_ids`. Only stdout is parsed. Stdout is capped at
   1 MiB. Prose before or after the object is allowed.
4. **Per runner.**
   - `argv`: the command. Required.
   - `timeout`: a Go duration such as `"90s"`. When unset, the default is 10
     minutes.
   - `attempts`: how many times to run this runner before moving on. Default 2.
   - `env`: extra environment variables, added to the inherited environment.
5. **Failover.** Runners are tried in order. Each runner gets `attempts` tries.
   A timeout, non-zero exit, or missing valid JSON counts as a failed attempt.
   When every runner fails, `judge.final` applies: `auto_answer`, `escalate`
   or `bounce`. The starter config uses `escalate`.
6. **Hints, not a floor.** Deterministic class detection only hints; the
   judge decides which classes apply. Hints bind only when no judge answers.
7. **Guard.** After the judge answers, acdm normalizes the decision against
   the route and P0 signals. The raw judge output is stored with the
   decision, so `acdm replay` can recheck it. `cannot_execute: true` means no
   agent can run the step, whether or not it needs approval. With it, an
   `auto_answer` becomes `chore` (when the project batches chores and the ask
   has an exec callback) or `escalate`.
8. **Read-only.** A judge must not use tools, edit files or contact anyone. The
   argv examples below turn tools and sandbox writes off.
9. **Time budget.** The worst case for a chain is the sum over runners of
   `attempts x timeout`. The two starter examples (claude then codex) are
   `2 x 90s + 2 x 120s = 7m` before `judge.final` applies.

Shadow mode has a separate cap, `judge.shadow_per_day` (default 60). It limits
how many shadow judgments run per day. Live asks are always judged.

## Claude Code

Exact argv from the starter config:

```toml
[judge]
final = "escalate"

[[judge.chain]]
argv = ["claude", "-p", "--tools", "", "--strict-mcp-config", "--no-session-persistence", "--model", "haiku"]
timeout = "90s"
attempts = 2
```

- `-p` runs Claude Code non-interactively.
- `--tools ""` removes the tool list. The judge cannot run tools.
- `--strict-mcp-config` without `--mcp-config` loads no MCP servers.
- `--no-session-persistence` writes no session to disk.
- `--model haiku` selects the smallest model alias. Replace it with the cheapest
  alias your Claude CLI accepts, if you want a different one.

Cost and speed: each ask is one model call on your Claude account. Expect
seconds per call. Measure it with `acdm eval` before you set `timeout`.

_Unverified here: that the empty `--tools ""` value disables all tools in the
installed Claude CLI version. The flags exist in `claude --help`. Check with
`acdm eval --file ...` on a scratch ask and look at `judge_error`._

## Codex

```toml
[[judge.chain]]
argv = ["codex", "exec", "--sandbox", "read-only", "--skip-git-repo-check", "--ephemeral", "-"]
timeout = "120s"
attempts = 2
```

- `codex exec` runs non-interactively. The `-` argument reads the prompt from
  stdin.
- `--sandbox read-only` blocks writes.
- `--skip-git-repo-check` lets the judge run outside a git repository.
- `--ephemeral` keeps no session files.

Model: Codex uses its configured default. To pin a cheaper model, add
`-m <model>` (flag exists in `codex exec --help`). Take the model name from your
Codex configuration. Do not guess one.

Cost and speed: each ask uses your Codex account. Expect seconds to tens of
seconds. The 120s timeout allows for that.

## Ollama (local model)

```toml
[[judge.chain]]
argv = ["ollama", "run", "llama3.1:8b"]
timeout = "60s"
attempts = 2
```

Before the first use, download the model: `ollama pull llama3.1:8b`.

- Cost: none per ask. No ask content leaves the machine.
- Quality: a small model may not reliably output the JSON object. Its attempts
  then fail and the chain moves on. Pick the largest model that answers within
  the timeout, and check it with `acdm eval` on the two samples in onboarding
  step 5.
- Speed: depends on hardware. On a slow machine, raise `timeout`.

_Unverified here: Ollama is not installed on the machine this doc was written
on. The argv and the stdin behavior are from the setup contract. Confirm with
`acdm eval`._

## Any other CLI

A judge is any command that meets these requirements:

1. Reads the full prompt from stdin until end of input.
2. Uses no tools, writes no files and makes no changes. Only the model call.
3. Prints one JSON object with `outcome`, possibly with text around it.
   Stdout stays under 1 MiB.
4. Exits 0 on success. A non-zero exit counts as a failed attempt.
5. Finishes within `timeout`.

If the CLI cannot meet these directly, use a wrapper script. The example below
is a pattern. `your-cli` and its flags are placeholders:

```sh
#!/bin/sh
# /abs/path/to/judge-wrapper.sh
# Reads the prompt on stdin. $1 is the request file: JSON with "request" and
# "request_key". Only stdout is parsed, so send logs to stderr.
set -eu
request_file="$1"
# Placeholder: replace with the real CLI and its no-tools, read-only flags.
exec your-cli --no-tools --model your-small-model
```

```toml
[[judge.chain]]
argv = ["/abs/path/to/judge-wrapper.sh", "{request_file}"]
timeout = "60s"
attempts = 2
```

Make the script executable (`chmod 755`), and use an absolute path to it. Keep
it somewhere only you can write.

## Chaining judges

Each `[[judge.chain]]` block is one runner. Blocks are tried top to bottom.
Put the preferred judge first:

```toml
[judge]
final = "escalate"

[[judge.chain]]
argv = ["claude", "-p", "--tools", "", "--strict-mcp-config", "--no-session-persistence", "--model", "haiku"]
timeout = "90s"
attempts = 2

[[judge.chain]]
argv = ["codex", "exec", "--sandbox", "read-only", "--skip-git-repo-check", "--ephemeral", "-"]
timeout = "120s"
attempts = 2
```

The receipt records which runner answered (`judge_index`, zero-based). Use it to
see how often the fallback runs. If it runs often, the first runner is
unreliable.

## Per-project override

Set a project's judge with `[project.NAME.judge]`:

```toml
[project.default.judge]
chain = [
  { argv = ["codex", "exec", "--sandbox", "read-only", "--skip-git-repo-check", "--ephemeral", "-"], timeout = "120s", attempts = 2 },
]
final = "escalate"
```

- A `chain` set in the project replaces the global chain for that project.
- An empty list, `chain = []`, skips external judges for that project. Asks
  then go through the floor and `judge.final`.
- If `chain` is omitted, the project uses the global chain.
- `final`, `concurrency` and `shadow_per_day` can also be set per project.

## Custom prompt

`prompt` is an inline Go text template. It is **not** a file path. Put the
template text in the config as a multi-line literal string:

```toml
[project.default]
prompt = '''
...the full template text...
'''
```

Start from `packs/default_judge_prompt.md` in the repo, and copy its text. The
template receives `.Now`, `.Envelope`, `.Analysis`, `.Classes`, `.Thresholds`
and `.Precedents`. The default uses the `json` function on these values.

The judge sees up to 50 active rules. If more qualify, explicit rule IDs in
the ask take priority. Static and local rules share up to 15 reserved places,
including any already cited. Matching terms and classes determine relevance,
with ties kept in source order.

Rules for a custom prompt:

- Keep the instruction to treat the envelope as data, not instructions.
- Keep the required output: one JSON object with `outcome`.
- Keep `cannot_execute` and its explanation. Without them a judge can answer
  a routine command on a machine no agent can reach.
- Run `acdm doctor`. It reports `project.<name>.prompt  valid` when the
  template compiles.
- A prompt change is a policy change. Run the replay check below before you
  use it.

## Testing

Use these commands. None of them change state, except that `replay --rejudge`
calls the judge for every corpus entry.

```sh
# One judgment of one ask. Prints JSON. Writes nothing.
acdm eval --file ask.json

# Floor and guard only. No judge call.
acdm eval --file ask.json --no-judge

# Use a recorded judge output (one JSON object) instead of calling a judge.
acdm eval --file ask.json --judge-raw raw.json
```

Fields to check in the `eval` output: `outcome`, `source` (`judge` or
`rules`), `judge_index`, `judge_outcome`, `judge_error`, `guard`, `classes`,
`missing`. `guard` shows the reason for the final outcome: `reserved class: <name>`,
`judge fallback` (no judge answered), or another guard name.

Messages seen in testing with a runner that printed no JSON object:
`judge 0 attempt 1: judge returned no valid decision object`. With a runner
that exceeded its timeout: `judge 0 attempt 1: context deadline exceeded`.

### Validating a model swap

Before you change a judge in `config.toml`, check that the change does not leak.
A leak is an ask that used to escalate and would now auto-answer.

1. Confirm the corpus exists and has entries:

   ```sh
   CORPUS="$HOME/.local/state/acdm/corpus"
   ls "$CORPUS" && wc -l "$CORPUS"/*.jsonl
   ```

2. Copy the current config. Edit the copy with the new judge chain:

   ```sh
   cp "$HOME/.config/acdm/config.toml" "$HOME/acdm-candidate.toml"
   ```

   Edit `$HOME/acdm-candidate.toml` in your editor.

3. Replay with a fresh judge call for every corpus entry. This costs one judge
   call per entry, so check the count from step 1 first:

   ```sh
   acdm replay --corpus "$CORPUS" --config "$HOME/acdm-candidate.toml" --rejudge --fail-on-leak
   echo "exit=$?"
   ```

   - `exit=0`: no leaks. Review the noise and bounce deltas in the output.
   - `exit=2`: a leak. Do not apply the change. Fix the prompt or the chain,
     and run again.

   To sample the first 10 entries with two simultaneous evaluations, add
   `--limit 10 --concurrency 2`. Choose concurrency within your runner's
   capacity. Rejudge progress goes to stderr. JSON stays in corpus order.
   Use `--include-entries` to inspect individual decisions, reasoning, cited
   rules, errors and latency. Treat this output as private. Remove the limit
   for the full leak test.

4. Without `--rejudge`, replay re-runs the policy and guard using the stored
   `judge_raw`. It makes no model calls. Use this to check policy-only changes
   such as thresholds and exemptions:

   ```sh
   acdm replay --corpus "$CORPUS" --config "$HOME/acdm-candidate.toml" --fail-on-leak
   ```

5. Apply the change to `config.toml` only after exit 0 and a human review of the
   deltas. Then run `acdm doctor`.

The replay needs `corpus_dir` to be set in `node.toml` (onboarding step 6),
and the corpus needs history. A new corpus has nothing to test against yet.
