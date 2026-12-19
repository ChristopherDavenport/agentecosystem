package lsp

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/ChristopherDavenport/agentworkspace"
)

// DiscoverOptions says what Discover looks for and how far it looks.
type DiscoverOptions struct {
	// Ecosystems are the ecosystems to look for, by the names Shipped
	// uses. Empty looks for none, so a caller must choose.
	Ecosystems []string
	// MaxDepth is how many directories below the root are visited.
	// Default 4.
	MaxDepth int
	// MaxDirs is how many directories are visited in all. Default 5000.
	MaxDirs int
	// MaxEntries is how many directory entries are read in all, so one
	// directory of millions of files cannot stall the walk. Default
	// MaxDirs*64.
	MaxEntries int
	// MaxPairs is how many pairs are returned. Default 16.
	MaxPairs int
	// Skip names directories that are not entered. Default .git,
	// node_modules, vendor, target, dist, build, .venv, venv and
	// __pycache__. A name starting with "." is always skipped.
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

const maxGoWorkBytes = 64 << 10

var defaultSkip = []string{".git", "node_modules", "vendor", "target", "dist", "build", ".venv", "venv", "__pycache__"}

// markers lists, for each ecosystem, the marker files in order of
// preference; a directory has the ecosystem when it holds the first of
// them that exists.
var markers = map[string][]string{
	"go":         {"go.mod"},
	"rust":       {"Cargo.toml"},
	"typescript": {"tsconfig.json", "package.json"},
	"python":     {"pyproject.toml", "setup.py", "requirements.txt"},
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
// The walk reads directories through ws.FS() alone, never follows a
// symbolic link to a directory, and reads no file but go.work, which it
// reads up to 64 KiB. Nothing is started.
func Discover(ctx context.Context, ws agentworkspace.Workspace, opts DiscoverOptions) ([]Pair, DiscoverReport, error) {
	var rep DiscoverReport
	if opts.MaxDepth <= 0 {
		opts.MaxDepth = 4
	}
	if opts.MaxDirs <= 0 {
		opts.MaxDirs = 5000
	}
	if opts.MaxEntries <= 0 {
		opts.MaxEntries = opts.MaxDirs * 64
	}
	if opts.MaxPairs <= 0 {
		opts.MaxPairs = 16
	}
	skip := opts.Skip
	if skip == nil {
		skip = defaultSkip
	}
	shipped := Shipped()
	var want []string
	for _, e := range opts.Ecosystems {
		if _, ok := shipped[e]; !ok || markers[e] == nil {
			if !slices.Contains(rep.Unknown, e) {
				rep.Unknown = append(rep.Unknown, e)
			}
			continue
		}
		if !slices.Contains(want, e) {
			want = append(want, e)
		}
	}
	if len(want) == 0 {
		return nil, rep, nil
	}

	fsys := ws.FS()
	found := map[string][]string{} // ecosystem -> directories, in walk order
	visited, entriesRead := 0, 0
	var walk func(dir string, depth int, claimed map[string]bool) error
	walk = func(dir string, depth int, claimed map[string]bool) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if visited >= opts.MaxDirs || rep.EntriesCut {
			rep.DirsCut = true
			return nil
		}
		visited++
		name := dir
		if name == "" {
			name = "."
		}
		entries, cut, err := readEntries(fsys, name, opts.MaxEntries-entriesRead)
		entriesRead += len(entries)
		if cut {
			rep.EntriesCut, rep.DirsCut = true, true
		}
		if err != nil {
			if dir == "" {
				return err
			}
			return nil // a directory that cannot be read is passed over
		}
		files := map[string]bool{}
		for _, e := range entries {
			if e.Type().IsRegular() {
				files[e.Name()] = true
			}
		}
		next, copied := claimed, false
		for _, eco := range want {
			if eco == "go" {
				if files["go.mod"] {
					found[eco] = append(found[eco], dir)
				}
				continue
			}
			for _, mk := range markers[eco] {
				if !files[mk] {
					continue
				}
				if !claimed[eco] {
					found[eco] = append(found[eco], dir)
					if !copied {
						next, copied = cloneSet(claimed), true
					}
					next[eco] = true
				}
				break
			}
		}
		for _, e := range entries {
			if rep.EntriesCut {
				break
			}
			if !e.IsDir() { // a symbolic link to a directory is not IsDir
				continue
			}
			n := e.Name()
			if strings.HasPrefix(n, ".") || slices.Contains(skip, n) {
				continue
			}
			if depth >= opts.MaxDepth {
				rep.DirsCut = true
				continue
			}
			if err := walk(path.Join(dir, n), depth+1, next); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk("", 0, map[string]bool{}); err != nil {
		return nil, rep, err
	}

	if slices.Contains(want, "go") {
		var note string
		found["go"], note = applyGoWork(fsys, found["go"])
		if note != "" {
			rep.Notes = append(rep.Notes, note)
		}
	}

	var pairs []Pair
	for _, eco := range want {
		base := shipped[eco]
		for _, dir := range found[eco] {
			p := base
			p.Dir = dir
			p.Command = slices.Clone(base.Command)
			p.Globs = slices.Clone(base.Globs)
			if o := opts.Overrides[eco]; len(o) > 0 {
				p.Command = slices.Clone(o)
			}
			pairs = append(pairs, p)
		}
	}
	slices.SortFunc(pairs, func(a, b Pair) int {
		if c := strings.Compare(a.Dir, b.Dir); c != 0 {
			return c
		}
		return strings.Compare(a.Ecosystem, b.Ecosystem)
	})
	if len(pairs) > opts.MaxPairs {
		pairs = pairs[:opts.MaxPairs]
		rep.PairsCut = true
	}
	slices.Sort(rep.Unknown)
	return pairs, rep, nil
}

func cloneSet(m map[string]bool) map[string]bool {
	out := make(map[string]bool, len(m)+1)
	for k, v := range m {
		out[k] = v
	}
	return out
}

// applyGoWork replaces the modules a go.work at the root names with one
// pair at the root. Directories are those holding a go.mod. A go.work
// that is larger than the read cap, or that cannot be parsed, is ignored
// (each module keeps its own pair) and the note says so.
func applyGoWork(fsys fs.FS, dirs []string) ([]string, string) {
	f, err := fsys.Open("go.work")
	if err != nil {
		return dirs, ""
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return dirs, ""
	}
	data, err := io.ReadAll(io.LimitReader(f, maxGoWorkBytes+1))
	if err != nil {
		return dirs, "go.work was ignored: it could not be read"
	}
	if len(data) > maxGoWorkBytes {
		return dirs, fmt.Sprintf("go.work was ignored: it is larger than %d bytes, so each module has its own pair", maxGoWorkBytes)
	}
	used, err := parseGoWorkUse(bytes.NewReader(data))
	if err != nil {
		return dirs, "go.work was ignored: it could not be read as lines of text"
	}
	if len(used) == 0 {
		return dirs, ""
	}
	var out []string
	named := false
	for _, d := range dirs {
		if used[d] {
			named = true
			continue
		}
		out = append(out, d)
	}
	if named {
		out = append(out, "")
	}
	return out, ""
}

// readEntries reads a directory's entries in batches, sorted by name,
// at most limit of them. It says whether it stopped short of the end.
func readEntries(fsys fs.FS, name string, limit int) (entries []fs.DirEntry, cut bool, err error) {
	if limit <= 0 {
		return nil, true, nil
	}
	f, err := fsys.Open(name)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	d, ok := f.(fs.ReadDirFile)
	if !ok {
		// No batches: read it whole and count after the fact.
		all, err := fs.ReadDir(fsys, name)
		if err != nil {
			return nil, false, err
		}
		sortEntries(all)
		if len(all) > limit {
			all, cut = all[:limit], true
		}
		return all, cut, nil
	}
	for {
		n := min(discoverBatch, limit-len(entries))
		batch, err := d.ReadDir(n)
		entries = append(entries, batch...)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, false, err
		}
		if len(entries) >= limit {
			// Stopped at the limit; there may be nothing more.
			if more, err := d.ReadDir(1); len(more) > 0 && err == nil {
				cut = true
			}
			break
		}
	}
	sortEntries(entries)
	return entries, cut, nil
}

func sortEntries(entries []fs.DirEntry) {
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
}

const discoverBatch = 256

// parseGoWorkUse reads the directories a go.work's use directives name,
// as cleaned relative paths ("" for the root). It is tolerant: lines it
// does not understand are skipped, and so are paths that leave the
// root.
func parseGoWorkUse(r io.Reader) (map[string]bool, error) {
	used := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if i := strings.Index(s, "//"); i >= 0 {
			s = strings.TrimSpace(s[:i])
		}
		s = strings.Trim(s, "\"`")
		if s == "" {
			return
		}
		c := path.Clean(s)
		if c == "." {
			c = ""
		}
		if path.IsAbs(c) || c == ".." || strings.HasPrefix(c, "../") {
			return
		}
		used[c] = true
	}
	inBlock := false
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 4096), maxGoWorkBytes)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if i := strings.Index(line, "//"); i == 0 {
			continue
		}
		switch {
		case inBlock:
			if strings.HasPrefix(line, ")") {
				inBlock = false
				continue
			}
			add(line)
		case strings.HasPrefix(line, "use"):
			rest := strings.TrimSpace(strings.TrimPrefix(line, "use"))
			if strings.HasPrefix(rest, "(") {
				rest = strings.TrimSpace(strings.TrimPrefix(rest, "("))
				if rest == "" || strings.HasPrefix(rest, "//") {
					inBlock = true
					continue
				}
				if strings.HasSuffix(rest, ")") { // use ( ./a )
					add(strings.TrimSuffix(rest, ")"))
					continue
				}
				inBlock = true
				add(rest)
				continue
			}
			add(rest)
		}
	}
	return used, sc.Err()
}
