package lsp

import (
	"context"
	"slices"
	"strings"

	"github.com/ChristopherDavenport/agentworkspace"

	"github.com/ChristopherDavenport/agentecosystem/internal/walk"
)

// DiscoverOptions says what Discover looks for and how far it looks.
type DiscoverOptions struct {
	// Ecosystems are the ecosystems to look for, by the names Shipped
	// uses. Empty looks for none, so a caller must choose.
	Ecosystems []string
	// MaxDepth is how many directories below the root are visited.
	// Default 12.
	MaxDepth int
	// MaxDirs is how many directories are visited in all, the least deep
	// first. Default 5000.
	MaxDirs int
	// MaxEntries is how many directory entries are read in all, so one
	// directory of millions of files cannot stall the walk. Default
	// MaxDirs*64.
	MaxEntries int
	// MaxPairs is how many pairs are returned, those of the least deep
	// directories. Default 16.
	MaxPairs int
	// Skip names directories that are not entered. Default .git,
	// node_modules, vendor, target, dist, build, .venv, venv,
	// __pycache__ and testdata. A name starting with "." is always skipped.
	Skip []string
	// Overrides maps an ecosystem to the command that replaces its
	// shipped one.
	Overrides map[string][]string
}

// DiscoverReport says what Discover left out.
type DiscoverReport struct {
	// DirsCut is true when the walk stopped short: it met the directory
	// bound, or directories lay below the depth bound.
	DirsCut bool `json:"dirsCut,omitempty"`
	// EntriesCut is true when the walk stopped because it had read
	// MaxEntries directory entries; a directory may have been cut
	// mid-read, so its entries are those that sorted first among what was
	// read, not among all it holds. DirsCut is set with it.
	EntriesCut bool `json:"entriesCut,omitempty"`
	// PairsCut is true when more pairs were found than MaxPairs.
	PairsCut bool `json:"pairsCut,omitempty"`
	// Notes say what was ignored and why, such as a go.work that was too
	// large to read.
	Notes []string `json:"notes,omitempty"`
	// Unknown lists the asked-for ecosystems with no shipped entry to
	// look for.
	Unknown []string `json:"unknown,omitempty"`
}

// Discover looks through the place for the ecosystems' marker files and
// returns a pair for each directory that holds one, with the shipped
// command, globs and language id (or the override's command), ordered by
// directory and then ecosystem.
//
// Go: every go.mod is its own pair, except the modules a go.work at the
// root names, which become one pair at the root. Rust, TypeScript and
// Python: only the top-most directory of a nest is a pair, since a
// manifest below another of the same ecosystem belongs to its workspace.
//
// Only a go.work at the root is read. A module under the root that it
// does not name gets its own pair, and its server and the root's index
// overlapping trees.
//
// The walk reads directories through ws.FS() alone, follows a symbolic link
// to a directory only when agentworkspace.FollowsDir says a walk enters it
// (a pair there has the link's name in its Dir), and reads no file but
// go.work, which it reads up to 64 KiB. Nothing is started.
func Discover(ctx context.Context, ws agentworkspace.Workspace, opts DiscoverOptions) ([]Pair, DiscoverReport, error) {
	var rep DiscoverReport
	if opts.MaxPairs <= 0 {
		opts.MaxPairs = 16
	}
	shipped := Shipped()
	want, unknown := askedFor(opts.Ecosystems, shipped)
	rep.Unknown = unknown
	if len(want) == 0 {
		return nil, rep, nil
	}
	fsys := ws.FS()
	found, wrep, err := walk.Walk(ctx, fsys, want, walk.Options{MaxDepth: opts.MaxDepth, MaxDirs: opts.MaxDirs, MaxEntries: opts.MaxEntries, Skip: opts.Skip})
	rep.DirsCut, rep.EntriesCut = wrep.DirsCut, wrep.EntriesCut
	if err != nil {
		return nil, rep, err
	}
	if slices.Contains(want, "go") {
		var note string
		found["go"], note = walk.ApplyGoWork(fsys, found["go"])
		if note != "" {
			rep.Notes = append(rep.Notes, note)
		}
	}

	var pairs []Pair
	for _, eco := range want {
		for _, dir := range found[eco] {
			pairs = append(pairs, pairAt(shipped[eco], dir, opts.Overrides))
		}
	}
	pairs, rep.PairsCut = walk.Shallowest(pairs, opts.MaxPairs, func(p Pair) string { return p.Dir })
	slices.SortFunc(pairs, func(a, b Pair) int {
		if c := strings.Compare(a.Dir, b.Dir); c != 0 {
			return c
		}
		return strings.Compare(a.Ecosystem, b.Ecosystem)
	})
	slices.Sort(rep.Unknown)
	return pairs, rep, nil
}

// askedFor splits the asked-for ecosystems into those there is something to
// look for and those unknown, each once.
func askedFor(asked []string, shipped map[string]Pair) (want, unknown []string) {
	for _, e := range asked {
		if _, ok := shipped[e]; !ok || !walk.Known(e) {
			if !slices.Contains(unknown, e) {
				unknown = append(unknown, e)
			}
			continue
		}
		if !slices.Contains(want, e) {
			want = append(want, e)
		}
	}
	return want, unknown
}

// pairAt is the shipped pair base in dir, with its override's command.
func pairAt(base Pair, dir string, overrides map[string][]string) Pair {
	p := base.clone()
	p.Dir = dir
	if o := overrides[p.Ecosystem]; len(o) > 0 {
		p.Command = slices.Clone(o)
	}
	return p
}
