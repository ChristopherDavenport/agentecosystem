package lsp

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChristopherDavenport/agentworkspace"
)

// tsFolder writes files to a new directory that is not a git repository.
func tsFolder(t *testing.T, files map[string]string) (*agentworkspace.Local, string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ws, err := agentworkspace.NewLocal(dir, []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CEILING_DIRECTORIES=" + filepath.Dir(dir),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.Close() })
	return ws, dir
}

// tsLogged is tsManager with what the server is sent kept, so that a test
// can count what tsserver was asked.
func tsLogged(ctx context.Context, t *testing.T, ws *agentworkspace.Local, opts Options) (*Manager, func(string) int) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "sent")
	pair := Shipped()["typescript"]
	pair.Command = []string{"sh", "-c", `tee "$0" | typescript-language-server --stdio`, log}
	opts.Allow = AllowAll
	m, err := NewManager(ws, []Pair{pair}, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	res, err := m.Start(ctx, "typescript", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Status.Failure, "Could not find a valid TypeScript installation") {
		t.Skipf("no TypeScript is installed: %s", res.Status.Failure)
	}
	if res.Status.State != StateReady {
		t.Fatalf("start = %+v", res)
	}
	return m, func(command string) int {
		b, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(string(b), `"`+command+`"`)
	}
}

// refsOf asks for the references to greet in lib/lib.ts.
func refsOf(ctx context.Context, t *testing.T, m *Manager) LocationsResult {
	t.Helper()
	res, err := m.References(ctx, Position{File: "lib/lib.ts", Line: 1, Symbol: "greet"}, true)
	if err != nil || !res.Answered {
		t.Fatalf("references = %+v, %v", res, err)
	}
	return res
}

const (
	tsLib = "export function greet(): number {\n  return 1;\n}\n"
	tsUse = "import { greet } from \"../lib/lib\";\nexport const v = greet();\n"
)

// After an edit of a source, that file alone is read again; the projects
// are loaded again when a config file or the list of files changes. A place
// without git tells by the size and time of its files.
func TestTypeScriptLoadsAgainOnlyWhenItMust(t *testing.T) {
	needTypeScript(t)
	files := map[string]string{
		"lib/lib.ts": tsLib, "lib/tsconfig.json": "{}",
		"a/use.ts": tsUse, "a/tsconfig.json": "{}",
		"b/use.ts": tsUse, "b/tsconfig.json": "{}",
	}
	for _, git := range []bool{true, false} {
		name := "without git"
		if git {
			name = "git"
		}
		t.Run(name, func(t *testing.T) {
			var ws *agentworkspace.Local
			var dir string
			if git {
				ws, dir = tsPlace(t, files, nil)
			} else {
				ws, dir = tsFolder(t, files)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
			defer cancel()
			m, asked := tsLogged(ctx, t, ws, Options{QueryTimeout: 60 * time.Second})
			write := func(name, content string) {
				if err := ws.WriteFile(ctx, name, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			expect := func(step string, want ...string) {
				t.Helper()
				res := refsOf(ctx, t, m)
				if got := placeLines(res.Locations); !slices.Equal(got, want) || res.Behind || res.Truncated {
					t.Errorf("%s: references = %v (%+v), want %v", step, got, res.Meta, want)
				}
			}
			first := []string{"a/use.ts:1", "a/use.ts:2", "b/use.ts:1", "b/use.ts:2", "lib/lib.ts:1"}
			expect("first", first...)
			opened := asked("openExternalProject")

			// The same edit as often as it is made: that file alone.
			write("a/use.ts", "import { greet } from \"../lib/lib\";\n\nexport const v = greet() + greet();\n")
			expect("after an edit", "a/use.ts:1", "a/use.ts:3", "b/use.ts:1", "b/use.ts:2", "lib/lib.ts:1")
			write("a/use.ts", "export const v = 0; // no import now\n")
			expect("after the import went", "b/use.ts:1", "b/use.ts:2", "lib/lib.ts:1")
			write("a/use.ts", tsUse)
			expect("after it came back", first...)
			if n, o := asked("reloadProjects"), asked("openExternalProject"); n != 0 || o != opened {
				t.Errorf("after edits of a source: %d reloads, %d projects opened (%d at first)", n, o, opened)
			}

			write("a/new.ts", tsUse)
			expect("after a new file", append([]string{"a/new.ts:1", "a/new.ts:2"}, first...)...)
			if n := asked("reloadProjects"); n != 1 {
				t.Errorf("after a new file: %d reloads", n)
			}
			if err := os.Remove(filepath.Join(dir, "a/new.ts")); err != nil {
				t.Fatal(err)
			}
			expect("after its removal", first...)
			write("a/tsconfig.json", `{"compilerOptions":{"strict":false}}`)
			expect("after a config changed", first...)
			if n := asked("reloadProjects"); n != 3 {
				t.Errorf("after a removal and a config change: %d reloads", n)
			}
			// A config that is gone is not loaded, and nothing is behind.
			if err := os.Remove(filepath.Join(dir, "b/tsconfig.json")); err != nil {
				t.Fatal(err)
			}
			res := refsOf(ctx, t, m)
			if res.Behind || res.Truncated || res.Message != "" || !slices.Equal(placeLines(res.Locations), first) {
				t.Errorf("after a config was removed: %v (%+v)", placeLines(res.Locations), res.Meta)
			}
			if git {
				cmd := exec.Command("git", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qam", "more")
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git commit: %v\n%s", err, out)
				}
				before := asked("reloadProjects")
				expect("after a commit", first...)
				if n := asked("reloadProjects"); n != before {
					t.Errorf("a commit, which changes no content, reloaded %d times", n-before)
				}
			}
		})
	}
}

// Neither the files a change names nor the ones a query names stay open
// past the bound, since each keeps its project in memory.
func TestTypeScriptHoldsFewDocumentsOpen(t *testing.T) {
	needTypeScript(t)
	files := map[string]string{}
	const n = maxTSOpen + 4
	name := func(i int) string { return fmt.Sprintf("p%02d/a.ts", i) }
	for i := range n {
		files[name(i)], files[fmt.Sprintf("p%02d/tsconfig.json", i)] = "export const a = 1;\n", "{}"
	}
	ws, _ := tsPlace(t, files, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	m := tsManager(ctx, t, ws)
	for i := range n {
		if err := ws.WriteFile(ctx, name(i), []byte("export const a: string = 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	diags, err := m.Diagnostics(ctx, "")
	if err != nil || !diags.Answered || !diags.Settled || len(diags.Diagnostics) != n {
		t.Errorf("diagnostics = %+v, %v", diags, err)
	}
	if open := m.servers[0].syncedDocs(); len(open) != 0 {
		t.Errorf("%d documents are open after diagnostics of files no query named", len(open))
	}
	for i := range n {
		if res, err := m.Hover(ctx, Position{File: name(i), Line: 1, Symbol: "a"}); err != nil || !res.Answered || res.Text == "" {
			t.Fatalf("hover = %+v, %v", res, err)
		}
	}
	if open := m.servers[0].syncedDocs(); len(open) != maxTSOpen || slices.Contains(open, fileURI(ws.Root()+"/"+name(0))) {
		t.Errorf("open = %v", open)
	}
}
