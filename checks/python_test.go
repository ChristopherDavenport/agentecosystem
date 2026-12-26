package checks

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ChristopherDavenport/agentecosystem/reader"
)

func TestPythonProjects(t *testing.T) {
	const only = ", and only a uv project with pytest gets a check"
	tests := []struct {
		name    string
		files   []string
		lock    string // of the uv.lock at the root, instead of pytestLock
		want    string
		skipped []string
	}{
		{name: "a uv project", files: []string{"pyproject.toml", "uv.lock"}, want: "python-test"},
		{name: "a workspace and its members", files: []string{"pyproject.toml", "uv.lock", "packages/a/pyproject.toml", "packages/b/pyproject.toml"}, want: "python-test"},
		{name: "no lock", files: []string{"pyproject.toml"}, skipped: []string{"the root: it has no uv.lock" + only}},
		{name: "pip", files: []string{"svc/requirements.txt"}, skipped: []string{`"svc": it has no uv.lock` + only}},
		{name: "no pyproject.toml", files: []string{"setup.py", "uv.lock"}, skipped: []string{"the root: it has no pyproject.toml" + only}},
		{name: "no pytest", files: []string{"pyproject.toml", "uv.lock"},
			// Named as a dependency, and a table that is not a package.
			lock:    "[[package]]\nname = \"p\"\ndependencies = [\n    { name = \"pytest\" },\n]\n\n[package.metadata]\nname = \"pytest\"\n",
			skipped: []string{"the root: pytest is not in its uv.lock"}},
		{name: "conflicting extras", files: []string{"pyproject.toml", "uv.lock"},
			lock:    "version = 1\nconflicts = [[\n    { package = \"p\", extra = \"a\" },\n    { package = \"p\", extra = \"b\" },\n]]\n\n" + pytestLock,
			skipped: []string{"the root: its extras or groups conflict, so not all can be installed at once"}},
		{name: "conflicts in a package's table", files: []string{"pyproject.toml", "uv.lock"}, lock: "[[package]]\nconflicts = 1\nname = \"pytest\"\n", want: "python-test"},
		{name: "a lock with CRLF", files: []string{"pyproject.toml", "uv.lock"}, lock: strings.ReplaceAll(pytestLock, "\n", "\r\n"), want: "python-test"},
		{name: "a lock too large", files: []string{"pyproject.toml", "uv.lock"}, lock: pytestLock + strings.Repeat("#", maxLockBytes),
			skipped: []string{"the root: its uv.lock is over 16777216 bytes"}},
		// The top-most directory of a nest is the one that is asked.
		{name: "a nest", files: []string{"pyproject.toml", "uv.lock", "sub/pyproject.toml", "sub/uv.lock"}, want: "python-test"},
		{name: "a uv project below one that is not", files: []string{"requirements.txt", "sub/pyproject.toml", "sub/uv.lock"},
			skipped: []string{"the root: it has no uv.lock" + only}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fsys := tree(tt.files...)
			if tt.lock != "" {
				fsys["uv.lock"].Data = []byte(tt.lock)
			}
			ds, rep, err := Discover(context.Background(), fsys, Options{})
			if err != nil || names(ds) != tt.want || !slices.Equal(rep.Skipped, tt.skipped) {
				t.Fatalf("checks = %q, skipped = %q, %v", names(ds), rep.Skipped, err)
			}
		})
	}
	// No tests asked for, nothing said.
	ds, rep, _ := Discover(context.Background(), tree("pyproject.toml"), Options{Kinds: []string{"vet"}})
	if len(ds) != 0 || len(rep.Skipped) != 0 {
		t.Errorf("checks = %q, skipped = %q", names(ds), rep.Skipped)
	}
}

