package walk

import (
	"context"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// maxAboveEntries is how many directory entries Above reads. It is far below
// a walk's bound, since a caller waits on Above to say what it would run.
const maxAboveEntries = 20_000

// Above returns the directory of the eco project that holds the file name,
// a valid slash path in fsys, choosing as Walk would in the file's
// repository: the nearest directory at or above the file that holds a .git.
// A Go module that a regular go.work at fsys's root names, as ApplyGoWork
// reads it, gives the root, else one that the repository's names gives the
// repository's top. ok is false when the file is in no repository or no project of
// eco, is not a regular file, or is reached through a symbolic link; when a
// directory on its path is one Skip names; and when one below the
// repository starts with ".". A nil skip is DefaultSkip. It reads at most
// maxAboveEntries entries, and past that ok is false.
//
// It lists the directories from the root down to the file's, so that a link
// is seen before anything is read through it.
func Above(ctx context.Context, fsys fs.FS, name, eco string, skip []string) (dir string, ok bool, err error) {
	if skip == nil {
		skip = DefaultSkip
	}
	parts := strings.Split(name, "/")
	var (
		repo     string // the deepest directory with a .git so far
		inRepo   bool   // one was met
		hidden   bool   // a directory below repo starts with "."
		rootWork bool   // the root holds a go.work
		repoWork bool   // repo holds one
		found    map[string][]string
	)
	left := maxAboveEntries
	for i, next := range parts {
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
		at := path.Join(parts[:i]...)
		entries, cut, err := ReadEntries(fsys, path.Join(".", at), left)
		if err != nil && at == "" {
			return "", false, err
		}
		if err != nil || cut {
			return "", false, nil
		}
		left -= len(entries)
		has := map[string]fs.FileMode{}
		for _, e := range entries {
			has[e.Name()] = e.Type()
		}
		m, ok := has["go.work"]
		work := ok && m.IsRegular()
		if at == "" {
			rootWork = work
		}
		if mode, ok := has[".git"]; ok {
			// A .git that is a link names no repository, and hides the one above.
			inRepo = mode.IsDir() || mode.IsRegular()
			repo, hidden, found, repoWork = at, false, map[string][]string{}, work
		}
		if inRepo {
			mark(found, []string{eco}, at, entries)
		}
		mode, ok := has[next]
		last := i == len(parts)-1
		if !ok || last && !mode.IsRegular() || !last && !mode.IsDir() {
			return "", false, nil
		}
		if !last {
			if slices.Contains(skip, next) {
				return "", false, nil
			}
			hidden = hidden || strings.HasPrefix(next, ".")
		}
	}
	dirs := found[eco]
	if !inRepo || hidden || len(dirs) == 0 {
		return "", false, nil
	}
	dir = dirs[len(dirs)-1] // Go's nearest; the others have the top-most alone
	// The root's go.work, which Discover reads, comes before the repository's.
	switch {
	case eco == "go" && rootWork && used(fsys, "", dir):
		return "", true, nil
	case eco == "go" && repoWork && used(fsys, repo, dir):
		return repo, true, nil
	}
	return dir, true, nil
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
