# Changelog

All user-visible changes to this library. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project
uses [Semantic Versioning](https://semver.org/); before v1.0.0 minor
versions may break the API.

## v0.0.13 - 2026-12-29

### Added

- `checks.Discover` gives a Node project with no lockfile a check: `Setup` is an
  offline `npm install`, and `Unproven` says that the versions are whichever the
  cache holds. One with a lockfile of yarn or bun still gets none.
- A Python check expects each test file to report something: `Expected` entries
  with `Any` and the new `SkipCounts`, by which a skipped test counts too. None
  is expected, and `ExpectNotes` says why, where the project's pytest settings
  choose among its tests. The `pytest` reader fills `Summary.Ran`.
- `Config.Unless`: file names that say another tool has the directory, and
  `Config.Own`: the lockfiles by which the language has it all the same.
- vitest's `--typecheck` in a test script is understood.

### Changed

- The search for projects is breadth-first and goes 12 directories down, not 4,
  so its bounds leave out the deepest ones. `testdata` is not entered. Where there are more
  servers or checks than the bound, the least deep are kept.
- A Go fetch downloads for the modules below its directory too, 64 at most, and
  brings back their `go.mod` and `go.sum` where go had to update them. One of
  those that cannot be downloaded does not fail it, and is named in its output.
- A uv fetch brings the wheels that a project's own build asks for, so that the
  check can install the project offline. Where uv cannot lock a project without
  building it, the fetch goes by the `uv.lock` there is, and says so.
- A uv fetch refuses a `.python-version` that holds a path, which uv would run.
- `Detect` does not name npm where pnpm has the directory, or below it, but in a
  directory with an npm lockfile. An npm fetch there failed or left a
  `package-lock.json`.
- A Node project whose script is not understood keeps its check unless the
  script names a project below that has one: examples with lockfiles of their own
  took it away.
- `go-test-json` reports a failure for output that holds text and not one event,
  with that text as the failure's `Output`; it only counted the lines in
  `Unparsed`. A check with this reader so fails where it passed, also at exit 0:
  a command that prints plain text alone, as a wrapper may, or as one beside the
  `go test -json` command does.

### Fixed

- A Node check that runs the package manager's `test` sets `CI=true` for it. A
  script such as `react-scripts test` watched for changes and ran until the
  check's time was up. New snapshots are not written there, and a test script that
  builds may take warnings for errors.
- A Go module with no Go file, one of several in a tree, gets no check. Its
  check could only fail.
- `go-test-json` names the compile error of a package that fails because one it
  needs does not build.
- The pnpm settings that keep a pinned version from being fetched reach a `pnpm`
  that a script calls, in the checks and in the pnpm entry's `env`.
- A fetch in a directory below the root is given the lockfiles of that directory
  and of those above it, and brings them back, for npm, pnpm and uv. It had the
  root's alone, so the tool took the newest versions and the locked ones were
  missing from the cache. The pnpm settings a fetch refuses are refused in each
  `pnpm-workspace.yaml` among them too.
- `lsp.Manager.Diagnostics` waits until gopls has diagnosed what it was told,
  within `SettleTimeout`, and not only for its answer for the documents it was
  sent. After a command changed or removed files, the list was the one from
  before, as settled. A pair of the `go` ecosystem asks gopls for verbose
  progress and, so that the wait is short, sets `diagnosticsDelay` to `0s`, where
  the pair's options say nothing of them. A server that pushes its diagnostics
  and reports no such progress is not waited for: one file is settled by its
  answer for the text sent, and the whole list not until `SettleTimeout` has
  passed since the last change it was told of.
- `lsp.Manager.Diagnostics` is not settled, and `Message` says why, while gopls
  shows errors in the `go.mod` or `go.work` of the pair's directory, or says it
  cannot load the workspace and shows none in another module's. A
  file that did not compile could be answered as settled with no error.

## v0.0.12 - 2026-12-28

- Requires agentworkspace v0.0.34.

## v0.0.11 - 2026-12-28

### Added

- `lsp.Discover`, `lsp.Locate`, `checks.Discover`, `checks.Locate` and
  `project.Find` look behind a symbolic link that the workspace follows out of
  it (agentworkspace's `FollowsDir`: `Local` with `WithFollowLinks`), and name
  what they find by the link. Any other link to a directory is passed over, as
  before.

### Changed

- A language server is told of the changes in every repository its directory
  holds, when that directory is in none itself, and in those it links to: a
  `go.work` beside the repositories it names no longer has every answer marked
  `Behind`, nor an edit in one repository missed by a question in another.
  `Behind` stays when the server covers files that are in no repository, or
  there are more than 32.
- Requires agentworkspace v0.0.33.

## v0.0.10 - 2026-12-25

### Added

- `lsp.Pair.Pyright`, set on the shipped `python` pair.
- The `pytest` reader: the JUnit report pytest writes to standard output, among
  what it prints. A report that is missing, broken or cut, or holds no test, a
  testcase with no name (`pytest.exit` in a test) and a source that fails are
  each a failure and no error.

### Changed

- The Python check runs pytest in the project's uv environment
  (`uv run --frozen --no-sync --python .venv/bin/python python -m pytest`) and
  reads its report with the `pytest` reader, where it ran whatever `python` was
  on `PATH` and judged by the exit status. It is derived only for a uv project
  whose `uv.lock` holds pytest and declares no conflicting extras or groups;
  `Report.Skipped` says why another gets none. It has `Setup`, which a place
  made for the run needs, and `pytest.toml`, `pytest.ini` and their dotted names
  are laid back, or removed where the tree had none. A pass is
  not definitive: no list of the tests that must run is made.
- The uv ecosystem's `after_fetch` syncs every package, extra and group, so
  pytest is not removed after a fetch when it is not in the `dev` group.

### Fixed

- The Python language server (pyright):
  - It reads the project's environment, `.venv` in the pair's directory, so
    imports of installed packages resolve, and reads it again when the
    packages change. With none, an answer says so. It runs that
    environment's python, and no python from `PATH`.
  - A query waits until pyright has found the project's files. Before, the
    first `references` or `rename` after a start covered one file.
  - Diagnostics are pulled: they are no longer old after an edit elsewhere,
    or empty.
  - The next answer after a file is made, or brought by a checkout, covers
    it: pyright is told to list the project again and waited for.

## v0.0.9 - 2026-12-25

### Added

- `checks.Locate(ctx, fsys, dir, opts)`: the checks of the one project that
  holds a directory, at any depth, inside the nearest repository. Of the
  enabled ecosystems it takes those whose project is deepest. Each check is
  what `Discover` gives for that directory, but its name depends on the
  directory alone, so the caller refuses one it already has. A Node project
  gets no check and a line in `Report.Skipped`. It runs nothing.
- `lsp.Locate(ctx, ws, file, opts)`: the pair of one file, found by walking the
  directories from the workspace's root to the file. The project is chosen as
  `Discover` chooses it, inside the nearest repository (a `.git`, a file or a
  directory), and at any depth. It gives none for a file outside a repository,
  through a link, or with a directory discovery skips anywhere on its path. A
  `go.work` at the workspace's root that lists the module gives the root, as
  `Discover` does; else one at the repository's top gives the top. It reads at most 20,000 directory entries. It takes any
  `.git` and reads no ignore rules; the caller asks git about those.
- `Manager.Add(pair)`: adds a pair to a running manager and starts nothing.
  At most 16 added pairs are kept; at the bound the oldest one whose server is
  off or failed is removed. `PairStatus.Added` says which pairs were added.
  `Manager.Remove(pair)` removes an added pair whose server is off or failed,
  and says whether it did.

### Changed

- Requires agentworkspace v0.0.32, which names no language.
- `Config` gains `dirs`, the directory names the language's tools fill, and a
  cache `dir_env` and `dir_pass`, what its command `dir` is given. `FromConfig`
  refuses HOME, PATH and a credential's name in these and in a cache's `env`,
  `dir_env` or `dir_pass` on a literal `dir`, a `dir_env` value with a NUL,
  `{home}` or a URL with user information, and a directory name that is a path.
- A config of your own with a command `dir` must supply the variables that
  command needs: agentworkspace no longer sets or passes them.

## v0.0.8 - 2026-12-25

### Added

- The root package holds what `agentworkspace/ecosystem` held beside the
  contract: `Config`, `FetchConfig`, `BackConfig`, `RefuseConfig`, `Step`,
  `ParseConfig`, `FromConfig`, `Shipped`, `Defaults` and the shipped
  `ecosystems.json`. A program calls these here; the contract types
  (`ecosystem.Ecosystem`, `Cache`, `Pin` and the rest) still come from
  `agentworkspace/ecosystem`. The copies in agentworkspace go away in a later
  release there.
- `Detect(ctx, root, ecosystems)`, returning a `Found` (ecosystem, directory,
  marker file) for each ecosystem in force and a `Report`. It differs from
  agentworkspace's `Detect(root)`: it looks below the root as
  `checks.Discover` and `lsp.Discover` do, not at the root alone; of a nest it
  names the top-most directory, for every ecosystem; the caller gives the
  ecosystems; and it returns an error where the old one panicked.
- `ecosystemtest`, the conformance table, with its docker test under the
  `docker` build tag (`AGENTECOSYSTEM_IMAGE`, `AGENTECOSYSTEM_RUNTIME`).

### Changed

- Requires agentworkspace v0.0.31.
- With it, after a plan's build step a run lays the person's files back again
  and removes literal `Remove` paths again.
- With it, a literal `Remove` path that runs through a link out of its
  repository ends the run.

## v0.0.7 - 2026-12-24

### Added

- `reader`: `js-test` reads the merged output of one run of vitest, jest or
  `node --test` (with `JSTestNodeReporter`) into counts, failures and
  `Summary.Ran`, one result for each title in a file (the worst, where two
  tests share it). Output with no report is a failure, and so is a run of
  node's that reports no test. `Options.Root` names files relative to the
  project.
- `checks`: a Node project's `test` check is read from its `package.json` as
  it was at the start: vitest (2 and later), jest (29 and later) or
  `node --test` called directly and judged by its report, one command for the
  project or one for each workspace member, over npm or pnpm. The person's
  test files, snapshots and runner configs are laid back, and configs the tree
  does not have are removed. `Expect` lists the test files and the tests
  whose titles can be read. The plan's build step runs the `build` script of
  each workspace member the tests need built, or the project's `pretest`; in
  place that writes to the person's own `dist`. `docs/node-checks.md` has the
  rules.
- `checks`: `Default.Setup`, the commands a made place runs before the plan
  (the install from the lockfile; never run it in the person's directory),
  `Default.Unproven`, why a pass is not definitive, `Report.Skipped`, the
  projects that get no check, and `Expected.Any`, a file that must have
  reported some test.
- `lsp`: the TypeScript pair works for real, with
  `typescript-language-server`, on npm, pnpm and plain JavaScript projects:
  definition, references, hover, symbols of a file and of the workspace,
  rename and diagnostics. Diagnostics are asked of TypeScript file by file.
  Before a search the projects under the pair's directory are loaded, at
  most 30, and before every query TypeScript is told what changed in the
  place. An answer says when it may be short: projects left out, a config
  that cannot be read, sources git ignores, an import through a path alias
  that is not followed, dependencies not installed. It needs Node.js,
  `typescript-language-server`, a TypeScript with a `tsserver` (the
  project's, or one installed beside the server; TypeScript 7 has none) and
  the project's dependencies installed. `Shipped` has the details.
- `lsp`: `Pair.LanguageIDs`, a languageId by file extension, and
  `Pair.TSServer`, which marks a server that is asked through `tsserver`.
  The shipped TypeScript pair sets both, and covers `.mts`, `.cts`, `.mjs` and
  `.cjs` too.

### Changed

- `checks`: the Node check was `npm test` for every directory with a
  `tsconfig.json` or `package.json`. It is now that, or `pnpm test`, only
  where the script is not understood, with `Unproven` saying so; a project
  with no `package.json`, no test script or no lockfile of npm's or pnpm's
  gets no check.
- `checks`: `Expected` has a new field, so an unkeyed literal of it no longer
  compiles.
- `lsp`: `Rename`, for every server, drops an edit given twice and refuses
  the whole list, with a message, where edits overlap.
- `lsp`: an answer with `Behind` or `Truncated` always has a `Message`.

## v0.0.6 - 2026-12-24

### Added

- `reader`: `cargo-test` reads what `cargo test --message-format
  json-render-diagnostics` prints (and plain `cargo test`, with poorer
  package names) into counts, failures and `Summary.Ran`. A binary that ends
  before it reports its result, as when a test calls
  `std::process::exit(0)`, is a failure even where cargo exits 0; so are a
  package that does not compile and a failed binary with its own harness.
  Where a container carries stdout and stderr apart and a line of cargo's
  lands inside one of a test binary's, the line is put together again. A
  header of cargo's that is itself cut in two is not, and a good run can then
  be judged failed; a container that merges the two streams has neither.
- `checks`: a Rust project's `Expect` lists the tests its packages' `tests`
  directories declare, so `Judge` finds one that did not run. What is not
  sure to run (an attribute that is not known, a `[[test]]` target, a module
  in another file) is left out and noted. Unit tests in source files are not
  expected, since they cannot be restored; a project with no others has the
  guard off, and says so in `ExpectNotes`.
- `lsp.Pair` gains `AwaitQuiescent` (a query waits, within its bound, until
  the server says through `experimental/serverStatus` that it has loaded the
  project, and is unanswered when it has not; diagnostics are pulled where
  the server offers that) and `InitializationOptions`.

### Changed

- `checks`: the Rust `test` check runs `cargo test --workspace`, where a
  root that is itself a package had only its own tests run, and is judged by
  the `cargo-test` reader, not by the exit status alone. `.cargo/config.toml`,
  `.cargo/config`, `rust-toolchain.toml` and `rust-toolchain`, in the project
  and the directories above it, and a `Cargo.toml` and `Cargo.lock` above it,
  are removed for the run when the person's tree has none, and are manifests
  when it has. `target` is always removed for the run, since cargo can take
  an old test binary in it for up to date, and the check always builds in the
  project's own `target`, whatever a config's `target-dir` says. Every `Cargo.toml` of the project
  is a manifest, and so is the `build.rs` beside it, there or not: a build
  script can rewrite the tests before they are compiled, which is shown and
  not prevented. The check is `Tested`.
- `lsp`: the Rust pair works with the real rust-analyzer. Before, a query
  made while it was loading was answered empty as if that were true, and a
  type error was a settled empty list. The pair turns `checkOnSave` off, so
  its diagnostics are rust-analyzer's own and the compiler's come from the
  check, and searches workspace symbols of every kind. What rust-analyzer
  says of its health is in the answer's `Message`: an error on every answer,
  a warning on diagnostics and on answers that hold nothing.
- `lsp`: a search of every server's symbols, and diagnostics with no file,
  no longer wait for a server that is loading once another has answered; the
  message names it.

### Fixed

- `checks`: in a location that holds several repositories, the Go checks
  named `go.work` at the location, outside every repository, and a maker
  refused the whole plan. Nothing above a project's repository is named now,
  and `go.work` is looked for in each directory from the project up to the
  repository's top, as go does; one the person's tree has is a manifest.
- `checks`: a symbolic link called `vendor` is removed for a Go run too when
  the person's tree has no `vendor`.
- `lsp`: `Diagnostics` with no file is `Settled` only when every running
  server answered.

## v0.0.5 - 2026-12-24

### Changed

- `checks`: the Go checks run with the Go version the project asks for.
  Every Go command sets GOTOOLCHAIN=auto, not local, so a go.mod that needs
  a newer Go than the installed one uses that toolchain, from the module
  cache or fetched where GOPROXY allows, instead of failing before anything
  compiles. A place with GOSUMDB=off still runs only the installed go.

## v0.0.4 - 2026-12-19

### Added

- `project`: a project's `workspace.md` as plain data (`File`, `Check`,
  `LanguageServer`), `File.Validate`, `Check.Plan`, `Check.Definitive`,
  `Merge` (naming of nested files' checks, refusal of a shipped name),
  `Find` and `BodyBlock`.
- `workspacemd`, a nested module: `Read` reads a `workspace.md`'s front
  matter by a closed list of keys. The Makefile, CI and `make release`
  handle a nested module (`SUBMODULES`, `scripts/`); a release writes a
  second tag, `workspacemd/vX.Y.Z`.
- `internal/naming` holds the slug and pattern-moving rules `checks` and
  `project` share; `internal/walk.Files` finds a file by name with the
  walk's skips and bounds.

### Changed

- Requires agentworkspace v0.0.24.
- `workspace.md` messages print a key or path component that is not plain as
  `<key>` or `<dir>`; `Merge` settles the root file's names first; a nested
  file's remove pattern that cannot be held under its directory, a
  description with control or format characters or over 200 bytes, and
  toolchain env names (`GOFLAGS`, `GOPROXY`, `NPM_CONFIG_*`, ...) are
  refused; a leading byte-order mark is skipped and a front matter opening
  line with trailing space is an error; an env value must be a string,
  number or boolean.

## v0.0.3 - 2026-12-19

### Added

- `checks`: `Shipped` (default checks per ecosystem) and `Discover`
  (derived, named checks for a tree's projects); `reader`: `Read` and
  `Names` for the `exit`, `go-test-json`, `tap` and `junit` readers.
  `lsp.Discover` and `checks.Discover` share `internal/walk`.
- `checks.Default` gains `Expect` (the tests the person's `*_test.go`
  files declare, read with go/parser, for a Go project; build-constrained
  and GOOS/GOARCH files left out and noted), `ExpectNotes` and
  `Manifests` (go.mod, go.sum); `checks.Judge` holds a run to the list;
  `reader.Summary.Ran` lists top-level test outcomes. A Go check's `Remove`
  names go.work, go.work.sum and vendor/** when the tree has none, and
  every Go command sets GOTOOLCHAIN=local, GOFLAGS= and GOENV=off.
- `checks.Expected.MaySkip` lists the tests whose own body calls
  Skip, Skipf or SkipNow, and `Judge` returns a third list, the tests
  reported skipped that do not skip of themselves.
- Requires agentworkspace v0.0.22.

## v0.0.2 - 2026-12-18

### Added

- `lsp.Discover` finds a place's language server pairs from marker
  files, with `DiscoverOptions` bounds and a `DiscoverReport`; and
  `Manager.Pairs`. The walk reads directories in batches under
  `MaxEntries` (`EntriesCut` in the report); a `go.work` larger than
  64 KiB or unreadable is ignored and noted (`Notes`).

- `Options.MaxRunning` caps the servers running at once (default 4,
  negative for no cap). A start past it stops the ready server with the
  oldest last query and no query in flight, reported in `Meta.Stopped`
  and the message (or `StartResult.Stopped`) and in the stopped pair's
  `Status.StoppedFor`; with none idle to stop, the start is refused.
- `Options.StartHint` and `Options.StopHint` name, in messages, how to
  start and stop a server (defaults `Start` and `language_server stop`).
- `Meta.More` counts the items a bound cut when the count is known.
- `Diagnostics` for the place and `WorkspaceSymbols` with no server
  running answer `Answered: false`, with how to start one and the pairs.
- `Manager.PairFor` returns the pair that would serve a file, with its
  state, starting nothing.

## v0.0.1 - 2026-12-18

### Added

- `lsp/internal/jsonrpc`: a JSON-RPC 2.0 connection with LSP `Content-Length`
  framing, size bounds, `$/cancelRequest` on a cancelled call, and a
  handler for the server's requests and notifications.
- `lsp`: `Manager`, a language server for each (ecosystem, directory)
  pair as a state machine (off, starting, ready, failed), with `Start`,
  `Stop`, `Status` and `Close`; file sync before a query; the queries
  `Definition`, `References`, `Hover`, `Symbols`, `WorkspaceSymbols`,
  `Rename` and `Diagnostics`; and `Shipped`, the default pairs for Go,
  Rust, TypeScript and Python. Only gopls is tested for real.
- The sync lists the tree against HEAD (staged changes included), and
  follows HEAD when it moves (checkouts, branch switches). The
  connection bounds header reads, requests in flight and
  `workspace/configuration` items; stored diagnostics are bounded in
  files and in items per file.
- The policy (`Options.Allow`) runs with no lock held; the start of a
  process is bounded by the start bound as `initialize` is; a start does
  not begin once `Close` has begun. Rename bounds its edits before it
  reads any file and clips new text (`Options.MaxEditBytes`). A listing
  over the sync bound is taken as a baseline and says so in
  `Meta.Message`. The JSON-RPC package is internal
  (`lsp/internal/jsonrpc`).
- Stored diagnostics are clipped in bytes when they arrive. The sync
  keeps the last HEAD while a listing is over the bound, takes a fresh
  baseline (behind once) when git no longer has it, and sends created
  (untracked and new) and deleted (gone) types in
  `workspace/didChangeWatchedFiles`.
