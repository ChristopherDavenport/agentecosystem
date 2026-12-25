package checks

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Which files each runner runs: its own defaults, unless the config or the
// arguments of the script say otherwise in a way that can be read.

// A nodeSelection is a set of test files of one command.
type nodeSelection struct {
	roots []string // the directories looked through
	named []string // files a script names outright
	take  func(file string) bool
	// globals says the runner's names need no import, and failsEmpty that a
	// file it runs that declares no test fails the run.
	globals, failsEmpty bool
}

// selections are the files a command runs, or why they cannot be told.
func (p *nodeProject) selections(t *nodeTree, run *nodeRun) ([]nodeSelection, error) {
	switch run.script.runner {
	case runnerVitest:
		return t.vitestSelections(run)
	case runnerJest:
		return t.jestSelections(run)
	}
	return t.nodeSelections(run)
}

// relative is file below dir, and whether it is there.
func relative(dir, file string) (string, bool) {
	if dir == "" {
		return file, true
	}
	return strings.CutPrefix(file, dir+"/")
}

// under is the start of an expression for what is below a directory.
func under(dir string) string {
	if dir == "" {
		return ""
	}
	return regexp.QuoteMeta(dir + "/")
}

// major is the first number of a version, or 0.
func major(version string) int {
	version, _, _ = strings.Cut(version, "(")
	first, _, _ := strings.Cut(version, ".")
	n, _ := strconv.Atoi(first)
	return n
}

// option says whether a script's arguments hold an option, and its value.
func (s nodeScript) option(name string) (value string, ok bool) {
	for i, a := range s.args {
		n, v, joined := strings.Cut(a, "=")
		if n != name {
			continue
		}
		if !joined && i+1 < len(s.args) && !strings.HasPrefix(s.args[i+1], "-") {
			v = s.args[i+1]
		}
		value, ok = v, true
	}
	return value, ok
}

// maxScannedBytes is how much JavaScript one Discover scans: a tree may
// hold any amount, and each megabyte can take half a second.
const maxScannedBytes = 32 << 20

var errScanned = errors.New("the tree holds more JavaScript than is scanned")

// scan says whether so many more bytes may be scanned, and takes them. Once
// the bound is passed nothing more is.
func (t *nodeTree) scan(bytes int) bool {
	if t.scanned+bytes > maxScannedBytes {
		t.scanned = maxScannedBytes + 1
		return false
	}
	t.scanned += bytes
	return true
}

// A configError is why one config file does not say which files are run.
type configError struct {
	file string
	why  error
}

func (e configError) Error() string { return fmt.Sprintf("%q: %v", e.file, e.why) }

func (e configError) Unwrap() error { return e.why }

// config reads a config file of the tree, once however many packages share
// it.
func (t *nodeTree) config(name string) (jsLit, error) {
	if c, ok := t.configs[name]; ok {
		return c.value, c.err
	}
	v, err := t.readConfig(name)
	t.configs[name] = nodeConfigRead{v, err}
	return v, err
}

func (t *nodeTree) readConfig(name string) (jsLit, error) {
	dir, base := path.Split(name)
	if !t.isFile(strings.TrimSuffix(dir, "/"), base) {
		return jsLit{}, errors.New("it is not a file of the tree")
	}
	src, err := readBounded(t.fsys, name)
	if err != nil {
		return jsLit{}, err
	}
	if !t.scan(len(src)) {
		return jsLit{}, errScanned
	}
	return exported(src, name)
}

// The files a vitest of a major version leaves out by default.
func vitestExcluded(version int) []string {
	if version >= 4 {
		return []string{"**/node_modules/**", "**/.git/**"}
	}
	return []string{"**/node_modules/**", "**/dist/**", "**/cypress/**", "**/.{idea,git,cache,output,temp}/**",
		"**/{karma,rollup,webpack,vite,vitest,jest,ava,babel,nyc,cypress,tsup,build,eslint,prettier}.config.*"}
}

// A vitestConfig is what of a config says which files vitest runs.
type vitestConfig struct {
	include, exclude, projects []string
	inline                     []vitestConfig // projects written out
	dir                        string
	globals, passEmpty         bool
	ignoresErrors              bool // or may
}

// narrows says whether it names files or directories of its own.
func (c vitestConfig) narrows() bool {
	return c.include != nil || c.exclude != nil || c.projects != nil || c.inline != nil || c.dir != ""
}

