package agentecosystem

import (
	"context"
	_ "embed"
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

// Shipped returns the shipped entries, parsed, keyed by name. A program that adds
// or replaces an entry starts from this, and then calls FromConfig on each.
func Shipped() (map[string]Config, error) {
	return ParseConfig(shippedJSON)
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
// checks.Discover and lsp.Discover look in with their default bounds: at most 4
// directories down and 5000 in all, no symbolic link followed, and no directory
// entered that is named .git, node_modules, vendor, target, dist, build, .venv,
// venv or __pycache__, or that starts with ".". What a place needs for an
// ecosystem at a directory holds below it, so of a nest only the top-most
// directory is a Found, for every ecosystem. The result is ordered by ecosystem,
// as eco is, then by directory, a parent before its subdirectories and siblings
// by name.
//
// A directory that cannot be opened or read is passed over. An error is the
// context's, or says the root cannot be read. A nil root is the caller's error.
// One ecosystem in two directories, neither below the other, is two Found, so a
// caller that wants names alone removes the duplicates.
func Detect(ctx context.Context, root *os.Root, eco []ecosystem.Ecosystem) ([]Found, Report, error) {
	found := make([][]Found, len(eco))
	wrep, err := walk.Dirs(ctx, walk.RootFS(root), walk.Options{}, func(dir string, _ []fs.DirEntry) {
		if dir == "" {
			dir = "."
		}
		var unclaimed []int // the ecosystems with no Found at or above dir
		for i := range eco {
			if n := len(found[i]); n == 0 || !walk.Within(dir, found[i][n-1].Dir) {
				unclaimed = append(unclaimed, i)
			}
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
			if g, ok := e.(*generic); ok {
				f.File = g.marker(at)
			}
			found[i] = append(found[i], f)
		}
	})
	rep := Report{DirsCut: wrep.DirsCut, EntriesCut: wrep.EntriesCut}
	if err != nil {
		return nil, rep, err
	}
	return slices.Concat(found...), rep, nil
}
