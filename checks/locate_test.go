package checks

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ChristopherDavenport/agentworkspace"
)

// Each project Discover finds, Locate finds from its directory, and gives what
// Discover gives, at any depth and whatever Discover's bounds.
func TestLocateEqualsDiscover(t *testing.T) {
	fsys := tree(
		// One repository of several projects: a root module, a nested one, a
		// Rust workspace and two directories whose names slug alike.
		".git/HEAD", "go.work", "go.mod", "a_test.go", "tools/go.mod", "tools/t_test.go",
		"rs/Cargo.toml", "rs/m/Cargo.toml", "rs/m/tests/t.rs",
		"a/b/go.mod", "a/b/x.go", "a-b/go.mod", "a-b/x.go",
		"both/go.mod", "both/x.go", "both/pyproject.toml", "both/uv.lock",
		"sub/repo/pyproject.toml", "sub/repo/uv.lock",
	)
	// And repositories beside it in it: a worktree, whose .git is a file.
	fsys[".worktrees/wt/.git"] = &fstest.MapFile{Data: []byte("gitdir: elsewhere\n")}
	fsys[".worktrees/wt/go.mod"] = &fstest.MapFile{}
	fsys["sub/repo/.git/HEAD"] = &fstest.MapFile{}
	fsys["sub/repo/setup.py"] = &fstest.MapFile{}

	all, rep, err := Discover(context.Background(), fsys, Options{})
	if err != nil || rep.ChecksCut {
		t.Fatalf("Discover = %v, %+v, %v", names(all), rep, err)
	}
	want := map[string][]Derived{}
	for _, d := range all {
		want[d.Dir] = append(want[d.Dir], d)
	}
	// Discover lists nothing below a dot directory.
	dirs := []string{"", "a-b", "a/b", "both", "rs", "sub/repo", "tools"}
	for dir, ds := range want {
		if !slices.Contains(dirs, dir) {
			t.Errorf("Discover has %s in %q", names(ds), dir)
		}
	}
	for _, dir := range dirs {
		got, rep, err := Locate(context.Background(), fsys, dir, Options{MaxChecks: 1, MaxDepth: 1, MaxDirs: 1, MaxEntries: 1})
		if err != nil || rep.ChecksCut || len(got) == 0 || len(got) != len(want[dir]) {
			t.Fatalf("Locate(%q) = %v, %+v, %v; want %v", dir, names(got), rep, err, names(want[dir]))
		}
		for i, d := range want[dir] {
			// a-b and a/b slug alike, and Discover hashed the second.
			if dir == "a/b" {
				d.Name = "go-" + d.Default.Kind + "-a-b"
			}
			if !reflect.DeepEqual(got[i], d) {
				t.Errorf("Locate(%q)[%d] =\n %+v\nwant\n %+v", dir, i, got[i], d)
			}
		}
	}
}

