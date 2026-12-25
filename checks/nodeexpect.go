package checks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
)

// The list of the tests a Node project's test files declare, by the names
// package reader gives them: the file in the tree, and the titles joined by
// " > ". Leaving a test out weakens the guard, and is noted. Expecting one
// that a good run does not report fails a good run, so whatever is not sure
// is left out.

// unexpectedDirs are not looked through for test files: what is in them is
// installed or built, and a run's tree may not have it.
var unexpectedDirs = []string{"node_modules", "dist", "build", "out", "coverage", "target", "vendor"}

// directories are dir and those below it that are looked through, within the
// bounds.
func (t *nodeTree) directories(dir string) []string {
	queue := []string{dir}
	for i := 0; i < len(queue) && len(queue) < maxScanDirs; i++ {
		for _, e := range t.list(queue[i]).entries {
			n := e.Name()
			if !e.IsDir() || strings.HasPrefix(n, ".") || slices.Contains(unexpectedDirs, n) {
				continue
			}
			queue = append(queue, path.Join(queue[i], n))
		}
	}
	return queue
}

// An expecting collects the expected tests of a project's commands.
type expecting struct {
	ctx context.Context
	t   *nodeTree
	// others are the directories of other projects and repositories.
	others map[string]bool

	files map[string]*expectedFile
	total int
	read  int
	stop  string

	left, lost, unsure, unscanned  int
	leftAt, lostAt, lostWhy, never string
	past                           string // the first file past what is scanned
}

type expectedFile struct {
	tests, maySkip map[string]bool
	any            bool
}

