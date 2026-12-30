package lsp

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChristopherDavenport/agentworkspace"

	"github.com/ChristopherDavenport/agentecosystem/lsp/internal/jsonrpc"
)

var pyFiles = map[string]string{
	".gitignore":           ".venv/\n__pycache__/\n",
	"pyproject.toml":       "[project]\nname = \"demo\"\nversion = \"0\"\n",
	"src/demo/__init__.py": "",
	"src/demo/calc.py":     "def add(a: int, b: int) -> int:\n    return a + b\n",
	"src/demo/use.py":      "from demo.calc import add\n\nTOTAL = add(1, 2)\n",
	"src/demo/app.py":      "import dep\n\nprint(dep.thing())\n",
	"src/demo/broken.py":   "from demo.calc import add\n\nadd(1, \"2\")\n",
	"tests/test_calc.py":   "from demo.calc import add\n\n\ndef test_add():\n    assert add(1, 2) == 3\n",
}

// pyUses are the lines of pyFiles that name add.
var pyUses = []string{
	"src/demo/broken.py:1", "src/demo/broken.py:3", "src/demo/calc.py:1",
	"src/demo/use.py:1", "src/demo/use.py:3", "tests/test_calc.py:1", "tests/test_calc.py:5",
}

const pyNewFile = "from demo.calc import add\n\nadd(3, 4)\n"

// needPyright skips the test when pyright or a python to make an
// environment with is missing.
func needPyright(t *testing.T) {
	t.Helper()
	for _, name := range []string{"pyright-langserver", "python3"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skipf("%s is not on PATH", name)
		}
	}
}

// pyVenv makes dir's .venv, with no network, and returns its site-packages.
func pyVenv(t *testing.T, dir string) string {
	t.Helper()
	cmd := exec.Command("python3", "-m", "venv", "--without-pip", ".venv")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("python3 -m venv does not run: %v\n%s", err, out)
	}
	found, err := filepath.Glob(filepath.Join(dir, ".venv/lib/python*/site-packages"))
	if err != nil || len(found) != 1 {
		t.Fatalf("site-packages = %v, %v", found, err)
	}
	return found[0]
}

func pyWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// pyInstall puts a package in site-packages as an installer would.
func pyInstall(t *testing.T, site, name string) {
	t.Helper()
	pyWrite(t, filepath.Join(site, name, "__init__.py"), "def thing() -> int:\n    return 1\n")
}

