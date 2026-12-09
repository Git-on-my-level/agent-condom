# Contributing to agent-condom

Thanks for helping. acdm is small on purpose: a deterministic core, policy in
packs, and a design doc that decides what the code should do.

## Prerequisites

- Go, at the version in `go.mod` (currently Go 1.24 or newer).
- No cgo: builds use `CGO_ENABLED=0`. Supported platforms are macOS and Linux.

## Before you open a PR

```sh
make check      # vet, race-enabled tests, and build
gofmt -l .      # must print nothing
```

CI runs the same checks, plus `sh -n install.sh` and the gofmt check.

For changes to the hostless Amp plugin, use Bun 1.4.4 (matching CI) and edit `contrib/amp/plugin.ts` or
`policy.ts`, then run `bun contrib/amp/build.ts` to regenerate the single-file
distribution and snapshots from the authoritative built-in TOML and judge prompt.
Run `bun contrib/amp/build.ts --check` and `bun test contrib/amp/*.test.js`
(or `make amp-check`). The bundle is reproducible only with the pinned Bun
version, so regenerate it with Bun 1.4.4. The parity suite builds real Go acdm
and evaluates disposable fixtures in a fresh OS temp directory, removed afterwards;
the plugin suite uses isolated UI adapters and opens no human dialogs. Real Amp
smoke checks must remain noninterrupting unless a human explicitly requests a
live approval sample. The Go daemon does not require Bun; Amp supplies the
installed plugin's runtime. No runtime dependency or local daemon is installed.

## Expectations

- **Tests are required** for behaviour changes and bug fixes. A bug fix should
  come with a test that fails without the fix.
- **Keep the core domain-agnostic.** Go code must not hard-code class names,
  vendor names or organisation rules such as "spend over $50". Those belong in
  policy packs (`packs/`) or in configuration. If you find yourself adding a
  special case for one kind of ask, it probably belongs in a pack.
- **`SPEC.md` is the design source of truth.** If your change alters behaviour
  the spec describes, update the spec in the same PR, or explain why the spec
  is wrong. Do not let code and spec drift.
- **Keep PRs focused.** One concern per PR; describe what changed and why, and
  note any user-visible change in `CHANGELOG.md` under `[Unreleased]`.
- **Security-relevant changes** (tokens, peers, judges, exec drivers, file
  permissions) need an explicit note in the PR description. See
  [SECURITY.md](SECURITY.md) for the threat model.
- **Docs follow behaviour.** Update `README.md`, `docs/` and the agent skill in
  `skills/acdm/` when you change CLI flags, exit codes or MCP tools.

## Reporting bugs and asking questions

Open a GitHub issue with the `acdm version` output, the command you ran and the
relevant `acdm doctor` lines. Do not paste answer tokens or private node keys.
Vulnerabilities go through the private process in [SECURITY.md](SECURITY.md).

## License

By contributing, you agree that your contributions are licensed under the
Apache License, Version 2.0 (see [LICENSE](LICENSE)).
