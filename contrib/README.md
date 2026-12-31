# Channel and callback presets

See the [read-only tool judge](tool-judge/README.md) for a standalone judge with optional adversarial verification of auto-answers.

## Built-in inbox channel

The built-in `inbox` driver is the default human surface. It writes one file per
open escalation to `<dir>/<handle>.json` (directory 0700, file 0600), and the
front-door agent lists and answers them with `acdm inbox` and `acdm resolve`.
No preset is needed. Set `dir` in `[channel.inbox.options]` to change the
location.

Set `notify` in `[channel.inbox.options]` to an argv list to run a command after
each new delivery. The rendered packet is sent on stdin. It is best effort: a
failure is logged and the delivery still succeeds, and the command gets 10
seconds. Use it to page a human, and still expect the front door to check
`acdm inbox`.

For the front-door procedure, item fields and resolve failures, see
[docs/front-door.md](../docs/front-door.md).

## Five channel verbs

An `exec` channel runs its configured argument vector with one verb appended.
Send one JSON object on stdin and write one JSON object to stdout. Exit 0 for
success, 10 for a transient failure, or 11 for a permanent failure. A timeout
kills the command's process group and leaves delivery uncertain. Keep logs on
stderr and protect request contents, which can include an answer token.

| Verb | Request fields | Successful reply |
| --- | --- | --- |
| `deliver` | `delivery_id`, `escalation_id`, `envelope`, `judged`, `rendered_packet`, `options`, `answer_token`, `existing_handle` | `{"status":"delivered","handle":"...","url":"..."}` or `{"status":"deferred"}` |
| `find` | `delivery_id`, `options` | `{"handle":"..."}` or `{"handle":null}` |
| `withdraw` | `handle`, `reason`, `options` | `{"ok":true}` |
| `open_count` | `options` | `{"open":3}` |
| `poll` | `handles`, `options` | `{"results":{"handle":{"state":"answered","choice":"Approve","text":"Looks good","by":"reviewer"}}}` |

Use `delivery_id` as an idempotency key before creating a handle. On timeout,
the router calls `find` with that same ID. For an existing handle, add the
packet to the existing surface when the surface supports it. Use an opaque
handle stable across restarts. Polling is optional. Return
`{"results":{}}` when unsupported. The valid states are `open`, `answered`,
and `dismissed`.

## Outbound webhook channel

The shell presets require `curl` and `jq`. Configure the webhook URL in the
daemon's `ACDM_WEBHOOK_URL` environment variable or in `options.url`. Pass
`options.format` as `slack`, `telegram`, `discord`, or `json` (default). For
Telegram, supply `options.chat_id` and point the URL at the bot's
`sendMessage` endpoint.

```toml
[channel.webhook]
driver = "exec"
home = "*"
argv = ["./contrib/drivers/webhook-channel.sh"]
ack_timeout = "15s"

[channel.webhook.options]
format = "slack"
```

The webhook is push-only. It reports zero open items and has no lookup or
polling. Use `max_per_24h` to limit sends. Use a receiver that honors the
`Idempotency-Key` header if the endpoint must suppress retries. Withdrawal
posts a follow-up notice. Use a stateful adapter to attach to existing
conversations or enforce a live open count. Endpoint-specific message limits
apply.

## Callbacks

Callbacks receive the callback JSON on stdin, with no appended verb.
`webhook-callback.sh` POSTs that payload unchanged to `ACDM_CALLBACK_URL`.
`generic-comment-callback.sh` formats the escalation and answer as a comment
and POSTs it to `ACDM_COMMENT_URL`. Either script also accepts the endpoint
as its first argument when its environment variable is unset. Adapt the
comment JSON and authentication to the receiving API or use a trusted relay.
Receivers can deduplicate using the `Idempotency-Key` header, which is set
to `callback_id`.

To let an envelope select a preset by name, register it in `config.toml`.

```toml
[callback.webhook]
argv = ["./contrib/callbacks/webhook-callback.sh"]
```

The envelope then uses `"callback": {"type": "exec", "preset": "webhook"}`.

## Standing precedent bridges

Projects can plug an external standing-decisions ledger into `precedents_cmd`
(read, query-aware on `{project, classes, question, envelope}`) and
`on_precedent_cmd` (async write-back on explicit `rule add` / `resolve --remember`):

- **[`precedents/shared-context/`](precedents/shared-context/README.md):** SQL
  schema (`rulings`, `ruling_events`, `partial_supersessions`, `proposals`,
  `v_binding_rulings`), `ctx changes`-synced reader, write-back hook, and
  `_commits` immutability/supersession audit for multi-host and cloud fleets.
- **[`precedents/rulings/`](precedents/rulings/README.md):** thin reader and
  writer bridge for a local-first [gbasin/rulings](https://github.com/gbasin/rulings)
  Git ledger.

## Built-in options

T3 uses the local CLI. Set `project` to a T3 project ID or path and optionally
`base_dir` to select the local runtime. Preferred thread IDs and links are
resolved within that project. Configure `title_template`, `title_prefix`,
`sends_per_handle_24h`, `provider`, and `model` in channel options. The
per-kind table can override the provider and model used for new threads.

```toml
[channel.decisions.options.kind.review]
provider = "provider-instance"
model = "model-slug"
```

Set `packet_template` on the project or override it in channel options.
Copy [the UI review example](templates/swe-ui-review.md) into that setting as
a TOML multiline string. Templates can use `.Envelope`, `.Judged`, `.Topic`,
`.Key`, `.SubjectURL`, `.Recommendation`, and `.ResolveCommand`. The driver
includes a resolution command when an answer token is available.

Set [Desk options](../docs/front-door.md#anx) `base_url`, `workspace` and `token_env`. ANX uses
structured fields and ignores `packet_template` (and never includes answer
tokens or resolve commands). Evidence may include `situation`, `details`,
`impact`, `recommendation_why`, `alternatives` (a list of button labels), and
`review_links` (a list of objects with `label` and `url`). The envelope subject
URL is included as a review link when specified.
