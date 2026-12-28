package lsp

import (
	"context"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChristopherDavenport/agentworkspace"
)

// linkedPlace is a workspace of links: work, which files under "work/" are
// in, beside clones, whose directories are each a git repository, committed.
// links are made in work, to a directory of clones or, absolute, to another,
// and only clones is followed.
func linkedPlace(t *testing.T, files, links map[string]string, env ...string) (ws *agentworkspace.Local, base string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	work, clones := filepath.Join(base, "work"), filepath.Join(base, "clones")
	must(os.MkdirAll(work, 0o755))
	must(os.MkdirAll(clones, 0o755))
	for name, content := range files {
		p := filepath.Join(base, name)
		must(os.MkdirAll(filepath.Dir(p), 0o755))
		must(os.WriteFile(p, []byte(content), 0o644))
	}
	repos, err := os.ReadDir(clones)
	must(err)
	for _, r := range repos {
		gitCommit(t, filepath.Join(clones, r.Name()))
	}
	for name, target := range links {
		if !filepath.IsAbs(target) {
			target = filepath.Join(clones, target)
		}
		p := filepath.Join(work, name)
		must(os.MkdirAll(filepath.Dir(p), 0o755))
		must(os.Symlink(target, p))
	}
	ws, err = agentworkspace.NewLocal(work, append([]string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
		"GIT_CONFIG_GLOBAL=/dev/null",
	}, env...), agentworkspace.WithFollowLinks(clones))
	must(err)
	t.Cleanup(func() { ws.Close() })
	return ws, base
}

