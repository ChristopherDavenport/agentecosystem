package lsp

import "encoding/json"

// Shipped returns the default pair for each ecosystem with a language
// server the package knows, keyed by the ecosystem's name. Each pair
// serves the workspace root; a caller sets Dir for a project that keeps
// its code in a directory.
//
// gopls, rust-analyzer, typescript-language-server and pyright-langserver
// have been run against this package.
//
// pyright's pair has Pyright. Its .venv is made by uv sync (a uv workspace's
// is at its root) and is read as Unix lays it out: Windows' Scripts and Lib
// are not.
//
// rust-analyzer loads the project after it has started, so its pair has
// AwaitQuiescent. Its pair also turns off checkOnSave: the cargo check
// rust-analyzer would run at startup is never run again, since no save is
// told to it, and its errors would stay after they were fixed. The pair's
// diagnostics are therefore rust-analyzer's own; the compiler's come from
// the ecosystem's check. rust-analyzer still builds the build scripts and
// procedural macros, which writes a target directory into the project.
// It also asks for workspace symbols of every kind, since rust-analyzer's
// default searches types alone and would not find a function.
//
// rust-analyzer needs the sources of the standard library (the rust-src
// component) and the crates it depends on. Offline without those crates it
// reports a warning, not an error, and resolves little of the standard
// library: nothing inside println!, and a wrong type for a String is not
// reported. An answer that may be short for that reason says so in its
// Message. Run once, with network, in the project's directory and with the
// place's CARGO_HOME, and again after the toolchain changes, this fetches
// those crates:
//
//	RUSTC_BOOTSTRAP=1 cargo fetch --locked --manifest-path "$(rustc --print sysroot)/lib/rustlib/src/rust/library/Cargo.toml"
//
// RUSTC_BOOTSTRAP lets a stable cargo read the standard library's
// manifest. With Rust 1.95 it is about 100 MB on disk; adding
// --target "$(rustc --print host-tuple)" fetches the host's alone, about
// 20 MB.
//
// typescript-language-server needs Node.js and a TypeScript with a
// tsserver: the project's own node_modules/typescript, or else one installed
// beside the server, which then answers and says so in Message. With
// neither it fails to start. TypeScript 7 has no tsserver, so for such a
// project the server's own answers, with the same note. The project's
// dependencies must be installed (npm install, pnpm install): without them
// imports of them do not resolve, and an answer says so.
//
// Before references, a rename or a search of the workspace's symbols, at
// most 30 projects are loaded, the nearest first and within half the query's
// time: tsserver keeps each in memory, and dies when its heap, which is
// node's default unless maxTsServerMemory is set in the initialization
// options, is full. The answer is then Truncated and says how many projects
// were not searched. A smaller heap, or much heavier projects, can still end
// it. The projects are those of each tsconfig.json and jsconfig.json, and of
// the configs they reference; the files of a config that nothing references
// are searched without its path aliases, and the answer is Truncated where
// one of them imports through one. What git ignores is not searched
// unless a loaded project holds it.
//
// Installed packages are not watched for changes: one is seen through the
// package.json or lockfile an install writes, and one edited where it is
// installed may not be seen until the server is started again.
//
// Its pair has TSServer, and turns off the second tsserver that answers
// while a project loads, which knows only the open files, and the download
// of types for untyped dependencies, which would use the network.
//
// Diagnostics are TypeScript's own, errors and unused-code hints, of one
// file at a time: a .js file is type-checked only where the project turns
// on checkJs, and an error that only the whole build finds, or a linter's,
// comes from the ecosystem's check. A package of a workspace that others
// import through built files (types in dist) is not traced back to its
// source, so references and renames from that source do not reach those
// uses; the answer says so. Building with declarationMap takes a query from
// the importing side to the source, but not one from the source to them.
func Shipped() map[string]Pair {
	return map[string]Pair{
		"go": {
			Ecosystem:  "go",
			Command:    []string{"gopls"},
			Globs:      []string{"**/*.go"},
			LanguageID: "go",
		},
		"rust": {
			Ecosystem:  "rust",
			Command:    []string{"rust-analyzer"},
			Globs:      []string{"**/*.rs"},
			LanguageID: "rust",

			AwaitQuiescent:        true,
			InitializationOptions: json.RawMessage(`{"checkOnSave":false,"workspace":{"symbol":{"search":{"kind":"all_symbols"}}}}`),
		},
		"typescript": {
			Ecosystem:  "typescript",
			Command:    []string{"typescript-language-server", "--stdio"},
			Globs:      []string{"**/*.{ts,tsx,mts,cts,js,jsx,mjs,cjs}"},
			LanguageID: "typescript",
			// Opened as TypeScript, the JSX of a .tsx or .jsx file is a
			// syntax error.
			LanguageIDs: map[string]string{
				".tsx": "typescriptreact",
				".js":  "javascript",
				".mjs": "javascript",
				".cjs": "javascript",
				".jsx": "javascriptreact",
			},

			TSServer: true,
			// No download of types, and no second server that answers
			// from the open files alone while the project loads.
			InitializationOptions: json.RawMessage(`{"disableAutomaticTypingAcquisition":true,"tsserver":{"useSyntaxServer":"never"}}`),
		},
		"python": {
			Ecosystem:  "python",
			Command:    []string{"pyright-langserver", "--stdio"},
			Globs:      []string{"**/*.py"},
			LanguageID: "python",
			Pyright:    true,
		},
	}
}
