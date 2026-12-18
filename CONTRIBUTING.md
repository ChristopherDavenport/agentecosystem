# Contributing

Issues and pull requests are welcome.

## Before you start

This repository is a scaffold; nothing is released. The design is
`docs/proposals/environments.md` in the agentworkspace repository; read
it first. The `Ecosystem` contract and the `fetch` package stay in
agentworkspace, and a change that needs them to move belongs there.

For anything larger than a bug fix, open an issue first so the shape of
the change can be discussed before you spend time on it.

## Development

Go 1.26 or later is required. The full local check is:

```sh
make check        # gofmt, tidy, vet, deps, staticcheck, govulncheck, race tests
```

The module imports the standard library and agentworkspace alone;
`make deps` and a test fail if anything else creeps in.

## Pull requests

- Keep the change focused; unrelated cleanups belong in their own PR.
- Add or update tests. Tests are table-driven and run offline.
- Run `make check` before pushing. CI runs the same steps on the minimum
  and current Go versions.
- Note user-visible changes under *Unreleased* in `CHANGELOG.md`.
