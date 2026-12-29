package agentecosystem_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChristopherDavenport/agentworkspace/ecosystem"

	"github.com/ChristopherDavenport/agentecosystem"
	"github.com/ChristopherDavenport/agentecosystem/checks"
)

// within runs f and fails the test if it has not returned in a few seconds: a
// read that waits on a FIFO is a hang, not an error.
func within(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not return: it waited on a FIFO", what)
	}
}

// detect runs Detect over root and returns each Found as "name dir file".
func detect(t *testing.T, root *os.Root, eco []ecosystem.Ecosystem) ([]string, agentecosystem.Report) {
	t.Helper()
	var found []agentecosystem.Found
	var rep agentecosystem.Report
	var err error
	within(t, "Detect", func() {
		found, rep, err = agentecosystem.Detect(context.Background(), root, eco)
	})
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	var out []string
	for _, f := range found {
		out = append(out, strings.TrimSpace(f.Ecosystem.Name()+" "+f.Dir+" "+f.File))
	}
	return out, rep
}

func defaults(t *testing.T) []ecosystem.Ecosystem {
	t.Helper()
	ds, err := agentecosystem.Defaults()
	if err != nil {
		t.Fatal(err)
	}
	return ds
}

// own is an ecosystem not made by FromConfig: a project with a file named Own.
type own struct{ ecosystem.Ecosystem }

func (own) Name() string { return "own" }

func (own) Recognise(root *os.Root) bool {
	_, err := root.Lstat("Own")
	return err == nil
}

func TestDetect(t *testing.T) {
	tests := []struct {
		name  string
		files []string
		links map[string]string // link to target
		eco   []ecosystem.Ecosystem
		want  []string
		cut   bool
	}{
		{name: "nothing recognised", files: []string{"README"}},
		{name: "go at the root", files: []string{"go.mod"}, want: []string{"go . go.mod"}},
		{name: "the second detect name", files: []string{"go.work"}, want: []string{"go . go.work"}},
		{name: "the first detect name of two", files: []string{"go.work", "go.mod"}, want: []string{"go . go.mod"}},
		{name: "rust two levels down", files: []string{"a/b/Cargo.toml"}, want: []string{"cargo a/b Cargo.toml"}},
		{name: "go at the root and below it", files: []string{"go.mod", "sub/go.mod", "sub/deeper/go.mod"}, want: []string{"go . go.mod"}},
		{name: "a nest below the root", files: []string{"a/Cargo.toml", "a/b/Cargo.toml", "ab/Cargo.toml"},
			want: []string{"cargo a Cargo.toml", "cargo ab Cargo.toml"}},
		{name: "two sibling projects, ordered by ecosystem then directory",
			files: []string{"web/package.json", "api/go.mod", "cli/go.mod"},
			want:  []string{"go api go.mod", "go cli go.mod", "npm web package.json"}},
		{name: "another ecosystem below", files: []string{"go.mod", "web/package.json"},
			want: []string{"go . go.mod", "npm web package.json"}},
		{name: "skipped directories", files: []string{"node_modules/x/package.json", "vendor/x/go.mod", "target/x/Cargo.toml", ".hidden/go.mod", "testdata/x/go.mod"}},
		{name: "a link to a directory is not entered", files: []string{".real/go.mod"},
			links: map[string]string{"linked": ".real"}},
		{name: "a marker that is a link", files: []string{"real"},
			links: map[string]string{"go.mod": "real", "sub/Cargo.toml": "../real"}},
		{name: "npm is not where pnpm is, nor below", files: []string{"package.json", "pnpm-lock.yaml", "packages/a/package.json"},
			want: []string{"pnpm . pnpm-lock.yaml"}},
		{name: "npm below pnpm where it has a lockfile", files: []string{"package.json", "pnpm-lock.yaml", "examples/a/package.json", "examples/a/package-lock.json", "examples/b/package.json"},
			want: []string{"npm examples/a package.json", "pnpm . pnpm-lock.yaml"}},
		{name: "lockfiles of both", files: []string{"package.json", "pnpm-lock.yaml", "package-lock.json"},
			want: []string{"npm . package.json", "pnpm . pnpm-lock.yaml"}},
		{name: "npm beside pnpm", files: []string{"a/package.json", "b/package.json", "b/pnpm-workspace.yaml"},
			want: []string{"npm a package.json", "pnpm b pnpm-workspace.yaml"}},
		{name: "the depth bound", files: []string{"1/2/3/4/5/6/7/8/9/10/11/12/go.mod", "a/b/c/d/e/f/g/h/i/j/k/l/m/Cargo.toml"},
			want: []string{"go 1/2/3/4/5/6/7/8/9/10/11/12 go.mod"}, cut: true},
		{name: "a nest beside a deeper one", files: []string{"b/Cargo.toml", "a/x/Cargo.toml", "b/x/Cargo.toml"},
			want: []string{"cargo a/x Cargo.toml", "cargo b Cargo.toml"}},
		{name: "an ecosystem of the caller's", files: []string{"x/Own", "x/y/Own", "z/Own", "x/go.mod"},
			eco: []ecosystem.Ecosystem{own{}}, want: []string{"own x", "own z"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := map[string]string{}
			for _, f := range tt.files {
				files[f] = ""
			}
			root := rootWith(t, files)
			for link, target := range tt.links {
				if err := root.MkdirAll(filepath.Dir(link), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := root.Symlink(target, link); err != nil {
					t.Skipf("symlink: %v", err)
				}
			}
			eco := tt.eco
			if eco == nil {
				eco = defaults(t)
			}
			got, rep := detect(t, root, eco)
			if !slices.Equal(got, tt.want) {
				t.Errorf("Detect = %q, want %q", got, tt.want)
			}
			if want := (agentecosystem.Report{DirsCut: tt.cut}); rep != want {
				t.Errorf("report = %+v, want %+v", rep, want)
			}
		})
	}
}

func TestDetectEnds(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	closed := rootWith(t, nil)
	closed.Close()
	tests := []struct {
		name string
		ctx  context.Context
		root *os.Root
		want error // nil wants any error
	}{
		{"a cancelled context", cancelled, rootWith(t, map[string]string{"go.mod": ""}), context.Canceled},
		{"a root that cannot be read", context.Background(), closed, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			found, _, err := agentecosystem.Detect(tt.ctx, tt.root, defaults(t))
			if err == nil || tt.want != nil && !errors.Is(err, tt.want) {
				t.Errorf("error = %v, want %v", err, tt.want)
			}
			if len(found) != 0 {
				t.Errorf("found = %v, want none", found)
			}
		})
	}
}

