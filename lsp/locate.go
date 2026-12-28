package lsp

import (
	"context"
	"io/fs"
	"path"
	"slices"

	"github.com/ChristopherDavenport/agentworkspace"

	"github.com/ChristopherDavenport/agentecosystem/internal/walk"
)

// Locate finds the project of one file, a path relative to the workspace
// root, and returns the pair Discover would give it in its repository. The
// bool is false, with no error, when there is none. opts is Discover's, but
// its bounds do not apply: Locate finds a project at any depth, and gives
// none when the directories on the path hold over 20,000 entries.
//
// The repository is the nearest directory at or above the file that holds
// a .git, a file or a directory, within the workspace. There is none for a
// file outside a repository or reached through a symbolic link that Discover
// does not follow. A directory
// Skip names (node_modules, vendor and the rest by default) gives none
// anywhere on the file's path, above the .git too, and one that starts with
// "." gives none below it. Go: the nearest go.mod; but the workspace root,
// as Discover has it, when a go.work there names that module, and else the
// repository's top when its go.work does. Rust, TypeScript and Python: the
// top-most marker.
//
// Locate takes any .git, whatever it holds, and reads no ignore rules. A
// caller that must keep out what is no real repository, or what the
// repository ignores, asks git before it adds the pair.
//
// Locate reads through ws.FS() alone and starts nothing. An error is the
// context's, or says the root cannot be read.
func Locate(ctx context.Context, ws agentworkspace.Workspace, file string, opts DiscoverOptions) (Pair, bool, error) {
	shipped := Shipped()
	want, _ := askedFor(opts.Ecosystems, shipped)
	name := path.Clean(file)
	// The file's ecosystem is the one whose globs match its name.
	i := slices.IndexFunc(want, func(eco string) bool {
		return slices.ContainsFunc(shipped[eco].Globs, func(g string) bool { return matchGlob(g, name) })
	})
	if i < 0 || !fs.ValidPath(name) {
		return Pair{}, false, nil
	}
	eco := want[i]
	dir, ok, err := walk.Above(ctx, ws.FS(), name, eco, opts.Skip)
	if !ok {
		return Pair{}, false, err
	}
	return pairAt(shipped[eco], dir, opts.Overrides), true, nil
}
