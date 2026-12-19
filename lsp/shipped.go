package lsp

// Shipped returns the default pair for each ecosystem with a language
// server the package knows, keyed by the ecosystem's name. Each pair
// serves the workspace root; a caller sets Dir for a project that keeps
// its code in a directory.
//
// Only gopls has been run against this package. The other commands are
// the servers' usual command lines, untested here.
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
		},
		"typescript": {
			Ecosystem:  "typescript",
			Command:    []string{"typescript-language-server", "--stdio"},
			Globs:      []string{"**/*.{ts,tsx,js,jsx}"},
			LanguageID: "typescript",
		},
		"python": {
			Ecosystem:  "python",
			Command:    []string{"pyright-langserver", "--stdio"},
			Globs:      []string{"**/*.py"},
			LanguageID: "python",
		},
	}
}
