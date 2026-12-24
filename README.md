# agentecosystem

What a language or package ecosystem needs for an agent working in an
isolated place: Go, npm, pnpm, cargo, uv, and a project's own.

Status: nothing released. The language server client is built; the rest
is planned.

## Built

- `lsp`: runs language servers in a place (a local directory, a
  container or a remote one) as state machines, one for each
  (ecosystem, directory) pair, and answers definition, references,
  hover, symbols, rename (the edit list; nothing is applied) and
  diagnostics. Only a query or an explicit start starts a server, and
  only when the caller's policy allows it; a server that dies stays
  failed until it is started again; nothing is pushed. At most
  `MaxRunning` servers run at once (default 4): a start past it stops the
  idle server whose last query is oldest and says so in the result. Before a query the
  server is told of the files that differ from the last commit (staged
  ones included), the untracked ones, and what a checkout or branch
  switch changed; files git ignores stay unseen. A
  diagnostics answer says which files the server has not answered for.
  `lsp.Shipped()` has the default pairs for Go, Rust, TypeScript and
  Python; only gopls and rust-analyzer have been run. See
  [Rust](#rust) for what rust-analyzer needs offline.
- `lsp.Discover`: finds the pairs a place has from its marker files
  (`go.mod`, `Cargo.toml`, `tsconfig.json`/`package.json`,
  `pyproject.toml`/`setup.py`/`requirements.txt`), bounded, and says what
  it cut.
- `checks`: the checks an ecosystem gets with no configuration. `Shipped`
  has, for Go, a `test` check (build the tests at the pin, run
  `go test -json`, lay the person's `*_test.go` and `testdata` back) and
  a `vet` check; for Rust, a `test` check ([below](#rust)); and the usual
  test commands for TypeScript and Python (unrun here). `Discover` finds a tree's projects by marker
  files and names one check each (`go-test`, `go-test-tools`), moving its
  paths under the project's directory.
  For Go, `Discover` also lists the tests the person's files declare
  (`Default.Expect`) so `Judge` can tell a run that skipped them (a
  `TestMain` that never calls `m.Run`, an `os.Exit` in an `init`) from a
  pass, and a test reported skipped whose own body has no `Skip` call (a
  helper or the source skipped it: `Judge`'s third list, a visible false
  finding for a test that skips through a helper), and removes a `go.work` or `vendor/` the tree did not have.
- `reader`: bounded readers for what a check prints (`exit`,
  `go-test-json`, `cargo-test`, `tap`, `junit`), giving counts and the
  failing tests.
  The text is the project's own: untrusted.
- `project`: a project's own `workspace.md` as plain data (`File`,
  `Check`), with `Validate`, `Check.Plan`, the naming of the checks of a
  file below the root, `Merge` with the checks an ecosystem ships and the
  person's configuration, `Find` and `BodyBlock`. Standard library and
  agentworkspace only.
- `workspacemd` (a nested module, `.../agentecosystem/workspacemd`, on a
  YAML library): `Read` turns the file's bytes into a `project.File` by a
  closed list of keys. See [docs/workspace-md.md](docs/workspace-md.md).
- `lsp/internal/jsonrpc` (internal): the JSON-RPC connection with LSP framing it stands on.

The package offers a Go API; the tools over it are written in
workspace-mcp.

## Rust

The `rust-test` check runs `cargo test` over the whole workspace, with the
`tests` directories laid back from the start, and names each failing test
by its binary (`my-crate`, `my-crate::it`, `my-crate (doc-tests)`). A test
binary that ends early, a runner or toolchain file that was not there at the
start, and a test of the person's in `tests/` that did not run do not pass.

- Unit tests inside source files are run, but not protected: they sit in
  the files the run takes as they are now. A project that has no others gets
  a pass that is not definitive.
- A build script (`build.rs`) or a procedural macro runs before the tests
  are compiled and can rewrite them. A new or changed `build.rs` is listed as
  a manifest, to be shown; it is not prevented.
- A crate in a directory below the outermost `Cargo.toml` that is not a
  member of its workspace is not run.
- Every run compiles from nothing where the place keeps no build cache.

rust-analyzer needs the crates the standard library itself depends on.
Offline without them it resolves little of the standard library, misses type
errors that involve it, and says so in the answer's message. Fetch them once,
with network, for the toolchain the project uses and into the `CARGO_HOME`
whose registry the place sees:

```sh
RUSTC_BOOTSTRAP=1 cargo fetch --locked --manifest-path \
  "$(rustc --print sysroot)/lib/rustlib/src/rust/library/Cargo.toml"
```

It is about 12 MB to download (tried with Rust 1.95) and is needed again
after a change of toolchain. rust-analyzer builds build scripts and
procedural macros, which writes a `target` directory into the project.

## Planned

- The ecosystem implementations and shipped configuration now in
  `agentworkspace/ecosystem`, and their conformance table.
- Checks: a named command with protected globs and a result reader
  (go-test-json, junit, tap, exit).
- The diagnostics event.
- Serving the project's `workspace.md` through workspace-mcp, and its
  language servers in force.

The `Ecosystem` contract and the `fetch` package stay in
[agentworkspace](../agentworkspace); this module imports it, never the
reverse. Each part is to be served by workspace-mcp to a plain MCP
client.

The design is `docs/proposals/environments.md` in agentworkspace.

## Development

```sh
make check
```

Go 1.26 or later. The module imports the standard library and
agentworkspace alone.

## Licence

MIT. See `LICENSE`.
