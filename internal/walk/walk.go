// Package walk is the walk over a place's directories that finds each
// ecosystem's marker files. The language servers (package lsp) and the
// checks (package checks) share it, so both name the same projects.
package walk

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

// Options bounds the walk. A zero bound takes its default.
type Options struct {
	// MaxDepth is how many directories below the root are visited. Default 4.
	MaxDepth int
	// MaxDirs is how many directories are visited in all. Default 5000.
	MaxDirs int
	// MaxEntries is how many directory entries are read in all. Default MaxDirs*64.
	MaxEntries int
	// Skip names directories that are not entered; nil takes DefaultSkip.
	// A name starting with "." is always skipped.
	Skip []string
}

// Report says what the walk left out.
type Report struct {
	DirsCut    bool
	EntriesCut bool
	// Cut lists, for Files alone, the directories at or below which a bound
	// on depth or directories left something unentered.
	Cut []string
}

// MaxGoWorkBytes bounds the read of a root go.work.
const MaxGoWorkBytes = 64 << 10

// DefaultSkip are the directory names not entered by default.
var DefaultSkip = []string{".git", "node_modules", "vendor", "target", "dist", "build", ".venv", "venv", "__pycache__"}

// Markers lists, for each ecosystem, the marker files in order of
// preference; a directory has the ecosystem when it holds the first of
// them that exists.
var Markers = map[string][]string{
	"go":         {"go.mod"},
	"rust":       {"Cargo.toml"},
	"typescript": {"tsconfig.json", "package.json"},
	"python":     {"pyproject.toml", "setup.py", "requirements.txt"},
}

// Known says whether the ecosystem has marker files.
func Known(eco string) bool { return Markers[eco] != nil }

// Dirs visits the directories of fsys within opts and calls visit with each
// one it reads and its entries, sorted by name: a directory before its
// subdirectories, subdirectories by name. The root is "". It does not enter
// the names in Skip or those starting with ".", nor follow a symbolic link to
// a directory but one fsys says a walk enters (agentworkspace.FollowsDir), which
// it visits by the link's name; and passes over a directory that cannot be read.
// An error is the context's or the root's.
func Dirs(ctx context.Context, fsys fs.FS, opts Options, visit func(dir string, entries []fs.DirEntry)) (Report, error) {
	return DirsFrom(ctx, fsys, "", opts, func(dir string, entries []fs.DirEntry) bool {
		visit(dir, entries)
		return true
	})
}

// DirsFrom is Dirs from the directory from down, "" for the root, its bound on
// depth counted from there. visit says whether to go below the directory it is
// given. An error is the context's or that of reading from.
func DirsFrom(ctx context.Context, fsys fs.FS, from string, opts Options, visit func(dir string, entries []fs.DirEntry) (enter bool)) (Report, error) {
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
		name := dir
		if name == "" {
			name = "."
		}
		entries, cut, err := ReadEntries(fsys, name, opts.MaxEntries-entriesRead)
		entriesRead += len(entries)
		if cut {
			rep.EntriesCut, rep.DirsCut = true, true
		}
		if err != nil {
			if dir == from {
				return err
			}
			return nil // a directory that cannot be read is passed over
		}
		if !visit(dir, entries) {
			return nil
		}
		for _, e := range entries {
			if rep.EntriesCut {
				break
			}
			n := e.Name()
			if strings.HasPrefix(n, ".") || slices.Contains(skip, n) {
				continue
			}
			if !entered(fsys, path.Join(dir, n), e.Type()) {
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
	err := walk(from, 0)
	return rep, err
}

// entered says whether a walk of fsys goes into name, whose entry has the type
// mode, as a directory: it is one, or a link that fsys follows to one.
func entered(fsys fs.FS, name string, mode fs.FileMode) bool {
	return mode.IsDir() || mode&fs.ModeSymlink != 0 && agentworkspace.FollowsDir(fsys, name)
}

// Within reports whether dir, met after top in the walk of Dirs, is below it.
// The root, "" or ".", holds every other directory. Since a directory's
// subdirectories are visited before anything else, a caller that keeps only
// the top-most directories of a kind need ask this of the last one it kept.
func Within(dir, top string) bool {
	return top == "" || top == "." || strings.HasPrefix(dir, top+"/")
}

// Walk looks through fsys for the markers of the ecosystems in want
// (names Known accepts) and returns the directories that hold one, by
// ecosystem, in walk order. Go: every directory with a go.mod. Rust,
// TypeScript and Python: the top-most directory of a nest only. It walks as
// Dirs does and reads no file.
func Walk(ctx context.Context, fsys fs.FS, want []string, opts Options) (map[string][]string, Report, error) {
	found := map[string][]string{} // ecosystem -> directories, in walk order
	rep, err := Dirs(ctx, fsys, opts, func(dir string, entries []fs.DirEntry) {
		mark(found, want, dir, entries)
	})
	rep.Cut = nil // Files alone says where
	if err != nil {
		return nil, rep, err
	}
	return found, rep, nil
}

// mark adds dir to found for each ecosystem of want whose marker is among
// its entries. It is the one choice of a project's directory, for directories
// met a parent before its subdirectories: every directory for Go, the
// top-most of a nest for the others.
func mark(found map[string][]string, want []string, dir string, entries []fs.DirEntry) {
	files := map[string]bool{}
	for _, e := range entries {
		if e.Type().IsRegular() {
			files[e.Name()] = true
		}
	}
	for _, eco := range want {
		if tops := found[eco]; eco != "go" && len(tops) > 0 && Within(dir, tops[len(tops)-1]) {
			continue
		}
		if slices.ContainsFunc(Markers[eco], func(mk string) bool { return files[mk] }) {
			found[eco] = append(found[eco], dir)
		}
	}
}

// ApplyGoWork replaces the modules a go.work at the root names with one
// pair at the root. Directories are those holding a go.mod. A go.work
// that is larger than the read cap, or that cannot be parsed, is ignored
// (each module keeps its own pair) and the note says so.
func ApplyGoWork(fsys fs.FS, dirs []string) ([]string, string) {
	f, err := fsys.Open("go.work")
	if err != nil {
		return dirs, ""
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return dirs, ""
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxGoWorkBytes+1))
	if err != nil {
		return dirs, "go.work was ignored: it could not be read"
	}
	if len(data) > MaxGoWorkBytes {
		return dirs, fmt.Sprintf("go.work was ignored: it is larger than %d bytes, so each module has its own pair", MaxGoWorkBytes)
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

// ReadEntries reads a directory's entries in batches, sorted by name,
// at most limit of them. It says whether it stopped short of the end.
func ReadEntries(fsys fs.FS, name string, limit int) (entries []fs.DirEntry, cut bool, err error) {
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
		n := min(batch, limit-len(entries))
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

const batch = 256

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
	sc.Buffer(make([]byte, 0, 4096), MaxGoWorkBytes)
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
