package checks

import (
	"context"
	"io/fs"
	"path"

	"github.com/ChristopherDavenport/agentecosystem/internal/walk"
)

// Locate returns the checks of the one project that holds dir, a slash path of
// a directory relative to the tree's root, "" or "." for the root. It is for a
// directory Discover did not list, and runs nothing.
//
// The project is the nearest one at or above dir, inside the nearest repository
// (a .git, a directory or a file): of the enabled ecosystems' projects there, a
// Go one the nearest go.mod, a Node one the nearest package.json and the others
// the top-most marker, those in the deepest directory. A go.work changes nothing. There is none through a
// symbolic link that Discover does not follow, with a directory opts.Skip names anywhere on the path, or with
// one starting "." below the repository, and none for an invalid path. The
// bounds MaxDepth, MaxDirs, MaxEntries and MaxChecks do not apply.
//
// Each Derived is what Discover gives for that directory, but for its name,
// which depends on the ecosystem, kind and directory alone: it can equal the name of another
// directory's check, and the caller refuses a name it already has. A Node
// project gets no check: rep.Skipped says so, as it does for a Python project
// that Discover would skip. A Go module with no Go file gets its check all the
// same: whoever asks from inside it is likely to be writing the first.
func Locate(ctx context.Context, fsys fs.FS, dir string, opts Options) ([]Derived, Report, error) {
	var rep Report
	shipped := Shipped()
	want := enabledIn(shipped, opts.Enabled, &rep)
	dir = path.Clean(dir)
	if len(want) == 0 || !fs.ValidPath(dir) {
		return nil, rep, nil
	}
	found, err := walk.AboveDir(ctx, fsys, dir, want, opts.Skip)
	if err != nil {
		return nil, rep, err
	}
	deepest := "" // they are all at or above dir, so the longest is the deepest
	for _, d := range found {
		if len(d) > len(deepest) {
			deepest = d
		}
	}
	var items []item
	for _, eco := range want {
		if d, ok := found[eco]; !ok || d != deepest {
			continue
		}
		why := ""
		switch {
		case eco == "typescript" && opts.wants("test"):
			why = "a Node project's check is derived only by Discover, since its plan is read from a script that may have changed since"
		case eco == "python" && opts.wants("test"):
			why = pythonSkip(fsys, deepest)
		}
		if why != "" {
			rep.skip([][2]string{{deepest, why}})
		} else if eco != "typescript" {
			items = opts.items(items, eco, deepest, shipped[eco])
		}
	}
	return derive(fsys, items, 0, &rep), rep, nil
}
