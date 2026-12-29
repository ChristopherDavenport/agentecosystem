# agentecosystem

What a language or package ecosystem (Go, npm, pnpm, cargo, uv, and a
project's own) needs for an agent working in an isolated place. Built are
the root package, `ecosystemtest`, the `lsp`, `checks`, `reader` and `project`
packages and the nested module `workspacemd`. The design is
`docs/proposals/environments.md` in `../agentworkspace`; read its
sections "A repository for ecosystems", "Several languages, and a
project's own tooling", "Everything is offered over MCP" and "Stages"
before writing code.

## Planned contents

- The diagnostics event (the language server client itself is built).
- Serving a project's `workspace.md` and its language servers in force (the reading is built: `project`, `workspacemd`).

## Layout

- The root package: the ecosystems. `config.go` makes an
  `ecosystem.Ecosystem` (the contract of `agentworkspace/ecosystem`) from
  JSON (`Config`, `ParseConfig`, `FromConfig`) and refuses a config the
  contract does not allow; `ecosystems.json` is the shipped entries
  (`Shipped`, `Defaults`), and a fetch command longer than a line is a file
  beside it that the entry names (`programs`); `Detect` asks each ecosystem's `Recognise` at
  every directory `internal/walk` visits and returns a `Found` for the
  top-most directory of each nest. No contract type is copied or aliased
  here.
- `ecosystemtest`: the conformance table, with a fake place and fetch. Its
  docker test (`-tags docker`, `AGENTECOSYSTEM_IMAGE`) runs it on real
  containers. It alone imports `testing` outside tests.
- `lsp`, `lsp/internal/jsonrpc`: the language server client (below).
- `checks`: `Shipped()` is the check each ecosystem gets with no
  configuration (plan, the restore patterns that are the person's tests,
  a reader name); `Discover` finds the projects of a tree by marker files
  and returns one named `Derived` check each, paths made relative to the
  project directory. `Locate` gives the same for the one project that holds
  a directory, at any depth, in its repository; a Node project gets none
  there. For Go it also lists the expected tests (`Expect`,
  `Judge`), the files that must stay absent (`Remove`) and the manifests;
  `Derived.Dir` and `Expected.Package` are untrusted project text. For Rust
  it does the same from the `tests` directories of the workspace's packages
  (`rustexpect.go`, over a small Rust lexer in `rustscan.go` and a TOML
  subset in `rustmanifest.go`): a test that is not sure to be reported by a
  good run is left out and noted, never expected. A Node project (ecosystem
  `typescript`) is found by its `package.json`, not by the walk's markers;
  `docs/node-checks.md` says what its check is and is kept true to the code.
  `nodeproject.go` finds projects and members, `nodelock.go` reads lockfiles,
  `nodescript.go` the test script, `nodeplan.go` and `nodefiles.go` make the
  check: `Setup` installs from the lockfile and is not part of the plan, so a
  caller in place never runs it; `Unproven` says why a pass is not
  definitive, said once for many packages (`nodesay.go`); `Report.Skipped`
  lists projects with no check. A Python project (`python.go`) gets a check
  when it is a uv project whose `uv.lock` holds pytest and declares no
  conflicts; each of its test files is expected to report something (`Any`,
  `SkipCounts`), and none where its pytest settings choose among them, which `ExpectNotes` says. `Expect` comes from `nodeselect.go` (which
  files, over `nodeconfig.go` and `nodeglob.go`) and `nodeexpect.go` (which
  tests, over the scanner `nodescan.go` and `nodetests.go`), with what is
  scanned bounded. Only Go's, Rust's, Node's and Python's `test` are run for
  real by the tests, Node's where node, pnpm and the npm cache allow, Python's
  where uv and its cache do; the rest are unrun defaults. It runs nothing, and reads only manifests, lockfiles,
  configs and the test files `Expect` needs.
- `reader`: `Read(name, r, opts)` turns a test run's output (`exit`,
  `go-test-json`, `cargo-test`, `js-test`, `tap`, `junit`, `pytest`) into a
  bounded `Summary`. `pytest` finds the JUnit report pytest writes to standard
  output and reads it with `junit`'s walk (`walkJUnit`); a report it cannot
  read is a failure, never an error. `js-test` reads the JSON report of vitest or jest, or the lines
  of `JSTestNodeReporter` for `node --test`, from merged output; it names
  files relative to `Options.Root`, which the caller sets to the real path.
  The output is written by project code: every string in a `Failure` is
  untrusted text. `cargo-test` reads stdout and stderr merged, where a header
  of cargo's can come early or late, or inside a line of libtest's:
  `cargosplit.go` puts a cut line together again, and `cargonames.go` settles
  which binary a block of results is of at the end. Its ids are cargo-nextest's
  (`pkg::target`), and `checks` builds the same ones for `Expect`.
  `GENERATE_TESTDATA=1 go test -run TestGenerate ./reader/` records the
  Go and cargo outputs missing from `reader/testdata`; `=all` rewrites them.