func TestPythonCheck(t *testing.T) {
	// A project two below the top of its repository, which is itself in a
	// directory of the tree. The repository has a pytest.ini at its top.
	fsys := tree("repo/.git/HEAD", "repo/pytest.ini", "repo/services/api/pyproject.toml", "repo/services/api/uv.lock")
	ds, _, err := Discover(context.Background(), fsys, Options{})
	if err != nil || len(ds) != 1 {
		t.Fatalf("checks = %q, %v", names(ds), err)
	}
	d := ds[0]
	const dir = "repo/services/api"
	run, setup := d.Default.Plan.Run[0], d.Default.Setup[0]
	if got := strings.Join(run.Argv, " "); got != "uv run --frozen --no-sync --python .venv/bin/python python -m pytest -q --junitxml=/dev/stdout --junit-prefix= --maxfail=0 --capture=fd" || run.Dir != dir {
		t.Errorf("run %q in %q", got, run.Dir)
	}
	if got := strings.Join(setup.Argv, " "); got != "uv sync --frozen --all-packages --all-extras --all-groups" || setup.Dir != dir {
		t.Errorf("setup %q in %q", got, setup.Dir)
	}
	for _, c := range []map[string]string{run.Env, setup.Env} {
		if c["UV_OFFLINE"] != "1" || c["UV_PYTHON_DOWNLOADS"] != "never" || c["PYTEST_ADDOPTS"] != "" || len(c) != 3 {
			t.Errorf("env %v", c)
		}
	}
	restore := []string{"**/tests/**", "**/test_*.py", "**/*_test.py", "**/conftest.py", "repo/pytest.ini"}
	if !slices.Equal(d.Default.Plan.Restore, restore) {
		t.Errorf("restore %q", d.Default.Plan.Restore)
	}
	// Nothing above the repository's top is named.
	remove := []string{
		"repo/services/api/pytest.toml", "repo/services/api/.pytest.toml", "repo/services/api/pytest.ini", "repo/services/api/.pytest.ini",
		"repo/services/pytest.toml", "repo/services/.pytest.toml", "repo/services/pytest.ini", "repo/services/.pytest.ini",
		"repo/pytest.toml", "repo/.pytest.toml", "repo/.pytest.ini",
	}
	if !slices.Equal(d.Default.Plan.Remove, remove) {
		t.Errorf("remove %q", d.Default.Plan.Remove)
	}
	if want := dir + "/pyproject.toml " + dir + "/uv.lock " + dir + "/tox.ini " + dir + "/setup.cfg " + dir + "/.python-version"; strings.Join(d.Default.Manifests, " ") != want {
		t.Errorf("manifests %q", d.Default.Manifests)
	}
	if len(d.Default.Expect) != 0 || len(d.Default.ExpectNotes) != 1 || d.Default.Reader != "pytest" {
		t.Errorf("expect %v %q, reader %q", d.Default.Expect, d.Default.ExpectNotes, d.Default.Reader)
	}
	if err := d.Default.Plan.Check(); err != nil {
		t.Error(err)
	}

	// Locate, from a member of the workspace, gives the root's check as
	// Discover does, or says why there is none.
	fsys["repo/services/api/packages/a/pyproject.toml"] = &fstest.MapFile{}
	got, _, err := Locate(context.Background(), fsys, dir+"/packages/a", Options{})
	if err != nil || len(got) != 1 || got[0].Dir != dir || !slices.Equal(got[0].Default.Plan.Remove, remove) {
		t.Errorf("Locate = %+v, %v", got, err)
	}
	delete(fsys, dir+"/uv.lock")
	got, rep, _ := Locate(context.Background(), fsys, dir+"/packages/a", Options{})
	if len(got) != 0 || len(rep.Skipped) != 1 || !strings.Contains(rep.Skipped[0], "it has no uv.lock") {
		t.Errorf("Locate = %q, skipped %q", names(got), rep.Skipped)
	}
}

// TestPytestRunsForReal derives the check of a small uv project and runs its
// commands as processes, where uv is installed and its cache holds pytest.
func TestPytestRunsForReal(t *testing.T) {
	if _, err := exec.LookPath("uv"); err != nil {
		t.Skip("uv is not on PATH")
	}
	root := t.TempDir()
	dir := filepath.Join(root, "svc")
	write := func(name, content string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("pyproject.toml", "[project]\nname = \"svc\"\nversion = \"0\"\nrequires-python = \">=3.13\"\n\n"+
		"[dependency-groups]\ntest = [\"pytest\"]\n\n"+
		// Options of a project's own that would cut the report short or end early.
		"[tool.pytest.ini_options]\naddopts = \"-x -s\"\n")
	write("app.py", "def add(a, b):\n    return a + b\n")
	write("tests/test_app.py", "from app import add\n\n\ndef test_bad():\n    print('<seen>')\n    assert add(1, 1) == 3\n\n\ndef test_ok():\n    assert add(1, 2) == 3\n")
	uv := func(d string, env []string, argv ...string) (string, error) {
		c := exec.Command(argv[0], argv[1:]...)
		c.Dir = d
		c.Env = append(os.Environ(), env...)
		out, err := c.CombinedOutput()
		return string(out), err
	}
	if out, err := uv(dir, nil, "uv", "lock", "--offline"); err != nil {
		t.Skipf("uv cannot lock pytest from its cache: %s", out)
	}

	ds, _, err := Discover(context.Background(), os.DirFS(root), Options{})
	if err != nil || len(ds) != 1 || ds[0].Name != "python-test-svc" {
		t.Fatalf("checks = %q, %v", names(ds), err)
	}
	d := ds[0].Default
	command := func(cmds []string, env map[string]string) (string, error) {
		var kv []string
		for k, v := range env {
			kv = append(kv, k+"="+v)
		}
		return uv(filepath.Join(root, ds[0].Dir), kv, cmds...)
	}
	read := func(out string) reader.Summary {
		t.Helper()
		s, err := reader.Read(d.Reader, strings.NewReader(out), reader.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	run := d.Plan.Run[0]

	// With no environment the run is an error, and none is made.
	if out, err := command(run.Argv, run.Env); err == nil || read(out).Failed != 1 {
		t.Fatalf("with no .venv: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, ".venv")); !os.IsNotExist(err) {
		t.Fatalf("the run made an environment: %v", err)
	}
	if out, err := command(d.Setup[0].Argv, d.Setup[0].Env); err != nil {
		t.Skipf("uv cannot sync from its cache: %s", out)
	}

	out, err := command(run.Argv, run.Env)
	s := read(out)
	if err == nil || s.Passed != 1 || s.Failed != 1 || len(s.Failures) != 1 || s.Failures[0].Test != "test_bad" ||
		!strings.Contains(s.Failures[0].Output, "add(1, 1)") {
		t.Fatalf("a failing run: %v, %+v\n%s", err, s, out)
	}
	// A test that ends the process with status 0 leaves no report.
	write("tests/test_app.py", "import os\n\n\ndef test_exit():\n    os._exit(0)\n")
	out, err = command(run.Argv, run.Env)
	if s := read(out); err != nil || s.Failed != 1 || s.Passed != 0 {
		t.Fatalf("os._exit(0): %v, %+v\n%s", err, s, out)
	}
}
