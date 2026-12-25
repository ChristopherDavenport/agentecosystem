package checks

import (
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/ChristopherDavenport/agentworkspace"
)

// What a Node check lays back, keeps out of the tree and shows when changed.

const maxNodeRestored = 500 // files a script names, restored one by one

// scriptExts are the extensions of a test file.
var scriptExts = []string{"js", "jsx", "ts", "tsx", "mjs", "cjs", "mts", "cts"}

// configExts are the extensions of a runner's config.
var configExts = []string{"js", "mjs", "cjs", "ts", "mts", "cts"}

// nodeTestPatterns are the person's tests under any runner.
func nodeTestPatterns() []string {
	var out []string
	for _, kind := range []string{"test", "spec"} {
		for _, ext := range scriptExts {
			out = append(out, "**/*."+kind+"."+ext)
		}
	}
	return append(out, "**/__tests__/**", "**/__snapshots__/**", "**/__mocks__/**")
}

// nodeRunnerPatterns are the other names node --test finds by itself.
func nodeRunnerPatterns() []string {
	var out []string
	for _, name := range []string{"*-test", "*_test", "test-*", "test"} {
		for _, ext := range configExts {
			out = append(out, "**/"+name+"."+ext)
		}
	}
	return append(out, "**/test/**")
}

func configNames(exts []string, bases ...string) []string {
	var out []string
	for _, b := range bases {
		for _, ext := range exts {
			out = append(out, b+"."+ext)
		}
	}
	return out
}

var (
	vitestConfigs = append(configNames(configExts, "vitest.config", "vitest.workspace"), "vitest.workspace.json")
	viteConfigs   = configNames(configExts, "vite.config")
	jestConfigs   = append(configNames(configExts, "jest.config"), "jest.config.json")
	// nodeSettings change what is installed or what a package manager does.
	nodeSettings = []string{".npmrc", ".pnpmfile.cjs", "pnpm-workspace.yaml"}
)

// nodeFiles collects a check's patterns, each once.
type nodeFiles struct {
	t                          *nodeTree
	p                          *nodeProject
	restore, remove, manifests []string
	restored                   int // files restored one by one
	refused                    []string
}

func addOnce(list *[]string, s string) {
	if !slices.Contains(*list, s) {
		*list = append(*list, s)
	}
}

// anchored says whether a pattern names what is under one path and nothing
// else: a name of the tree may hold what the grammar reads as more.
func anchored(pattern, at string) bool {
	rp, err := agentworkspace.ParseRestore(pattern)
	if err != nil {
		return false
	}
	a, ok := rp.Anchor()
	return ok && a == at
}

// add puts a path on a list, or notes that the grammar cannot name it.
func (f *nodeFiles) add(list *[]string, name string) {
	if anchored(name, name) {
		addOnce(list, name)
		return
	}
	addOnce(&f.refused, path.Dir(name))
}

func (f *nodeFiles) removeUnder(dir string) {
	if anchored(dir+"/**", dir) {
		addOnce(&f.remove, dir)
		addOnce(&f.remove, dir+"/**")
		return
	}
	addOnce(&f.refused, path.Dir(dir))
}

// settle puts a file the tree has on there, and one it has not on the list
// of what must stay absent.
func (f *nodeFiles) settle(name string, there *[]string) {
	dir, base := path.Split(name)
	switch e, known := f.t.entry(strings.TrimSuffix(dir, "/"), base); {
	case e != nil:
		f.add(there, name)
	case known:
		f.add(&f.remove, name)
	}
}

// files are the patterns of a project's check.
func (p *nodeProject) files(t *nodeTree, found *nodeFound, r nodeRuns) *nodeFiles {
	f := &nodeFiles{t: t, p: p}
	f.restore = nodeTestPatterns()
	vitest, jest, node := r.fallback, r.fallback, false
	if r.fallback {
		node = strings.Contains(p.root.test, "--test")
	}
	for _, run := range r.runs {
		vitest = vitest || run.script.runner == runnerVitest
		jest = jest || run.script.runner == runnerJest
		node = node || run.script.runner == runnerNode
	}
	if node {
		f.restore = append(f.restore, nodeRunnerPatterns()...)
	}
	if p.dir != "" {
		p.note("the restore patterns match at any depth, so they also lay back test files outside %s", dirName(p.dir))
	}
	f.levels(r, vitest, jest)
	for _, run := range r.runs {
		f.configs(run)
		if run.script.runner == runnerNode {
			for _, arg := range run.script.paths {
				f.testPath(run.dir, arg)
			}
		}
	}
	f.shown(found)
	for _, dir := range f.refused {
		p.note("files cannot be laid back in or kept out of %q: the pattern grammar refuses its name", dir)
	}
	return f
}

// levels settles the files a runner or a package manager reads by name: in
// the project and its members, and in the directories above the project that
// are looked through.
func (f *nodeFiles) levels(r nodeRuns, vitest, jest bool) {
	p := f.p
	below := []string{p.dir}
	for _, m := range p.members {
		below = append(below, m.dir)
	}
	// vitest looks for its config in the --root it is given.
	for _, run := range r.runs {
		if run.script.root != "" {
			if dir, ok := treePath(run.dir, run.script.root); ok {
				addOnce(&below, dir)
			}
		}
	}
	top, _ := repoTop(f.t.fsys, p.dir) // "" where none is seen
	above := upTo(p.dir, top)[1:]
	for i, level := range slices.Concat(below, above) {
		in := i < len(below)
		// What the project has of its runner's configs is laid back; what is
		// above it is only shown.
		config := &f.restore
		if !in {
			config = &f.manifests
		}
		each := func(names []string, there *[]string) {
			for _, name := range names {
				f.settle(path.Join(level, name), there)
			}
		}
		if vitest {
			each(vitestConfigs, config)
			each(viteConfigs, &f.manifests)
		}
		if jest && in {
			each(jestConfigs, config)
		}
		each(nodeSettings, &f.manifests)
		f.removeUnder(path.Join(level, "node_modules"))
	}
}