func TestLocate(t *testing.T) {
	fsys := tree(
		"one/.git/HEAD", "one/go.mod", "one/pkg/deep/er/still/x.go", "one/tools/go.mod", "one/tools/sub/t.go",
		"one/vendor/v/go.mod", "one/node_modules/n/go.mod", "one/.hidden/go.mod",
		"one/vendor/repo/.git/HEAD", "one/vendor/repo/go.mod",
		"deep/a/b/c/d/e/.git/HEAD", "deep/a/b/c/d/e/f/g/go.mod", "deep/a/b/c/d/e/f/g/h/x.go",
		".worktrees/wt/go.mod", ".worktrees/wt/pkg/x.go",
		"two/.git/HEAD", "two/README.md", "two/x/y.txt",
		"none/go.mod", "none/sub/x.go",
		"both/.git/HEAD", "both/go.mod", "both/requirements.txt", "both/pyproject.toml", "both/uv.lock",
		"rs/.git/HEAD", "rs/Cargo.toml", "rs/m/Cargo.toml", "rs/m/src/lib.rs", "rs/m/gocode/go.mod", "rs/m/gocode/x.go",
		"web/.git/HEAD", "web/go.mod", "web/app/package.json", "web/app/sub/tsconfig.json", "web/app/sub/x.ts",
		"web/mixed/go.mod", "web/mixed/package.json", "web/ts/tsconfig.json", "web/ts/x.ts",
		"mono/.git/HEAD", "mono/tsconfig.json", "mono/package.json", "mono/go.mod", "mono/packages/app/package.json", "mono/packages/app/src/x.ts",
		"tsroot/.git/HEAD", "tsroot/tsconfig.json", "tsroot/web/package.json",
		"work/.git/HEAD", "work/go.work", "work/m/go.mod",
		"outer/go.mod", "outer/in/.git/HEAD", "outer/in/x.go",
	)
	fsys[".worktrees/wt/.git"] = &fstest.MapFile{Data: []byte("gitdir: elsewhere\n")}

	const node = ": a Node project's check is derived only by Discover, since its plan is read from a script that may have changed since"
	goBoth := func(at string) string { return "go test " + at + ",go vet " + at }
	tests := []struct {
		name, dir string
		opts      Options
		want      string // "eco kind dir" of each check
		skipped   string
	}{
		{name: "a project's directory", dir: "one", want: goBoth("one")},
		{name: "a sub-directory, deeper than discovery goes", dir: "one/pkg/deep/er/still", want: goBoth("one")},
		{name: "an uncleaned path", dir: "./one//pkg/../pkg/deep/", want: goBoth("one")},
		{name: "a nested module", dir: "one/tools/sub", want: goBoth("one/tools")},
		{name: "a repository below four levels", dir: "deep/a/b/c/d/e/f/g/h", want: goBoth("deep/a/b/c/d/e/f/g")},
		{name: "a worktree under a dot directory", dir: ".worktrees/wt/pkg", want: goBoth(".worktrees/wt")},
		{name: "a kind", dir: "one", opts: Options{Kinds: []string{"vet"}}, want: "go vet one"},
		{name: "Go and Python in one directory", dir: "both", want: goBoth("both") + ",python test both"},
		{name: "only the enabled", dir: "both", opts: Options{Enabled: []string{"python", "cobol"}}, want: "python test both"},
		{name: "a Rust workspace member", dir: "rs/m/src", want: "rust test rs"},
		{name: "Go below a Rust workspace", dir: "rs/m/gocode", want: goBoth("rs/m/gocode")},
		{name: "Rust where Go is not enabled", dir: "rs/m/gocode", opts: Options{Enabled: []string{"rust"}}, want: "rust test rs"},
		{name: "a go.work at the repository's top", dir: "work/m", want: goBoth("work/m")},
		{name: "a Node project", dir: "web/app/sub", skipped: `"web/app"` + node},
		{name: "a Node project, no tests asked for", dir: "web/app/sub", opts: Options{Kinds: []string{"vet"}}},
		{name: "Node not enabled", dir: "web/app/sub", opts: Options{Enabled: []string{"go"}}, want: goBoth("web")},
		{name: "Go and Node in one directory", dir: "web/mixed", want: goBoth("web/mixed"), skipped: `"web/mixed"` + node},
		{name: "a Node package below another", dir: "mono/packages/app/src", skipped: `"mono/packages/app"` + node},
		{name: "a Node project below a tsconfig.json", dir: "tsroot/web", skipped: `"tsroot/web"` + node},
		{name: "a tsconfig.json alone", dir: "tsroot"},
		{name: "a tsconfig.json alone, in a Go module", dir: "web/ts", want: goBoth("web")},

		{name: "no repository", dir: "none/sub"},
		{name: "the root, in no repository", dir: ""},
		{name: "the root by its dot", dir: "."},
		{name: "a repository with no project", dir: "two/x"},
		{name: "a module above the repository", dir: "outer/in"},
		{name: "vendor", dir: "one/vendor/v"},
		{name: "node_modules", dir: "one/node_modules/n"},
		{name: "a hidden directory", dir: "one/.hidden"},
		{name: "a repository in vendor", dir: "one/vendor/repo"},
		{name: "an own skip list", dir: "one/pkg/deep", opts: Options{Skip: []string{"deep"}}},
		{name: "a file", dir: "one/go.mod"},
		{name: "a missing directory", dir: "one/nope"},
		{name: "above the root", dir: "../x"},
		{name: "an absolute path", dir: "/one"},
		{name: "not enabled", dir: "one", opts: Options{Enabled: []string{"rust"}}},
		{name: "only unknown ecosystems", dir: "one", opts: Options{Enabled: []string{"cobol"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ds, rep, err := Locate(context.Background(), fsys, tt.dir, tt.opts)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, d := range ds {
				got = append(got, d.Ecosystem+" "+d.Default.Kind+" "+d.Dir)
			}
			if s := strings.Join(got, ","); s != tt.want {
				t.Errorf("Locate(%q) = %q, want %q", tt.dir, s, tt.want)
			}
			if s := strings.Join(rep.Skipped, "\n"); s != tt.skipped {
				t.Errorf("skipped = %q, want %q", s, tt.skipped)
			}
			if slices.Contains(tt.opts.Enabled, "cobol") && !slices.Equal(rep.Unknown, []string{"cobol"}) {
				t.Errorf("unknown = %v", rep.Unknown)
			}
		})
	}
}

// A repository at the root of the tree.
func TestLocateTheRoot(t *testing.T) {
	for _, dir := range []string{"", ".", "pkg"} {
		ds, _, err := Locate(context.Background(), tree(".git/HEAD", "go.mod", "pkg/x.go"), dir, Options{})
		if err != nil || names(ds) != "go-test,go-vet" {
			t.Errorf("Locate(%q) = %q, %v", dir, names(ds), err)
		}
	}
}

// A name depends on the directory alone, so two directories can have one.
func TestLocateNames(t *testing.T) {
	fsys := tree(".git/HEAD", "a/b/go.mod", "a-b/go.mod")
	for _, dir := range []string{"a/b", "a-b"} {
		ds, _, err := Locate(context.Background(), fsys, dir, Options{Kinds: []string{"test"}})
		if err != nil || names(ds) != "go-test-a-b" {
			t.Errorf("Locate(%q) = %q, %v", dir, names(ds), err)
		}
	}
}

func TestLocateEndedContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := Locate(ctx, tree(".git/HEAD", "go.mod"), "", Options{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want the context's", err)
	}
}

// Nothing is found through a symbolic link: the directory, one on its way, the
// repository or its .git.
func TestLocateDoesNotFollowLinks(t *testing.T) {
	root := t.TempDir()
	for _, f := range []string{"one/.git/HEAD", "one/go.mod", "one/pkg/sub/x.go", "linked/go.mod"} {
		f = filepath.Join(root, f)
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{"viarepo": "one", "one/linkdir": "pkg", "linked/.git": "../one/.git"} {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	for dir, want := range map[string]string{
		"one/pkg/sub": "go-test-one", "viarepo": "", "viarepo/pkg": "",
		"one/linkdir": "", "one/linkdir/sub": "", "linked": "",
	} {
		ds, _, err := Locate(context.Background(), os.DirFS(root), dir, Options{Kinds: []string{"test"}})
		if err != nil || names(ds) != want {
			t.Errorf("Locate(%q) = %q, %v; want %q", dir, names(ds), err, want)
		}
	}
}

// Behind a link the tree's file system follows, a project gets its checks under
// the link's name, whatever it is asked with.
func TestChecksBehindAFollowedLink(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for f, text := range map[string]string{
		"clones/a/.git/HEAD": "", "clones/a/go.mod": "module a\n", "clones/a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n",
		"clones/web/.git/HEAD": "", "clones/web/package.json": `{"scripts":{"test":"node --test"}}`, "clones/web/package-lock.json": `{"lockfileVersion":3,"packages":{"":{}}}`,
		"clones/web/x.test.js": "import test from \"node:test\";\ntest(\"x\", () => {});\n",
		"clones/other/go.mod":  "module other\n", "work/go.work": "go 1.22\n",
	} {
		f = filepath.Join(base, f)
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range []string{"a", "web"} {
		if err := os.Symlink(filepath.Join(base, "clones", r), filepath.Join(base, "work", r)); err != nil {
			t.Fatal(err)
		}
	}
	ws, err := agentworkspace.NewLocal(filepath.Join(base, "work"), nil, agentworkspace.WithFollowLinks(filepath.Join(base, "clones")))
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	ds, rep, err := Discover(context.Background(), ws.FS(), Options{Kinds: []string{"test"}})
	if want := "go-test-a,typescript-test-web"; err != nil || names(ds) != want {
		t.Fatalf("Discover = %q, %+v, %v; want %q", names(ds), rep, err, want)
	}
	if d := ds[0]; d.Dir != "a" || d.Default.Plan.Run[0].Dir != "a" || len(d.Default.Expect) != 1 {
		t.Errorf("a = %+v", d)
	}
	if d := ds[1]; len(d.Default.Expect) != 1 || !strings.HasPrefix(d.Default.Expect[0].Package, "web/") {
		t.Errorf("web expects %+v, %q", d.Default.Expect, d.Default.ExpectNotes)
	}
	ds, _, err = Locate(context.Background(), ws.FS(), "a", Options{Kinds: []string{"test"}})
	if err != nil || names(ds) != "go-test-a" {
		t.Errorf("Locate = %q, %v", names(ds), err)
	}
}
