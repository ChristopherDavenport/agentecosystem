# The check of a Node project

How `checks` derives the test check of a project with a `package.json`, and
how `reader` reads it. The ecosystem's name stays `typescript`, for
JavaScript too.

## Why not `npm test`

- The `test` script is in `package.json`, which the session may change.
- The exit status alone passes runs that ran little: a test that calls
  `process.exit(0)` ends jest with status 0 and no report, and makes
  `node --test` report the file as one passing test.
- A check's container has no `node_modules`: ignored directories are not
  carried into it.

So the runner is read from the project as it was at the start, called
directly, and judged by its report.

This holds against a session that does not attack the runner. The source
under test runs in the runner's own process, where it can print a false
report or replace what `expect` does; that is shown by reading the change,
and not prevented. So it is with the builds (below): they run the scripts of
`package.json` as the session has them.

## Projects and packages

- A **project** is the top-most directory of a nest that has a `package.json`,
  and each directory below it with a lockfile of its own. Each gets one check.
  Projects are found by their `package.json`, not by the markers the language
  server's walk takes: a directory with a `tsconfig.json` alone would claim
  the projects below it.
- Its **packages** are itself and the workspace members its lockfile names:
  the keys of `packages` without `node_modules` in `package-lock.json`, the
  `importers` in `pnpm-lock.yaml`. No workspace glob is read. A member with a
  lockfile of its own is a member and no project: its package manager
  installs it from the project's. A name the pattern grammar cannot take, or
  that leads out of the project, is left out with a note.
- Where the search for `package.json` files stopped at a bound (12
  levels down or 5000 directories, by default) below a project and there is one further down, or too much
  to tell, the project's `Unproven` says so: such a package or project is
  neither found nor checked. A tree that is merely deeper than that says
  nothing.
- A lockfile that cannot be read (over 16 MiB, or in a form not expected)
  leaves the project alone, its members unknown, with `Unproven` saying so.
- Where the project's own `test` script is understood, it is the one command.
  A member whose script is understood but names another runner is not run by
  it, and `Unproven` says so.
