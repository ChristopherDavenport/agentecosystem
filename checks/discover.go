package checks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/ChristopherDavenport/agentworkspace"

	"github.com/ChristopherDavenport/agentecosystem/internal/walk"
)

// Options says which checks Discover derives and how far it looks.
type Options struct {
	// Enabled are the ecosystems to derive checks for, by the names of
	// Shipped. Empty, or "all" among them, is every shipped ecosystem.
	Enabled []string
	// Kinds restricts the checks to these kinds ("test", "vet"). Empty
	// is every kind.
	Kinds []string
	// MaxDepth, MaxDirs, MaxEntries and Skip bound the walk as lsp's
	// DiscoverOptions do (defaults 4, 5000, MaxDirs*64, and the usual
	// vendored and generated directories).
	MaxDepth, MaxDirs, MaxEntries int
	Skip                          []string
	// MaxChecks is how many checks are returned. Default 32.
	MaxChecks int
}

// Report says what Discover left out or could not do.
type Report struct {
	DirsCut    bool `json:"dirsCut,omitempty"`
	EntriesCut bool `json:"entriesCut,omitempty"`
	// ChecksCut is true when more checks were found than MaxChecks.
	ChecksCut bool `json:"checksCut,omitempty"`
	// Unknown lists the asked-for ecosystems with no shipped checks.
	Unknown []string `json:"unknown,omitempty"`
}

// A Derived is a Default made for one project directory.
type Derived struct {
	// Name is the check's name: <ecosystem>-<kind> for a project at the
	// root, <ecosystem>-<kind>-<directory> otherwise, matching
	// ^[a-z][a-z0-9_-]{0,31}$ and unique among the derived checks. It is
	// stable for the same tree.
	Name      string `json:"name"`
	Ecosystem string `json:"ecosystem"`
	// Dir is the project's directory relative to the tree's root; ""
	// is the root. It is a name from the project's tree: untrusted text.
	Dir string `json:"dir"`
	// Default is the ecosystem's default with every command's Dir under
	// Dir and the restore patterns moved under Dir where the pattern
	// grammar allows.
	Default Default `json:"default"`
	// Notes say where the result is wider than the project: a restore
	// pattern that matches at any depth cannot be limited to a directory,
	// so it stays as it is and also restores test files outside Dir.
	Notes []string `json:"notes,omitempty"`
}

var nameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// Discover finds the projects of the tree by their marker files, as
// package lsp does (the same markers, walk and bounds; a Go project is
// every directory with a go.mod, whether or not a go.work names it, since
// `go test ./...` from the root covers only the root's module), and
// returns the check of each of the enabled ecosystems and kinds, ordered
// by directory, ecosystem and kind.
//
// It reads directories alone, follows no symbolic link to a directory,
// reads no file, and runs nothing. The caller gives the tree: the working
// tree, or the pinned one.
func Discover(ctx context.Context, fsys fs.FS, opts Options) ([]Derived, Report, error) {
	var rep Report
	if opts.MaxChecks <= 0 {
		opts.MaxChecks = 32
	}
	shipped := Shipped()
	var want []string
	enabled := opts.Enabled
	if len(enabled) == 0 || slices.Contains(enabled, "all") {
		enabled = slices.Sorted(maps.Keys(shipped))
	}
	for _, e := range enabled {
		if e == "all" {
			continue
		}
		if _, ok := shipped[e]; !ok || !walk.Known(e) {
			if !slices.Contains(rep.Unknown, e) {
				rep.Unknown = append(rep.Unknown, e)
			}
			continue
		}
		if !slices.Contains(want, e) {
			want = append(want, e)
		}
	}
	slices.Sort(rep.Unknown)
	if len(want) == 0 {
		return nil, rep, nil
	}
	found, wrep, err := walk.Walk(ctx, fsys, want, walk.Options{MaxDepth: opts.MaxDepth, MaxDirs: opts.MaxDirs, MaxEntries: opts.MaxEntries, Skip: opts.Skip})
	rep.DirsCut, rep.EntriesCut = wrep.DirsCut, wrep.EntriesCut
	if err != nil {
		return nil, rep, err
	}

	type item struct {
		eco, dir string
		def      Default
	}
	var items []item
	for _, eco := range want {
		for _, dir := range found[eco] {
			for _, d := range shipped[eco] {
				if len(opts.Kinds) > 0 && !slices.Contains(opts.Kinds, d.Kind) {
					continue
				}
				items = append(items, item{eco, dir, d})
			}
		}
	}
	slices.SortStableFunc(items, func(a, b item) int {
		if c := strings.Compare(a.dir, b.dir); c != 0 {
			return c
		}
		if c := strings.Compare(a.eco, b.eco); c != 0 {
			return c
		}
		return strings.Compare(a.def.Kind, b.def.Kind)
	})
	if len(items) > opts.MaxChecks {
		items = items[:opts.MaxChecks]
		rep.ChecksCut = true
	}

	used := map[string]bool{}
	out := make([]Derived, 0, len(items))
	for _, it := range items {
		def, notes := moveTo(it.def, it.dir)
		if it.eco == "go" {
			notes = append(notes, goExtras(fsys, it.dir, it.def.Kind, &def)...)
		}
		out = append(out, Derived{
			Name:      uniqueName(it.eco, it.def.Kind, it.dir, used),
			Ecosystem: it.eco,
			Dir:       it.dir,
			Default:   def,
			Notes:     notes,
		})
	}
	return out, rep, nil
}

