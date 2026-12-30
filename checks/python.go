package checks

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/ChristopherDavenport/agentworkspace"

	"github.com/ChristopherDavenport/agentecosystem/internal/walk"
)

// pytestCmd is the pytest of a uv project, run in the project's directory:
//
//   - --python .venv/bin/python: a missing or broken environment is an error.
//     Without it uv makes an empty one, and deletes a broken one, in the
//     person's own project.
//   - python -m pytest, not the script: it puts the root on sys.path.
//   - --junitxml=/dev/stdout and --junit-prefix=: the report package reader
//     reads. --maxfail=0 and --capture=fd keep a project's own options from
//     cutting it short or garbling it; the other options keep their meaning.
func pytestCmd() agentworkspace.PlanCommand {
	return uvCmd("uv", "run", "--frozen", "--no-sync", "--python", ".venv/bin/python",
		"python", "-m", "pytest", "-q", "--junitxml=/dev/stdout", "--junit-prefix=", "--maxfail=0", "--capture=fd")
}

// uvCmd is a uv command that stays offline, with no pytest options from outside
// the plan. In place nothing else sets these.
func uvCmd(argv ...string) agentworkspace.PlanCommand {
	c := cmd("", argv...)
	c.Env = map[string]string{"UV_OFFLINE": "1", "UV_PYTHON_DOWNLOADS": "never", "PYTEST_ADDOPTS": ""}
	return c
}

// pythonSkip says why the Python project in dir gets no check, "" when it gets
// one: it is a uv project whose lock holds pytest and declares no conflicts. A
// member of a uv workspace is not asked about, since the walk gives the top-most
// directory alone.
func pythonSkip(fsys fs.FS, dir string) string {
	for _, name := range []string{"uv.lock", "pyproject.toml"} {
		if info, err := fs.Stat(fsys, path.Join(dir, name)); err != nil || !info.Mode().IsRegular() {
			return "it has no " + name + ", and only a uv project with pytest gets a check"
		}
	}
	f, err := fsys.Open(path.Join(dir, "uv.lock"))
	if err != nil {
		return "its uv.lock cannot be read"
	}
	defer f.Close()
	src, err := io.ReadAll(io.LimitReader(f, maxLockBytes+1))
	switch {
	case err != nil:
		return "its uv.lock cannot be read"
	case len(src) > maxLockBytes:
		return fmt.Sprintf("its uv.lock is over %d bytes", maxLockBytes)
	}
	table := "" // the header of the table a line is in, "" above them all
	for line := range strings.Lines(string(src)) {
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(line, "["):
			table = line
		case table == "" && strings.HasPrefix(line, "conflicts = "):
			return "its extras or groups conflict, so not all can be installed at once"
		case table == "[[package]]" && line == `name = "pytest"`:
			return ""
		}
	}
	return "pytest is not in its uv.lock"
}

// pythonExtras adds to a Python check what depends on the tree. pytest takes a
// configuration file of its own in the project's directory, or in one above it,
// before a pyproject.toml, so in each up to the repository's top (the tree's
// root where no repository is seen) one the tree has is laid back and one it has
// not must stay absent.
func pythonExtras(fsys fs.FS, dir string, d *Default) (notes []string) {
	top, _ := repoTop(fsys, dir) // "" where none is seen
	for _, up := range upTo(dir, top) {
		refused := false
		// pytest 9 takes the .toml ones first.
		for _, f := range []string{"pytest.toml", ".pytest.toml", "pytest.ini", ".pytest.ini"} {
			name := path.Join(up, f)
			_, bad := agentworkspace.ParseRestore(name)
			switch _, err := fs.Stat(fsys, name); {
			case bad != nil:
				refused = true
			case err == nil:
				d.Plan.Restore = append(d.Plan.Restore, name)
			case errors.Is(err, fs.ErrNotExist):
				d.Plan.Remove = append(d.Plan.Remove, name)
			}
		}
		if refused {
			notes = append(notes, fmt.Sprintf("a pytest configuration cannot be kept out of %s: the pattern grammar refuses its name", up))
		}
	}
	files, err := pythonTestFiles(fsys, dir, top)
	if err != nil {
		d.ExpectNotes = []string{"no list of the test files that must run was made, so a pass does not say that they did: " + err.Error()}
		return notes
	}
	for _, f := range files {
		d.Expect = append(d.Expect, Expected{Package: f, Any: true, SkipCounts: true})
	}
	d.ExpectNotes = []string{"each test file must report a test, and which tests it holds is not read"}
	return notes
}

