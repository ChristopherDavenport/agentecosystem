package walk

import (
	"context"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// maxAboveEntries is how many directory entries Above and AboveDir read. It is
// far below a walk's bound, since a caller waits on them to say what it would
// run.
const maxAboveEntries = 20_000

// Above returns the directory of the eco project that holds the file name,
// a valid slash path in fsys, choosing as Walk would in the file's
// repository: the nearest directory at or above the file that holds a .git.
// A Go module that a regular go.work at fsys's root names, as ApplyGoWork
// reads it, gives the root, else one that the repository's names gives the
// repository's top. ok is false when the file is in no repository or no project of
// eco, is not a regular file, or is reached through a symbolic link that Walk
// would not enter; when a directory on its path is one Skip names; and when one below the
// repository starts with ".". A nil skip is DefaultSkip. It reads at most
// maxAboveEntries entries, and past that ok is false.
func Above(ctx context.Context, fsys fs.FS, name, eco string, skip []string) (dir string, ok bool, err error) {
	a, ok, err := ascend(ctx, fsys, strings.Split(name, "/"), true, []string{eco}, skip)
	dirs := a.found[eco]
	if !ok || len(dirs) == 0 {
		return "", false, err
	}
	dir = dirs[len(dirs)-1] // Go's nearest; the others have the top-most alone
	// The root's go.work, which Discover reads, comes before the repository's.
	switch {
	case eco == "go" && a.rootWork && used(fsys, "", dir):
		return "", true, nil
	case eco == "go" && a.repoWork && used(fsys, a.repo, dir):
		return a.repo, true, nil
	}
	return dir, true, nil
}

// AboveDir returns, for each ecosystem of want that has a project holding the
// directory dir, that project's directory, chosen as Walk would in dir's
// repository; but typescript's is the nearest directory with a package.json,
// which makes a Node project wherever it is. dir is "." for the root, or a
// valid slash path. It reads no go.work. There is none when dir is missing or
// not a directory, and otherwise where Above finds none for a file in dir, dir's
// own name counting as a directory on the path. It reads at most
// maxAboveEntries entries, dir's own among them.
func AboveDir(ctx context.Context, fsys fs.FS, dir string, want, skip []string) (map[string]string, error) {
	var parts []string
	if dir != "." {
		parts = strings.Split(dir, "/")
	}
	a, ok, err := ascend(ctx, fsys, parts, false, want, skip)
	if !ok {
		return nil, err
	}
	out := map[string]string{}
	for eco, dirs := range a.found {
		out[eco] = dirs[len(dirs)-1]
	}
	delete(out, "typescript")
	if a.node != nil && slices.Contains(want, "typescript") {
		out["typescript"] = *a.node
	}
	return out, nil
}

// ascent is what ascend met on the way down.
type ascent struct {
	found    map[string][]string // the repository's projects, by ecosystem
	node     *string             // the repository's nearest directory with a package.json
	repo     string              // the deepest directory with a .git
	rootWork bool                // the root holds a regular go.work
	repoWork bool                // repo holds one
}

// ascend lists the directories from the root down parts, so that a link is seen,
// and left alone unless a walk enters it, before anything is read through it, and marks the projects of want in the
// repository. file says the last of parts names a regular file, not a
// directory, which is then listed too. ok is false, and there is nothing to
// read in a, where Above says there is no project whatever the markers are.
func ascend(ctx context.Context, fsys fs.FS, parts []string, file bool, want, skip []string) (a ascent, ok bool, err error) {
	if skip == nil {
		skip = DefaultSkip
	}
	var (
		inRepo bool // a .git was met
		hidden bool // a directory below a.repo starts with "."
	)
	left := maxAboveEntries
	for i := 0; i <= len(parts); i++ {
		if err := ctx.Err(); err != nil {
			return ascent{}, false, err
		}
		at := path.Join(parts[:i]...)
		entries, cut, err := ReadEntries(fsys, path.Join(".", at), left)
		if err != nil && at == "" {
			return ascent{}, false, err
		}
		if err != nil || cut {
			return ascent{}, false, nil
		}
		left -= len(entries)
		has := map[string]fs.FileMode{}
		for _, e := range entries {
			has[e.Name()] = e.Type()
		}
		m, ok := has["go.work"]
		work := ok && m.IsRegular()
		if at == "" {
			a.rootWork = work
		}
		if mode, ok := has[".git"]; ok {
			// A .git that is a link names no repository, and hides the one above.
			inRepo = mode.IsDir() || mode.IsRegular()
			a.repo, a.found, a.node, a.repoWork, hidden = at, map[string][]string{}, nil, work, false
		}
		if inRepo {
			mark(a.found, want, at, entries)
			if m, ok := has["package.json"]; ok && m.IsRegular() {
				a.node = &at
			}
		}
		if i == len(parts) {
			break
		}
		next, isFile := parts[i], file && i == len(parts)-1
		mode, ok := has[next]
		if !ok || isFile && !mode.IsRegular() || !isFile && !entered(fsys, path.Join(at, next), mode) {
			return ascent{}, false, nil
		}
		if isFile {
			break
		}
		if slices.Contains(skip, next) {
			return ascent{}, false, nil
		}
		hidden = hidden || strings.HasPrefix(next, ".")
	}
	if !inRepo || hidden {
		return ascent{}, false, nil
	}
	return a, true, nil
}

// used says whether the go.work in top, a directory above dir, gives the
// module in dir to top.
func used(fsys fs.FS, top, dir string) bool {
	sub, err := fs.Sub(fsys, path.Join(".", top))
	if err != nil {
		return false
	}
	rel := strings.TrimPrefix(strings.TrimPrefix(dir, top), "/")
	left, _ := ApplyGoWork(sub, []string{rel}) // rel, or "" when it is named
	return left[0] == ""
}
