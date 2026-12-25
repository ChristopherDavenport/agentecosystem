package lsp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

var allEcosystems = []string{"go", "rust", "typescript", "python"}

func TestLocate(t *testing.T) {
	ws := discoverPlace(t,
		// Two repositories side by side.
		"one/.git/HEAD", "one/go.mod", "one/a.go", "one/pkg/deep/er/still/x.go",
		"one/tools/go.mod", "one/tools/t.go", "one/README.md", "one/x.rs",
		"two/.git/HEAD", "two/go.mod", "two/b.go",
		// A worktree, whose .git is a file, under a dot directory.
		".worktrees/wt/.git=gitdir: elsewhere\n", ".worktrees/wt/go.mod", ".worktrees/wt/w.go",
		// A go.work lists a and not b.
		`work/go.work=use ./a\n`, "work/.git/HEAD", "work/a/go.mod", "work/a/a.go",
		"work/b/go.mod", "work/b/b.go", "work/loose.go",
		// A go.work below the repository's top is not read.
		"low/.git/HEAD", `low/sub/go.work=use ./m\n`, "low/sub/m/go.mod", "low/sub/m/m.go",
		// A Rust workspace member and a TypeScript nest.
		"rs/.git/HEAD", "rs/Cargo.toml", "rs/crates/m/Cargo.toml", "rs/crates/m/src/lib.rs",
		"web/.git/HEAD", "web/tsconfig.json", "web/packages/a/package.json", "web/packages/a/i.tsx",
		"py/.git/HEAD", "py/svc/requirements.txt", "py/svc/app.py", "py/other.py",
		// Directories discovery does not enter, below a repository's top.
		"one/vendor/v/go.mod", "one/vendor/v/v.go", "one/node_modules/n/package.json",
		"one/node_modules/n/n.js", "one/.hidden/go.mod", "one/.hidden/h.go",
		"one/.git/hooks/go.mod", "one/.git/hooks/h.go",
		// Nor is a repository inside one reached, at any depth, while one
		// under a dot directory is.
		"one/vendor/repo/.git/HEAD", "one/vendor/repo/go.mod", "one/vendor/repo/r.go",
		"node_modules/p/.git/HEAD", "node_modules/p/go.mod", "node_modules/p/p.go",
		".venv/lib/.git/HEAD", ".venv/lib/go.mod", ".venv/lib/v.go",
		// No .git up to the root.
		"none/go.mod", "none/n.go", "top.go",
	)
	root := ws.Root()
	for link, target := range map[string]string{
		"one/linkdir": "tools",
		"one/link.go": "a.go",
		"viarepo":     "one",
		"linked/.git": "../one/.git",
	} {
		link = filepath.Join(root, link)
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"linked/go.mod", "linked/l.go"} {
		if err := os.WriteFile(filepath.Join(root, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name, file string
		want       string // "eco:dir", or "" for none
	}{
		{"a file at the top", "one/a.go", "go:one"},
		{"deeper than discovery's depth", "one/pkg/deep/er/still/x.go", "go:one"},
		{"an uncleaned name", "./one//pkg/../a.go", "go:one"},
		{"a nested module", "one/tools/t.go", "go:one/tools"},
		{"the other repository", "two/b.go", "go:two"},
		{"a worktree under a dot directory", ".worktrees/wt/w.go", "go:.worktrees/wt"},
		{"a module go.work lists", "work/a/a.go", "go:work"},
		{"a module go.work does not list", "work/b/b.go", "go:work/b"},
		{"no module, beside a go.work", "work/loose.go", ""},
		{"a go.work below the top", "low/sub/m/m.go", "go:low/sub/m"},
		{"a Rust workspace member", "rs/crates/m/src/lib.rs", "rust:rs"},
		{"a TypeScript nest", "web/packages/a/i.tsx", "typescript:web"},
		{"Python", "py/svc/app.py", "python:py/svc"},
		{"no marker above", "py/other.py", ""},
		{"vendor", "one/vendor/v/v.go", ""},
		{"node_modules", "one/node_modules/n/n.js", ""},
		{"a dot directory in the repository", "one/.hidden/h.go", ""},
		{"inside .git", "one/.git/hooks/h.go", ""},
		{"a repository in vendor", "one/vendor/repo/r.go", ""},
		{"a repository in node_modules, in none", "node_modules/p/p.go", ""},
		{"a repository in a dot directory skipped by name", ".venv/lib/v.go", ""},
		{"a link to a directory", "one/linkdir/t.go", ""},
		{"a link to the file", "one/link.go", ""},
		{"a link to the repository", "viarepo/a.go", ""},
		{"a .git that is a link", "linked/l.go", ""},
		{"no .git", "none/n.go", ""},
		{"no .git, at the root", "top.go", ""},
		{"no such file", "one/nope.go", ""},
		{"no such directory", "one/nope/x.go", ""},
		{"a directory", "one/pkg", ""},
		{"no ecosystem's file", "one/README.md", ""},
		{"an ecosystem with no marker there", "one/x.rs", ""},
		{"above the root", "../x.go", ""},
		{"an absolute name", "/etc/x.go", ""},
		{"the root", ".", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, ok, err := Locate(context.Background(), ws, tt.file, DiscoverOptions{Ecosystems: allEcosystems})
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			if ok {
				got = p.Ecosystem + ":" + p.Dir
			}
			if got != tt.want {
				t.Fatalf("Locate(%q) = %q, want %q", tt.file, got, tt.want)
			}
		})
	}
}

func TestLocateOptions(t *testing.T) {
	ws := discoverPlace(t, ".git/HEAD", "go.mod", "a.go", "gen/g.go", "vendor/v.go")
	locate := func(ctx context.Context, file string, opts DiscoverOptions) (string, error) {
		p, ok, err := Locate(ctx, ws, file, opts)
		if !ok {
			return "", err
		}
		return p.Ecosystem + ":" + p.Dir + " " + p.Command[0], err
	}
	bg := context.Background()
	goOnly := DiscoverOptions{Ecosystems: []string{"go"}}
	if got, err := locate(bg, "a.go", goOnly); got != "go: gopls" || err != nil {
		t.Fatalf("got %q, %v", got, err)
	}
	for name, opts := range map[string]DiscoverOptions{
		"none asked":        {},
		"another ecosystem": {Ecosystems: []string{"rust", "cobol"}},
	} {
		if got, err := locate(bg, "a.go", opts); got != "" || err != nil {
			t.Fatalf("%s: got %q, %v", name, got, err)
		}
	}
	skip := DiscoverOptions{Ecosystems: []string{"go"}, Skip: []string{"gen"}}
	if got, _ := locate(bg, "gen/g.go", skip); got != "" {
		t.Fatalf("a skipped directory gave %q", got)
	}
	if got, _ := locate(bg, "vendor/v.go", skip); got != "go: gopls" {
		t.Fatalf("an own skip list gave %q", got)
	}
	over := DiscoverOptions{Ecosystems: []string{"go"}, Overrides: map[string][]string{"go": {"my-gopls"}}}
	if got, _ := locate(bg, "a.go", over); got != "go: my-gopls" {
		t.Fatalf("an override gave %q", got)
	}
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if _, err := locate(ctx, "a.go", goOnly); err == nil {
		t.Fatal("a cancelled context gave no error")
	}
}

// A go.work at the root that joins repositories gives the root's pair for the
// modules it names, as Discover does.
func TestLocateUnderARootGoWork(t *testing.T) {
	ws := discoverPlace(t,
		`go.work=use (\n\t./one\n\t./two/a\n)\n`,
		"one/.git/HEAD", "one/go.mod", "one/x.go", "one/tools/go.mod", "one/tools/x.go",
		// Its own go.work names both; the root's wins for a.
		"two/.git/HEAD", `two/go.work=use (\n\t./a\n\t./b\n)\n`,
		"two/a/go.mod", "two/a/x.go", "two/b/go.mod", "two/b/x.go",
		"other/.git/HEAD", "other/go.mod", "other/x.go",
		".worktrees/wt/.git=gitdir: elsewhere\n", ".worktrees/wt/go.mod", ".worktrees/wt/x.go",
	)
	opts := DiscoverOptions{Ecosystems: []string{"go"}}
	pairs, _, err := Discover(context.Background(), ws, opts)
	if err != nil {
		t.Fatal(err)
	}
	// two/b is the one Discover sees otherwise: it reads no repository's go.work.
	if got := summary(pairs); got != "go:,go:one/tools,go:other,go:two/b" {
		t.Fatalf("Discover = %q", got)
	}
	for file, want := range map[string]string{
		"one/x.go": "go:", "two/a/x.go": "go:", "one/tools/x.go": "go:one/tools",
		"other/x.go": "go:other", "two/b/x.go": "go:two", ".worktrees/wt/x.go": "go:.worktrees/wt",
	} {
		p, ok, err := Locate(context.Background(), ws, file, opts)
		if got := summary([]Pair{p}); err != nil || !ok || got != want {
			t.Errorf("Locate(%q) = %q, %v, %v; want %q", file, got, ok, err, want)
		}
		i := slices.IndexFunc(pairs, func(d Pair) bool { return d.Dir == p.Dir })
		if i >= 0 && !reflect.DeepEqual(pairs[i], p) {
			t.Errorf("Locate(%q) = %+v, Discover has %+v", file, p, pairs[i])
		}
	}
}

// Locate follows no link, so a go.work that is one names nothing.
func TestLocateDoesNotReadALinkedGoWork(t *testing.T) {
	ws := discoverPlace(t, `real.work=use ./one\n`, "one/.git/HEAD", "one/go.mod", "one/x.go")
	if err := os.Symlink("real.work", filepath.Join(ws.Root(), "go.work")); err != nil {
		t.Fatal(err)
	}
	p, ok, err := Locate(context.Background(), ws, "one/x.go", DiscoverOptions{Ecosystems: []string{"go"}})
	if err != nil || !ok || p.Dir != "one" {
		t.Fatalf("Locate = %+v, %v, %v; want one", p, ok, err)
	}
}

// Locate gives none past its own bound on entries, which Discover's options
// do not raise.
func TestLocateBoundsEntries(t *testing.T) {
	ws := discoverPlace(t, ".git/HEAD", "go.mod", "a.go", "under/b.go")
	opts := DiscoverOptions{Ecosystems: []string{"go"}, MaxEntries: 1 << 20}
	if _, ok, err := Locate(context.Background(), ws, "under/b.go", opts); !ok || err != nil {
		t.Fatalf("within the bound: %v, %v", ok, err)
	}
	for i := range 20_000 {
		if err := os.WriteFile(filepath.Join(ws.Root(), "under", fmt.Sprintf("f%d", i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if p, ok, err := Locate(context.Background(), ws, "under/b.go", opts); ok || err != nil {
		t.Fatalf("past the bound: %+v, %v", p, err)
	}
}

func TestLocateEqualsDiscover(t *testing.T) {
	ws := discoverPlace(t,
		".git/HEAD", `go.work=use (\n\t./a\n\t./b\n)\n`,
		"a/go.mod", "a/x.go", "b/go.mod", "b/x.go", "c/go.mod", "c/x.go", "c/d/go.mod", "c/d/x.go",
		"rs/Cargo.toml", "rs/m/Cargo.toml", "rs/x.rs", "rs2/Cargo.toml", "rs2/x.rs",
		"web/package.json", "web/sub/tsconfig.json", "web/x.ts",
		"py/pyproject.toml", "py/sub/setup.py", "py/x.py",
	)
	opts := DiscoverOptions{Ecosystems: allEcosystems, Overrides: map[string][]string{"rust": {"ra"}}}
	pairs, _, err := Discover(context.Background(), ws, opts)
	if err != nil {
		t.Fatal(err)
	}
	// One file of each project Discover finds; the root's is a listed module's.
	files := map[string]string{
		"go:": "a/x.go", "go:c": "c/x.go", "go:c/d": "c/d/x.go",
		"rust:rs": "rs/x.rs", "rust:rs2": "rs2/x.rs",
		"typescript:web": "web/x.ts", "python:py": "py/x.py",
	}
	if len(pairs) != len(files) {
		t.Fatalf("pairs = %q", summary(pairs))
	}
	for _, want := range pairs {
		file := files[want.Ecosystem+":"+want.Dir]
		got, ok, err := Locate(context.Background(), ws, file, opts)
		if err != nil || !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("Locate(%q) = %+v, %v, %v; want %+v", file, got, ok, err, want)
		}
	}
}
