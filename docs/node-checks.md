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
and not prevented.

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
  `exit` reader, `Unproven` saying why; where a project below has a check of
  its own there is none, since a script like `cd server && npm test` is that
  project's. Where the root has no test script and the members' are not
  understood, there is none either.
- **No check**, and a line in `Report.Skipped`: no `package.json`, no test
  script in any package, npm's placeholder script, or no lockfile this knows
  (yarn, bun, none), since a place cannot install it. A project that runs
  `node --test` and has no dependencies or workspaces needs no lockfile.

## The script

Supported: vitest 2 and later, jest 29 and later, and `node --test`. Where the
lockfile gives an older version of vitest or jest, the script is not
understood; a newer one than 5 or 30 is taken to be as those. A script is read
as text, never run. It is understood when it is one command: optional
`NAME=value` words, which become the command's `Env`, optional `npx`, then
`vitest`, `jest` or `node … --test` with arguments on this list:

- **kept**, with their value: vitest and jest `--config`/`-c`, `--project`,
  `--root`, `--dir`, `--passWithNoTests`, `--environment`, `--runInBand`/`-i`,
  `--maxWorkers`, `--pool`, `--testTimeout`; node `--import`, `--require`/`-r`,
  `--loader`, `--experimental-loader`, `--experimental-strip-types`,
  `--experimental-transform-types`, `--experimental-vm-modules`,
  `--experimental-test-module-mocks`, `--no-warnings`, `--conditions`/`-C`,
  `--env-file`, `--test-concurrency`, `--test-timeout`,
  `--test-force-exit`; and paths.
- **dropped**: `run`, `--run`, `watch`, `--reporter`, `--reporters`,
  `--outputFile`, `--silent`, `--verbose`, `--color`, `--coverage` and what
  begins with `--coverage.`, `--test-reporter`,
  `--test-reporter-destination`.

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
| jest | `node <at>/node_modules/jest/bin/jest.js --json …` |
| node | `node … --test --test-reporter=data:text/javascript,… …` |

`<at>` is the member (`.`) or the way up to the project, by where the lockfile
installs the runner: with npm the nearest at or above the member, with pnpm
the member where it lists it and else the root. `npm exec` and `pnpm exec`
are not used: both take a script shell and node options from an `.npmrc`,
`pnpm` runs `.pnpmfile.cjs`, and `npm exec` runs a version from its cache
where the project has none. Standard output must be a pipe, as it is in a
place, since vitest opens it by name. vitest 5 writes its report to a file
without the output file. node's reporter prints each event as one line of
JSON with its file, which neither its TAP nor its default output gives.

## Dependencies

`Default.Setup` are the commands a made place runs before the plan's build
step, each with the lockfile's directory as its `Dir`:

- `pnpm-lock.yaml`: `pnpm install --offline --frozen-lockfile
  --ignore-scripts --ignore-pnpmfile`, with `--ignore-workspace` where the
  directory has no `pnpm-workspace.yaml` and one above it does: without it
  pnpm installs the workspace above, nothing here, and succeeds
- `package-lock.json` or `npm-shrinkwrap.json`: `npm ci --offline
  --ignore-scripts --no-audit --no-fund`

They are not in `Plan.Build`, since a caller that runs a plan in the person's
own directory runs its build step there, and `npm ci` deletes `node_modules`
first. A caller that does not know `Setup` has a check that fails, not one
that deletes. What is installed comes from the place's caches; a package that
is not in them fails the setup. Install scripts do not run, so a package that
builds native code, or a `prepare` that builds a sibling, is not ready: a
note says so where a `pretest`, `prepare` or `postinstall` of the project's
own is not run.

## Protected files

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

`Summary.Ran` holds one result a test: `Package` is the file, relative to
`Options.Root` where the path is under it, and `Test` the titles from the
outermost `describe` joined by ` > `. A file that failed outside a test, or
that node reports as a test of the file's own name with nothing under it, is
a failure or, where it passed, a file that reported no test. `pending` in a
failed vitest file is not a skip: the test did not run.

## Expected tests

`Expect` has every test file the runner runs. A run must report at least one
test of each (`Expected.Any`, so that a file of nothing but computed tests is
held to too), and each test whose title can be read from the text: `test`/`it`
and `describe` called with a plain string, or a template without a
substitution, at the top level of the file or directly inside such a
`describe`. Left out, and counted in a note: `.each`, titles that are
computed, calls inside loops, conditions or functions. `MaySkip` are those
marked `.skip`, `.todo`, `.skipIf`, `.runIf` or `.fails`, everything in a
`describe` marked so, those beside an `.only`, and those that call a `skip`
of their context.

Which files the runner runs is its default (`__tests__/**` is jest's alone)
unless its config or arguments say `include`, `exclude`, `testMatch`, `dir`
and the like: those are read when they are lists of plain strings, and where
they are not, the list is empty and `Unproven` says so. A file that imports
`@playwright/test` is never expected.
