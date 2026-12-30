package walk

import (
	"context"
	"io/fs"
	"path"
	"slices"
)

// Hit is a regular file Files found.
type Hit struct {
	Path string // slash path within the tree
	Size int64
}

// Files walks as Dirs does and returns the regular files called name, a
// directory's own before its subdirectories', subdirectories by name. A symbolic link is not a regular file and is not returned.
func Files(ctx context.Context, fsys fs.FS, name string, opts Options) ([]Hit, Report, error) {
	var hits []Hit
	rep, err := Dirs(ctx, fsys, opts, func(dir string, entries []fs.DirEntry) {
		for _, e := range entries {
			if e.Name() == name && e.Type().IsRegular() {
				var size int64
				if info, err := e.Info(); err == nil {
					size = info.Size()
				}
				hits = append(hits, Hit{Path: path.Join(dir, name), Size: size})
			}
		}
	})
	if err != nil {
		return nil, rep, err
	}
	slices.SortFunc(hits, func(a, b Hit) int { return Compare(path.Dir(a.Path), path.Dir(b.Path)) })
	return hits, rep, nil
}