var (
	// pytestSection is the start of pytest's table in a file it shares, and
	// anySection of any.
	pytestSection = regexp.MustCompile(`(?m)^\[(tool\.pytest(\.ini_options)?|tool:pytest|pytest)\][^\n]*$`)
	anySection    = regexp.MustCompile(`(?m)^\[+[\w.:"' -]+\]+[ \t]*(#.*)?\r?$`)
	// pytestChooses are the settings that leave files out, or take in others
	// than pytest does by itself.
	pytestChooses = regexp.MustCompile(`\b(python_files|python_functions|python_classes|norecursedirs|collect_imported_tests)\b|(^|[\s"'=])(-[km]|--(ignore|ignore-glob|deselect|pyargs|collect-only|co|lf|last-failed|sw|stepwise|rootdir|confcutdir|noconftest)\b)`)
	testpaths     = regexp.MustCompile(`(?m)^testpaths[ \t]*=[ \t]*(\[[^\]]*\]|[^\n]*(\n[ \t]+[^\n]*)*)`)
	// conftestChooses is what a conftest.py leaves tests out by.
	conftestChooses = regexp.MustCompile(`\bcollect_ignore|\bpytest_ignore_collect\b|\bpytest_deselected\b|\bitems\[:\]`)
	// A file has to hold a test function, or a method of a class pytest takes
	// for tests: a helper called test_util.py reports nothing.
	pythonTest = regexp.MustCompile(`(?m)^(async[ \t]+)?def test|^class[ \t]+(Test|\w+\([^)]*TestCase\b)[^\n]*:[^\n]*\n(([ \t][^\n]*)?\r?\n)*?[ \t]+(async[ \t]+)?def test`)
)

// pythonTestFiles are the files under dir that pytest finds by itself and that
// hold a test, as it names them in its report. The error says what may have it
// find others: then none is expected, since a good run must not fail by it.
func pythonTestFiles(fsys fs.FS, dir, top string) ([]string, error) {
	in := []string{dir}
	config, at := "", ""
	for _, up := range upTo(dir, top) {
		for _, name := range []string{"pytest.toml", ".pytest.toml", "pytest.ini", ".pytest.ini", "pyproject.toml", "tox.ini", "setup.cfg"} {
			src, err := readBounded(fsys, path.Join(up, name))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			} else if err != nil {
				return nil, fmt.Errorf("%s cannot be read", name)
			}
			text := string(src)
			if loc := pytestSection.FindStringIndex(text); loc != nil {
				text = text[loc[1]:]
				if end := anySection.FindStringIndex(text); end != nil {
					text = text[:end[0]]
				}
			} else if !strings.Contains(name, "pytest.") {
				continue
			}
			if config == "" {
				config, at = name, up
				if m := pytestChooses.FindString(text); m != "" {
					return nil, fmt.Errorf("%s says %s", name, strings.Trim(m, " \t\r\n\"'="))
				}
				if m := testpaths.FindStringSubmatch(text); m != nil {
					in = nil
					for _, p := range strings.FieldsFunc(m[1], func(r rune) bool { return strings.ContainsRune(" \t\r\n,[]\"'", r) }) {
						if !fs.ValidPath(path.Clean(p)) || strings.ContainsAny(p, "*?#") {
							return nil, fmt.Errorf("the testpaths of %s are not plain", name)
						}
						in = append(in, path.Join(dir, p))
					}
				}
			}
		}
	}
	if config != "" && at != dir {
		return nil, fmt.Errorf("its pytest configuration is above it")
	}
	var out []string
	for _, root := range in {
		if info, err := fs.Stat(fsys, cmp.Or(root, ".")); err != nil || !info.IsDir() {
			return nil, errors.New("a path of its testpaths is not a directory")
		}
		var odd error
		rep, err := walk.DirsFrom(context.Background(), fsys, root, walk.Options{MaxDirs: maxScanDirs}, func(d string, entries []fs.DirEntry) bool {
			if d != root && (pytestPasses(path.Base(d)) || slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.Name() == "pyvenv.cfg" })) {
				return false
			}
			for _, e := range entries {
				n := e.Name()
				conftest := n == "conftest.py"
				stem, py := strings.CutSuffix(n, ".py")
				if !e.Type().IsRegular() || !py || !conftest && !strings.HasPrefix(stem, "test_") && !strings.HasSuffix(stem, "_test") {
					continue
				}
				src, err := readBounded(fsys, path.Join(d, n))
				switch {
				case conftest && (err != nil || conftestChooses.Match(src)):
					odd = errors.New("a conftest.py chooses among the tests")
				case conftest || err != nil || !pythonTest.Match(src):
				default:
					rel := strings.TrimPrefix(strings.TrimPrefix(path.Join(d, stem), dir), "/")
					out = append(out, strings.ReplaceAll(rel, "/", "."))
				}
			}
			return odd == nil && len(out) <= maxTestFiles
		})
		switch {
		case odd != nil:
			return nil, odd
		case err != nil || rep.DirsCut || rep.EntriesCut || len(out) > maxTestFiles:
			return nil, errors.New("the project has too many files to read")
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// pytestPasses says whether pytest goes past a directory of the name, by the default of
// norecursedirs, beside those the walk does not enter.
func pytestPasses(name string) bool {
	return strings.HasSuffix(name, ".egg") || slices.Contains([]string{"CVS", "_darcs", "{arch}"}, name)
}
