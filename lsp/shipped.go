package lsp

import "encoding/json"

// Shipped returns the default pair for each ecosystem with a language
// server the package knows, keyed by the ecosystem's name. Each pair
// serves the workspace root; a caller sets Dir for a project that keeps
// its code in a directory.
//
// Only gopls and rust-analyzer have been run against this package. The
// other commands are the servers' usual command lines, untested here.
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
		},
		"python": {
			Ecosystem:  "python",
			Command:    []string{"pyright-langserver", "--stdio"},
			Globs:      []string{"**/*.py"},
			LanguageID: "python",
		},
	}
}
