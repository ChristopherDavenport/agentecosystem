package lsp

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ChristopherDavenport/agentworkspace"
)

// Against the real gopls, which answers for the document it was sent long
// before it has looked at the rest: after a command the list holds what the
// command did, settled. gopls's own delay is left on, which the wait covers.
func TestGoplsDiagnosticsAfterACommand(t *testing.T) {
	if _, err := exec.LookPath("gopls"); err != nil {
		t.Skip("gopls is not on PATH")
	}
	const (
		good   = "package p\n\nfunc F() int { return 1 }\n"
		broken = "package p\n\nfunc F() int { return }\n"
		user   = "package p\n\nimport \"example.com/m/lib\"\n\nfunc F() { lib.L() }\n"
	)
	mod := func(path string) string { return "module " + path + "\n\ngo 1.22\n" }
	for _, tt := range []struct {
		name    string
		had     []string          // the files with errors as committed, b.go broken then
		open    string            // the one document opened, if any
		write   map[string]string // what the command writes
		remove  string
		between string   // asked about before the whole list
		want    []string // the files with errors after it
	}{
		{name: "another package broken", open: "a/u.go", write: map[string]string{"b/b.go": broken}, want: []string{"b/b.go"}},
		{name: "another package mended", had: []string{"b/b.go"}, open: "a/u.go", write: map[string]string{"b/b.go": good}},
		{name: "three files broken at once", open: "a/u.go", write: map[string]string{"b/b.go": broken, "c/c.go": broken, "d/d.go": broken}, want: []string{"b/b.go", "c/c.go", "d/d.go"}},
		{name: "the only open document removed", open: "lib/l.go", remove: "lib/l.go", want: []string{"user/u.go", "user2/u.go"}},
		{name: "removed with no document open", remove: "lib/l.go", want: []string{"user/u.go", "user2/u.go"}},
		{name: "the module path changed", open: "a/u.go", write: map[string]string{"go.mod": mod("example.com/n")}, want: []string{"user/u.go", "user2/u.go"}},
		{name: "another file asked about first", open: "a/u.go", write: map[string]string{"b/b.go": broken}, between: "c/c.go", want: []string{"b/b.go"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			files := map[string]string{
				"go.mod": mod("example.com/m"), "a/u.go": good, "b/b.go": good, "c/c.go": good, "d/d.go": good,
				"lib/l.go": "package lib\n\nfunc L() {}\n", "user/u.go": user, "user2/u.go": user,
			}
			if tt.had != nil {
				files["b/b.go"] = broken
			}
			ctx, dir, m := realGopls(t, files)
			failing := func(file string) ([]string, DiagnosticsResult) {
				res, err := m.Diagnostics(ctx, file)
				if err != nil || !res.Answered {
					t.Fatalf("diagnostics = %+v, %v", res, err)
				}
				var out []string
				for _, d := range res.Diagnostics {
					if d.Severity == "error" {
						out = append(out, d.File)
					}
				}
				slices.Sort(out)
				return slices.Compact(out), res
			}
			if tt.open != "" {
				failing(tt.open)
			}
			eventually(t, "the errors as committed", func() bool {
				got, _ := failing("")
				return slices.Equal(got, tt.had)
			})
			for name, content := range tt.write {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if tt.remove != "" {
				if err := os.Remove(filepath.Join(dir, tt.remove)); err != nil {
					t.Fatal(err)
				}
			}
			if tt.between != "" {
				failing(tt.between)
			}
			if got, res := failing(""); !res.Settled || !slices.Equal(got, tt.want) {
				t.Fatalf("errors in %v, want %v: %+v", got, tt.want, res)
			}
		})
	}
}

// Against the real gopls: a command that leaves go.mod unreadable leaves a file
// that does not compile with no error to show, so nothing is settled until the
// file is mended.
func TestGoplsDiagnosticsOfAWorkspaceItCannotLoad(t *testing.T) {
	if _, err := exec.LookPath("gopls"); err != nil {
		t.Skip("gopls is not on PATH")
	}
	const good = "module example.com/m\n\ngo 1.22\n"
	for _, tt := range []struct {
		name string
		open string // the one document opened, if any
		ask  []string
	}{
		{"with a document open", "a/u.go", []string{"b/b.go", ""}},
		{"with none", "", []string{""}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, dir, m := realGopls(t, map[string]string{"go.mod": good, "a/u.go": "package a\n", "b/b.go": "package b\n"})
			settled := func(file string) bool {
				res, err := m.Diagnostics(ctx, file)
				if err != nil || !res.Answered {
					t.Fatalf("diagnostics = %+v, %v", res, err)
				}
				return res.Settled
			}
			write := func(name, content string) {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if !settled(tt.open) {
				t.Fatal("unsettled as committed")
			}
			write("go.mod", good+"nonsense\n")
			write("b/b.go", "package b\n\nfunc B() int {}\n")
			for _, file := range tt.ask {
				if settled(file) {
					t.Errorf("%q is settled", file)
				}
			}
			write("go.mod", good)
			if !settled("") {
				t.Error("unsettled when mended")
			}
		})
	}
}

// Against the real gopls: another module's unreadable go.mod, once a file of
// it has been asked about, leaves the list of the pair's own module settled,
// though gopls says on that it cannot load the workspace.
func TestGoplsDiagnosticsBesideAModuleItCannotLoad(t *testing.T) {
	if _, err := exec.LookPath("gopls"); err != nil {
		t.Skip("gopls is not on PATH")
	}
	ctx, dir, m := realGopls(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.22\n", "a/u.go": "package a\n",
		"testdata/bad/go.mod": "nonsense\n", "testdata/bad/x.go": "package bad\n",
	})
	ask := func(file string) DiagnosticsResult {
		res, err := m.Diagnostics(ctx, file)
		if err != nil || !res.Answered {
			t.Fatalf("diagnostics = %+v, %v", res, err)
		}
		return res
	}
	ask("testdata/bad/x.go")
	if res := ask(""); !res.Settled {
		t.Fatalf("as committed: %+v", res)
	}
	if err := os.WriteFile(filepath.Join(dir, "a/u.go"), []byte("package a\n\nfunc F() int {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := ask("")
	if !res.Settled || !slices.ContainsFunc(res.Diagnostics, func(d Diagnostic) bool { return d.File == "a/u.go" && d.Severity == "error" }) {
		t.Fatalf("after the change: %+v", res)
	}
}

// realGopls is a manager over a repository of files, its gopls started, with a
// delay of gopls's own for the wait to cover.
func realGopls(t *testing.T, files map[string]string) (context.Context, string, *Manager) {
	t.Helper()
	dir := newEnv(t, files, true).dir
	ws, err := agentworkspace.NewLocal(dir, []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "GOTOOLCHAIN=local", "GOPROXY=off", "GOFLAGS=-mod=mod", "GOWORK=off", "GIT_CONFIG_GLOBAL=/dev/null"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	pair := Shipped()["go"]
	pair.InitializationOptions = json.RawMessage(`{"diagnosticsDelay":"1s"}`)
	m, err := NewManager(ws, []Pair{pair}, Options{Allow: AllowAll, StartTimeout: 40 * time.Second, QueryTimeout: 40 * time.Second, SettleTimeout: 20 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	if _, err := m.Start(ctx, "go", ""); err != nil {
		t.Fatal(err)
	}
	return ctx, dir, m
}
