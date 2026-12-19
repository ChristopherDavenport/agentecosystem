package lsp

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChristopherDavenport/agentworkspace"
)

func discoverPlace(t *testing.T, files ...string) *agentworkspace.Local {
	t.Helper()
	dir := t.TempDir()
	for _, f := range files {
		content := ""
		if name, c, ok := strings.Cut(f, "="); ok {
			f, content = name, strings.NewReplacer(`\n`, "\n", `\t`, "\t").Replace(c)
		}
		p := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ws, err := agentworkspace.NewLocal(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.Close() })
	return ws
}

func summary(pairs []Pair) string {
	var out []string
	for _, p := range pairs {
		out = append(out, p.Ecosystem+":"+p.Dir)
	}
	return strings.Join(out, ",")
}

func TestDiscover(t *testing.T) {
	all := []string{"go", "rust", "typescript", "python"}
	tests := []struct {
		name  string
		files []string
		opts  DiscoverOptions
		want  string
	}{
		{"none asked, none found", []string{"go.mod"}, DiscoverOptions{}, ""},
		{"go modules are each a pair", []string{"go.mod", "tools/go.mod", "x/y/go.mod", "x/y/z/go.mod"}, DiscoverOptions{Ecosystems: []string{"go"}}, "go:,go:tools,go:x/y,go:x/y/z"},
		{"go.work names modules: one pair at the root", []string{"go.work=go 1.22\\nuse (\\n\\t./a\\n\\t./b // note\\n)\\nuse ./c\\n", "a/go.mod", "b/go.mod", "c/go.mod", "other/go.mod"}, DiscoverOptions{Ecosystems: []string{"go"}}, "go:,go:other"},
		{"go.work naming the root", []string{"go.work=use .\\n", "go.mod"}, DiscoverOptions{Ecosystems: []string{"go"}}, "go:"},
		{"go.work that names nothing present", []string{"go.work=use ./gone\\n", "a/go.mod"}, DiscoverOptions{Ecosystems: []string{"go"}}, "go:a"},
		{"rust top-most only", []string{"Cargo.toml", "crates/a/Cargo.toml", "other/Cargo.toml"}, DiscoverOptions{Ecosystems: []string{"rust"}}, "rust:"},
		{"rust siblings are separate", []string{"a/Cargo.toml", "b/Cargo.toml"}, DiscoverOptions{Ecosystems: []string{"rust"}}, "rust:a,rust:b"},
		{"typescript prefers tsconfig", []string{"tsconfig.json", "package.json", "web/package.json"}, DiscoverOptions{Ecosystems: []string{"typescript"}}, "typescript:"},
		{"typescript package.json alone", []string{"app/package.json"}, DiscoverOptions{Ecosystems: []string{"typescript"}}, "typescript:app"},
		{"typescript nest below a package.json", []string{"package.json", "packages/a/tsconfig.json"}, DiscoverOptions{Ecosystems: []string{"typescript"}}, "typescript:"},
		{"python markers in order, top-most", []string{"setup.py", "requirements.txt", "sub/pyproject.toml", "req/requirements.txt"}, DiscoverOptions{Ecosystems: []string{"python"}}, "python:"},
		{"python requirements alone", []string{"svc/requirements.txt"}, DiscoverOptions{Ecosystems: []string{"python"}}, "python:svc"},
		{"only the asked ecosystems", []string{"go.mod", "Cargo.toml", "package.json"}, DiscoverOptions{Ecosystems: []string{"rust"}}, "rust:"},
		{"ordered by dir then ecosystem", []string{"b/go.mod", "a/Cargo.toml", "a/go.mod", "a/pyproject.toml"}, DiscoverOptions{Ecosystems: all}, "go:a,python:a,rust:a,go:b"},
		{"skipped directories", []string{"node_modules/x/go.mod", "vendor/go.mod", ".hidden/go.mod", "target/go.mod", "ok/go.mod"}, DiscoverOptions{Ecosystems: []string{"go"}}, "go:ok"},
		{"own skip list", []string{"vendor/go.mod", "gen/go.mod"}, DiscoverOptions{Ecosystems: []string{"go"}, Skip: []string{"gen"}}, "go:vendor"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pairs, rep, err := Discover(context.Background(), discoverPlace(t, tt.files...), tt.opts)
			if err != nil {
				t.Fatal(err)
			}
			if got := summary(pairs); got != tt.want {
				t.Fatalf("pairs = %q, want %q (report %+v)", got, tt.want, rep)
			}
		})
	}
}

