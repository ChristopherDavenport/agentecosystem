package checks

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/ChristopherDavenport/agentecosystem/internal/walk"
)

// The list of the tests the person's Rust test files declare: those in the
// tests directory of each package of the workspace, which are restored from
// the pin. Leaving a test out weakens the guard, and is noted. Expecting a
// test that a good run does not report fails a good run, so whatever is not
// sure is left out.

const (
	maxMemberDepth    = 16  // directories below the project
	maxMemberPattern  = 512 // bytes of one member pattern
	maxShownManifests = 500 // Cargo.toml files of a project listed as manifests
)

const rustUnitNote = "Rust's unit tests inside source files are not restored and not expected: they sit in files the run takes as they are now"

type rustListing struct {
	fsys fs.FS
	dir  string // the project's directory

	listed               map[string][]fs.DirEntry
	entries, dirs, files int
	total                int
	stop                 string // why no list can be made

	edition string                     // [workspace.package] edition of the project's manifest
	tests   map[string]map[string]bool // package id -> test -> ignored
	dropped int
	sample  string // a test left out, with its file
	outside string // a module in another file, with the file it is in

	shown []string // files whose change must be shown

	declared      int    // test targets left out as [[test]] declares them
	declaredFirst string // one of them
	left          []string
}

func (l *rustListing) note(format string, args ...any) {
	if len(l.left) < maxExpectNotes {
		l.left = append(l.left, fmt.Sprintf(format, args...))
	}
}

// list reads a directory once, within the bounds.
func (l *rustListing) list(d string) []fs.DirEntry {
	if list, ok := l.listed[d]; ok || l.stop != "" {
		return list
	}
	if l.dirs++; l.dirs > maxScanDirs {
		l.stop = "the project has too many directories"
		return nil
	}
	name := d
	if name == "" {
		name = "."
	}
	list, cut, err := walk.ReadEntries(l.fsys, name, maxScanEntries-l.entries)
	l.entries += len(list)
	switch {
	case cut:
		l.stop = "the project has too many files to read"
		return nil
	case err != nil:
		l.note("%s cannot be read: %v", name, err)
		list = nil
	}
	l.listed[d] = list
	return list
}

// entry is what a directory holds under a name, or nil. A symbolic link is
// neither a directory nor a regular file here, so none is followed.
func (l *rustListing) entry(d, name string) fs.DirEntry {
	list := l.list(d)
	i, ok := slices.BinarySearchFunc(list, name, func(e fs.DirEntry, n string) int { return strings.Compare(e.Name(), n) })
	if !ok {
		return nil
	}
	return list[i]
}

func (l *rustListing) isDir(d, name string) bool {
	e := l.entry(d, name)
	return e != nil && e.IsDir()
}

func (l *rustListing) isFile(d, name string) bool {
	e := l.entry(d, name)
	return e != nil && e.Type().IsRegular()
}

func skippedDir(name string) bool {
	return strings.HasPrefix(name, ".") || slices.Contains(walk.DefaultSkip, name)
}

func (l *rustListing) manifest(d string) (cargoManifest, error) {
	src, err := readBounded(l.fsys, path.Join(d, "Cargo.toml"))
	if err != nil {
		return cargoManifest{}, err
	}
	return parseCargoManifest(src)
}