// gitCommit commits what dir holds, in a repository made there when it has none.
func gitCommit(t *testing.T, dir string) {
	t.Helper()
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "c"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

// A project behind a link the workspace follows is found by the link's name,
// one behind any other link is not, and none is found twice through a link
// met inside a linked directory.
func TestDiscoverEntersAFollowedLink(t *testing.T) {
	ws, base := linkedPlace(t, map[string]string{
		"clones/a/go.mod": "", "clones/a/x.go": "", "clones/b/go.mod": "", "clones/unlinked/go.mod": "",
		"clones/b/tools/go.mod": "", "clones/b/tools/t.go": "", "work/own/go.mod": "", "elsewhere/go.mod": "",
	}, map[string]string{"a": "a", "libs/b": "b", "alias": "/nowhere", "vendor": "a", ".hid": "a"})
	for link, target := range map[string]string{
		"work/out": filepath.Join(base, "elsewhere"), "work/same": "own",
		"clones/a/round": filepath.Join(base, "clones"), "clones/a/up": "..", "clones/a/home": filepath.Join(base, "work"),
	} {
		if err := os.Symlink(target, filepath.Join(base, link)); err != nil {
			t.Fatal(err)
		}
	}
	opts := DiscoverOptions{Ecosystems: []string{"go"}}
	pairs, rep, err := Discover(t.Context(), ws, opts)
	if want := "go:a,go:libs/b,go:libs/b/tools,go:own"; err != nil || summary(pairs) != want || rep.DirsCut {
		t.Errorf("pairs = %q, %+v, %v; want %q", summary(pairs), rep, err, want)
	}

	for file, want := range map[string]string{
		"a/x.go": "a", "libs/b/tools/t.go": "libs/b/tools",
		"a/round/a/x.go": "", "a/up/a/x.go": "", "vendor/x.go": "",
	} {
		p, ok, err := Locate(t.Context(), ws, file, opts)
		if err != nil || ok != (want != "") || p.Dir != want {
			t.Errorf("Locate(%s) = %q, %v, %v; want %q", file, p.Dir, ok, err, want)
		}
	}

	// A go.work at the root names linked modules as any others.
	if err := ws.WriteFile(t.Context(), "go.work", []byte("go 1.22\n\nuse (\n\t./a\n\t./libs/b\n)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pairs, _, err = Discover(t.Context(), ws, opts)
	if want := "go:,go:libs/b/tools,go:own"; err != nil || summary(pairs) != want {
		t.Errorf("with a go.work, pairs = %q, %v; want %q", summary(pairs), err, want)
	}
	if p, ok, err := Locate(t.Context(), ws, "a/x.go", opts); !ok || p.Dir != "" || err != nil {
		t.Errorf("with a go.work, Locate(a/x.go) = %q, %v, %v; want the root", p.Dir, ok, err)
	}
}

// What git lists for a server is of each repository its directory holds or
// links to, and it says when it covers files in none.
func TestListingOfSeveralRepositories(t *testing.T) {
	files := map[string]string{
		"clones/a/x.go": "a", "clones/b/sub/y.go": "b", "clones/b/z.go": "b",
		"work/go.work": "go 1.22\n", "work/near/n.go": "n", "work/README.md": "",
	}
	for name, tc := range map[string]struct {
		links  map[string]string
		repos  []string // of work, besides the clones
		loose  bool     // near is in no repository
		dirs   string
		listed string
	}{
		"links beside a go.work": {map[string]string{"a": "a", "b": "b"}, []string{"near"}, false, "a,b,near", "a/x.go,b/z.go,go.work,near/n.go"},
		"a file in none":         {map[string]string{"a": "a"}, nil, true, "a", "a/x.go,go.work"},
		"a link below a top":     {map[string]string{"s": "b/sub"}, []string{"near"}, false, "near,s", "go.work,near/n.go"},
		"a link to several":      {map[string]string{"all": "."}, []string{"near"}, false, "all/a,all/b,near", "all/a/x.go,all/b/z.go,go.work,near/n.go"},
		"in a repository":        {map[string]string{"a": "a"}, []string{"."}, false, ",a", "a/x.go,near/n.go"},
	} {
		t.Run(name, func(t *testing.T) {
			ws, base := linkedPlace(t, files, tc.links, "GIT_CEILING_DIRECTORIES=/")
			for _, r := range tc.repos {
				gitCommit(t, filepath.Join(base, "work", r))
			}
			m, err := NewManager(ws, []Pair{goPair}, Options{})
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			s := (*m.servers.Load())[0]
			for _, f := range []string{"clones/a/x.go", "clones/b/z.go", "work/near/n.go"} {
				if err := os.WriteFile(filepath.Join(base, f), []byte("edited"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			g, over, ok := s.listGit(t.Context())
			if got := strings.Join(s.repos.dirs, ","); !ok || over || got != tc.dirs || s.repos.missed != tc.loose {
				t.Errorf("repositories = %q, missed %v, over %v, ok %v; want %q, missed %v", got, s.repos.missed, over, ok, tc.dirs, tc.loose)
			}
			slices.Sort(g.changed)
			if got := strings.Join(g.changed, ","); got != tc.listed {
				t.Errorf("changed = %q, want %q", got, tc.listed)
			}
		})
	}
}

// TestGoplsOverLinkedRepositories asks the real gopls about modules of two
// repositories, linked into a workspace, under a go.work and without one.
func TestGoplsOverLinkedRepositories(t *testing.T) {
	for _, bin := range []string{"gopls", "go"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s is not on PATH", bin)
		}
	}
	files := map[string]string{
		"clones/a/go.mod": "module example.com/a\n\ngo 1.22\n",
		"clones/a/a.go":   "package a\n\n// Greet says hello.\nfunc Greet(name string) string {\n\treturn \"hello \" + name\n}\n",
		"clones/a/in.go":  "package a\n\nvar In = Greet(\"a\")\n",
		"clones/b/go.mod": "module example.com/b\n\ngo 1.22\n",
		"clones/b/b.go":   "package b\n\nimport \"example.com/a\"\n\nvar Out = a.Greet(\"b\")\n",
	}
	for name, work := range map[string]string{"go.work": "go 1.22\n\nuse (\n\t./a\n\t./b\n)\n", "no go.work": ""} {
		t.Run(name, func(t *testing.T) {
			ws, base := linkedPlace(t, files, map[string]string{"a": "a", "b": "b"}, "GOTOOLCHAIN=local", "GOPROXY=off", "GOFLAGS=")
			want := "a/a.go,a/in.go"
			if work != "" {
				want += ",b/b.go"
				if err := ws.WriteFile(t.Context(), "go.work", []byte(work), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
			defer cancel()
			pairs, _, err := Discover(ctx, ws, DiscoverOptions{Ecosystems: []string{"go"}})
			if err != nil {
				t.Fatal(err)
			}
			m, err := NewManager(ws, pairs, Options{Allow: AllowAll, StartTimeout: 40 * time.Second, QueryTimeout: 40 * time.Second, SettleTimeout: 20 * time.Second})
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			refs, err := m.References(ctx, Position{File: "a/a.go", Line: 4, Symbol: "Greet"}, true)
			var got []string
			for _, l := range refs.Locations {
				got = append(got, l.File)
			}
			slices.Sort(got)
			if err != nil || !refs.Answered || refs.Behind || strings.Join(got, ",") != want {
				t.Fatalf("references = %+v, %v; want %s", refs, err, want)
			}
			if work == "" {
				return
			}
			// An edit of one repository's file, which no query named, is seen
			// in the other.
			hover := func() string {
				h, err := m.Hover(ctx, Position{File: "b/b.go", Line: 5, Symbol: "Greet"})
				if err != nil || !h.Answered || h.Behind {
					t.Fatalf("hover = %+v, %v", h, err)
				}
				return h.Text
			}
			if h := hover(); !strings.Contains(h, "Greet(name string) string") {
				t.Fatalf("hover = %q", h)
			}
			if err := os.WriteFile(filepath.Join(base, "clones/a/a.go"), []byte("package a\n\nfunc Greet(name string, n int) string {\n\treturn name\n}\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if h := hover(); !strings.Contains(h, "Greet(name string, n int) string") {
				t.Errorf("hover after an edit of a = %q", h)
			}
		})
	}
}

// The other servers name what is behind a link by the link too, in answers
// and in diagnostics.
func TestServersOverLinkedRepositories(t *testing.T) {
	files := map[string]string{
		"clones/py/pyproject.toml": "[project]\nname = \"p\"\nversion = \"0\"\n",
		"clones/py/a.py":           "def greet(n: str) -> str:\n    return n\n",
		"clones/py/b.py":           "from a import greet\n\nx: str = greet(\"y\")\n",
	}
	for n, c := range rustFiles {
		files["clones/rs/"+n] = c
	}
	for n, c := range tsFiles {
		files["clones/ts/"+n] = c
	}
	for _, tc := range []struct {
		eco, link, file string
		line            int
		uses            string // a file that uses greet
		from, to        string // an edit that breaks the file
		need            func(*testing.T)
	}{
		{"rust", "rs", "greeter/src/lib.rs", 2, "app/src/main.rs", "    42\n", "    true\n", needRust},
		{"typescript", "ts", "packages/lib/src/index.ts", 2, "scripts/run.mts", "\"hello \" + name", "3", needTypeScript},
		{"python", "py", "a.py", 1, "b.py", "return n", "return 3", func(t *testing.T) {
			if _, err := exec.LookPath("pyright-langserver"); err != nil {
				t.Skip("pyright-langserver is not on PATH")
			}
		}},
	} {
		t.Run(tc.eco, func(t *testing.T) {
			tc.need(t)
			ws, _ := linkedPlace(t, files, map[string]string{"in/" + tc.link: tc.link}, "CARGO_NET_OFFLINE=true")
			ctx, cancel := context.WithTimeout(t.Context(), 150*time.Second)
			defer cancel()
			pairs, _, err := Discover(ctx, ws, DiscoverOptions{Ecosystems: []string{tc.eco}})
			if err != nil || summary(pairs) != tc.eco+":in/"+tc.link {
				t.Fatalf("pairs = %q, %v", summary(pairs), err)
			}
			m, err := NewManager(ws, pairs, Options{Allow: AllowAll, StartTimeout: 60 * time.Second, QueryTimeout: 90 * time.Second, SettleTimeout: 30 * time.Second})
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			if st, err := m.Start(ctx, tc.eco, "in/"+tc.link); err != nil {
				t.Fatal(err)
			} else if strings.Contains(st.Status.Failure, "Could not find a valid TypeScript installation") {
				t.Skip(st.Status.Failure)
			}
			dir := "in/" + tc.link + "/"
			refs, err := m.References(ctx, Position{File: dir + tc.file, Line: tc.line, Symbol: "greet"}, true)
			if err != nil || !refs.Answered || !slices.ContainsFunc(refs.Locations, func(l Location) bool { return l.File == dir+tc.uses }) ||
				slices.ContainsFunc(refs.Locations, func(l Location) bool { return l.Outside || !strings.HasPrefix(l.File, dir) }) {
				t.Errorf("references = %+v, %v", refs, err)
			}
			b, err := fs.ReadFile(ws.FS(), dir+tc.file)
			if err != nil {
				t.Fatal(err)
			}
			if err := ws.WriteFile(ctx, dir+tc.file, []byte(strings.Replace(string(b), tc.from, tc.to, 1)), 0o644); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{dir + tc.file, ""} {
				d, err := m.Diagnostics(ctx, name)
				if err != nil || !d.Settled || !slices.ContainsFunc(d.Diagnostics, func(x Diagnostic) bool { return x.File == dir+tc.file && x.Severity == "error" }) {
					t.Errorf("diagnostics of %q = %+v, %v", name, d, err)
				}
			}
		})
	}
}

// A tsserver at the root is told of a change behind a link.
func TestTSScanEntersAFollowedLink(t *testing.T) {
	ws, _ := linkedPlace(t, map[string]string{"clones/ts/src/i.ts": "", "clones/ts/node_modules/x/i.ts": "", "work/package.json": "{}"}, map[string]string{"web": "ts", "node_modules": "ts"})
	pair := Shipped()["typescript"]
	m, err := NewManager(ws, []Pair{pair}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	stamps, complete := (*m.servers.Load())[0].tsScan(t.Context())
	if got := strings.Join(slices.Sorted(maps.Keys(stamps)), ","); !complete || got != "package.json,web/src/i.ts" {
		t.Errorf("scanned %q, complete %v", got, complete)
	}
}