func TestDiscoverUsesShippedAndOverrides(t *testing.T) {
	ws := discoverPlace(t, "go.mod", "ui/package.json")
	pairs, rep, err := Discover(context.Background(), ws, DiscoverOptions{
		Ecosystems: []string{"go", "typescript", "cobol", "go"},
		Overrides:  map[string][]string{"go": {"my-gopls", "-remote=auto"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Unknown) != 1 || rep.Unknown[0] != "cobol" {
		t.Fatalf("report = %+v", rep)
	}
	if len(pairs) != 2 {
		t.Fatalf("pairs = %+v", pairs)
	}
	if g := pairs[0]; g.Ecosystem != "go" || strings.Join(g.Command, " ") != "my-gopls -remote=auto" || g.LanguageID != "go" || g.Globs[0] != "**/*.go" {
		t.Fatalf("go = %+v", g)
	}
	if ts := pairs[1]; ts.Dir != "ui" || ts.Command[0] != "typescript-language-server" {
		t.Fatalf("ts = %+v", ts)
	}
	// The shipped table is not changed by an override.
	if Shipped()["go"].Command[0] != "gopls" {
		t.Fatal("the shipped command was changed")
	}
}

func TestDiscoverBounds(t *testing.T) {
	t.Run("depth", func(t *testing.T) {
		ws := discoverPlace(t, "a/b/go.mod", "a/b/c/d/e/go.mod")
		pairs, rep, err := Discover(context.Background(), ws, DiscoverOptions{Ecosystems: []string{"go"}, MaxDepth: 2})
		if err != nil || summary(pairs) != "go:a/b" || !rep.DirsCut {
			t.Fatalf("pairs = %q, rep = %+v, %v", summary(pairs), rep, err)
		}
		_, rep, _ = Discover(context.Background(), ws, DiscoverOptions{Ecosystems: []string{"go"}, MaxDepth: 5})
		if rep.DirsCut {
			t.Fatalf("rep = %+v", rep)
		}
	})
	t.Run("dirs", func(t *testing.T) {
		var files []string
		for i := range 10 {
			files = append(files, fmt.Sprintf("d%d/go.mod", i))
		}
		pairs, rep, err := Discover(context.Background(), discoverPlace(t, files...), DiscoverOptions{Ecosystems: []string{"go"}, MaxDirs: 4})
		if err != nil || !rep.DirsCut || len(pairs) != 3 {
			t.Fatalf("pairs = %q, rep = %+v, %v", summary(pairs), rep, err)
		}
	})
	t.Run("pairs", func(t *testing.T) {
		var files []string
		for i := range 5 {
			files = append(files, fmt.Sprintf("m%d/go.mod", i))
		}
		pairs, rep, err := Discover(context.Background(), discoverPlace(t, files...), DiscoverOptions{Ecosystems: []string{"go"}, MaxPairs: 2})
		if err != nil || !rep.PairsCut || summary(pairs) != "go:m0,go:m1" {
			t.Fatalf("pairs = %q, rep = %+v, %v", summary(pairs), rep, err)
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, _, err := Discover(ctx, discoverPlace(t, "go.mod"), DiscoverOptions{Ecosystems: []string{"go"}}); err == nil {
			t.Fatal("no error")
		}
	})
}

func TestDiscoverDoesNotFollowASymlinkedDirectory(t *testing.T) {
	ws := discoverPlace(t, "real/go.mod")
	if err := os.Symlink("real", filepath.Join(ws.Root(), "link")); err != nil {
		t.Fatal(err)
	}
	pairs, _, err := Discover(context.Background(), ws, DiscoverOptions{Ecosystems: []string{"go"}})
	if err != nil || summary(pairs) != "go:real" {
		t.Fatalf("pairs = %q, %v", summary(pairs), err)
	}
}

func TestManagerWithNoPairs(t *testing.T) {
	ws := newEnv(t, basicFiles, true)
	m2, err := NewManager(ws, nil, Options{Allow: AllowAll})
	if err != nil {
		t.Fatal(err)
	}
	defer m2.Close()
	if len(m2.Pairs()) != 0 || len(m2.Status()) != 0 {
		t.Fatal("a manager with no pairs has some")
	}
	meta, err := m2.ask(context.Background(), "a.go", func(context.Context, *asked) error { return nil })
	if err != nil || meta.Answered || !strings.Contains(meta.Message, "no language server covers a.go") {
		t.Fatalf("meta = %+v, %v", meta, err)
	}
	if _, err := m2.Diagnostics(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
}

func TestManagerPairsAreCopies(t *testing.T) {
	m := newManager(t, newEnv(t, basicFiles, true), Options{})
	got := m.Pairs()
	if len(got) != 1 || got[0].Ecosystem != "go" {
		t.Fatalf("pairs = %+v", got)
	}
	got[0].Command[0] = "changed"
	if m.Pairs()[0].Command[0] != "gopls" {
		t.Fatal("Pairs returned the manager's own slice")
	}
}

// plainFS hides fs.ReadDirFile, as an FS that cannot read in batches.
type plainFS struct{ fs.FS }

func (p plainFS) ReadDir(name string) ([]fs.DirEntry, error) { return fs.ReadDir(p.FS, name) }

func (p plainFS) Open(name string) (fs.File, error) {
	f, err := p.FS.Open(name)
	if err != nil {
		return nil, err
	}
	return struct{ fs.File }{f}, nil
}

type plainWS struct{ *agentworkspace.Local }

func (p plainWS) FS() fs.FS { return plainFS{p.Local.FS()} }

func TestDiscoverBoundsEntriesInOneDirectory(t *testing.T) {
	var files []string
	for i := range 1000 {
		files = append(files, fmt.Sprintf("big/f%04d.txt", i))
	}
	files = append(files, "big/go.mod", "a/go.mod", "z/go.mod")
	for name, wrap := range map[string]func(*agentworkspace.Local) agentworkspace.Workspace{
		"batched": func(l *agentworkspace.Local) agentworkspace.Workspace { return l },
		"whole":   func(l *agentworkspace.Local) agentworkspace.Workspace { return plainWS{l} },
	} {
		t.Run(name, func(t *testing.T) {
			ws := wrap(discoverPlace(t, files...))
			pairs, rep, err := Discover(context.Background(), ws, DiscoverOptions{Ecosystems: []string{"go"}, MaxEntries: 300})
			if err != nil {
				t.Fatal(err)
			}
			if !rep.EntriesCut || !rep.DirsCut {
				t.Fatalf("rep = %+v", rep)
			}
			// The walk stopped inside "big" and went no further, so z was
			// never visited.
			for _, p := range pairs {
				if p.Dir == "z" {
					t.Fatalf("walked on past the cut: %q", summary(pairs))
				}
			}
			// Within the bound nothing is cut.
			pairs, rep, err = Discover(context.Background(), ws, DiscoverOptions{Ecosystems: []string{"go"}, MaxEntries: 5000})
			if err != nil || rep.EntriesCut || summary(pairs) != "go:a,go:big,go:z" {
				t.Fatalf("pairs = %q, rep = %+v, %v", summary(pairs), rep, err)
			}
		})
	}
}

func TestDiscoverIgnoresAGoWorkOverTheCap(t *testing.T) {
	huge := "use ./a" + strings.Repeat(" ", 100<<10) + "\\n"
	ws := discoverPlace(t, "go.work="+huge, "a/go.mod", "b/go.mod")
	pairs, rep, err := Discover(context.Background(), ws, DiscoverOptions{Ecosystems: []string{"go"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := summary(pairs); got != "go:a,go:b" {
		t.Fatalf("pairs = %q rep = %+v", got, rep)
	}
	if len(rep.Notes) != 1 || !strings.Contains(rep.Notes[0], "go.work was ignored") {
		t.Fatalf("notes = %v", rep.Notes)
	}
}
