# agentecosystem

What a language or package ecosystem needs for an agent working in an
isolated place: Go, npm, pnpm, cargo, uv, and a project's own.

Status: before v1.0.0. What is built is below, what is planned after it.

## Built

- The language ecosystems (the root package): `Config`, `ParseConfig` and
  `FromConfig` make an `ecosystem.Ecosystem` (the contract of
  `agentworkspace/ecosystem`) from JSON; `Shipped` and `Defaults` give the
  entries for Go, npm, pnpm, cargo and uv; `Detect` says which are in force
  where in a project. See [Ecosystems](#ecosystems).
- `ecosystemtest`: the conformance table every `ecosystem.Ecosystem` holds
  to, with a fake place and a fake fetch.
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
  diagnostics answer says which files the server has not answered for, and
  is settled only once gopls has said that it looked at what changed, and not
  while it cannot load the workspace.
  `lsp.Shipped()` has the default pairs for Go, Rust, TypeScript and
  Python. pyright reads the environment at `.venv` in the project's
  directory (`uv sync` makes it); without one, installed packages do not
  resolve and an answer says so. See [Rust](#rust) and
  [Node](#node) for what their servers need.
- `lsp.Discover`: finds the pairs a place has from its marker files
  (`go.mod`, `Cargo.toml`, `tsconfig.json`/`package.json`,
  `pyproject.toml`/`setup.py`/`requirements.txt`), bounded, and says what
  it cut.
- `lsp.Locate`: finds the pair of one file when it is asked about, in the
  file's repository (the nearest `.git`), however deep. It follows no link,
  and a directory discovery skips anywhere on the path gives none. A Go
  module that the `go.work` at the workspace's root lists is in the root's
  pair, as with `Discover`; else one that the repository's lists is in the
  repository's. It takes any `.git` and reads no ignore rules; the caller
  asks git. `Manager.Add` adds the pair to a running manager and starts
  nothing. At most 16 added pairs are kept.
- `checks`: the checks an ecosystem gets with no configuration. `Shipped`
  has, for Go, a `test` check (build the tests at the pin, run
  `go test -json`, lay the person's `*_test.go` and `testdata` back) and
  a `vet` check; for Rust, Node and Python, a `test` check ([Rust](#rust),
  [Node](#node), [Python](#python)).
  `Discover` finds a tree's projects by marker files and names one check each (`go-test`, `go-test-tools`), moving its
  paths under the project's directory.
  For Go, `Discover` also lists the tests the person's files declare
  (`Default.Expect`) so `Judge` can tell a run that skipped them (a
  `TestMain` that never calls `m.Run`, an `os.Exit` in an `init`) from a
  pass, and a test reported skipped whose own body has no `Skip` call (a
  helper or the source skipped it: `Judge`'s third list, a visible false
  finding for a test that skips through a helper), and removes a `go.work` or `vendor/` the tree did not have.
  `Locate` gives the checks of the one project that holds a directory, at any
  depth, in its repository, as `Discover` would. A check's name depends on the
  directory alone, and a Node project gets none.
- `reader`: bounded readers for what a check prints (`exit`,
  `go-test-json`, `cargo-test`, `js-test`, `tap`, `junit`, `pytest`), giving
  counts and the failing tests.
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

## Ecosystems

```go
eco, err := agentecosystem.Defaults() // cargo, go, npm, pnpm, uv
root, err := os.OpenRoot(dir)
found, report, err := agentecosystem.Detect(ctx, root, eco)
for _, f := range found {
	fmt.Println(f.Ecosystem.Name(), f.Dir, f.File) // go . go.mod
}
```

A program that used `ecosystem.Shipped`, `FromConfig`, `ParseConfig`,
`Config` or `Defaults` of `agentworkspace/ecosystem` calls the same names in
this module, and takes the contract types from there as before. agentworkspace
has no copy of them since v0.0.32, and names no language: an entry says what it
needs. `dirs` are the directories its tools fill: a fetch's walk never enters
the names in `never`, and enters those in `only_tracked` only where git tracks a
file under them. A cache whose `dir` is a command has `dir_env`, the variables
set for it, and `dir_pass`, those it takes from the host beside HOME, PATH, the
XDG cache and data homes and the cache's own `env`. The shipped entries
are in `ecosystems.json`.

`Detect` is not the old one:

- It looks through the whole tree, not at the root alone, within the walk
  `checks.Discover` and `lsp.Discover` use (at most 12 directories down and the 5000
  least deep, no links followed, `node_modules`, `vendor`, `target` and the like skipped),
  and `Report` says when a bound cut it.
- Each `Found` says at which directory, and by which marker file. Of a nest
  only the top-most directory is named, for every ecosystem. npm is not named
  where pnpm has the directory or one above it (`Config.Unless`), but in a
  directory with an npm lockfile of its own (`Config.Own`).
- The caller gives the ecosystems, its own included.
- It takes a context and returns an error instead of panicking.

A Go fetch downloads for the modules below its directory too, 64 at most. An npm
one takes one lockfile: a package below with a lockfile of its own is fetched by
its own directory. A uv fetch refuses a `.python-version` that holds a path.
proxy.golang.org redirects to `storage.googleapis.com` for some
large module zips, which the shipped entry does not allow a fetch to reach: a
project that needs one, and has it in no cache, is not fetched.

The table runs on real containers with `go test -tags docker
./ecosystemtest/ -run DockerEcosystem -timeout 60m`;
`AGENTECOSYSTEM_IMAGE` names an image with go, node and npm, cargo and uv
(it skips when unset), and `AGENTECOSYSTEM_RUNTIME` the runtime.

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

## Node

The `typescript-test` check, for JavaScript too, runs vitest (2 and later),
jest (29 and later) or `node --test` for an npm or pnpm project. It reads the
`test` script as it was at the start and calls the runner itself, so a
script changed to `true` changes nothing, and it goes by the runner's
report, so a run that ends early does not pass. In a workspace each member's
tests are run. [docs/node-checks.md](docs/node-checks.md) has the rules.

- The caller has to know `Default.Setup`, `Default.Unproven` and
  `reader.Options.Root`. `Setup` installs from the lockfile, offline, and is
  for a place made for the run: in the person's own directory `npm ci` would
  delete `node_modules`.
- What the lockfile names has to be in the npm or pnpm cache the place sees.
- Workspace members that others import from an unbuilt `dist` are built first,
  with their own `build` script. Install scripts do not run.
- The source under test runs in the runner's process and can change what it
  reports. The check holds against tests that were weakened, skipped or left
  out, not against source written to fool the runner.
- With no lockfile `Setup` is `npm install`, offline, and `Default.Unproven`
  says that the versions are whichever the cache holds. A project on yarn or
  bun gets no check, unless it runs `node --test` and has no dependencies.

The language server is `typescript-language-server`. It needs Node.js, a
TypeScript with a `tsserver` (the project's own, or one beside the server;
TypeScript 7 has none) and the project's dependencies installed; an answer
that may be short says so. At most 30 TypeScript projects are searched.

## Python

The `python-test` check runs `python -m pytest` in the project's own uv
environment (`.venv`), with the `tests` directories, the test files, every
`conftest.py` and pytest's own files (`pytest.toml`, `pytest.ini` and their
dotted names) laid back from the start, and goes by the JUnit report pytest
writes to its output. A run that ends early has no report, or a test in it with
no name, and does not pass. It needs pytest 5.1 or later.

- It is for a uv project whose `uv.lock` holds pytest. A pip or poetry project
  gets no check, and a member of a uv workspace gets none of its own: the
  root's run collects its tests.
- A project that declares conflicting extras or groups gets no check. A fetch
  asks for all of them there too: uv refuses conflicting extras, as the fetch's
  own command did before, and installs both of conflicting groups.
- Each test file has to report a test, or that it was skipped. Which tests a
  file holds is not read. No file is expected, and `Default.ExpectNotes` says
  so, where the project chooses among its tests (`python_files`, `-m`, `-k` or
  `--ignore` in its options, `collect_ignore` in a `conftest.py`) or has its
  pytest configuration above it.
- In a place made for the run, `Default.Setup` installs everything first
  (`uv sync --frozen --all-packages --all-extras --all-groups`, offline), at
  every run, which is slow for a large environment. In place nothing is
  installed, and a missing `.venv` is an error.
- A project's own pytest options keep their meaning, but `--stepwise`,
  `-p no:capture`, `-p no:junitxml` and `-c` among them are not supported.
  Two members with test files of one name are refused by pytest itself.
- When the project has no pytest configuration of its own, one in a `tox.ini`,
  `setup.cfg` or `pyproject.toml` above it can take over.
- With `pytest-rerunfailures`, each attempt that is run again is counted as a
  pass.
- A test that writes a report of its own and ends the run with status 0 is not
  defended against. `pytest.exit(returncode=0)` in a `conftest.py` hook leaves
  no trace in the report, and is seen only by the test files it kept from
  running.

## Planned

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