// treePath joins a directory and a path a script names, which must stay in
// the tree.
func treePath(dir, name string) (string, bool) {
	if path.IsAbs(name) {
		return "", false
	}
	out := path.Join(dir, name)
	if out == "." {
		out = ""
	}
	return out, out != ".." && !strings.HasPrefix(out, "../")
}

// configs settles the files --config names.
func (f *nodeFiles) configs(run *nodeRun) {
	base, inside := run.dir, true
	if run.script.runner == runnerVitest && run.script.root != "" {
		base, inside = treePath(base, run.script.root)
	}
	for _, c := range run.script.configs {
		if strings.HasPrefix(c, "{") {
			continue // jest takes a config written out
		}
		name, ok := treePath(base, c)
		if !inside || !ok || name == "" {
			f.p.doubt("the config %q that a test script names is outside the tree", word(c))
			continue
		}
		f.settle(name, &f.restore)
	}
}

// testPath lays back the files of an argument of node --test that the
// patterns by name do not. The shell would have expanded a glob to the files
// there were; those are the ones named, and a directory that may hold source
// is never laid back whole.
func (f *nodeFiles) testPath(dir, arg string) {
	name, ok := treePath(dir, arg)
	switch {
	case !ok:
		f.p.doubt("a test script names %s, which is outside the tree and is not laid back", word(arg))
	case strings.ContainsAny(arg, "*?[{"):
		f.matching(arg, name)
	case name != "" && f.t.isDir(name):
		if slices.Contains([]string{"test", "tests", "__tests__"}, path.Base(name)) && anchored(name+"/**", name) {
			addOnce(&f.restore, name+"/**")
		}
	default:
		d, base := path.Split(name)
		if f.t.isFile(strings.TrimSuffix(d, "/"), base) {
			f.named(name)
		}
	}
}

// matching names the files of the tree that a pattern matches.
func (f *nodeFiles) matching(arg, pattern string) {
	res, err := globs("", []string{pattern})
	if err != nil {
		f.p.doubt("the files of %s cannot be told, so they are not laid back", word(arg))
		return
	}
	queue := []string{fixedDir(pattern)}
	for i := 0; i < len(queue) && f.restored <= maxNodeRestored; i++ {
		if len(queue) > maxScanDirs {
			f.p.doubt("a test script's pattern covers more than %d directories, and not all are searched", maxScanDirs)
			return
		}
		for _, e := range f.t.list(queue[i]).entries {
			switch name := path.Join(queue[i], e.Name()); {
			case walked(e):
				queue = append(queue, name)
			case e.Type().IsRegular() && matchesAny(res, name):
				f.named(name)
			}
		}
	}
}

// fixedDir is the directory of a pattern that has no pattern in its name.
func fixedDir(pattern string) string {
	segs := strings.Split(pattern, "/")
	n := 0
	for n < len(segs)-1 && !strings.ContainsAny(segs[n], "*?[{(") {
		n++
	}
	return path.Join(segs[:n]...)
}

// walked says whether a pattern is matched below an entry.
func walked(e fs.DirEntry) bool {
	return e.IsDir() && e.Name() != "node_modules" && !strings.HasPrefix(e.Name(), ".")
}

// named lays back one file a script names, unless a pattern by name does.
func (f *nodeFiles) named(name string) {
	for _, p := range f.restore {
		if rp, err := agentworkspace.ParseRestore(p); err == nil && rp.Matches(name) {
			return
		}
	}
	if f.restored++; f.restored > maxNodeRestored {
		f.p.doubt("a test script names more than %d files, and the rest are not laid back", maxNodeRestored)
		return
	}
	f.add(&f.restore, name)
}

// shown adds the manifests: every package.json of the project and the
// tsconfig.json beside it, and the lockfiles.
func (f *nodeFiles) shown(found *nodeFound) {
	p := f.p
	nested := func(dir string) bool {
		return slices.ContainsFunc(found.projects, func(o *nodeProject) bool {
			return o != p && within(o.dir, p.dir) && within(dir, o.dir)
		})
	}
	dirs := []string{p.dir}
	for _, m := range p.members {
		dirs = append(dirs, m.dir)
	}
	for _, d := range found.packages {
		if within(d, p.dir) && !nested(d) {
			addOnce(&dirs, d)
		}
	}
	if len(dirs) > maxShownManifests {
		dirs = dirs[:maxShownManifests]
		p.note("the project has more than %d package.json files, and a change to the rest is not shown", maxShownManifests)
	}
	for _, d := range dirs {
		addOnce(&f.manifests, path.Join(d, "package.json"))
		if f.t.isFile(d, "tsconfig.json") {
			addOnce(&f.manifests, path.Join(d, "tsconfig.json"))
		}
	}
	// npm takes a shrinkwrap over a package-lock, so one that appears counts.
	locks := []string{"package-lock.json", "npm-shrinkwrap.json"}
	switch {
	case p.pnpm():
		locks = []string{"pnpm-lock.yaml"}
	case p.lockfile == "":
		locks = nil
	}
	for _, name := range locks {
		addOnce(&f.manifests, path.Join(p.dir, name))
	}
}