- `project`: a project's `workspace.md` as plain data (`File`, `Check`),
  `Validate` (every problem joined, naming file, check and key, never
  quoting a value; a check over the timeout cap is dropped alone),
  `Check.Plan`, `Merge` (a nested file's check is `<name>-<slug of dir>`; a
  name an ecosystem ships is refused, only the person's configuration
  replaces a shipped check), `Find`, `BodyBlock`. Standard library and
  agentworkspace only. Format: `docs/workspace-md.md`.
- `workspacemd` (nested module, own `go.mod`, `go.yaml.in/yaml/v3`): `Read`
  walks the YAML nodes against a closed list of keys, as agentworkspace's
  `compose` does, and refuses aliases, anchors, merge keys, custom tags,
  repeated keys and depth over 16. No error quotes a value.
- `internal/naming`: slug, short hash, name fitting and pattern moving that
  `checks` and `project` share. `internal/walk`: the marker table and the one directory walk (`Dirs`),
  breadth-first, so that its bounds cut the deepest;
  `lsp.Discover`, `checks.Discover`, `project.Find` and `Detect` go through
  it, so all see the same projects. `lsp.Locate` and `checks.Locate` walk one
  path (`Above`, `AboveDir`) and choose with the same step (`mark`).

## Built: `lsp`

- `lsp/internal/jsonrpc`: a JSON-RPC 2.0 connection over a reader and a writer
  with LSP's `Content-Length` framing, with size bounds and a clean end
  when the reader ends.
- `lsp`: `Manager` runs one language server for each `Pair` (ecosystem,
  directory) in a place that is an `agentworkspace.Starter`, as machine 3
  of `../agentworkspace/docs/proposals/behaviours.md`: states off,
  starting, ready, failed. It offers a Go API with plain result structs
  (definition, references, hover, symbols, rename as an edit list,
  diagnostics with settle and an `Unsettled` list). The tools over it are
  written elsewhere (`../workspace-mcp`).
- Rules the code keeps: every query method returns a question the
  server did not answer as `Meta{Answered: false}` with a nil error, and
  an error only when the caller's context ended or the manager is closed;
  the policy runs without a lock held; at most `Options.MaxRunning`
  servers run (default 4), and making room is reported, never silent:
  the stopped pair is named in the result's `Stopped` and message, and
  in its `Status` as `StoppedFor` until it is started again; nothing starts a server but a query or `Start`,
  and only when `Options.Allow` permits (a nil `Allow` refuses); a dead
  server stays failed until `Start`; nothing is pushed: no event, nothing
  attached to a write's result; every wait has a bound and a context;
  files are read through the place's `FS()` and commands run through its
  `Exec`, never the host's file system.
- `lsp.Discover` finds a place's pairs from marker files (go.mod, Cargo.toml,
  tsconfig.json or package.json, pyproject.toml, setup.py or
  requirements.txt) through `FS()` alone: it follows no symlinked directory
  but those `agentworkspace.FollowsDir` names,
  reads no file but a root `go.work` (64 KiB), and is bounded in depth,
  directories and pairs, with a report of what was cut. `Manager.Pairs`
  lists a manager's pairs; a manager may have none.
- `lsp.Locate` finds the pair of one file when it is asked about, in the
  file's repository (the nearest `.git`): through no link discovery does not
  follow, and with no
  directory `walk` skips by name anywhere on the path. It takes any `.git`
  and reads no ignore rules; the caller asks git. `Manager.Add` adds the
  pair, at most 16 of them. The list of servers is copy-on-write: a method
  that indexes it loads it once.