func readVitestConfig(v jsLit) (vitestConfig, error) {
	var c vitestConfig
	if v.kind != litObject {
		return c, errConfig
	}
	if root, ok := v.props["root"]; ok && !here(root) {
		return c, errors.New("it sets root")
	}
	test, ok := v.props["test"]
	if !ok {
		return c, nil
	}
	if test.kind != litObject || test.spread {
		return c, errors.New("its test options are not written out")
	}
	for key, value := range test.props {
		ok := true
		switch key {
		case "include":
			c.include, ok = value.stringList()
		case "exclude":
			c.exclude, ok = value.excludeList()
		case "projects", "workspace":
			c.projects, c.inline, ok = readProjects(value)
		case "dir":
			c.dir, ok = value.str, value.kind == litString
		case "root":
			ok = here(value)
		case "globals":
			c.globals, ok = value.truth, value.kind == litBool
		case "passWithNoTests":
			c.passEmpty, ok = value.truth, value.kind == litBool
		case "dangerouslyIgnoreUnhandledErrors":
			c.ignoresErrors = value.kind != litBool || value.truth
		case "testNamePattern", "shard", "changed", "related":
			ok = false
		case "typecheck":
			_, only := value.props["only"]
			ok = value.kind == litObject && !value.spread && !only
		}
		if !ok {
			return c, fmt.Errorf("its test.%s is not written out as it can be read", key)
		}
	}
	return c, nil
}

// readProjects reads the projects of a config: patterns of directories, and
// projects written out, each with what it runs. One that extends another takes
// options from elsewhere, and is not read.
func readProjects(v jsLit) (patterns []string, inline []vitestConfig, ok bool) {
	if v.kind != litArray || v.spread {
		return nil, nil, false
	}
	for _, item := range v.items {
		if item.kind == litString {
			patterns = append(patterns, item.str)
			continue
		}
		if _, extends := item.props["extends"]; extends || item.kind != litObject || item.spread {
			return nil, nil, false
		}
		c, err := readVitestConfig(item)
		if err != nil || c.projects != nil || c.inline != nil {
			return nil, nil, false
		}
		inline = append(inline, c)
	}
	return patterns, inline, len(v.items) > 0
}

func here(v jsLit) bool { return v.kind == litString && (v.str == "." || v.str == "./") }

// vitestConfigFile is the config vitest takes from a directory: the first
// above or at it that has one.
func (t *nodeTree) vitestConfigFile(root string) (file string, found bool) {
	names := append(configNames(configExts, "vitest.config"), viteConfigs...)
	for _, dir := range upTo(root, "") {
		for _, name := range names {
			if t.isFile(dir, name) {
				return path.Join(dir, name), true
			}
		}
	}
	return "", false
}

// vitestAt reads the config that says what vitest run from root runs.
func (t *nodeTree) vitestAt(root, named string, version int) (vitestConfig, string, error) {
	var c vitestConfig
	file, found := t.vitestConfigFile(root)
	if named != "" {
		var ok bool
		if file, ok = treePath(root, named); !ok {
			return c, "", errors.New("its --config is outside the tree")
		}
		found = true
	}
	at := root
	if found {
		if at = path.Dir(file); at == "." {
			at = ""
		}
	}
	// vitest before 4 takes its projects from a file of their own.
	if version < 4 && slices.ContainsFunc(append(configNames(configExts, "vitest.workspace"), "vitest.workspace.json"), func(n string) bool { return t.isFile(at, n) || t.isFile(root, n) }) {
		return c, "", errors.New("it has a vitest.workspace file")
	}
	if !found {
		return c, at, nil
	}
	v, err := t.config(file)
	if err == nil {
		c, err = readVitestConfig(v)
	}
	if err != nil {
		return c, "", configError{file, err}
	}
	// A config above names files from where, is not plain.
	if at != root && named == "" && c.narrows() {
		return c, "", configError{file, errors.New("it is above the package and says which files are run")}
	}
	return c, at, nil
}

