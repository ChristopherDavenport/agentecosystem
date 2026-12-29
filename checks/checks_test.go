package checks

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ChristopherDavenport/agentworkspace"

	"github.com/ChristopherDavenport/agentecosystem/internal/naming"

	"github.com/ChristopherDavenport/agentecosystem/lsp"
	"github.com/ChristopherDavenport/agentecosystem/reader"
)

// pytestLock is a uv.lock that holds pytest.
const pytestLock = "version = 1\n\n[[package]]\nname = \"pytest\"\nversion = \"9.2.0\"\n"

// tree is a tree of empty files, but a uv.lock is pytestLock.
func tree(files ...string) fstest.MapFS {
	m := fstest.MapFS{}
	for _, f := range files {
		m[f] = &fstest.MapFile{}
		if path.Base(f) == "uv.lock" {
			m[f].Data = []byte(pytestLock)
		}
	}
	return m
}

func names(ds []Derived) string {
	var out []string
	for _, d := range ds {
		out = append(out, d.Name)
	}
	return strings.Join(out, ",")
}

func TestShippedAreValid(t *testing.T) {
	lspNames := lsp.Shipped()
	readers := reader.Names()
	for eco, defs := range Shipped() {
		if _, ok := lspNames[eco]; !ok {
			t.Errorf("%s is not an ecosystem name lsp uses", eco)
		}
		for _, d := range defs {
			id := eco + "/" + d.Kind
			if err := d.Plan.Check(); err != nil {
				t.Errorf("%s: %v", id, err)
			}
			if d.Description == "" || len(d.Description) > 200 {
				t.Errorf("%s: description of %d bytes", id, len(d.Description))
			}
			if !slices.Contains(readers, d.Reader) {
				t.Errorf("%s: no reader %q", id, d.Reader)
			}
			for _, p := range d.Tests {
				if !slices.Contains(d.Plan.Restore, p) {
					t.Errorf("%s: test pattern %q is not in Restore", id, p)
				}
			}
			for _, p := range d.Plan.Restore {
				if _, err := agentworkspace.ParseRestore(p); err != nil {
					t.Errorf("%s: %v", id, err)
				}
			}
			if d.Tested != ((eco == "go" || eco == "rust" || eco == "python") && d.Kind == "test") {
				t.Errorf("%s: only the go, rust and python test checks are run for real", id)
			}
		}
	}
	// A caller that changes a result does not change the table.
	a := Shipped()
	a["go"][0].Plan.Run[0].Argv[0] = "changed"
	if Shipped()["go"][0].Plan.Run[0].Argv[0] != "go" {
		t.Fatal("Shipped shares its slices")
	}
}

func TestDiscover(t *testing.T) {
	tests := []struct {
		name  string
		files []string
		opts  Options
		want  string
	}{
		{"no project", []string{"README.md", "src/x.txt"}, Options{}, ""},
		{"single module", []string{"go.mod", "a.go"}, Options{}, "go-test,go-vet"},
		{"kinds", []string{"go.mod"}, Options{Kinds: []string{"vet"}}, "go-vet"},
		{"nested modules", []string{"go.mod", "a.go", "tools/go.mod", "tools/t.go", "x/y/go.mod", "x/y/z/z.go"}, Options{Kinds: []string{"test"}}, "go-test,go-test-tools,go-test-x-y"},
		{"a module of several with no Go file of its own", []string{"go.mod", "a/go.mod", "a/a.go", "b/go.mod", "b/x.css", "b/_c/c.go"}, Options{Kinds: []string{"test"}}, "go-test-a"},
		{"modules whose code is where other tools build", []string{"go.mod", "build/b.go", "a/go.mod", "a/dist/d.go", "b/go.mod", "b/target/t.go", "c/go.mod", "c/vendor/v.go", "c/testdata/t.go", "c/.d/d.go"}, Options{Kinds: []string{"test"}}, "go-test,go-test-a,go-test-b"},
		{"go.work: a check for each module", []string{"go.work", "go.mod", "x.go", "a/go.mod", "a/a.go", "b/go.mod", "b/b.go"}, Options{Kinds: []string{"test"}}, "go-test,go-test-a,go-test-b"},
		// An empty package.json has no test script; node_test.go has the rest.
		{"mixed go and node", []string{"go.mod", "web/package.json", "web/tsconfig.json"}, Options{Kinds: []string{"test"}}, "go-test"},
		{"only the enabled", []string{"go.mod", "Cargo.toml", "pyproject.toml", "uv.lock"}, Options{Enabled: []string{"rust", "python"}}, "python-test,rust-test"},
		{"all by name", []string{"Cargo.toml"}, Options{Enabled: []string{"all"}}, "rust-test"},
		{"skipped directories", []string{"vendor/go.mod", "node_modules/p/go.mod", "ok/go.mod"}, Options{Kinds: []string{"test"}}, "go-test-ok"},
		{"python nest is one project", []string{"pyproject.toml", "uv.lock", "sub/pyproject.toml"}, Options{}, "python-test"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ds, _, err := Discover(context.Background(), tree(tt.files...), tt.opts)
			if err != nil {
				t.Fatal(err)
			}
			if got := names(ds); got != tt.want {
				t.Fatalf("checks = %q, want %q", got, tt.want)
			}
			for _, d := range ds {
				if !nameRE.MatchString(d.Name) {
					t.Errorf("name %q is not valid", d.Name)
				}
				if err := d.Default.Plan.Check(); err != nil {
					t.Errorf("%s: %v", d.Name, err)
				}
			}
		})
	}
}

