// Package agentecosystem will hold what a language or package ecosystem
// needs for an agent working in an isolated place: the ecosystem
// implementations and their shipped configuration, checks and their
// result readers, a language server client with its diagnostics event,
// and the reading of a project's workspace.md. The root package holds
// nothing yet; the language server client is in package lsp.
package agentecosystem