// moveTo makes the default of the root the default of dir.
func moveTo(d Default, dir string) (Default, []string) {
	if dir == "" {
		return d, nil
	}
	join := func(c agentworkspace.PlanCommand) agentworkspace.PlanCommand {
		c.Dir = path.Join(dir, c.Dir)
		if c.Env != nil {
			c.Env = maps.Clone(c.Env)
		}
		c.Argv = slices.Clone(c.Argv)
		return c
	}
	p := d.Plan
	p.Run = mapCmds(p.Run, join)
	p.Build = mapCmds(p.Build, join)
	if p.Baseline != nil {
		b := *p.Baseline
		b.Build = mapCmds(b.Build, join)
		p.Baseline = &b
	}
	var notes []string
	move := func(patterns []string) []string {
		var out []string
		for _, pat := range patterns {
			moved, wide := movePattern(pat, dir)
			out = append(out, moved)
			if wide {
				notes = append(notes, fmt.Sprintf("restore pattern %q matches at any depth, so it cannot be limited to %s and also restores matching files outside it", pat, dir))
			}
		}
		return out
	}
	p.Restore = move(p.Restore)
	p.Remove = slices.Clone(p.Remove)
	d.Manifests = mapStrings(d.Manifests, func(m string) string { return path.Join(dir, m) })
	d.Tests = slices.Clone(d.Tests)
	if len(d.Tests) > 0 {
		d.Tests = p.Restore // the same patterns, moved the same way
	}
	d.Plan = p
	return d, notes
}

func mapCmds(cs []agentworkspace.PlanCommand, f func(agentworkspace.PlanCommand) agentworkspace.PlanCommand) []agentworkspace.PlanCommand {
	if cs == nil {
		return nil
	}
	out := make([]agentworkspace.PlanCommand, len(cs))
	for i, c := range cs {
		out[i] = f(c)
	}
	return out
}

// movePattern puts a restore pattern under dir when the grammar of
// agentworkspace.ParseRestore can say it: a literal path or dir/**.
// A pattern that matches at any depth (**/name, **/glob, **/dir/**) would
// need a wildcard in the middle of a path, which the grammar refuses, so
// it is kept as it is and wide is true.
func movePattern(pat, dir string) (moved string, wide bool) {
	rp, err := agentworkspace.ParseRestore(pat)
	if err != nil {
		return pat, true
	}
	if _, anchored := rp.Anchor(); !anchored {
		return pat, true
	}
	cand := dir + "/" + pat
	if _, err := agentworkspace.ParseRestore(cand); err != nil {
		return pat, true // a directory name the grammar cannot take
	}
	return cand, false
}

func slug(dir string) string {
	var b strings.Builder
	dash := true
	for _, r := range strings.ToLower(dir) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
			dash = false
		} else if !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func shortHash(s string, n int) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])[:n]
}

// uniqueName makes the check's name: readable, within the name grammar,
// stable, and not in used. A name that is too long, or was taken, gets a
// short hash of the directory.
func uniqueName(eco, kind, dir string, used map[string]bool) string {
	base := eco + "-" + kind
	if s := slug(dir); dir != "" {
		if s == "" {
			s = "dir"
		}
		base += "-" + s
	}
	name := base
	hashed := false
	if len(name) > 32 {
		name = fit(base, shortHash(dir, 8))
		hashed = true
	}
	for used[name] || !nameRE.MatchString(name) {
		if !hashed {
			name = fit(base, shortHash(dir, 6))
			hashed = true
			continue
		}
		name = fit(base, shortHash(name+dir, 8))
	}
	used[name] = true
	return name
}

// fit joins base and a suffix with "-", cutting base so the result is at
// most 32 bytes.
func fit(base, suffix string) string {
	room := 32 - len(suffix) - 1
	if len(base) > room {
		base = strings.TrimRight(base[:room], "-_")
	}
	return base + "-" + suffix
}

func mapStrings(in []string, f func(string) string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = f(s)
	}
	return out
}

// goExtras adds to a Go check what depends on the tree: the files that
// must stay absent when the person's tree has none (a go.work or a vendor
// directory the model adds can change which code the tests build
// against), and, for the test check, the tests the person's files
// declare.
func goExtras(fsys fs.FS, dir, kind string, d *Default) (notes []string) {
	absent := func(name string) bool {
		_, err := fs.Stat(fsys, name)
		return errors.Is(err, fs.ErrNotExist)
	}
	for _, f := range []string{"go.work", "go.work.sum"} {
		if absent(f) {
			d.Plan.Remove = append(d.Plan.Remove, f)
		}
	}
	vendor := path.Join(dir, "vendor")
	if absent(vendor) {
		pat := vendor + "/**"
		if _, err := agentworkspace.ParseRestore(pat); err == nil {
			d.Plan.Remove = append(d.Plan.Remove, pat)
		} else {
			notes = append(notes, fmt.Sprintf("a vendor directory cannot be kept out of %s: the pattern grammar refuses its name", dir))
		}
	}
	if kind == "test" {
		d.Expect, d.ExpectNotes = expectedTests(fsys, dir)
	}
	return notes
}