func TestDiscoverMovesTheProjectsPaths(t *testing.T) {
	ds, _, err := Discover(context.Background(), tree("go.mod", "x.go", "tools/go.mod", "tools/t.go"), Options{Kinds: []string{"test"}})
	if err != nil || len(ds) != 2 {
		t.Fatalf("checks = %v, %v", names(ds), err)
	}
	root, sub := ds[0], ds[1]
	if root.Dir != "" || root.Default.Plan.Run[0].Dir != "" || len(root.Notes) != 0 {
		t.Fatalf("root = %+v", root)
	}
	if sub.Dir != "tools" || sub.Default.Plan.Run[0].Dir != "tools" || sub.Default.Plan.Baseline.Build[0].Dir != "tools" {
		t.Fatalf("sub = %+v", sub)
	}
	// The go patterns match at any depth: kept, with a note for each.
	if !slices.Equal(sub.Default.Plan.Restore, []string{"**/*_test.go", "**/testdata/**"}) || len(sub.Notes) != 2 {
		t.Fatalf("restore = %v, notes = %v", sub.Default.Plan.Restore, sub.Notes)
	}
	if !slices.Equal(sub.Default.Tests, sub.Default.Plan.Restore) {
		t.Fatalf("tests = %v", sub.Default.Tests)
	}
	// The root's table was not changed by the move.
	if Shipped()["go"][0].Plan.Run[0].Dir != "" {
		t.Fatal("the shipped default was changed")
	}
}

func TestMovePattern(t *testing.T) {
	tests := []struct {
		pat, dir, want string
		wide           bool
	}{
		{"tests/**", "crates/a", "crates/a/tests/**", false},
		{"conftest.py", "svc", "svc/conftest.py", false},
		{"**/*_test.go", "tools", "**/*_test.go", true},
		{"**/testdata/**", "tools", "**/testdata/**", true},
		{"**/conftest.py", "svc", "**/conftest.py", true},
		{"tests/**", "has[glob]", "tests/**", true}, // the directory cannot be named in the grammar
		{"not a pattern ***", "x", "not a pattern ***", true},
	}
	for _, tt := range tests {
		got, wide := naming.MovePattern(tt.pat, tt.dir)
		if got != tt.want || wide != tt.wide {
			t.Errorf("MovePattern(%q, %q) = %q, %v; want %q, %v", tt.pat, tt.dir, got, wide, tt.want, tt.wide)
		}
	}
	// And for a real default: rust's tests/** moves, **/tests/** stays.
	ds, _, _ := Discover(context.Background(), tree("crates/a/Cargo.toml"), Options{})
	if len(ds) != 1 || !slices.Equal(ds[0].Default.Plan.Restore, []string{"crates/a/tests/**", "**/tests/**"}) || len(ds[0].Notes) != 1 {
		t.Fatalf("rust = %+v", ds)
	}
	if err := ds[0].Default.Plan.Check(); err != nil {
		t.Fatal(err)
	}
}

