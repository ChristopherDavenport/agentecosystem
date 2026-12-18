# agentecosystem

What a language or package ecosystem (Go, npm, pnpm, cargo, uv, and a
project's own) needs for an agent working in an isolated place. The
repository is a scaffold: nothing is built yet. The design is
`docs/proposals/environments.md` in `../agentworkspace`, which still
calls this repository `agentlanguages`; read its sections "A repository
for languages", "Several languages, and a project's own tooling",
"Everything is offered over MCP" and "Stages" before writing code.

## Planned contents

None of this exists yet.

- The ecosystem implementations and shipped configuration that today
  live in `agentworkspace/ecosystem` (`FromConfig`, `Detect`, `Shipped`,
  `ecosystems.json`) and its conformance table `agentworkspace/ecosystemtest`.
- Checks: a named command with protected globs and a result reader such
  as go-test-json, junit, tap or exit, and the readers.
- A language server client (LSP over a process's pipes) and the
  diagnostics event.
- Reading a project's `workspace.md` (Markdown with front matter).

## Module

- Module path: `github.com/ChristopherDavenport/agentecosystem`.
- Go 1.26 is the floor. One package, `agentecosystem`, at the root for
  now.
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