func (t *nodeTree) vitestSelections(run *nodeRun) ([]nodeSelection, error) {
	s := run.script
	if _, ok := s.option("--project"); ok {
		return nil, errors.New("its script gives --project")
	}
	root, ok := treePath(run.dir, s.root)
	if !ok {
		return nil, errors.New("its --root is outside the tree")
	}
	version := major(run.version)
	named := ""
	if len(s.configs) > 0 {
		named = s.configs[len(s.configs)-1]
	}
	c, at, err := t.vitestAt(root, named, version)
	if err != nil {
		return nil, err
	}
	run.ignoresErrors = c.ignoresErrors
	if dir, ok := s.option("--dir"); ok {
		c.dir = dir
	}
	if v, ok := s.option("--passWithNoTests"); ok && v != "false" {
		c.passEmpty = true
	}
	if c.projects == nil && c.inline == nil {
		sel, err := vitestSelection(root, c, version, s.paths)
		return []nodeSelection{sel}, err
	}
	if c.include != nil || c.exclude != nil || c.dir != "" {
		return nil, errors.New("its config has projects and says which files to run")
	}
	var out []nodeSelection
	if c.projects != nil {
		if out, err = t.vitestProjects(at, c, version, s.paths); err != nil {
			return nil, err
		}
	}
	for _, project := range c.inline {
		project.passEmpty = project.passEmpty || c.passEmpty
		sel, err := vitestSelection(at, project, version, s.paths)
		if err != nil {
			return nil, err
		}
		out = append(out, sel)
	}
	return out, nil
}

// vitestProjects reads projects that are directories, each with a config of
// its own or none.
func (t *nodeTree) vitestProjects(at string, c vitestConfig, version int, filters []string) ([]nodeSelection, error) {
	var out []nodeSelection
	res, err := globs(under(at), c.projects)
	if err != nil {
		return nil, err
	}
	for _, dir := range t.directories(at) {
		if !matchesAny(res, dir) {
			continue
		}
		own := vitestConfig{}
		for _, name := range append(configNames(configExts, "vitest.config"), viteConfigs...) {
			if !t.isFile(dir, name) {
				continue
			}
			v, err := t.config(path.Join(dir, name))
			if err == nil {
				own, err = readVitestConfig(v)
			}
			if err != nil || own.projects != nil {
				return nil, configError{path.Join(dir, name), errors.New("a project's config cannot be read")}
			}
			break
		}
		own.passEmpty = own.passEmpty || c.passEmpty
		sel, err := vitestSelection(dir, own, version, filters)
		if err != nil {
			return nil, err
		}
		out = append(out, sel)
	}
	if len(out) == 0 {
		return nil, errors.New("its projects are not directories of the tree")
	}
	return out, nil
}

func vitestSelection(root string, c vitestConfig, version int, filters []string) (nodeSelection, error) {
	sel := nodeSelection{globals: c.globals, failsEmpty: !c.passEmpty}
	base, ok := treePath(root, c.dir)
	if !ok {
		return sel, errors.New("its dir is outside the tree")
	}
	include, exclude := c.include, c.exclude
	if include == nil {
		include = []string{"**/*.{test,spec}.?(c|m)[jt]s?(x)"}
	}
	if exclude == nil {
		exclude = []string{defaultExclude}
	}
	if i := slices.Index(exclude, defaultExclude); i >= 0 {
		exclude = slices.Concat(exclude[:i], vitestExcluded(version), exclude[i+1:])
		exclude = slices.DeleteFunc(exclude, func(p string) bool { return p == defaultExclude })
	}
	in, err := globs("", include)
	if err != nil {
		return sel, err
	}
	out, err := globs("", exclude)
	if err != nil {
		return sel, err
	}
	var has []string
	for _, f := range filters {
		if strings.Contains(f, ":") || path.IsAbs(f) {
			return sel, errors.New("its script filters by a line or an absolute path")
		}
		clean := path.Clean(f)
		if strings.HasSuffix(f, "/") {
			clean += "/"
		}
		has = append(has, clean)
	}
	sel.roots = []string{base}
	sel.take = func(file string) bool {
		rel, ok := relative(base, file)
		if !ok || !matchesAny(in, rel) || len(has) > 0 && !slices.ContainsFunc(has, func(f string) bool { return strings.Contains(rel, f) }) {
			return false
		}
		// What is excluded may be a directory.
		for p := rel; p != "." && p != "/"; p = path.Dir(p) {
			if matchesAny(out, p) {
				return false
			}
		}
		return true
	}
	return sel, nil
}

