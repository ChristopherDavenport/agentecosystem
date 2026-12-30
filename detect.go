package agentecosystem

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"sync"

	"github.com/ChristopherDavenport/agentworkspace/ecosystem"

	"github.com/ChristopherDavenport/agentecosystem/internal/walk"
)

// shippedJSON is the shipped languages: Go, npm, pnpm, cargo and uv, as config.
//
//go:embed ecosystems.json
var shippedJSON []byte

// programs are the scripts a shipped fetch runs, each named in shippedJSON by its file.
//
//go:embed go_modules.sh uv_build_requires.py uv_lock.sh
var programs embed.FS

// Shipped returns the shipped entries, parsed, keyed by name. A program that adds
// or replaces an entry starts from this, and then calls FromConfig on each.
func Shipped() (map[string]Config, error) {
	entries, err := ParseConfig(shippedJSON)
	for _, c := range entries {
		if c.Fetch == nil {
			continue
		}
		for _, step := range c.Fetch.Run {
			for _, cmd := range step.Alternatives {
				last := len(cmd) - 1
				if text, err := programs.ReadFile(cmd[last]); err == nil {
					cmd[last] = string(text)
				}
			}
		}
	}
	return entries, err
}

// defaults are the shipped languages, built once.
var defaults = sync.OnceValues(func() ([]ecosystem.Ecosystem, error) {
	entries, err := Shipped()
	if err != nil {
		return nil, err
	}
	var out []ecosystem.Ecosystem
	for _, name := range sortedKeys(entries) {
		e, err := FromConfig(name, entries[name])
		if err != nil {
			return nil, fmt.Errorf("shipped ecosystem: %w", err)
		}
		out = append(out, e)
	}
	return out, nil
})

// Defaults returns the shipped languages, in name order. The error is the one a
// broken shipped entry gives, which a test keeps from happening.
func Defaults() ([]ecosystem.Ecosystem, error) {
	ds, err := defaults()
	if err != nil {
		return nil, err
	}
	return slices.Clone(ds), nil
}

// Found is an ecosystem in force at a directory, and below it.
type Found struct {
	Ecosystem ecosystem.Ecosystem
	// Dir is the directory, relative to the project's root and slash-separated,
	// "." for the root itself. It is a name from the project: untrusted text.
	Dir string
	// File is the marker file in Dir that named the ecosystem. It is "" for an
	// ecosystem not made by FromConfig, which does not say.
	File string
}

// Report says what Detect left out. An ecosystem may be in force where Found
// does not say when a bound cut the walk.
type Report struct {
	// DirsCut is true when the walk stopped short: it met the directory bound,
	// or directories lay below the depth bound.
	DirsCut bool `json:"dirsCut,omitempty"`
	// EntriesCut is true when the walk stopped because it had read as many
	// directory entries as it may. DirsCut is set with it.
	EntriesCut bool `json:"entriesCut,omitempty"`
}

// Detect says which of eco are in force where in the project under root. Each is
// asked, with its own Recognise, at the root and at each directory below it that
// checks.Discover and lsp.Discover look in with their default bounds: at most 12
// directories down and the 5000 least deep in all, no symbolic link followed, and
// no directory entered that is named .git, node_modules, vendor, target, dist,
// build, .venv, venv, __pycache__ or testdata, or that starts with ".". What a place needs for an
// ecosystem at a directory holds below it, so of a nest only the top-most
// directory is a Found, for every ecosystem. One whose Config.Unless names a file
// of a directory is a Found neither there nor below, but where one of its Config.Own
// is: npm is not where pnpm is, unless an example there has npm's lockfile.
// The result is ordered by ecosystem,
// as eco is, then by directory, a parent before its subdirectories and siblings
// by name.
//
// A directory that cannot be opened or read is passed over. An error is the
// context's, or says the root cannot be read. A nil root is the caller's error.
// One ecosystem in two directories, neither below the other, is two Found, so a
// caller that wants names alone removes the duplicates.
func Detect(ctx context.Context, root *os.Root, eco []ecosystem.Ecosystem) ([]Found, Report, error) {
	found := make([][]Found, len(eco))
	claimed := make([][]string, len(eco)) // where it is found
	barred := make([][]string, len(eco))  // where another has its place
	wrep, err := walk.Dirs(ctx, walk.RootFS(root), walk.Options{}, func(dir string, entries []fs.DirEntry) {
		if dir == "" {
			dir = "."
		}
		var unclaimed []int
		for i := range eco {
			in := func(d string) bool { return dir == d || walk.Within(dir, d) }
			if slices.ContainsFunc(claimed[i], in) {
				continue
			}
			if g, _ := eco[i].(*generic); g != nil && !holds(entries, g.c.Own) {
				if holds(entries, g.c.Unless) {
					barred[i] = append(barred[i], dir)
				}
				if slices.ContainsFunc(barred[i], in) {
					continue
				}
			}
			unclaimed = append(unclaimed, i)
		}
		if len(unclaimed) == 0 {
			return
		}
		at := root
		if dir != "." {
			sub, err := walk.OpenDir(root, dir)
			if err != nil {
				return
			}
			defer sub.Close()
			at = sub
		}
		for _, i := range unclaimed {
			e := eco[i]
			if !e.Recognise(at) {
				continue
			}
			f := Found{Ecosystem: e, Dir: dir}
			if g, _ := e.(*generic); g != nil {
				f.File = firstFile(at, g.c.Detect)
			}
			claimed[i] = append(claimed[i], dir)
			found[i] = append(found[i], f)
		}
	})
	rep := Report{DirsCut: wrep.DirsCut, EntriesCut: wrep.EntriesCut}
	if err != nil {
		return nil, rep, err
	}
	for _, f := range found {
		slices.SortFunc(f, func(a, b Found) int { return walk.Compare(a.Dir, b.Dir) })
	}
	return slices.Concat(found...), rep, nil
}

// holds says whether a regular file among entries has one of the names.
func holds(entries []fs.DirEntry, names []string) bool {
	return slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.Type().IsRegular() && slices.Contains(names, e.Name()) })
}
