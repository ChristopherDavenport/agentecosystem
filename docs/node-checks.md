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
- Its **packages** are itself and the workspace members its lockfile names:
  the keys of `packages` without `node_modules` in `package-lock.json`, the
  `importers` in `pnpm-lock.yaml`. No workspace glob is read.
- Where the project's own `test` script is understood, it is the one command.
  Else there is one command for each member whose script is understood, in the
  member's directory. The root's script is then taken to be what calls them,
  and a note says it is not run itself.
- A member with a test script that is not understood is named in
  `Default.Unproven`: reasons why a pass is not definitive, whatever else ran.
- Where nothing is understood, the check is `npm test` or `pnpm test` with the
  `exit` reader, `Unproven` saying why; where a project below has a check of
  its own there is none, since a script like `cd server && npm test` is that
  project's.
- **No check**, and a line in `Report.Skipped`: no `package.json`, no test
  script in any package, npm's placeholder script, or no lockfile this knows
  (yarn, bun, none), since a place cannot install it. A project that runs
  `node --test` and has no dependencies needs no lockfile.

## The script

Supported: vitest 2 to 5, jest 29 and 30, and `node --test`. A script is read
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
  `--test-force-exit`; and paths, globs unexpanded.
- **dropped**: `run`, `--run`, `watch`, `--reporter`, `--reporters`,
  `--outputFile`, `--silent`, `--verbose`, `--color`, `--coverage` and what
  begins with `--coverage.`, `--test-reporter`,
  `--test-reporter-destination`.

Anything else is not understood: another argument (`--test-isolation=none`
among them, which lets a test print a line the reader takes for node's), a
word of the shell's (`&&`, `|`, `;`, `$`, `` ` ``, `>`), a quote that does not
close.

| Runner | Command |
|---|---|
| vitest | `node <at>/node_modules/vitest/vitest.mjs run --reporter=json --outputFile=/dev/stdout …` |
| jest | `node <at>/node_modules/jest/bin/jest.js --json …` |
| node | `node … --test --test-reporter=data:text/javascript,… …` |

`<at>` is the member (`.`) or the way up to the project, by where the lockfile
installs the runner. `npm exec` and `pnpm exec` are not used: both take a
script shell and node options from an `.npmrc`, `pnpm` runs `.pnpmfile.cjs`,
and `npm exec` runs a version from its cache where the project has none.
Standard output must be a pipe, as it is in a place, since vitest opens it by
name. vitest 5 writes its report to a file without the output file. node's
reporter prints each event as one line of JSON with its file, which neither
its TAP nor its default output gives.

## Dependencies

`Default.Setup` are the commands a made place runs before the plan's build
step, each with the lockfile's directory as its `Dir`:

- `pnpm-lock.yaml`: `pnpm install --offline --frozen-lockfile
  --ignore-scripts --ignore-pnpmfile`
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
  --test` also the names node finds by itself and the script's own paths; the
  runner's config (`vitest.config.*`, `vitest.workspace.*`, `jest.config.*`)
  where the project has one, and the file a kept `--config` names.
- **Removed** where the person's tree has none: those configs and
  `vite.config.*` in the project and its members, and for vitest, which looks
  above, in each directory up to the repository's top; `.npmrc`,
  `.pnpmfile.cjs` and `pnpm-workspace.yaml` likewise. `node_modules` is always
  removed.
- **Shown** when changed (manifests): every `package.json`, the lockfiles,
  `pnpm-workspace.yaml`, `.npmrc`, `.pnpmfile.cjs`, `vite.config.*`,
  `tsconfig.json`.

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