// TestDetectFindsWhatChecksFind holds Detect to the walk of checks.Discover:
// each Go and Rust project it finds is at or below a Found of go or cargo.
func TestDetectFindsWhatChecksFind(t *testing.T) {
	root := rootWith(t, map[string]string{
		"go.mod":                 "module a\n",
		"tools/go.mod":           "module a/tools\n",
		"svc/api/Cargo.toml":     "",
		"svc/api/sub/Cargo.toml": "",
		"lib/Cargo.toml":         "",
		"lib/go/go.mod":          "module b\n",
		"a/b/c/d/go.mod":         "module c\n",
		"a/b/c/d/e/go.mod":       "module d\n",
		"vendor/x/go.mod":        "module e\n",
		"target/Cargo.toml":      "",
		".hidden/go.mod":         "module f\n",
	})
	found, _, err := agentecosystem.Detect(context.Background(), root, defaults(t))
	if err != nil {
		t.Fatal(err)
	}
	derived, _, err := checks.Discover(context.Background(), root.FS(), checks.Options{Enabled: []string{"go", "rust"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(derived) == 0 {
		t.Fatal("checks found nothing")
	}
	names := map[string]string{"go": "go", "rust": "cargo"}
	for _, d := range derived {
		dir := d.Dir
		if dir == "" {
			dir = "."
		}
		if !slices.ContainsFunc(found, func(f agentecosystem.Found) bool {
			return f.Ecosystem.Name() == names[d.Ecosystem] &&
				(f.Dir == "." || f.Dir == dir || strings.HasPrefix(dir, f.Dir+"/"))
		}) {
			t.Errorf("checks found %s at %q, and Detect has no %s at or above it", d.Ecosystem, dir, names[d.Ecosystem])
		}
	}
}
