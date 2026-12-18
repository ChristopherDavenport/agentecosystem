# agentecosystem

What a language or package ecosystem needs for an agent working in an
isolated place: Go, npm, pnpm, cargo, uv, and a project's own.

Status: nothing released, scaffold only. The package has no code yet.

## Planned

- The ecosystem implementations and shipped configuration now in
  `agentworkspace/ecosystem`, and their conformance table.
- Checks: a named command with protected globs and a result reader
  (go-test-json, junit, tap, exit).
- A language server client and the diagnostics event.
- Reading a project's `workspace.md` and its closed list of settable
  parts.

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