// jestConfigOf is the config jest takes in a directory, and the directory it
// is in.
func (t *nodeTree) jestConfigOf(run *nodeRun) (jsLit, string, error) {
	empty := jsLit{kind: litObject}
	if n := len(run.script.configs); n > 0 {
		c := run.script.configs[n-1]
		file, ok := treePath(run.dir, c)
		if strings.HasPrefix(c, "{") || !ok {
			return empty, "", errors.New("its --config is not a file of the tree")
		}
		v, err := t.config(file)
		if err != nil {
			return empty, "", configError{file, err}
		}
		if file = path.Dir(file); file == "." {
			file = ""
		}
		return v, file, nil
	}
	var there []string
	for _, name := range jestConfigs {
		if t.isFile(run.dir, name) {
			there = append(there, path.Join(run.dir, name))
		}
	}
	var packaged struct {
		Jest json.RawMessage `json:"jest"`
	}
	if src, err := readBounded(t.fsys, path.Join(run.dir, "package.json")); err == nil && json.Unmarshal(src, &packaged) == nil && packaged.Jest != nil {
		there = append(there, "package.json")
	}
	switch {
	case len(there) == 0:
		return empty, run.dir, nil
	case len(there) > 1:
		return empty, "", errors.New("it has more than one config")
	case there[0] == "package.json":
		v, err := exported(packaged.Jest, "package.json")
		return v, run.dir, err
	}
	v, err := t.config(there[0])
	if err != nil {
		return empty, "", configError{there[0], err}
	}
	return v, run.dir, nil
}

// A jestConfig is what of a config says which files jest runs.
type jestConfig struct {
	rootDir                      string
	roots, match, regex, ignored []string
	extensions                   []string
	globals                      bool
}

func readJestConfig(v jsLit, dir string, version int) (jestConfig, error) {
	c := jestConfig{rootDir: dir, globals: true, ignored: []string{"/node_modules/"}, extensions: []string{"js", "mjs", "cjs", "jsx", "ts", "tsx"}}
	if version >= 30 {
		c.extensions = append(c.extensions, "mts", "cts")
	}
	if v.kind != litObject {
		return c, errConfig
	}
	for key, value := range v.props {
		ok := true
		switch key {
		case "rootDir":
			c.rootDir, ok = treePath(dir, value.str)
			ok = ok && value.kind == litString
		case "roots":
			c.roots, ok = value.stringList()
		case "testMatch":
			c.match, ok = value.oneOrMore()
		case "testRegex":
			c.regex, ok = value.oneOrMore()
		case "testPathIgnorePatterns":
			c.ignored, ok = value.stringList()
		case "modulePathIgnorePatterns":
			var more []string
			more, ok = value.stringList()
			c.ignored = append(slices.Clip(c.ignored), more...)
		case "moduleFileExtensions":
			c.extensions, ok = value.stringList()
		case "injectGlobals":
			c.globals, ok = value.truth, value.kind == litBool
		case "preset":
			// ts-jest's presets say how a file is compiled, not which run.
			ok = value.kind == litString && (value.str == "ts-jest" || strings.HasPrefix(value.str, "ts-jest/presets/"))
		case "projects", "testNamePattern", "filter", "shard", "runner":
			ok = false
		}
		if !ok {
			return c, fmt.Errorf("its %s is not written out as it can be read", key)
		}
	}
	return c, nil
}

// expression compiles a pattern of jest's, which it matches against a file's
// whole path; here that is "/" and the path in the tree.
func (c jestConfig) expression(flags, pattern string) (*regexp.Regexp, error) {
	root := ""
	if c.rootDir != "" {
		root = regexp.QuoteMeta("/" + c.rootDir)
	}
	re, err := regexp.Compile(flags + strings.ReplaceAll(pattern, "<rootDir>", root))
	if err != nil {
		return nil, fmt.Errorf("the pattern %q is not read", word(pattern))
	}
	return re, nil
}

func (c jestConfig) expressions(flags string, patterns []string) ([]*regexp.Regexp, error) {
	var out []*regexp.Regexp
	for _, p := range patterns {
		re, err := c.expression(flags, p)
		if err != nil {
			return nil, err
		}
		out = append(out, re)
	}
	return out, nil
}