- Else there is one command for each member whose script is understood, in the
  member's directory. The root's script is not run. Where it is one `npm` or
  `pnpm` command that goes to the workspace (`-r`, `--recursive`, `--filter`,
  `--workspace`, `--workspaces`, and npm's `-w`), with no word of the shell's,
  it only calls the members' and a note says so; otherwise it may run tests of
  its own, and `Unproven` says it is not run.
- A member with a test script that is not understood is named in
  `Default.Unproven`: reasons why a pass is not definitive, whatever else ran.
- Where nothing is understood, the check is `npm test` or `pnpm test` with the
  `exit` reader, `Unproven` saying why; where the script names the directory of
  a project below that has a check of its own there is none, since a script
  like `cd server && npm test` is that project's. Where the root has no test script and the members' are not
  understood, there is none either.
  It runs with `CI=true`: `react-scripts test`, for one, else watches for changes,
  terminal or none, and never ends. Under it runners also write no new snapshots, and
  some refuse `.only`. The builds and the install run without it. A script that
  asks to watch itself (`jest --watchAll`) runs until the plan's time is up.
- **No check**, and a line in `Report.Skipped`: no `package.json`, no test
  script in any package, npm's placeholder script, or a package manager this
  does not install with (a lockfile of yarn or bun, or a `packageManager` that
  names one or a pnpm with no lockfile). A project that runs `node --test` and
  has no dependencies or workspaces needs none.
- A project with **no lockfile** at all is npm's. `package.json` says whether it
  has the runner, a workspace's members are not known, and `Unproven` says both
  that and that the versions are those the place's cache holds.

## The script

Supported: vitest 2 and later, jest 29 and later, and `node --test`. Where the
lockfile gives an older version of vitest or jest, the script is not
understood; a newer one than 5 or 30 is taken to be as those. A script is read
as text, never run. It is understood when it is one command: optional
`NAME=value` words, which become the command's `Env`, optional `npx`,
optional `cross-env` with more of those words, then `vitest`, `jest` or
`node … --test` with arguments on this list:

- **kept**, with their value: vitest and jest `--config`/`-c`, `--project`,
  `--root`, `--dir`, `--passWithNoTests`, `--environment`, `--runInBand`/`-i`,
  `--maxWorkers`, `--pool`, `--testTimeout`; node `--import`, `--require`/`-r`,
  `--loader`, `--experimental-loader`, `--experimental-strip-types`,
  `--experimental-transform-types`, `--experimental-vm-modules`,
  `--experimental-test-module-mocks`, `--no-warnings`, `--conditions`/`-C`,
  `--env-file`, `--test-concurrency`, `--test-timeout`,
  `--test-force-exit`; jest's own `--forceExit`, `--detectOpenHandles`,
  `--no-cache`, `--ci`; vitest's own `--no-file-parallelism`, `--fileParallelism`,
  `--typecheck`;
  and paths.
- **dropped**: `run`, `--run`, `watch`, `--reporter`, `--reporters`,
  `--outputFile`, `--silent`, `--verbose`, `--color`, `--coverage` and what
  begins with `--coverage.`, `--test-reporter`,
  `--test-reporter-destination`; jest's own `--no-coverage`, `--watch`,
  `--watchAll`, `--colors`, `--logHeapUsage`, `-u`/`--updateSnapshot`, `--bail`/`-b`;
  vitest's own `--watch=false`, `--no-watch`, `--no-coverage`, `--bail`,
  `--hideSkippedTests`, `-u`/`--update`. So a changed snapshot fails and is
  not written, and a failure does not stop the tests after it.

A missing snapshot is written and the test passes, unless the script has
jest's `--ci`, which the check never adds: the person's snapshots are laid
back, so a missing one is a new test's.

Anything else is not understood: another argument (`--test-isolation=none`
among them, which lets a test print a line the reader takes for node's), a
word of the shell's (`&&`, `|`, `;`, `$`, `` ` ``, `>`), a quote that does not
close. So are:

- `NODE_OPTIONS` that sets the test reporter or isolation, for node;
- vitest's other subcommands (`bench`, `dev`, `init`, `list`, `related`,
  `typecheck`), which are no filters;
- jest's `--reporters` followed by more than one word, all of which it takes
  for reporters;
- a pattern outside quotes (`*`, `?`, `[`) given to vitest or jest: the shell
  would have put file names in its place. For `node --test` it is kept as it
  is, node matching it itself; node 20 does not, and such a run fails there.

| Runner | Command |
|---|---|
| vitest | `node <at>/node_modules/vitest/vitest.mjs run --reporter=json --outputFile=/dev/stdout …` |
| jest | `node <at>/node_modules/jest/bin/jest.js --json --outputFile=/dev/stdout …` |
| node | `node … --test --test-reporter=data:text/javascript,… …` |

`<at>` is the member (`.`) or the way up to the project, by where the
lockfile installs the runner: with npm the nearest at or above the member,
with pnpm the member where it lists it and else the root. `npm exec` and
`pnpm exec` are not used: both take a script shell and node options from an
`.npmrc`, `pnpm` runs `.pnpmfile.cjs`, and `npm exec` runs a version from its
cache where the project has none. Standard output must be a pipe, as it is in
a place, since vitest and jest open it by name. jest is given the output file
too: without it its report shares the pipe with what it writes to stderr,
which then lands inside a long report and a good run reads as failed. vitest
5 writes its report to a file without the output file. node's reporter prints
each event as one line of JSON with its file, which neither its TAP nor its
default output gives.

## Dependencies

`Default.Setup` are the commands a made place runs before the plan's build
step, each with the lockfile's directory as its `Dir`:

- `pnpm-lock.yaml`: `pnpm install --offline --frozen-lockfile
  --ignore-scripts --ignore-pnpmfile`, with `--ignore-workspace` where the
  directory has no `pnpm-workspace.yaml` and one above it does: without it
  pnpm installs the workspace above, nothing here, and succeeds. Every `pnpm`
  command, the fallback's `pnpm test` among them, has
  `--config.manage-package-manager-versions=false` (pnpm 10) and
  `--config.pm-on-fail=ignore` (pnpm 11): where `packageManager` pins another
  version than is installed, pnpm would else try to fetch it, and fail or
  hang. And `--config.verify-deps-before-run=false`: pnpm 11 else installs
  before a script where the install is not to its liking, install scripts and
  all. The same three are set as variables, since the flags do not reach a
  `pnpm` that a script calls: `NPM_CONFIG_MANAGE_PACKAGE_MANAGER_VERSIONS` (in
  capitals, as pnpm 10 empties the other spelling for its scripts),
  `pnpm_config_pm_on_fail` and `pnpm_config_verify_deps_before_run`.
- `package-lock.json` or `npm-shrinkwrap.json`: `npm ci --offline
  --ignore-scripts --no-audit --no-fund`
- neither: `npm install --offline --no-package-lock --ignore-scripts --no-audit
  --no-fund`

A `pnpm` that is corepack's shim takes the pinned version before pnpm runs,
and the flags do not reach it: that version has to be in corepack's cache in
the place, or the setup fails. No environment is set to get round it.
`COREPACK_ENABLE_STRICT=0` does not help, and
`COREPACK_ENABLE_PROJECT_SPEC=0` runs the version corepack was last told to
use instead, which fails where only the pinned one is cached.

They are not in `Plan.Build`, since a caller that runs a plan in the person's
own directory runs its build step there, and `npm ci` deletes `node_modules`
first. A caller that does not know `Setup` has a check that fails, not one
that deletes. What is installed comes from the place's caches; a package that
is not in them fails the setup. Install scripts do not run, so a package that
builds native code, or a `prepare` that builds a sibling, is not ready: a
note says so where a `prepare` or `postinstall` of the project's own is not
run.

## Builds

The members of a workspace import each other by name, through the entries
their `package.json` names, and those are often what a build writes: a tree
holds none of it, or what was built from older source. `Plan.Build` has the
builds the tests need. A caller that runs a plan in the person's own
directory runs them there, as it should: a stale `dist/` would test old
source.

A member is built when all of these hold:

- the tests import it: a member whose script is run names it among its
  `dependencies`, `devDependencies` or `peerDependencies`, directly or
  through other members. Where the root is run itself, or the check falls
  back to `npm test`, every member counts;
- an entry of it is not in the tree, or is in a `build/`, `dist/`, `lib/` or
  `out/` directory and ignored by git, by the tree's `.gitignore` files and
  `.git/info/exclude`. The entries are the targets of `exports`, under the
  conditions node and vite use (`types` alone does not count), and where
  there is no `exports`, `main` and `module`;
- it has a `build` script.

Each is `npm run build` or `pnpm run build` in the member's directory, once,
those depended on first; members that depend on each other in the order of
their names, with a note. An entry that is missing with no `build` script is
noted.

`npm` and `pnpm` run a package's `pretest` before its `test`, so the
`pretest` of each package whose script is run is a build command too, after
those. Where the root has one, it is the person's own way of getting ready:
it is run, and no member is built beside it. `posttest` is not run. The
fallback's `npm test` runs its own `pretest`.

A plan with builds has 1200 seconds, which also ends a build that watches or
serves and so never does.

## Protected files

A build that writes a protected file does not keep what it wrote: after the
[build step](#builds) the run lays the restored files back again, and removes
the literal paths of the removed ones again.

- **Restored:** `**/*.{test,spec}.{js,jsx,ts,tsx,mjs,cjs,mts,cts}`,
  `**/__tests__/**`, `**/__snapshots__/**`, `**/__mocks__/**`; for `node
  --test` also the names node finds by itself and the script's own paths (a
  file by its name, a pattern by the files the tree has that match it, a
  directory whole only when it is called `test`, `tests` or `__tests__`); the
  runner's config (`vitest.config.*`, `vitest.workspace.*`, `jest.config.*`)
  where the project or a member has one, and the file a kept `--config` names.
- **Removed** where the person's tree has none: those configs and
  `vite.config.*` in the project and its members, and for vitest, which looks
  above, in each directory up to the repository's top; `.npmrc`,
  `.pnpmfile.cjs` and `pnpm-workspace.yaml` likewise. `node_modules` is always
  removed, in the same directories.
- **Shown** when changed (manifests): every `package.json`, the lockfiles,
  `pnpm-workspace.yaml`, `.npmrc`, `.pnpmfile.cjs`, `vite.config.*`,
  `tsconfig.json`, and a runner's config above the project.

## The reader, `js-test`

Reads the merged output of one command:

- the report of vitest or jest: one JSON object that starts with
  `{"num…TestSuites"` and has `testResults`, which can follow a test's own
  text on the same line and be followed by more text. The last such object
  counts.
- the event lines of node's reporter, each with a fixed prefix.
- **neither: one failure**, whose output is the end of what was printed.

`Summary.Ran` holds one result for each title in a file, the worst where two
tests share it, while the counts have every test: `Package` is the file, relative to
`Options.Root` where the path is under it, and `Test` the titles from the
outermost `describe` joined by ` > `. A file that failed outside a test, or
that node reports as a test of the file's own name with nothing under it, is
a failure or, where it passed, a file that reported no test; a run of node's
that reports no test at all is a failure. In a file that passed, `pending` is
a skip (vitest says it of tests under a `describe.todo` or a nested
`describe.skip`); in a failed file the test did not run. So a killed worker of
vitest 2 or 4 reads as skipped to the reader alone: the run still exits 1, and
an expected test reported skipped without a skip of its own is a finding.

## Expected tests

`Expect` has the test files the runner runs, each named by its path in the
tree, which is what the reader reports when `Options.Root` is the place's root.
A run must report at least one test of each file (`Expected.Any`), so that a
file of nothing but computed tests is held to too, and each test whose title
can be read from the text. Expecting a test that a good run does not report
fails a good run, so whatever is not sure is left out, and the notes count it.
A check judged by the `exit` reader expects nothing.

### Which files

The files of each command, never below `node_modules`, `dist`, `build`, `out`,
`coverage`, `target`, `vendor` or a hidden directory, in another project or
repository, or behind a symbolic link. `.gitignore` has no part in it.

- **vitest**: `**/*.{test,spec}.?(c|m)[jt]s?(x)`, less what its version
  excludes by default (before 4 `dist`, `cypress`, config files and more; from
  4 `node_modules` and `.git`). The config is the one `--config` names, or the
  first `vitest.config.*` or `vite.config.*` at or above the package (or
  `--root`). Read: `include`, `exclude` (which may take in
  `...configDefaults.exclude`), `dir`, `globals`, `passWithNoTests`, and
  `projects`: patterns of directories, each with a config of its own, and
  projects written out with no `extends`. `--dir`, `--root` and the
  arguments, which are filters, apply.
- **jest**: its `testMatch` for the version, under `rootDir`. The config is
  the one `--config` names, or `jest.config.*` or the `jest` key of
  `package.json` in the package. Read: `rootDir`, `roots`, `testMatch`,
  `testRegex`, `testPathIgnorePatterns`, `modulePathIgnorePatterns`,
  `moduleFileExtensions`, `injectGlobals`, and `preset` when it is one of
  `ts-jest`'s. The arguments are filters.
- **node**: the files and patterns the script names. With none, the names
  every version from 20 finds by itself (`*.test.*`, `*-test.*`, `*_test.*`,
  `test-*.*`, `test.*` and what is in `test/`, of `.js`, `.cjs` and `.mjs`);
  TypeScript's only where the script has node strip the types. A directory
  named as an argument is not looked into.

A config is read as text. What it exports must be an object written out, one
given to `defineConfig` or the like, or a `const` of the file that is one of
those and is named nowhere but there and in the export; and the values above
plain: `mergeConfig`, a spread, a function or a variable there leaves the
command's files unexpected,
and `Unproven` says which and why. So do `root`, `testNamePattern`, `shard`,
jest's `projects` and `runner`, a `--project`, and before vitest 4 a
`vitest.workspace.*` file. Where vitest's config sets
`dangerouslyIgnoreUnhandledErrors` the tests are expected and `Unproven` says
that it does: tests lost with a worker that died are then `pending` in a file
reported passed, at exit status 0, which is what skipped tests look like.

### Which tests

One `Discover` scans 32 MiB of JavaScript in all. A test file past that is
held to having run a test and nothing more, or not expected at all where it
has a word by which all its tests might be skipped, and a note counts them.

The scanner tells strings, templates, comments, regular expressions, JSX and
brackets apart. A file it cannot follow is expected to have run a test and
nothing more (for node only when its name and text say it is node's test).

`test`, `it`, `describe` and `suite` count when they are the runner's:
imported or required from `vitest`, `@jest/globals`, `node:test` or `test`, or
global (jest always; vitest where the config says `globals: true`). A name the
file also declares as something else, and `test.extend`, are left alone. A
test is named when it is called with a plain string, or a template without a
substitution, at the top of the file or directly inside such a `describe`:
not `.each`, not in a loop, a condition or a function, not after a `return`.

`MaySkip` are those marked `.skip`, `.todo`, `.skipIf`, `.runIf` or `.fails`
(or given `skip` or `todo` in options, or no function), everything in a
`describe` marked so, those beside an `.only` (node ignores `.only`), and
those that call a `skip` of their context; a `skip` called by a hook or a
helper of the file makes it all of them.

The reports differ, and the list follows them:

- node reports no test of a suite it skips, so those are not expected at all.
  It reports those of a `describe.todo`, as passing or as todo by version.
- vitest 2 reports those of a `describe.todo` as not run, so they are not
  expected under vitest.
- A test file that declares no test fails in vitest (without
  `passWithNoTests`) and in jest, and passes in node. So `Any` holds every
  vitest and jest file, unless it skips something and no test of it is sure to
  run; a node file only when a test is declared that runs whatever the file's
  values are.

A file that imports `@playwright/test` is never expected.
