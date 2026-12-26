package checks

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"

	"github.com/ChristopherDavenport/agentworkspace"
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
	d.ExpectNotes = []string{"no list of the tests that must run was made, so a pass does not say that they did"}
	return notes
}
