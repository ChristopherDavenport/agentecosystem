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
// a valid slash path in fsys, choosing as Walk and ApplyGoWork would in the
// file's repository: the nearest directory at or above the file that holds
// a .git. ok is false when the file is in no repository or no project of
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
		repo   string // the deepest directory with a .git so far
		inRepo bool   // one was met
		hidden bool   // a directory below repo starts with "."
		goWork bool   // repo holds a go.work
		found  map[string][]string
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
		if mode, ok := has[".git"]; ok {
			// A .git that is a link names no repository, and hides the one above.
			inRepo = mode.IsDir() || mode.IsRegular()
			repo, hidden, found = at, false, map[string][]string{}
			m, ok := has["go.work"]
			goWork = ok && m.IsRegular()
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
	if eco != "go" || !goWork {
		return dir, true, nil
	}
	sub, err := fs.Sub(fsys, path.Join(".", repo))
	if err != nil {
		return "", false, err
	}
	rel := strings.TrimPrefix(strings.TrimPrefix(dir, repo), "/")
	used, _ := ApplyGoWork(sub, []string{rel}) // rel, or "" when it is listed
	return path.Join(repo, used[0]), true, nil
}
