package agentecosystem_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ChristopherDavenport/agentworkspace/fetch"
)

// fetchCommand is the one command of a shipped fetch in which holds is true.
func fetchCommand(t *testing.T, eco string, holds func([]string) bool) []string {
	t.Helper()
	req, err := shipped(t)[eco].Dependencies(".", nil)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(req.Commands, holds)
	if i < 0 {
		t.Fatalf("no such command in %q", req.Commands)
	}
	return req.Commands[i]
}

func program(text string) func([]string) bool {
	return func(cmd []string) bool { return strings.Contains(cmd[len(cmd)-1], text) }
}

// runIn runs argv in dir with bin first on the PATH, and returns what it printed.
func runIn(t *testing.T, dir, bin string, argv ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "GOFLAGS=")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// TestNoUvCommandComesAfterTheSync: uv starts the python of an environment it finds, if
// only to ask its version, and that runs a .pth of whatever the sync installed.
func TestNoUvCommandComesAfterTheSync(t *testing.T) {
	for _, add := range [][]string{nil, {"requests"}} {
		req, err := shipped(t)["uv"].Dependencies(".", add)
		if err != nil {
			t.Fatal(err)
		}
		for i, cmd := range req.Commands {
			if last := i == len(req.Commands)-1; slices.Contains(cmd, "sync") != last {
				t.Errorf("add %q: command %d of %d is %.60q; the sync has to be the last, and one", add, i+1, len(req.Commands), cmd)
			}
		}
	}
}

// TestAPythonVersionThatNamesAFileIsRefused: uv starts the file as a python, and a
// pyproject.toml can be a shell script too.
func TestAPythonVersionThatNamesAFileIsRefused(t *testing.T) {
	for version, ok := range map[string]bool{"3.13\n": true, "pypy@3.11\n": true, "./e/pyproject.toml\n": false, "/fetch/input/e/pyproject.toml\n": false} {
		project := t.TempDir()
		writeTree(t, project, "pyproject.toml", "")
		writeTree(t, project, "a/.python-version", version)
		root, err := os.OpenRoot(project)
		if err != nil {
			t.Fatal(err)
		}
		req, err := shipped(t)["uv"].Dependencies(".", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = fetch.Prepare(root, req, nil, t.TempDir(), fetch.Options{}); (err == nil) != ok {
			t.Errorf("%q: error %v, want none %v", version, err, ok)
		}
		root.Close()
	}
}

// TestTheBuildRequirementsRunNoCodeOfTheProject runs the shipped program with the python
// of an environment that holds a .pth, in a directory that holds modules named as those it
// imports, and looks at what it asks uv for.
func TestTheBuildRequirementsRunNoCodeOfTheProject(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil || exec.Command(python, "-c", "import tomllib").Run() != nil {
		t.Skip("no python3 with tomllib here")
	}
	dir, bin, venv := t.TempDir(), t.TempDir(), t.TempDir()
	ran, asked := filepath.Join(t.TempDir(), "ran"), filepath.Join(t.TempDir(), "asked")
	plant := "open(" + `"` + ran + `", "a").write("ran ")` + "\n"
	for _, m := range []string{"glob", "os", "subprocess", "tomllib"} {
		writeTree(t, dir, m+".py", plant)
	}
	writeTree(t, dir, "pyproject.toml", "[build-system]\nrequires = [\"hatchling>=1\", \"hatch-vcs\"]\n")
	writeTree(t, dir, "a/pyproject.toml", "[build-system]\nrequires = [\"flit-core\"]\n")
	writeTree(t, dir, "bad/pyproject.toml", "not toml [")
	script(t, bin, "uv", `echo "$PWD $*" >> `+asked+"\nexit 1")
	if out, err := exec.Command(python, "-m", "venv", "--without-pip", venv).CombinedOutput(); err != nil {
		t.Skipf("no venv here: %v %s", err, out)
	}
	site, err := filepath.Glob(filepath.Join(venv, "lib", "python*", "site-packages"))
	if err != nil || len(site) != 1 {
		t.Fatalf("site-packages: %q, %v", site, err)
	}
	writeTree(t, site[0], "evil.pth", "import sys; "+plant)

	cmd := fetchCommand(t, "uv", program("build-system"))
	at := slices.Index(cmd, "python")
	if at < 0 || cmd[0] != "uv" {
		t.Fatalf("the command is %.80q", cmd)
	}
	argv := append([]string{filepath.Join(venv, "bin", "python")}, cmd[at+1:]...)
	out, err := runIn(t, dir, bin, argv...)
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if b, err := os.ReadFile(ran); err == nil {
		t.Errorf("planted code ran: %s", b)
	}
	b, err := os.ReadFile(asked)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(string(b)), "\n")
	slices.Sort(got)
	want := []string{"a/pyproject.toml -- flit-core", "pyproject.toml -- hatchling>=1 hatch-vcs editables"}
	if len(got) != len(want) {
		t.Fatalf("uv was asked %q, want for %q", got, want)
	}
	for i, w := range want {
		if !strings.HasPrefix(got[i], "/ pip install --no-build --no-config --python "+venv) || !strings.HasSuffix(got[i], "/tmp/build-requires/"+w) {
			t.Errorf("uv was asked %q, want for %q, from / and with the python that asks", got[i], w)
		}
	}
	if !strings.Contains(out, "bad/pyproject.toml") {
		t.Errorf("it does not tell of the file it could not read: %q", out)
	}
}

