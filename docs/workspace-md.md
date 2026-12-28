# workspace.md

A project's own file for how its work is checked. A harness that offers
checks, services and language servers to an agent needs to know the
project's lint, its generator's verify step, the database its tests need;
without a place to say them every harness needs outside knowledge of every
project. `workspace.md` is that place, to a workspace what a compose file
is to its services. It adds no tool and no machine: it is a third source of
rules, beside what an ecosystem ships (a Go module has `go-test`) and what
the person configured.

Design: "Where a machine's rules come from: workspace.md" in
`../agentworkspace/docs/proposals/behaviours.md`. This repository holds the
data (package `project`) and the reader (nested module `workspacemd`).

## The file

Markdown with front matter: the first line is exactly `---` and the front
matter runs to the next line that is exactly `---`. The rest is the body. A
file with no front matter is a body alone; a fence that is never closed is
refused.

```markdown
---
checks:
  lint:
    description: static analysis
    run: ["golangci-lint", "run", "./..."]
    timeout: 5m
  integration:
    build: ["go", "test", "-c", "-o", "{out}/it.test", "./integration"]
    run: ["{out}/it.test"]
    reader: exit
    restore: ["integration/testdata/**", "**/*_test.go"]
    services: [db]
    env: {DATABASE_URL: "postgres://postgres:example@db:5432/app"}
services:
  file: compose.yaml
---
Run `lint` before `integration`; the integration tests need the `db`
service and take a minute.
```

## The keys

A closed list; every other key, at any level, is refused.

- `checks`: a mapping of name to check. A name is a lowercase letter, then
  lowercase letters, digits and dashes, at most 40 characters, at most 32
  checks to a file. Each check:
  - `description`: a string.
  - `run` (required) and `build`: one command as a list of strings, or a
    list of such lists. A plain string is refused: write the command as a
    list of arguments. They are argument lists, not shell: nothing is
    interpolated and a `$` is passed through as written.
  - `dir`: relative to the file's directory, clean, no `..`.
  - `env`: a mapping of name to a scalar. A name the docker client or the C
    library reads (`PATH`, `HOME`, `DOCKER_*`, `LD_*`, ...) is refused.
  - `timeout`: `90s`, `5m`, or an integer of seconds. Over the harness's
    cap (1800 s here) it refuses that check alone, with a note.
  - `reader`: the name of a reader (`exit`, `go-test-json`, `cargo-test`, `tap`, `junit`).
  - `restore`, `remove`: patterns of the restore grammar
    (`agentworkspace.ParseRestore`). A check that restores nothing is not
    definitive: it runs in a fresh place and protects nothing, and its
    result says so. Every `workspace.md` is restored from the pin whatever
    a check says.
  - `services`: names of services of the compose file.
- `services.file`: the compose file's path, relative to the file's
  directory. Only the root file may name one; a nested file's is dropped
  with a note.
- `language_servers`: a mapping of ecosystem to `command`, a list of
  strings. Read and checked; not in force yet.

## What is refused, and why

- A reason where a person might try it: `image`, `network`, `hosts`,
  `fetch`, `cache`, `caches`, `secrets`, `limits`, `memory`, `cpus`,
  `privileged`, `volumes` and `ports` are "not something a project file may
  set": a project may change how its checks run, not what the maker does,
  and nothing in the file runs on the host or reaches outside the place.
  `baseline` and `carry` are "not built yet".
- Everything else: "not a key this reader knows".
- In the YAML: more than one document, aliases, anchors, merge keys, custom
  tags, keys that are not strings, repeated keys, nesting over 16, a file
  over 256 KiB.
- An error names the file, the key path and the line, and never quotes a
  value: the file is a project's text.

## Names, and who wins

- A check of the root file keeps its name. A check of a file below the root
  (`web/workspace.md`) is `<name>-<slug of the directory>`, by the rule an
  ecosystem's checks below the root use; its commands run in its directory,
  and its restore patterns are moved under it where the grammar allows (a
  pattern that matches at any depth, such as `**/*_test.go`, cannot be
  limited to a directory and is kept as written). When two names collide
  the later file gets a short hash of its path, with a note.
- The person's configuration replaces anything of the same name. A project
  may not take a name an ecosystem ships: its `go-test` is refused with a
  note saying to name it differently, since a weaker check under a shipped
  name would be read as the shipped one, with its protections.

## Finding the files, and the body

`project.Find` finds the files with the walk that finds ecosystems (its
skips and bounds on depth and count; no symbolic link is followed but one the workspace is set to follow out of it): files
over 256 KiB or past 16 are reported as skipped. `project.BodyBlock` is the
body as it is shown: control, bidirectional and invisible characters
removed, clipped at a line end, every line prefixed with `  | ` so it
cannot pass for a line of the text around it. The body is context and
decides nothing.

## What this step does not do

No baseline run for a project's check, so its build is cold in each run;
ignored directories (`node_modules`, a virtual environment) are not carried;
language server commands are not in force; a project check passes on its
exit status and its reader's failures, with no list of expected tests.
Which file is read (the person's, as they left it, not an agent's), the
consent a local run needs, and serving all this to a client are the
harness's: workspace-mcp and dax.