- A server that loads its project after `initialize` (rust-analyzer) has
  `Pair.AwaitQuiescent`: a query waits in `loading.go` until the server says
  it is quiescent, and is unanswered when its bound passes first. A query's
  body may then run twice, so it starts its result afresh each time.
- What changed is listed by git in each repository the pair's directory holds
  or links to (`findRepos` in `sync.go`); an answer is `Behind` while the
  server covers files that are in none.
- A server that pushes its diagnostics never says that it has looked at a file it was
  only told of, and quiet after an answer says nothing: gopls looks past the changed
  package later. A pair of the `go` ecosystem asks gopls for verbose progress and a
  `diagnosticsDelay` of `0s`, where its options say nothing of them (`diagnosing.go`).
  A request no server knows is answered after the begin of each diagnosis of what was
  sent has arrived, and each is waited for until it has ended. A pushing server that
  reports none is not waited for: one file is settled by its answer for the text sent,
  whatever another file's change does to it, and the whole list not until
  `SettleTimeout` has passed since the last change it was told of.
- gopls that cannot load the workspace (an unreadable `go.mod`) can show a file that
  does not compile with no error. With an error on the `go.mod` or `go.work` of the pair's
  directory nothing is settled (`notLoaded`). Nor while its "Error loading workspace"
  progress is open (only while a document is), except while another module's `go.mod` or
  `go.work` has an error: the progress cannot be told apart by module and stays up for a
  broken `testdata` module. With `GOFLAGS` that go rejects gopls shows neither.
- pyright (`pyright.go`, `Pair.Pyright`) is given `.venv` under the pair's
  directory through `workspace/configuration`, waits in `loading.go` for its
  "Found N source files" log line and is pulled from for diagnostics. When
  `.venv`'s site-packages changed or a file newly appeared (untracked, back
  after a deletion, or added since the last HEAD; an edit is seen without
  it), it is told to read its configuration again, which lists the files anew, and the line is
  waited for again; only one after its next `workspace/configuration`
  request counts.
- gopls, rust-analyzer, typescript-language-server and pyright are tested
  for real (`TestGopls`, `TestRustAnalyzer`, the `TestTypeScript` and
  `TestPyright` tests, skipped where they do not run).

## Module

- Module path: `github.com/ChristopherDavenport/agentecosystem`.
- Go 1.26 is the floor. The root package is `agentecosystem`, with the
  packages above under it.
- The module imports the standard library and
  `github.com/ChristopherDavenport/agentworkspace` alone. The allowed
  list is in the Makefile (`ALLOWED`) and in `boundary_test.go`; extend
  both together. `make deps` and a test enforce it.
- agentworkspace keeps the `Ecosystem` contract and the `fetch` package.
  This module imports agentworkspace; agentworkspace never imports this
  module.
- Everything here must be served by workspace-mcp to a plain MCP client.
  It is not dax's alone.
- A project's `workspace.md` may set only a closed list of parts. It
  never sets anything that runs on the host or reaches outside the place.

## Nested module

`workspacemd` is a nested module: the root may not import YAML. Releases
are lockstep as agentworkspace's: root and nested module at one version
from one commit, the nested go.mod requiring the root at exactly that
version with `replace ... => ..` (`make replaces` checks it, `make
extracted` builds without it, `scripts/`). `make release` writes the tags
`vX.Y.Z` and `workspacemd/vX.Y.Z`. `boundary_test.go` skips a directory
with a go.mod.

## Siblings

Peer repositories, each independently versioned:

- `../agentworkspace`: where an agent's tools act. It owns the
  `Ecosystem` contract and `fetch`, and holds the design.
- `../workspace-mcp`: serves workspace tools over MCP; it is where this
  module's parts reach a plain MCP client.
- `../dax`: the first product to use it.
- `../agentturn`: the agent loop. The diagnostics event is an event
  source in its terms.

## Conventions

Mirror `../agentsmd`: a `Makefile` with `build`, `deps`, `test`, `vet`,
`fmt`, `tidy`, `tidy-check`, `lint`, `vuln`, `check` and `release`
targets, the same CI workflow shape, a `CHANGELOG.md` in Keep a
Changelog form, and annotated `v*` tags whose message becomes the
release notes. `make check` must pass before any commit. In this
workspace run it as `GOWORK=off GOFLAGS=-mod=readonly make check`.

Tests are table-driven and offline.