// rustExpectedTests lists the tests of the integration test targets of a
// Rust project: its own package and the members of its workspace. Each
// Expected.Package is "<package>::<target>", as the cargo-test reader names
// a binary. found are the directories of cargoDirs. It also returns the
// files the manifests name whose change must be shown. When nothing is
// expected, the first note says the guard is off.
func rustExpectedTests(fsys fs.FS, dir string, found []string) (expect []Expected, manifests, notes []string) {
	l := &rustListing{fsys: fsys, dir: dir, listed: map[string][]fs.DirEntry{}, tests: map[string]map[string]bool{}}
	off := func(why string) []string {
		return append([]string{"the guard that the person's tests ran is off: " + why, rustUnitNote}, l.left...)
	}
	root, err := l.manifest(dir)
	if err != nil {
		return nil, nil, off("Cargo.toml cannot be read: " + err.Error())
	}
	l.edition = root.workspaceEdition
	isPackage := root.hasPackage || root.hasProject || root.packageUnread
	if !isPackage && !root.hasWorkspace && !root.workspaceUnread {
		return nil, nil, off("Cargo.toml has neither [package] nor [workspace]")
	}
	if isPackage {
		l.pkg(dir, root)
		l.built(dir, root)
	}
	known := map[string]bool{dir: true}
	if root.workspaceUnread {
		l.note("the workspace is written as an inline table, so its members' tests are not expected")
	}
	for _, m := range l.members(root) {
		known[m] = true
		l.shown = append(l.shown, path.Join(m, "Cargo.toml"), path.Join(m, "build.rs"))
		man, err := l.manifest(m)
		if err != nil {
			l.note("the package in %s is left out: its Cargo.toml cannot be read: %v", m, err)
			continue
		}
		l.pkg(m, man)
		l.built(m, man)
	}
	manifests = l.shown
	if l.stop != "" {
		return nil, manifests, off(l.stop)
	}
	l.nested(found, known)

	for id, set := range l.tests {
		e := Expected{Package: id}
		for name := range set {
			e.Tests = append(e.Tests, name)
		}
		slices.Sort(e.Tests)
		for _, name := range e.Tests {
			if set[name] {
				e.MaySkip = append(e.MaySkip, name)
			}
		}
		expect = append(expect, e)
	}
	slices.SortFunc(expect, func(a, b Expected) int { return strings.Compare(a.Package, b.Package) })

	// The counts go ahead of the single cases, which the bound may cut.
	var counts []string
	if l.declared > 0 {
		counts = append(counts, fmt.Sprintf("%s declared with [[test]] %s not expected, such as %s", counted(l.declared, "test target", "test targets"), pick(l.declared, "is", "are"), l.declaredFirst))
	}
	if l.dropped > 0 {
		why := pick(l.dropped, "its name may keep it out of a run or have it printed otherwise", "their names may keep them out of a run or have them printed otherwise")
		counts = append(counts, fmt.Sprintf("%s not expected, since an attribute, an import or %s, such as %s", counted(l.dropped, "test is", "tests are"), why, l.sample))
	}
	if l.outside != "" {
		counts = append(counts, "modules written in other files are not followed, so tests in them are not expected, such as "+l.outside)
	}
	details := append(counts, l.left...)
	if len(details) > maxExpectNotes {
		details = details[:maxExpectNotes]
	}
	l.left = details
	if len(expect) == 0 {
		return nil, manifests, off("no test in a package's tests directory can be expected")
	}
	return expect, manifests, append([]string{rustUnitNote}, details...)
}

// pkg lists the tests of one package's integration test targets, which
// cargo finds by itself in tests/ unless the manifest says otherwise.
func (l *rustListing) pkg(d string, m cargoManifest) {
	where := d
	if where == "" {
		where = "the root"
	}
	var why string
	switch {
	case m.packageUnread:
		why = "its package is written as an inline table"
	case !m.hasPackage && m.hasProject:
		why = "its Cargo.toml has [project], the old name of [package]"
	case !m.hasPackage:
		why = "its Cargo.toml has no [package]"
	case !isPackageName(m.name):
		why = "its package name cannot be read"
	case m.autotestsOff:
		why = "its Cargo.toml turns autotests off"
	}
	declares := len(m.tests) > 0 || m.testsUnread
	var named, paths map[string]bool
	if why == "" && declares {
		named, paths, why = l.declaredTargets(d, m)
	}
	if why != "" {
		l.note("the package in %s is left out: %s", where, why)
		return
	}
	for _, t := range m.tests {
		if l.declared++; l.declaredFirst == "" {
			l.declaredFirst = m.name + "::" + t.name
		}
	}
	add := func(name, file string) {
		// Cargo finds no target of its own where a declared one has the
		// name or the path.
		if !named[name] && !paths[file] {
			l.target(m.name+"::"+name, file)
		}
	}
	e := l.entry(d, "tests")
	if e == nil {
		return
	}
	tests := path.Join(d, "tests")
	if !e.IsDir() {
		l.note("%s is not a directory, and is not followed", tests)
		return
	}
	for _, e := range l.list(tests) {
		n := e.Name()
		switch {
		case strings.HasPrefix(n, "."): // cargo passes these over
		case e.IsDir():
			if sub := path.Join(tests, n); l.isFile(sub, "main.rs") {
				add(n, path.Join(sub, "main.rs"))
			}
		case !strings.HasSuffix(n, ".rs"):
		case e.Type().IsRegular():
			add(strings.TrimSuffix(n, ".rs"), path.Join(tests, n))
		default:
			l.note("%s is not a regular file, and is not followed", path.Join(tests, n))
		}
		if l.stop != "" {
			return
		}
	}
}

