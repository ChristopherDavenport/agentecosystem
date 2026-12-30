package checks

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/ChristopherDavenport/agentworkspace"

	"github.com/ChristopherDavenport/agentecosystem/internal/naming"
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
	// DiscoverOptions do (defaults 12, 5000, MaxDirs*64, and the usual
	// vendored and generated directories).
	MaxDepth, MaxDirs, MaxEntries int
	Skip                          []string
	// MaxChecks is how many checks are returned, those of the least deep
	// directories. Default 32.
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
	// Skipped names the projects that were found and get no check, each with
	// its directory and why. At most 32 of Node's, and of Python's, are listed,
	// each with a last line for the rest. The directory names are untrusted
	// project text.
	Skipped []string `json:"skipped,omitempty"`
}

// A Derived is a Default made for one project directory.
type Derived struct {
	// Name is the check's name: <ecosystem>-<kind> for a project at the
	// root, <ecosystem>-<kind>-<directory> otherwise, matching
	// ^[a-z][a-z0-9_-]{0,31}$ and unique among those of one Discover. It is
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
// A Node project is found by its package.json instead, and one with a
// lockfile of its own is a project wherever it is. A Python project gets a
// check when it is a uv project whose uv.lock holds pytest. rep.Skipped says
// which get none.
//
// It follows no symbolic link to a directory but one agentworkspace.FollowsDir
// says a walk enters, whose project is named by the link, reads only the manifests,
// lockfiles and test files it needs, each within a bound, and runs nothing.
// The caller gives the tree: the working tree, or the pinned one.
func Discover(ctx context.Context, fsys fs.FS, opts Options) ([]Derived, Report, error) {
	var rep Report
	if opts.MaxChecks <= 0 {
		opts.MaxChecks = 32
	}
	shipped := Shipped()
	want := enabledIn(shipped, opts.Enabled, &rep)
	if len(want) == 0 {
		return nil, rep, nil
	}
	found, wrep, err := walk.Walk(ctx, fsys, want, walk.Options{MaxDepth: opts.MaxDepth, MaxDirs: opts.MaxDirs, MaxEntries: opts.MaxEntries, Skip: opts.Skip})
	rep.DirsCut, rep.EntriesCut = wrep.DirsCut, wrep.EntriesCut
	if err != nil {
		return nil, rep, err
	}

	var items []item
	for _, eco := range want {
		if eco == "typescript" {
			if !opts.wants("test") {
				continue
			}
			node, err := nodeChecks(ctx, newNodeTree(fsys), found[eco], walk.Options{MaxDepth: opts.MaxDepth, MaxDirs: opts.MaxDirs, MaxEntries: opts.MaxEntries, Skip: opts.Skip}, &rep)
			if err != nil {
				return nil, rep, err
			}
			for _, c := range node {
				items = append(items, item{eco: eco, dir: c.dir, def: c.def, made: true, notes: c.notes})
			}
			continue
		}
		var skipped [][2]string
		for _, dir := range found[eco] {
			why := ""
			switch {
			case eco == "go" && len(found[eco]) > 1 && !hasGoFile(ctx, fsys, dir):
				// The only module may be a new one, about to get its first.
				why = "it is one of several modules and holds no Go file"
			case eco == "python" && opts.wants("test"):
				why = pythonSkip(fsys, dir)
			}
			if why != "" {
				skipped = append(skipped, [2]string{dir, why})
				continue
			}
			items = opts.items(items, eco, dir, shipped[eco])
		}
		rep.skip(skipped)
	}
	return derive(fsys, items, opts.MaxChecks, &rep), rep, nil
}

// enabledIn are the ecosystems asked for that have checks and marker files, and
// rep.Unknown lists the others.
func enabledIn(shipped map[string][]Default, enabled []string, rep *Report) []string {
	if len(enabled) == 0 || slices.Contains(enabled, "all") {
		enabled = slices.Sorted(maps.Keys(shipped))
	}
	var want []string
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
	return want
}

// wants says whether a check of the kind is asked for.
func (o Options) wants(kind string) bool {
	return len(o.Kinds) == 0 || slices.Contains(o.Kinds, kind)
}

// An item is a check still to be made Derived.
type item struct {
	eco, dir string
	def      Default
	// made says def is already the project's own, with these notes.
	made  bool
	notes []string
}

// items appends to items the defaults asked for, of eco's project in dir.
func (o Options) items(items []item, eco, dir string, defs []Default) []item {
	for _, d := range defs {
		if o.wants(d.Kind) {
			items = append(items, item{eco: eco, dir: dir, def: d})
		}
	}
	return items
}

// derive makes the items Derived, ordered by directory, ecosystem and kind, and
// named apart from each other. When limit is not zero it makes the limit least deep.
func derive(fsys fs.FS, items []item, limit int, rep *Report) []Derived {
	if limit > 0 {
		items, rep.ChecksCut = walk.Shallowest(items, limit, func(it item) string { return it.dir })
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

	used := map[string]bool{}
	out := make([]Derived, 0, len(items))
	for _, it := range items {
		def, notes := it.def, it.notes
		if !it.made {
			def, notes = moveTo(it.def, it.dir)
			switch it.eco {
			case "go":
				notes = append(notes, goExtras(fsys, it.dir, it.def.Kind, &def)...)
			case "rust":
				notes = append(notes, rustExtras(fsys, it.dir, it.def.Kind, &def)...)
			case "python":
				notes = append(notes, pythonExtras(fsys, it.dir, &def)...)
			}
		}
		out = append(out, Derived{
			Name:      uniqueName(it.eco, it.def.Kind, it.dir, used),
			Ecosystem: it.eco,
			Dir:       it.dir,
			Default:   def,
			Notes:     notes,
		})
	}
	return out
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
	d.Setup = mapCmds(d.Setup, join)
	d.Unproven = slices.Clone(d.Unproven)
	if p.Baseline != nil {
		b := *p.Baseline
		b.Build = mapCmds(b.Build, join)
		p.Baseline = &b
	}
	var notes []string
	move := func(patterns []string) []string {
		var out []string
		for _, pat := range patterns {
			moved, wide := naming.MovePattern(pat, dir)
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

// uniqueName makes the check's name: readable, within the name grammar,
// stable, and not in used. A name that is too long, or was taken, gets a
// short hash of the directory.
func uniqueName(eco, kind, dir string, used map[string]bool) string {
	base := eco + "-" + kind
	if s := naming.Slug(dir); dir != "" {
		if s == "" {
			s = "dir"
		}
		base += "-" + s
	}
	name := base
	hashed := false
	if len(name) > 32 {
		name = naming.Fit(base, naming.ShortHash(dir, 8), 32)
		hashed = true
	}
	for used[name] || !nameRE.MatchString(name) {
		if !hashed {
			name = naming.Fit(base, naming.ShortHash(dir, 6), 32)
			hashed = true
			continue
		}
		name = naming.Fit(base, naming.ShortHash(name+dir, 8), 32)
	}
	used[name] = true
	return name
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

// repoTop is the outermost repository a project directory is in: the
// top-most directory from the tree's root down to dir that holds an entry
// named .git. found is false when none is seen on the way, as in a tree
// without git or one that does not show it.
//
// A tool reads files in every directory above a project, and a check may
// name none above this one: a place that holds several repositories refuses
// a whole plan whose literal or dir/** pattern lies in none of them, and what
// is in no repository is not carried into a run.
func repoTop(fsys fs.FS, dir string) (top string, found bool) {
	rest := dir
	for {
		if _, err := fs.Stat(fsys, path.Join(top, ".git")); err == nil {
			return top, true
		}
		if rest == "" {
			return "", false
		}
		var next string
		next, rest, _ = strings.Cut(rest, "/")
		top = path.Join(top, next)
	}
}

// upTo are dir and each directory above it, up to top.
func upTo(dir, top string) []string {
	out := []string{dir}
	for dir != top && dir != "" {
		if dir = path.Dir(dir); dir == "." {
			dir = ""
		}
		out = append(out, dir)
	}
	return out
}

// hasGoFile says whether a module holds a Go file of its own: go test fails in
// one that does not. It is taken to where the search is cut or cannot be made. The
// search passes over what go does, and not build, dist or target, which go reads.
func hasGoFile(ctx context.Context, fsys fs.FS, dir string) bool {
	found := false
	rep, err := walk.DirsFrom(ctx, fsys, dir, walk.Options{Skip: []string{"vendor", "testdata"}}, func(d string, entries []fs.DirEntry) bool {
		nested := d != dir && slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.Name() == "go.mod" })
		if found || nested || strings.HasPrefix(path.Base(d), "_") {
			return false
		}
		found = slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.Type().IsRegular() && path.Ext(e.Name()) == ".go" })
		return !found
	})
	return found || err != nil || rep.DirsCut
}

// goExtras adds to a Go check what depends on the tree: the files that
// must stay absent when the person's tree has none (a go.work or a vendor
// directory the model adds can change which code the tests build
// against), and, for the test check, the tests the person's files
// declare. Go looks for go.work in every parent, so it is each directory up
// to the repository's top, or the tree's root alone where no repository is
// seen; one the tree has is a manifest.
func goExtras(fsys fs.FS, dir, kind string, d *Default) (notes []string) {
	absent := func(name string) bool {
		_, err := fs.Stat(fsys, name)
		return errors.Is(err, fs.ErrNotExist)
	}

	levels := []string{""}
	if top, found := repoTop(fsys, dir); found {
		levels = upTo(dir, top)
	}
	for _, up := range levels {
		refused := false
		for _, f := range []string{"go.work", "go.work.sum"} {
			name := path.Join(up, f)
			switch _, err := agentworkspace.ParseRestore(name); {
			case !absent(name):
				d.Manifests = append(d.Manifests, name)
			case err == nil:
				d.Plan.Remove = append(d.Plan.Remove, name)
			default:
				refused = true
			}
		}
		if refused {
			notes = append(notes, fmt.Sprintf("a go.work cannot be kept out of %s: the pattern grammar refuses its name", up))
		}
	}
	vendor := path.Join(dir, "vendor")
	if absent(vendor) {
		// The bare name too: a symbolic link called vendor is what the tree
		// holds, not the files read through it.
		pat := vendor + "/**"
		if _, err := agentworkspace.ParseRestore(pat); err == nil {
			d.Plan.Remove = append(d.Plan.Remove, vendor, pat)
		} else {
			notes = append(notes, fmt.Sprintf("a vendor directory cannot be kept out of %s: the pattern grammar refuses its name", dir))
		}
	}
	if kind == "test" {
		d.Expect, d.ExpectNotes = expectedTests(fsys, dir)
	}
	return notes
}

// rustExtras adds to a Rust check what depends on the tree.
//
// What the person's tree has not must stay absent, and what it has is a
// manifest, so that a change to it is shown:
//
//   - .cargo/config.toml (or config), which cargo reads, and
//     rust-toolchain.toml (or rust-toolchain), which rustup reads, in the
//     project's directory and in each one above it: a runner that runs
//     nothing, a toolchain that is a path. Above is up to the repository's
//     top (repoTop), or the tree's root where none is seen. A literal path is
//     looked up through links, and .cargo itself is kept out too where it is
//     no link already, so that a link added there goes. A literal matches no
//     directory, only a file or a link.
//   - Cargo.toml and Cargo.lock above the project: a workspace there, with
//     its profiles and patches, changes the build.
//
// The project's target directory is always removed, whether or not the tree
// derived from has one: that is a working tree, where an ignored target
// usually is. A run holds only what git does not ignore, so all that is lost
// is a project that keeps source in a directory cargo writes to. Cargo
// tells by time whether a binary is up to date, so one built before the
// person's tests were laid back can be run in place of them.
//
// Every Cargo.toml found in the project is a manifest, since it says what
// is built and tested, and so is the build.rs beside it, there or not. A
// build script can rewrite the person's tests before they are compiled:
// that is not prevented here, only shown.
func rustExtras(fsys fs.FS, dir, kind string, d *Default) (notes []string) {
	shown := map[string]bool{}
	for _, m := range d.Manifests {
		shown[m] = true
	}
	show := func(names ...string) {
		for _, n := range names {
			if !shown[n] {
				shown[n] = true
				d.Manifests = append(d.Manifests, n)
			}
		}
	}
	var refused []string
	keepOut := func(at string, patterns ...string) {
		for _, p := range patterns {
			if _, err := agentworkspace.ParseRestore(p); err == nil {
				d.Plan.Remove = append(d.Plan.Remove, p)
			} else if !slices.Contains(refused, at) {
				refused = append(refused, at)
			}
		}
	}
	settle := func(at, name string) {
		switch _, err := fs.Stat(fsys, name); {
		case err == nil:
			show(name)
		case errors.Is(err, fs.ErrNotExist):
			keepOut(at, name)
		}
	}

	top, _ := repoTop(fsys, dir) // "" where none is seen
	for _, up := range upTo(dir, top) {
		cargo := path.Join(up, ".cargo")
		if e, known := treeEntry(fsys, up, ".cargo"); known && (e == nil || e.IsDir()) {
			keepOut(up, cargo)
		} else if known {
			show(cargo)
		}
		for _, f := range []string{".cargo/config.toml", ".cargo/config", "rust-toolchain.toml", "rust-toolchain"} {
			settle(up, path.Join(up, f))
		}
		if up != dir {
			settle(up, path.Join(up, "Cargo.toml"))
			settle(up, path.Join(up, "Cargo.lock"))
		}
	}

	target := path.Join(dir, "target")
	keepOut(dir, target, target+"/**")
	for _, at := range refused {
		notes = append(notes, fmt.Sprintf("cargo and rustup settings and build output cannot be kept out of %s: the pattern grammar refuses its name", at))
	}

	found, cut := cargoDirs(fsys, dir)
	for _, p := range found {
		show(path.Join(p, "Cargo.toml"), path.Join(p, "build.rs"))
	}
	if cut {
		notes = append(notes, fmt.Sprintf("the project was not searched to its end for Cargo.toml files (at most %d are kept), so a change to another one, or to its build.rs, is not shown", maxShownManifests))
	}
	if kind == "test" {
		var more []string
		d.Expect, more, d.ExpectNotes = rustExpectedTests(fsys, dir, found)
		// A manifest can name a file above the repository.
		for _, name := range more {
			at := path.Dir(name)
			if at == "." {
				at = ""
			}
			if at == top || !slices.Contains(upTo(top, ""), at) {
				show(name)
			}
		}
	}
	return notes
}

// treeEntry is what a directory of the tree holds under a name, a symbolic
// link not followed: nil when it holds nothing of the name. known is false
// when the directory cannot be read through, and nothing can be said.
func treeEntry(fsys fs.FS, dir, name string) (entry fs.DirEntry, known bool) {
	if dir == "" {
		dir = "."
	}
	list, cut, err := walk.ReadEntries(fsys, dir, maxScanEntries)
	if err != nil {
		return nil, false
	}
	for _, e := range list {
		if e.Name() == name {
			return e, true
		}
	}
	return nil, !cut
}