// testFiles are the files of a selection, in order.
func (x *expecting) testFiles(sel nodeSelection) []string {
	var out []string
	take := func(dir, name string) {
		e, _ := x.t.entry(dir, name)
		file := path.Join(dir, name)
		if e != nil && e.Type().IsRegular() && !strings.HasPrefix(name, ".") && slices.Contains(scriptExts, strings.TrimPrefix(path.Ext(name), ".")) {
			out = append(out, file)
		}
	}
	for _, file := range sel.named {
		dir, base := path.Split(file)
		dir = strings.TrimSuffix(dir, "/")
		if !slices.ContainsFunc(strings.Split(dir, "/"), func(n string) bool { return slices.Contains(unexpectedDirs, n) }) {
			take(dir, base)
		}
	}
	for _, root := range sel.roots {
		if !x.t.isDir(root) {
			continue
		}
		dirs := x.t.directories(root)
		if len(dirs) >= maxScanDirs {
			x.stop = "the project has too many directories"
		}
		for _, dir := range dirs {
			if x.other(root, dir) {
				continue
			}
			for _, e := range x.t.list(dir).entries {
				if sel.take(path.Join(dir, e.Name())) {
					take(dir, e.Name())
				}
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// other says whether dir, below root, is in another project or repository.
func (x *expecting) other(root, dir string) bool {
	for ; dir != root && dir != ""; dir = parent(dir) {
		if x.others[dir] {
			return true
		}
		if e, _ := x.t.entry(dir, ".git"); e != nil {
			return true
		}
	}
	return false
}

func parent(dir string) string {
	if d := path.Dir(dir); d != "." {
		return d
	}
	return ""
}

// file reads one test file of a command.
func (x *expecting) file(name, runner string, sel nodeSelection) {
	if x.read++; x.read > maxTestFiles {
		x.stop = "the project has too many test files"
		return
	}
	src, err := readBounded(x.t.fsys, name)
	var toks []jsToken
	if err == nil && !x.t.scan(len(src)) {
		x.skim(name, runner, sel, src)
		return
	}
	if err == nil {
		ext := path.Ext(name)
		toks, err = scanJS(src, ext != ".ts" && ext != ".mts" && ext != ".cts")
	}
	if err != nil {
		x.unread(name, runner, sel, src, err)
		return
	}
	found := findTests(toks, runner, sel.globals)
	if found.playwright {
		return
	}
	if found.leftOut > 0 {
		x.left += found.leftOut
		if x.leftAt == "" {
			x.leftAt = name
		}
	}
	held := found.sure || !found.mayAllSkip && (sel.failsEmpty || found.certain)
	if !held && len(found.tests) == 0 {
		if x.unsure++; x.never == "" {
			x.never = name
		}
		return
	}
	f := x.expected(name)
	f.any = f.any || held
	for _, test := range found.tests {
		if !f.tests[test] {
			f.tests[test] = true
			if x.total++; x.total > maxExpectedNames {
				x.stop = "the project has too many tests"
				return
			}
		}
		if found.maySkip[test] {
			f.maySkip[test] = true
		}
	}
}

// unread takes a file whose tests cannot be told: it is held to having run
// one, where a run of it that declares none would fail, or where it says it
// is a test of node's.
func (x *expecting) unread(name, runner string, sel nodeSelection, src []byte, why error) {
	if bytes.Contains(src, []byte("@playwright/test")) {
		return
	}
	if x.lost++; x.lostAt == "" {
		x.lostAt, x.lostWhy = name, why.Error()
	}
	x.held(name, runner, sel, src)
}

func (x *expecting) held(name, runner string, sel nodeSelection, src []byte) {
	if sel.failsEmpty || runner == runnerNode && strings.Contains(path.Base(name), "test") && bytes.Contains(src, []byte("node:test")) {
		x.expected(name).any = true
	}
}

// skipWords are how a file says that tests of it may not run.
var skipWords = []string{"skip", "todo", "xit(", "xtest(", "xdescribe(", "fit(", "fdescribe(", ".only", "only:", "runIf"}

// skim takes a file past what is scanned: it is held to having run a test,
// unless it has a word by which all of its tests might not.
func (x *expecting) skim(name, runner string, sel nodeSelection, src []byte) {
	if x.unscanned++; x.past == "" {
		x.past = name
	}
	if bytes.Contains(src, []byte("@playwright/test")) || slices.ContainsFunc(skipWords, func(w string) bool { return bytes.Contains(src, []byte(w)) }) {
		return
	}
	x.held(name, runner, sel, src)
}

func (x *expecting) expected(name string) *expectedFile {
	if x.files[name] == nil {
		x.files[name] = &expectedFile{tests: map[string]bool{}, maySkip: map[string]bool{}}
	}
	return x.files[name]
}

func (x *expecting) notes() []string {
	var out []string
	if x.left > 0 {
		out = append(out, fmt.Sprintf("%s not expected by name (a computed title, .each, or a call in a loop, a condition or a function), such as in %q", counted(x.left, "test is", "tests are"), x.leftAt))
	}
	if x.lost > 0 {
		out = append(out, fmt.Sprintf("the tests of %s are not named, since the scanner cannot follow %s, such as %q: %s", counted(x.lost, "file", "files"), pick(x.lost, "it", "them"), x.lostAt, x.lostWhy))
	}
	if x.unscanned > 0 {
		out = append(out, fmt.Sprintf("no test is named in %s past the %d MiB of JavaScript that are scanned, from %q on: %s held to having run a test, or not expected at all", counted(x.unscanned, "file", "files"), maxScannedBytes>>20, x.past, pick(x.unscanned, "it is", "each is")))
	}
	if x.unsure > 0 {
		out = append(out, fmt.Sprintf("%s not expected at all, since nothing %s is sure to run, such as %q", counted(x.unsure, "file is", "files are"), pick(x.unsure, "it declares", "they declare"), x.never))
	}
	return out
}

// expect lists the tests of the files a project's commands run. A command
// whose files cannot be told leaves its own out, and the check unproven.
func (p *nodeProject) expect(ctx context.Context, t *nodeTree, found *nodeFound, runs []*nodeRun) ([]Expected, []string) {
	x := &expecting{ctx: ctx, t: t, others: map[string]bool{}, files: map[string]*expectedFile{}}
	for _, o := range found.projects {
		if o != p {
			x.others[o.dir] = true
		}
	}
	off := func(why string) ([]Expected, []string) {
		return nil, append([]string{"the guard that the person's tests ran is off: " + why}, x.notes()...)
	}
	for _, run := range runs {
		sels, err := p.selections(t, run)
		if err != nil {
			// Packages with a config each, wrong in one way, are one thing.
			why := err
			var config configError
			if errors.As(err, &config) {
				why = config.why
			}
			told := "which files " + run.script.runner + " runs in " + place + " cannot be told, so no test there is expected: "
			p.unproven.say(run.dir, told+err.Error(), told+why.Error())
			continue
		}
		if run.ignoresErrors {
			told := "vitest in " + place + " is set to ignore unhandled errors (dangerouslyIgnoreUnhandledErrors), so tests lost with a process that died may pass as skipped"
			p.unproven.say(run.dir, told, told)
		}
		for _, sel := range sels {
			for _, name := range x.testFiles(sel) {
				// The caller returns the context's error.
				if x.stop != "" || x.ctx.Err() != nil {
					return off(x.stop)
				}
				x.file(name, run.script.runner, sel)
			}
		}
	}
	if x.stop != "" {
		return off(x.stop)
	}
	var out []Expected
	for _, name := range slices.Sorted(maps.Keys(x.files)) {
		f := x.files[name]
		e := Expected{Package: name, Tests: append([]string{}, slices.Sorted(maps.Keys(f.tests))...), Any: f.any}
		e.MaySkip = slices.Sorted(maps.Keys(f.maySkip))
		out = append(out, e)
	}
	if len(out) == 0 {
		return off("no test file can be expected")
	}
	return out, x.notes()
}