// matching are the expressions a test file's path must match one of.
func (c jestConfig) matching(version int) ([]*regexp.Regexp, error) {
	if c.regex != nil {
		return c.expressions("", c.regex)
	}
	match := c.match
	if match == nil {
		match = []string{"**/__tests__/**/*.[jt]s?(x)", "**/?(*.)+(spec|test).[tj]s?(x)"}
		if version >= 30 {
			match = []string{"**/__tests__/**/*.?([mc])[jt]s?(x)", "**/?(*.)+(spec|test).?([mc])[jt]s?(x)"}
		}
	}
	var out []*regexp.Regexp
	for _, m := range match {
		before := "/"
		if rest, ok := strings.CutPrefix(m, "<rootDir>/"); ok {
			before, m = under("/"+c.rootDir), rest
			if c.rootDir == "" {
				before = "/"
			}
		} else if !strings.HasPrefix(m, "**/") {
			return nil, errGlob
		}
		res, err := globs(before, []string{m})
		if err != nil {
			return nil, err
		}
		out = append(out, res...)
	}
	return out, nil
}

func (t *nodeTree) jestSelections(run *nodeRun) ([]nodeSelection, error) {
	s := run.script
	for _, name := range []string{"--root", "--dir", "--project"} {
		if _, ok := s.option(name); ok {
			return nil, fmt.Errorf("its script gives %s", name)
		}
	}
	v, dir, err := t.jestConfigOf(run)
	if err != nil {
		return nil, err
	}
	version := major(run.version)
	c, err := readJestConfig(v, dir, version)
	if err != nil {
		return nil, err
	}
	match, err := c.matching(version)
	if err != nil {
		return nil, err
	}
	ignored, err := c.expressions("", c.ignored)
	if err != nil {
		return nil, err
	}
	// The arguments are patterns too, whatever their case.
	filters, err := c.expressions("(?i)", s.paths)
	if err != nil {
		return nil, err
	}
	sel := nodeSelection{globals: c.globals, failsEmpty: true, roots: []string{c.rootDir}}
	if c.roots != nil {
		sel.roots = nil
		for _, r := range c.roots {
			rest := strings.TrimPrefix(strings.TrimPrefix(r, "<rootDir>"), "/")
			root, ok := treePath(c.rootDir, rest)
			if !ok {
				return nil, errors.New("its roots are outside the tree")
			}
			sel.roots = append(sel.roots, root)
		}
	}
	sel.take = func(file string) bool {
		whole := "/" + file
		return slices.Contains(c.extensions, strings.TrimPrefix(path.Ext(file), ".")) && matchesAny(match, whole) &&
			!matchesAny(ignored, whole) && (len(filters) == 0 || matchesAny(filters, whole))
	}
	return []nodeSelection{sel}, nil
}

// nodeSelections are the files node --test runs: those the script names, or
// else those it finds by their names. Which names it finds grows with its
// version, so only those every version from 20 finds are taken, and
// TypeScript's only where the script has node strip the types.
func (t *nodeTree) nodeSelections(run *nodeRun) ([]nodeSelection, error) {
	s := run.script
	var out []nodeSelection
	if len(s.paths) == 0 {
		exts := "{js,cjs,mjs}"
		_, strip := s.option("--experimental-strip-types")
		_, transform := s.option("--experimental-transform-types")
		if strip || transform {
			exts = "{js,cjs,mjs,ts,cts,mts}"
		}
		res, err := globs(under(run.dir), []string{"**/*.test." + exts, "**/*-test." + exts, "**/*_test." + exts,
			"**/test-*." + exts, "**/test." + exts, "**/test/**/*." + exts})
		if err != nil {
			return nil, err
		}
		return []nodeSelection{{roots: []string{run.dir}, take: func(f string) bool { return matchesAny(res, f) }}}, nil
	}
	for _, arg := range s.paths {
		name, ok := treePath(run.dir, arg)
		if !ok {
			continue // said to be unproven where it is laid back
		}
		if !strings.ContainsAny(arg, "*?[{") {
			// What node does with a directory differs by version.
			dir, base := path.Split(name)
			if t.isFile(strings.TrimSuffix(dir, "/"), base) {
				out = append(out, nodeSelection{named: []string{name}})
			}
			continue
		}
		res, err := globs("", []string{name})
		if err != nil {
			return nil, err
		}
		out = append(out, nodeSelection{roots: []string{fixedDir(name)}, take: func(f string) bool { return matchesAny(res, f) }})
	}
	return out, nil
}