func TestNames(t *testing.T) {
	// Directories that slug alike, a long one, and one with no letters.
	files := []string{"a/b/go.mod", "a-b/go.mod", "a_b/go.mod", "x/" + strings.Repeat("very-long-directory/", 3) + "go.mod", "x/y/z/go.mod"}
	for _, f := range files {
		files = append(files, path.Dir(f)+"/x.go")
	}
	opts := Options{Kinds: []string{"test"}, MaxDepth: 8}
	ds, _, err := Discover(context.Background(), tree(files...), opts)
	if err != nil || len(ds) != len(files)/2 {
		t.Fatalf("checks = %v, %v", names(ds), err)
	}
	seen := map[string]bool{}
	for _, d := range ds {
		if !nameRE.MatchString(d.Name) || seen[d.Name] {
			t.Errorf("name %q is invalid or repeated (all: %s)", d.Name, names(ds))
		}
		seen[d.Name] = true
	}
	// Stable: the same tree gives the same names.
	again, _, _ := Discover(context.Background(), tree(files...), opts)
	if names(again) != names(ds) {
		t.Fatalf("names changed: %s vs %s", names(again), names(ds))
	}
	// Plain directories keep readable names.
	if !strings.Contains(names(ds), "go-test-a-b") {
		t.Fatalf("names = %s", names(ds))
	}
	used := map[string]bool{}
	n1 := uniqueName("typescript", "test", "packages/some/very/deeply/nested/project", used)
	if len(n1) > 32 || !nameRE.MatchString(n1) {
		t.Fatalf("overflow name = %q", n1)
	}
	if n2 := uniqueName("typescript", "test", "packages/some/very/deeply/nested/project", used); n2 == n1 || !nameRE.MatchString(n2) {
		t.Fatalf("collision name = %q after %q", n2, n1)
	}
	if got := uniqueName("go", "test", "日本", map[string]bool{}); !nameRE.MatchString(got) {
		t.Fatalf("name = %q", got)
	}
}

func TestDiscoverBoundsAndReport(t *testing.T) {
	var files []string
	for i := range 6 {
		files = append(files, fmt.Sprintf("m%d/go.mod", i), fmt.Sprintf("m%d/x.go", i))
	}
	ds, rep, err := Discover(context.Background(), tree(files...), Options{Kinds: []string{"test"}, MaxChecks: 2})
	if err != nil || len(ds) != 2 || !rep.ChecksCut {
		t.Fatalf("checks = %s, rep = %+v, %v", names(ds), rep, err)
	}
	_, rep, _ = Discover(context.Background(), tree("a/b/c/d/e/f/go.mod"), Options{MaxDepth: 2})
	if !rep.DirsCut {
		t.Fatalf("rep = %+v", rep)
	}
	_, rep, _ = Discover(context.Background(), tree(files...), Options{MaxDirs: 3})
	if !rep.DirsCut {
		t.Fatalf("rep = %+v", rep)
	}
	_, rep, _ = Discover(context.Background(), tree(files...), Options{MaxEntries: 2})
	if !rep.EntriesCut {
		t.Fatalf("rep = %+v", rep)
	}
	ds, rep, _ = Discover(context.Background(), tree("go.mod"), Options{Enabled: []string{"cobol", "go"}})
	if len(rep.Unknown) != 1 || rep.Unknown[0] != "cobol" || len(ds) != 2 {
		t.Fatalf("checks = %s, rep = %+v", names(ds), rep)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := Discover(ctx, tree("go.mod"), Options{}); err == nil {
		t.Fatal("a cancelled context was ignored")
	}
}

func TestDiscoverDoesNotFollowASymlinkedDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "real", "go.mod"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	ds, _, err := Discover(context.Background(), os.DirFS(dir), Options{Kinds: []string{"test"}})
	if err != nil || names(ds) != "go-test-real" {
		t.Fatalf("checks = %s, %v", names(ds), err)
	}
}

// TestGoTestRunsForReal takes the derived Go check of a temp module with
// one failing test, runs its Run command as a process in the project's
// directory, and reads the output with the check's reader.
func TestGoTestRunsForReal(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not on PATH")
	}
	root := t.TempDir()
	dir := filepath.Join(root, "svc")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"go.mod":    "module example.com/svc\n\ngo 1.22\n",
		"a.go":      "package svc\n\nfunc Add(a, b int) int { return a + b }\n",
		"a_test.go": "package svc\n\nimport \"testing\"\n\nfunc TestAddOK(t *testing.T) { if Add(1, 2) != 3 { t.Fatal(\"bad\") } }\nfunc TestAddBad(t *testing.T) { if Add(1, 1) != 3 { t.Errorf(\"1+1 is %d\", Add(1, 1)) } }\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ds, _, err := Discover(context.Background(), os.DirFS(root), Options{Kinds: []string{"test"}})
	if err != nil || len(ds) != 1 || ds[0].Name != "go-test-svc" || ds[0].Dir != "svc" {
		t.Fatalf("checks = %+v, %v", ds, err)
	}
	d := ds[0]
	run := d.Default.Plan.Run[0]
	cmd := exec.Command(run.Argv[0], run.Argv[1:]...)
	cmd.Dir = filepath.Join(root, run.Dir)
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off", "GOTOOLCHAIN=local")
	out, _ := cmd.Output() // the failing test makes it exit non-zero
	s, err := reader.Read(d.Default.Reader, strings.NewReader(string(out)), reader.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if s.Passed != 1 || s.Failed != 1 || len(s.Failures) != 1 || s.Failures[0].Test != "TestAddBad" || !strings.Contains(s.Failures[0].Output, "1+1 is 2") {
		t.Fatalf("summary = %+v", s)
	}
}