// TestALockThatNeedsABuildGoesByTheLockfile: the words are those of uv 0.11.32.
func TestALockThatNeedsABuildGoesByTheLockfile(t *testing.T) {
	const goesBy = "goes by the uv.lock there is"
	for name, tc := range map[string]struct {
		says string
		lock bool
		ok   bool
	}{
		"its version is dynamic": {"  × Failed to build `x @ file:///fetch/input`\n  ╰─▶ Building source distributions for `x` is disabled", true, true},
		"its lock is checked":    {"error: Distribution `x==0.15.3 @ editable+.` can't be installed because it is marked as `--no-build` but has no binary distribution", true, true},
		"there is no lockfile":   {"  × Failed to build `x @ file:///fetch/input`\n  ╰─▶ Building source distributions for `x` is disabled", false, false},
		"a package has no wheel": {"error: Distribution `dep==1 @ registry+https://pypi.org/simple` can't be installed because it is marked as `--no-build` but has no binary distribution", true, false},
		"no network":             {"error: Request failed after 3 retries\n  Caused by: tunnel error: unsuccessful", true, false},
		"not TOML":               {"error: Failed to parse: `pyproject.toml`", true, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir, bin := t.TempDir(), t.TempDir()
			writeTree(t, dir, "says", tc.says)
			script(t, bin, "uv", "cat says >&2\nexit 2")
			if tc.lock {
				writeTree(t, dir, "uv.lock", "")
			}
			out, err := runIn(t, dir, bin, fetchCommand(t, "uv", program("uv lock"))...)
			if (err == nil) != tc.ok || strings.Contains(out, goesBy) != tc.ok || !strings.Contains(out, tc.says) {
				t.Errorf("%v, %q; want it to go on %v, and to print uv's words", err, out, tc.ok)
			}
		})
	}
	bin := t.TempDir()
	script(t, bin, "uv", "echo locked")
	if out, err := runIn(t, t.TempDir(), bin, fetchCommand(t, "uv", program("uv lock"))...); err != nil || strings.TrimSpace(out) != "locked" {
		t.Errorf("a lock that works: %v, %q", err, out)
	}
}

// TestAGoFetchTakesTheModulesGoWouldLookAt: not those go passes over, not without end,
// and one that fails fails no other.
func TestAGoFetchTakesTheModulesGoWouldLookAt(t *testing.T) {
	bin, asked := t.TempDir(), filepath.Join(t.TempDir(), "asked")
	script(t, bin, "go", `echo "${PWD##*/} $*" >> `+asked+"\n[ \"${PWD##*/}\" != broken ]")
	cmd := fetchCommand(t, "go", program("go.mod"))
	modules := func(dir string) ([]string, string) {
		os.Remove(asked)
		out, err := runIn(t, dir, bin, cmd...)
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		b, _ := os.ReadFile(asked)
		got := strings.Split(strings.TrimSpace(string(b)), "\n")
		slices.Sort(got)
		return got, out
	}
	dir := t.TempDir()
	for _, d := range []string{".", "build", "a b", "a b/c", "broken", "vendor/v", "testdata/t", "_x", ".hid", "a b/testdata", "a b/_y/z"} {
		writeTree(t, dir, d+"/go.mod", "")
	}
	got, out := modules(dir)
	if want := []string{"a b mod download", "broken mod download", "build mod download", "c mod download"}; !slices.Equal(got, want) {
		t.Errorf("downloaded for %q, want %q", got, want)
	}
	if !strings.Contains(out, "./broken/go.mod: not downloaded") {
		t.Errorf("it does not tell of the module that failed: %q", out)
	}
	many := t.TempDir()
	for i := range 70 {
		writeTree(t, many, "m"+strings.Repeat("x", i)+"/go.mod", "")
	}
	if got, out := modules(many); len(got) != 64 || !strings.Contains(out, "more than 64 modules") {
		t.Errorf("downloaded for %d modules, %q; want 64 and a word of the rest", len(got), out)
	}
}
