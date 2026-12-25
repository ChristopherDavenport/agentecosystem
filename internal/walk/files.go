package walk

import (
	"context"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// Hit is a regular file Files found.
type Hit struct {
	Path string // slash path within the tree
	Size int64
}

// Files walks as Walk does (the same skips, the same bounds on depth,
// directories and entries; a symbolic link to a directory is not entered)
// and returns the regular files called name, in walk order: a directory's
// own file before its subdirectories', subdirectories by name. A symbolic
// link is not a regular file and is not returned.
func Files(ctx context.Context, fsys fs.FS, name string, opts Options) ([]Hit, Report, error) {
	var rep Report
	if opts.MaxDepth <= 0 {
		opts.MaxDepth = 4
	}
	if opts.MaxDirs <= 0 {
		opts.MaxDirs = 5000
	}
	if opts.MaxEntries <= 0 {
		opts.MaxEntries = opts.MaxDirs * 64
	}
	skip := opts.Skip
	if skip == nil {
		skip = DefaultSkip
	}
	var hits []Hit
	visited, entriesRead := 0, 0
	var walk func(dir string, depth int) error
	walk = func(dir string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if visited >= opts.MaxDirs || rep.EntriesCut {
			rep.DirsCut = true
			rep.Cut = append(rep.Cut, dir)
			return nil
		}
		visited++
		dn := dir
		if dn == "" {
			dn = "."
		}
		entries, cut, err := ReadEntries(fsys, dn, opts.MaxEntries-entriesRead)
		entriesRead += len(entries)
		if cut {
			rep.EntriesCut, rep.DirsCut = true, true
		}
		if err != nil {
			if dir == "" {
				return err
			}
			return nil
		}
		for _, e := range entries {
			if e.Name() == name && e.Type().IsRegular() {
				var size int64
				if info, err := e.Info(); err == nil {
					size = info.Size()
				}
				hits = append(hits, Hit{Path: path.Join(dir, name), Size: size})
			}
		}
		for _, e := range entries {
			if rep.EntriesCut {
				break
			}
			if !e.IsDir() {
				continue
			}
			n := e.Name()
			if strings.HasPrefix(n, ".") || slices.Contains(skip, n) {
				continue
			}
			if depth >= opts.MaxDepth {
				rep.DirsCut = true
				if len(rep.Cut) == 0 || rep.Cut[len(rep.Cut)-1] != dir {
					rep.Cut = append(rep.Cut, dir)
				}
				continue
			}
			if err := walk(path.Join(dir, n), depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk("", 0); err != nil {
		return nil, rep, err
	}
	return hits, rep, nil
}
