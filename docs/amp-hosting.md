# Optional hosting for full acdm

The default direction is a hostless personal Amp plugin, where feasible.
That does not mean the existing Go daemon runs inside a plugin or a
Cloudflare Worker. This note describes optional hosting for full acdm, not
a prerequisite for trying the personal plugin. It does not authorize a new
Box, an account connection, or a paid deployment.

## The current daemon needs one durable host

Full acdm keeps one authoritative configuration and state store. Its
[runtime](../internal/app/app.go) opens the database, starts listeners, and
runs background workers. The [store](../internal/store/store.go) uses
modernc SQLite, a filesystem lock with `unix.Flock`, and WAL transactions.
The [inbox](../internal/driver/inbox.go),
[corpus](../internal/store/corpus.go), and
[peer identity](../internal/peer/certs.go) also use files.

The [judge](../internal/judge/exec.go),
[command drivers](../internal/driver/exec.go), and
[callbacks](../internal/engine/callbacks.go) execute external programs.
A hosted installation must retain its state across restarts and provide
those programs and their credentials.

For the existing hosted architecture, see
[Prepare the central host](amp.md#prepare-the-central-host).
That guide keeps the operator API and human answer tokens on the host and
publishes only the worker MCP endpoint. Hosting does not add native Amp
approvals or a remote human front door.

## Amp Box is a supported platform path, not a verified deployment

[Amp Boxes](https://ampcode.com/docs/boxes) support hosted applications and
provide `AMP_DEPLOYMENT_DATA_DIRECTORY`, which survives deployments.
A Box adaptation must place acdm's mutable state there, supervise the
daemon and MCP gateway, install the selected external judge, and keep the
operator API private. Backups remain necessary. Deleting the Box deletes
its data.

No Box deployment or personal Remote MCP account connection was performed
or verified in this task. Platform support is not proof that this application
has completed deployment, recovery, or cross-client tests.

## Standalone Workers requires a port

A Worker that forwards requests to a Go host is a gateway, not standalone
Workers hosting. No standalone Workers implementation exists or has been
tested here.

[Workers WebAssembly support](https://developers.cloudflare.com/workers/runtime-apis/webassembly/)
does not provide a Linux runtime. Wasm threading is unavailable, and WASI
support is experimental and incomplete. The
[Workers filesystem](https://developers.cloudflare.com/workers/runtime-apis/nodejs/fs/)
is memory-based, with nonpersistent request-local temporary files.
[Node compatibility](https://developers.cloudflare.com/workers/runtime-apis/nodejs/)
lists `child_process` and `sqlite` as non-functional stub modules.
Compiling Go to Wasm does not replace these dependencies.

A genuine port needs the following changes:

- Replace file-backed SQLite and locking with platform storage. One named
  [SQLite-backed Durable Object](https://developers.cloudflare.com/durable-objects/api/sqlite-storage-api/)
  fits the single-owner model. Its SQL and transaction APIs are not a
  drop-in replacement for Go's `database/sql`.
  [D1](https://developers.cloudflare.com/d1/worker-api/d1-database/) is another
  storage option, but also requires transaction changes and separate scheduling.
- Replace the [engine timer loop](../internal/engine/engine.go) with persisted
  due work and [Durable Object alarms](https://developers.cloudflare.com/durable-objects/api/alarms/).
  Alarms execute at least once and have bounded automatic retries. Preserve
  delivery IDs, receipts, reconciliation, and explicit retry scheduling.
- Replace executable judges and drivers with HTTP or platform adapters.
  Preserve deterministic policy checks and fail-safe escalation. Provider
  credentials, data disclosure, and costs need separate approval.
- Store the inbox and configuration durably, use secret bindings for
  credentials, and provide a separately authenticated operator interface.
  Replace filesystem corpus appends with durable records and replay-compatible
  exports. Replace command callbacks or reject them explicitly.
- Preserve the [worker MCP security boundary](../internal/mcp/http.go), including
  bearer authentication and exclusion of human answer tokens. Test recovery,
  concurrent decisions, duplicate deliveries, and
  [Workers limits](https://developers.cloudflare.com/workers/platform/limits/).

## Containers are a separate paid option

[Cloudflare Containers](https://developers.cloudflare.com/containers/) run
Linux applications on the Workers Paid plan. They could retain the Go daemon
and its executables, but that is container hosting, not execution inside a
Worker isolate.

The [Containers FAQ](https://developers.cloudflare.com/containers/faq/)
states that disk is ephemeral by default and restarts after sleep use a fresh
disk. Immutable snapshots are point-in-time state, not continuous database
durability. FUSE access to object storage does not establish SQLite WAL,
locking, or crash-recovery guarantees. A container's associated Durable Object
does not automatically persist the daemon's files. Disabling idle sleep does
not prevent host failures.

Containers therefore need a proven persistence and recovery design before
they can host full acdm safely. This path is unimplemented and untested here.
No Cloudflare deployment, resource change, or paid operation was performed.