// pyManager runs the shipped python pair over ws. Nothing is started.
func pyManager(t *testing.T, ws *agentworkspace.Local, opts Options) *Manager {
	t.Helper()
	opts.Allow = AllowAll
	opts.StartTimeout, opts.QueryTimeout = 60*time.Second, 60*time.Second
	m, err := NewManager(ws, []Pair{Shipped()["python"]}, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	return m
}

// pyErrors are the lines of file that Diagnostics reports, which must be
// final.
func pyErrors(ctx context.Context, t *testing.T, m *Manager, file string) []int {
	t.Helper()
	res, err := m.Diagnostics(ctx, file)
	if err != nil || !res.Answered || !res.Settled {
		t.Fatalf("diagnostics of %q = %+v, %v", file, res, err)
	}
	var lines []int
	for _, d := range res.Diagnostics {
		lines = append(lines, d.Line)
	}
	slices.Sort(lines)
	return lines
}

func TestPyright(t *testing.T) {
	needPyright(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	ws, dir := tsPlace(t, pyFiles, nil)
	pyInstall(t, pyVenv(t, dir), "dep")
	add := Position{File: "src/demo/calc.py", Line: 1, Symbol: "add"}

	// The first question after a start: without the wait it is one edit.
	m := pyManager(t, ws, Options{})
	ren, err := m.Rename(ctx, add, "plus")
	if err != nil || !ren.Answered || ren.Message != "" {
		t.Fatalf("rename = %+v, %v", ren, err)
	}
	if got := slices.Compact(editedLines(ren.Files)); !slices.Equal(got, pyUses) {
		t.Fatalf("rename edits %v, want %v", got, pyUses)
	}

	def, err := m.Definition(ctx, Position{File: "src/demo/app.py", Line: 3, Symbol: "thing"})
	if err != nil || len(def.Locations) != 1 || !strings.HasSuffix(def.Locations[0].File, "site-packages/dep/__init__.py") {
		t.Fatalf("definition = %+v, %v", def, err)
	}

	// Diagnostics: a file never named, then one the server already had, and
	// one broken and mended by an edit elsewhere.
	if got := pyErrors(ctx, t, m, "src/demo/broken.py"); !slices.Equal(got, []int{3}) {
		t.Fatalf("diagnostics of broken.py on lines %v", got)
	}
	if got := pyErrors(ctx, t, m, "src/demo/use.py"); len(got) != 0 {
		t.Fatalf("diagnostics of use.py on lines %v", got)
	}
	calc := filepath.Join(dir, "src/demo/calc.py")
	pyWrite(t, calc, strings.Replace(pyFiles["src/demo/calc.py"], "add", "plus", 1))
	if got := pyErrors(ctx, t, m, "src/demo/use.py"); !slices.Equal(got, []int{1}) {
		t.Fatalf("after add was renamed, diagnostics of use.py on lines %v", got)
	}
	pyWrite(t, calc, pyFiles["src/demo/calc.py"])
	if got := pyErrors(ctx, t, m, "src/demo/use.py"); len(got) != 0 {
		t.Fatalf("after add was back, diagnostics of use.py on lines %v", got)
	}

	// A file just made, untracked and then committed, is in the next answer.
	want := slices.Clone(pyUses)
	for _, f := range []struct {
		name   string
		commit bool
	}{{"src/demo/made.py", false}, {"src/demo/sub/committed.py", true}} {
		pyWrite(t, filepath.Join(dir, f.name), pyNewFile)
		if f.commit {
			for _, args := range [][]string{{"add", f.name}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "new"}} {
				cmd := exec.Command("git", args...)
				cmd.Dir = dir
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
			}
		}
		want = append(want, f.name+":1", f.name+":3")
		slices.Sort(want)
		refs, err := m.References(ctx, add, true)
		if err != nil || !refs.Answered {
			t.Fatalf("references = %+v, %v", refs, err)
		}
		if got := placeLines(refs.Locations); !slices.Equal(got, want) {
			t.Fatalf("references after %s = %v, want %v", f.name, got, want)
		}
	}
	if err := os.Rename(filepath.Join(dir, "src/demo/made.py"), filepath.Join(dir, "src/demo/moved.py")); err != nil {
		t.Fatal(err)
	}
	for i := range want {
		want[i] = strings.Replace(want[i], "made.py", "moved.py", 1)
	}
	slices.Sort(want)
	// Diagnostics first, of the files git lists, the new one opened by none.
	res, err := m.Diagnostics(ctx, "")
	if err != nil || !res.Settled || res.Message != "" {
		t.Fatalf("diagnostics = %+v, %v", res, err)
	}
	refs, err := m.References(ctx, add, true)
	if got := placeLines(refs.Locations); err != nil || !slices.Equal(got, want) {
		t.Fatalf("references after a rename = %v, %v, want %v", got, err, want)
	}
}

// A pair below a hidden directory, which pyright excludes only below the
// directory it serves, sees a new file as any other does.
func TestPyrightHiddenDir(t *testing.T) {
	needPyright(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ws, dir := tsPlace(t, map[string]string{
		".tools/app/pyproject.toml": "[project]\nname = \"app\"\nversion = \"0\"\n",
		".tools/app/calc.py":        pyFiles["src/demo/calc.py"],
	}, nil)
	p := Shipped()["python"]
	p.Dir = ".tools/app"
	m, err := NewManager(ws, []Pair{p}, Options{Allow: AllowAll, StartTimeout: time.Minute, QueryTimeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	add := Position{File: ".tools/app/calc.py", Line: 1, Symbol: "add"}
	if res, err := m.References(ctx, add, true); err != nil || len(res.Locations) != 1 {
		t.Fatalf("references = %+v, %v", res, err)
	}
	pyWrite(t, filepath.Join(dir, ".tools/app/made.py"), "from calc import add\n\nadd(3, 4)\n")
	res, err := m.References(ctx, add, true)
	want := []string{".tools/app/calc.py:1", ".tools/app/made.py:1", ".tools/app/made.py:3"}
	if got := placeLines(res.Locations); err != nil || !slices.Equal(got, want) {
		t.Fatalf("references = %v, %v, want %v", got, err, want)
	}
}

// A .venv that leads outside the workspace is one pyright follows and the
// workspace cannot read: it is not said to be missing.
func TestPyrightLinkedVenv(t *testing.T) {
	needPyright(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ws, dir := tsPlace(t, pyFiles, nil)
	outside := t.TempDir()
	pyInstall(t, pyVenv(t, outside), "dep")
	if err := os.Symlink(filepath.Join(outside, ".venv"), filepath.Join(dir, ".venv")); err != nil {
		t.Fatal(err)
	}
	m := pyManager(t, ws, Options{})
	def, err := m.Definition(ctx, Position{File: "src/demo/app.py", Line: 3, Symbol: "thing"})
	if err != nil || len(def.Locations) != 1 || !strings.HasSuffix(def.Locations[0].File, "site-packages/dep/__init__.py") {
		t.Fatalf("definition = %+v, %v", def, err)
	}
	if !strings.HasPrefix(def.Message, ".venv in the workspace root cannot be read in the workspace") {
		t.Fatalf("message = %q", def.Message)
	}
}

// A reload is for a file that is new, not for one only edited.
func TestPyrightWhatAppears(t *testing.T) {
	ws := newEnv(t, map[string]string{"a.py": "a = 1\n", "b.py": "b = 1\n", "c.py": "c = 1\n", "d.py": "d = 1\n"}, true)
	commit := func(add string) {
		ws.git(t, "add", add)
		ws.git(t, "commit", "-q", "-m", add)
	}
	ws.git(t, "checkout", "-q", "-b", "other")
	ws.write(t, "d.py", "d = 2\n")
	ws.write(t, "there.py", "e = 1\n")
	commit("-A")
	ws.git(t, "checkout", "-q", "-")
	m := newManager(t, ws, Options{}, Shipped()["python"])
	s := m.list()[0]
	r, w := io.Pipe()
	sess := session{conn: jsonrpc.NewConn(r, io.Discard), diag: newDiagnosing()}
	t.Cleanup(func() { sess.conn.Close(); w.Close() })
	s.baseline(tctx(t), sess)
	for _, step := range []struct {
		name string
		do   func()
		want bool
	}{
		{"an edit", func() { ws.write(t, "a.py", "a = 2\n") }, false},
		{"an untracked file", func() { ws.write(t, "new.py", "x = 1\n") }, true},
		{"a staged file", func() { ws.write(t, "staged.py", "x = 1\n"); ws.git(t, "add", "staged.py") }, true},
		{"a committed file", func() { ws.write(t, "committed.py", "x = 1\n"); commit("committed.py") }, true},
		{"an edit committed", func() { ws.write(t, "b.py", "b = 2\n"); commit("b.py") }, false},
		{"a file not the pair's", func() { ws.write(t, "notes.md", "x\n") }, false},
		{"a deletion", func() { ws.git(t, "rm", "-q", "c.py") }, false},
		{"a deleted file back", func() { ws.git(t, "checkout", "-q", "HEAD", "--", "c.py") }, true},
		{"a branch's files", func() { ws.git(t, "checkout", "-q", "other") }, true},
		{"an edit on a new branch", func() { ws.git(t, "checkout", "-q", "-b", "edits"); ws.write(t, "d.py", "d = 3\n"); commit("d.py") }, false},
		{"a switch of edits alone", func() { ws.git(t, "checkout", "-q", "other") }, false},
	} {
		step.do()
		s.syncMu.Lock()
		s.appeared = false
		s.syncListing(tctx(t), sess)
		got := s.appeared
		s.syncMu.Unlock()
		if got != step.want {
			t.Errorf("%s: appeared %v, want %v", step.name, got, step.want)
		}
	}
}

// A line that may be of a listing made before a change is not taken for the
// one that follows it.
func TestPyrightRearm(t *testing.T) {
	l := newLoading()
	line := json.RawMessage(`{"type":3,"message":"Found 2 source files"}`)
	quiescent := func(want bool, when string) {
		t.Helper()
		if l.quiescent != want {
			t.Fatalf("%s: quiescent %v", when, l.quiescent)
		}
	}
	l.scanned("window/logMessage", line)
	quiescent(true, "after the first line")
	l.rearm()
	l.scanned("window/logMessage", line)
	quiescent(false, "after a line before the question")
	s := &server{root: "/w"}
	if _, err := s.pyRequests(l)(context.Background(), "workspace/configuration", json.RawMessage(`{"items":[{"section":"python"}]}`)); err != nil {
		t.Fatal(err)
	}
	quiescent(false, "after the question")
	l.scanned("window/logMessage", line)
	quiescent(true, "after the line that follows")
}

// sentFrames takes what a connection writes, a message a write.
type sentFrames chan []byte

func (c sentFrames) Write(b []byte) (int, error) {
	c <- b
	return len(b), nil
}

// A pyright that has not asked for its configuration is told again; one that
// has is not.
func TestPyrightToldAgain(t *testing.T) {
	m := newManager(t, newEnv(t, map[string]string{"a.py": ""}, false), Options{}, Shipped()["python"])
	s := m.list()[0]
	r, w := io.Pipe()
	sent := make(sentFrames, 4)
	sess := session{conn: jsonrpc.NewConn(r, sent), load: newLoading(), diag: newDiagnosing()}
	t.Cleanup(func() { sess.conn.Close(); w.Close() })
	reload := func() {
		s.syncMu.Lock()
		defer s.syncMu.Unlock()
		s.pyReload(tctx(t), sess)
	}
	sess.load.rearm()
	reload() // neither the environment nor a file has changed
	select {
	case b := <-sent:
		if !strings.Contains(string(b), "workspace/didChangeConfiguration") {
			t.Fatalf("sent %s", b)
		}
	case <-tctx(t).Done():
		t.Fatal("nothing was sent")
	}
	if _, err := s.pyRequests(sess.load)(tctx(t), "workspace/configuration", json.RawMessage(`{"items":[]}`)); err != nil {
		t.Fatal(err)
	}
	before := sess.load.reloadCount()
	reload() // a reload would rearm before it sends
	if got := sess.load.reloadCount(); got != before {
		t.Fatalf("told again after it asked: %d reloads, were %d", got, before)
	}
}

func TestPyrightEnvironment(t *testing.T) {
	needPyright(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	ws, dir := tsPlace(t, pyFiles, nil)
	m := pyManager(t, ws, Options{})
	const note = "no .venv in the workspace root: installed packages do not resolve; make one with uv sync"

	def, err := m.Definition(ctx, Position{File: "src/demo/app.py", Line: 3, Symbol: "thing"})
	if err != nil || !def.Answered || len(def.Locations) != 0 || def.Message != note {
		t.Fatalf("definition with no .venv = %+v, %v", def, err)
	}
	if got := pyErrors(ctx, t, m, "src/demo/app.py"); !slices.Equal(got, []int{1}) {
		t.Fatalf("with no .venv, diagnostics on lines %v", got)
	}

	// Made after the start, and asked about at once.
	site := pyVenv(t, dir)
	pyInstall(t, site, "dep")
	res, err := m.Diagnostics(ctx, "src/demo/app.py")
	if err != nil || !res.Settled || res.Message != "" || len(res.Diagnostics) != 0 {
		t.Fatalf("with a .venv made, diagnostics = %+v, %v", res, err)
	}

	// Then a package installed into it.
	pyWrite(t, filepath.Join(dir, "src/demo/later.py"), "import extra\n\nextra.thing()\n")
	if got := pyErrors(ctx, t, m, "src/demo/later.py"); !slices.Equal(got, []int{1}) {
		t.Fatalf("before the install, diagnostics on lines %v", got)
	}
	pyInstall(t, site, "extra")
	if got := pyErrors(ctx, t, m, "src/demo/later.py"); len(got) != 0 {
		t.Fatalf("after the install, diagnostics on lines %v", got)
	}
}

// What a pair with Pyright is told and tells no other server is.
func TestPyrightOnly(t *testing.T) {
	ws, _ := tsPlace(t, pyFiles, nil)
	for name, p := range Shipped() {
		m, err := NewManager(ws, []Pair{p}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		caps := m.list()[0].initializeParams()["capabilities"].(map[string]any)
		_, pulls := caps["textDocument"].(map[string]any)["diagnostic"]
		_, configures := caps["workspace"].(map[string]any)["configuration"]
		if want := name == "python"; pulls != want || configures != want || p.Pyright != want {
			t.Errorf("%s: diagnostic %v, configuration %v, Pyright %v, want %v", name, pulls, configures, p.Pyright, want)
		}
		m.Close()
	}
}

func TestPyrightAnswers(t *testing.T) {
	s := &server{root: "/w/svc"}
	for _, c := range []struct{ method, params, want string }{
		{"workspace/configuration", `{"items":[{"section":"python"},{"section":"python.analysis"}]}`, `[{"pythonPath":"/w/svc/.venv/bin/python"},null]`},
		{"client/registerCapability", `{}`, `null`},
	} {
		res, err := s.pyRequests(newLoading())(context.Background(), c.method, json.RawMessage(c.params))
		got, _ := json.Marshal(res)
		if err != nil || string(got) != c.want {
			t.Errorf("%s = %s, %v; want %s", c.method, got, err, c.want)
		}
	}
	for message, want := range map[string]bool{
		"Found 7 source files":       true,
		"Found 1 source file":        true,
		"No source files found.":     true,
		"Found 7 source files soon":  false,
		"Searching for source files": false,
	} {
		l := newLoading()
		params, _ := json.Marshal(map[string]any{"type": 3, "message": message})
		l.scanned("window/logMessage", params)
		if l.quiescent != want {
			t.Errorf("%q: quiescent %v, want %v", message, l.quiescent, want)
		}
	}
}