// declaredTargets are the names and files of a package's [[test]] tables,
// or why they do not tell which of the files in tests/ cargo still finds by
// itself: it does that from the 2018 edition on, where one is declared.
func (l *rustListing) declaredTargets(d string, m cargoManifest) (named, paths map[string]bool, why string) {
	edition := m.edition
	if m.editionInherited {
		edition = l.edition
	}
	if m.editionUnread || len(edition) != 4 || strings.Trim(edition, "0123456789") != "" || edition < "2018" {
		return nil, nil, "its Cargo.toml declares test targets with [[test]] and its edition is not known to be 2018 or later"
	}
	const unread = "its [[test]] targets cannot be read"
	if m.testsUnread {
		return nil, nil, unread
	}
	named, paths = map[string]bool{}, map[string]bool{}
	for _, t := range m.tests {
		if t.name == "" {
			return nil, nil, unread
		}
		named[t.name] = true
		if t.path == "" {
			continue
		}
		// A path relative to the package, which may go up and back in.
		file := path.Join(d, t.path)
		if strings.HasPrefix(t.path, "/") || strings.Contains(t.path, `\`) || file == ".." || strings.HasPrefix(file, "../") {
			return nil, nil, unread
		}
		paths[file] = true
	}
	return named, paths, ""
}

func isPackageName(name string) bool {
	return name != "" && len(name) <= maxRustTestName && !slices.ContainsFunc([]byte(name), func(c byte) bool { return !isBareKeyByte(c) })
}

// target adds the tests of one test target's source file.
func (l *rustListing) target(id, file string) {
	if l.files++; l.files > maxTestFiles {
		l.stop = "the project has too many test files"
		return
	}
	src, err := readBounded(l.fsys, file)
	if err != nil {
		l.note("%s was not read: %v", file, err)
		return
	}
	f, err := scanRustTests(src)
	if err != nil {
		l.note("the tests of %s are not expected: %v", file, err)
		return
	}
	if f.dropped > 0 {
		l.dropped += f.dropped
		if l.sample == "" {
			l.sample = file + ": " + f.sample
		}
	}
	if len(f.outside) > 0 && l.outside == "" {
		l.outside = "mod " + f.outside[0] + " in " + file
	}
	for _, t := range f.tests {
		set := l.tests[id]
		if set == nil {
			set = map[string]bool{}
			l.tests[id] = set
		}
		if _, ok := set[t.name]; !ok {
			if l.total++; l.total > maxExpectedNames {
				l.stop = "the project has too many tests"
				return
			}
		}
		set[t.name] = set[t.name] || t.ignored
	}
}

// memberPattern checks a workspace member pattern, and gives the reason
// when it is one the lister does not follow.
func memberPattern(p string) (clean, why string) {
	switch {
	case len(p) > maxMemberPattern:
		return "", "it is too long"
	case strings.HasPrefix(p, "/") || strings.Contains(p, `\`) || slices.Contains(strings.Split(p, "/"), ".."):
		return "", "it is not a path inside the project"
	case strings.Contains(p, "**"):
		return "", "** is not followed"
	case strings.Contains(p, "[!"):
		return "", "[! is not followed"
	}
	clean = path.Clean(p)
	if strings.Count(clean, "/") >= maxMemberDepth {
		return "", "it is too deep"
	}
	for _, seg := range strings.Split(clean, "/") {
		if _, err := path.Match(seg, ""); errors.Is(err, path.ErrBadPattern) {
			return "", "it is not a pattern"
		}
	}
	return clean, ""
}

// members are the directories, sorted, that the workspace's member patterns
// match, that are not excluded and that hold a Cargo.toml. Cargo also makes
// members of path dependencies; those are not chased.
func (l *rustListing) members(root cargoManifest) []string {
	switch {
	case root.membersUnread:
		l.note("the workspace's members cannot be read, so their tests are not expected")
		return nil
	case root.excludeUnread:
		l.note("the workspace's exclude cannot be read, so its members' tests are not expected")
		return nil
	}
	excluded := func(rel string) bool {
		return slices.ContainsFunc(root.exclude, func(x string) bool {
			x = path.Clean(x)
			return x == "." || rel == x || strings.HasPrefix(rel, x+"/")
		})
	}
	found := map[string]bool{}
	steps := 0
	for _, pattern := range root.members {
		clean, why := memberPattern(pattern)
		if why != "" {
			l.beyond(pattern)
			l.note("the workspace member %q is left out: %s", pattern, why)
			continue
		}
		if clean == "." {
			continue // the root's own package
		}
		dirs := []string{l.dir}
		for _, seg := range strings.Split(clean, "/") {
			var next []string
			for _, d := range dirs {
				if !strings.ContainsAny(seg, "*?[") {
					if !skippedDir(seg) && l.isDir(d, seg) {
						next = append(next, path.Join(d, seg))
					}
					continue
				}
				for _, e := range l.list(d) {
					if steps++; steps > maxScanEntries {
						l.stop = "the workspace's member patterns match too much"
						return nil
					}
					if ok, _ := path.Match(seg, e.Name()); ok && e.IsDir() && !skippedDir(e.Name()) {
						next = append(next, path.Join(d, e.Name()))
					}
				}
			}
			dirs = next
		}
		if len(dirs) == 0 && !strings.ContainsAny(clean, "*?[") {
			l.note("the workspace member %q was not found, or is in a directory the lister does not enter", pattern)
		}
		for _, d := range dirs {
			rel := strings.TrimPrefix(strings.TrimPrefix(d, l.dir), "/")
			if !excluded(rel) && l.isFile(d, "Cargo.toml") {
				found[d] = true
			}
		}
	}
	out := make([]string, 0, len(found))
	for d := range found {
		out = append(out, d)
	}
	slices.Sort(out)
	return out
}

// cargoDirs are the directories of a project that hold a Cargo.toml, the
// project's own and the nearest to it first, at most maxShownManifests. cut
// says that there may be more.
func cargoDirs(fsys fs.FS, dir string) (found []string, cut bool) {
	queue := []string{dir}
	entries := 0
	for i := 0; i < len(queue); i++ {
		if i >= maxScanDirs {
			return found, true
		}
		d, name := queue[i], queue[i]
		if name == "" {
			name = "."
		}
		list, short, err := walk.ReadEntries(fsys, name, maxScanEntries-entries)
		entries += len(list)
		cut = cut || short
		if err != nil {
			cut = true
			continue
		}
		for _, e := range list {
			switch n := e.Name(); {
			case e.IsDir():
				// What is under these is not the project's source.
				if n != ".git" && n != "target" && n != "node_modules" {
					queue = append(queue, path.Join(d, n))
				}
			case n == "Cargo.toml":
				if len(found) >= maxShownManifests {
					return found, true
				}
				found = append(found, d)
			}
		}
	}
	return found, cut
}

// nested notes the directories that hold a Cargo.toml and are no package
// the lister read. A test's fixtures and vendored crates are not counted.
func (l *rustListing) nested(found []string, known map[string]bool) {
	count, first := 0, ""
	for _, d := range found {
		rel := strings.TrimPrefix(strings.TrimPrefix(d, l.dir), "/")
		if known[d] || slices.ContainsFunc(strings.Split(rel, "/"), func(n string) bool {
			return rel != "" && (skippedDir(n) || n == "tests" || n == "testdata")
		}) {
			continue
		}
		if count++; first == "" {
			first = d
		}
	}
	if count > 0 {
		l.note("the tests of %s a Cargo.toml are not expected, such as %s: no member pattern takes %s in (a path dependency, which cargo may test all the same, an excluded crate or a project of its own)", counted(count, "directory that holds", "directories that hold"), first, pick(count, "it", "them"))
	}
}

// built adds the build script a manifest names, when it is in the tree.
func (l *rustListing) built(d string, m cargoManifest) {
	if m.build == "" {
		return
	}
	if p := path.Join(d, m.build); p != ".." && !strings.HasPrefix(p, "../") {
		l.shown = append(l.shown, p)
	}
}

// beyond adds the manifest and build script of a member that is named
// beyond the project's directory, and is in the tree.
func (l *rustListing) beyond(pattern string) {
	d := path.Join(l.dir, pattern)
	if strings.HasPrefix(pattern, "/") || strings.ContainsAny(pattern, "*?[") || d == ".." || strings.HasPrefix(d, "../") {
		return
	}
	if d == "." {
		d = ""
	}
	if _, err := fs.Stat(l.fsys, path.Join(d, "Cargo.toml")); err == nil {
		l.shown = append(l.shown, path.Join(d, "Cargo.toml"), path.Join(d, "build.rs"))
	}
}
