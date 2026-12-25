// Package agentecosystem holds what is known of each language or package
// ecosystem an agent works on in an isolated place.
//
// The contract, ecosystem.Ecosystem and its types, is package
// agentworkspace/ecosystem. This package implements it from JSON config
// (Config, ParseConfig, FromConfig), ships the entries for Go, npm, pnpm, cargo
// and uv, which are config and not code (Shipped, Defaults), and says which
// ecosystems are in force at which directory of a project (Detect). The
// conformance table for an implementation is package ecosystemtest; checks,
// result readers, the language server client and the reading of a project's
// workspace.md are in packages checks, reader, lsp and project.
package agentecosystem
