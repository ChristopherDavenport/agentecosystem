package lsp

import (
	"context"
	"fmt"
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

// No more projects are loaded than the bound, the nearest to the asked file
// first; the answer says how many were not searched.
func TestTypeScriptLoadsNoMoreThanTheBound(t *testing.T) {
	needTypeScript(t)
	const others = 34
	files := map[string]string{"lib/lib.ts": tsLib, "lib/tsconfig.json": "{}"}
	for i := range others {
		dir := fmt.Sprintf("p%02d/", i)
		files[dir+"use.ts"], files[dir+"tsconfig.json"] = tsUse, "{}"
	}
	ws, _ := tsPlace(t, files, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	m, asked := tsLogged(ctx, t, ws, Options{QueryTimeout: 60 * time.Second})

	res := refsOf(ctx, t, m)
	got := placeLines(res.Locations)
	want := fmt.Sprintf("%d of %d projects were not searched (loading ends at %d,", others+1-maxTSProjects, others+1, maxTSProjects)
	if !res.Truncated || !strings.Contains(res.Message, want) {
		t.Errorf("references = %+v, want %q", res.Meta, want)
	}
	// The declaration, and two lines in each project loaded but lib's.
	if len(got) != 1+2*(maxTSProjects-1) || !slices.Contains(got, "p00/use.ts:2") || slices.Contains(got, "p33/use.ts:2") {
		t.Errorf("references = %d: %v", len(got), got)
	}
	// What is held is kept: a query from elsewhere opens only what it
	// needs for its own sake.
	opened := asked("openExternalProject")
	res2, err := m.References(ctx, Position{File: "p33/use.ts", Line: 2, Symbol: "greet"}, true)
	if err != nil || !res2.Answered || !slices.Contains(placeLines(res2.Locations), "p33/use.ts:2") {
		t.Errorf("references from a project that was left out = %+v, %v", res2, err)
	}
	if n := asked("openExternalProject"); n != opened+1 {
		t.Errorf("%d more projects were opened for one more", n-opened)
	}
	if n := len(m.servers[0].ts.held); n != maxTSProjects {
		t.Errorf("%d projects are held", n)
	}
}

// Loading ends when it has taken half the query's time.
func TestTypeScriptLoadsWithinTheTime(t *testing.T) {
	needTypeScript(t)
	ws, _ := tsPlace(t, map[string]string{
		"lib/lib.ts": tsLib, "lib/tsconfig.json": "{}",
		"a/use.ts": tsUse, "a/tsconfig.json": "{}",
		"b/use.ts": tsUse, "b/tsconfig.json": "{}",
	}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	const bound = 62 * time.Second
	past := make(chan time.Time)
	close(past)
	m, _ := tsLogged(ctx, t, ws, Options{QueryTimeout: bound, after: func(d time.Duration) <-chan time.Time {
		if d == bound/2 {
			return past
		}
		return time.After(d)
	}})
	res := refsOf(ctx, t, m)
	if !res.Truncated || !strings.Contains(res.Message, "2 of 3 projects were not searched") {
		t.Errorf("references = %v (%+v)", placeLines(res.Locations), res.Meta)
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

const tsPaths = `"compilerOptions":{"strict":true,"module":"esnext","moduleResolution":"bundler","noEmit":true,"paths":{"@/*":["./src/*"]}}`

// A config of another name that a tsconfig.json references is loaded, by
// opening a file of it. One that nothing references is not: its files are
// searched with the loose ones, and the answer says what that may miss.
func TestTypeScriptSearchesConfigsOfOtherNames(t *testing.T) {
	needTypeScript(t)
	const test = "import { greet } from \"@/lib\";\ngreet(\"t\");\n"
	base := map[string]string{
		"package.json": `{"name":"v"}`,
		"src/lib.ts":   "export const greet = (n: string): string => n;\n",
		"src/use.ts":   "import { greet } from \"./lib\";\nexport const a = greet(\"a\");\n",
	}
	src := []string{"src/lib.ts:1", "src/use.ts:1", "src/use.ts:2"}
	for _, tt := range []struct {
		name  string
		files map[string]string
		want  []string
		said  string // by the search and by the diagnostics of the test file
	}{
		{
			// Vite's layout.
			name: "referenced",
			files: map[string]string{
				"tsconfig.json":      `{"files":[],"references":[{"path":"./tsconfig.app.json"},{"path":"./tsconfig.test.json"}]}`,
				"tsconfig.app.json":  "{\n  // the app\n  " + tsPaths + `,"include":["src",],}`,
				"tsconfig.test.json": `{` + tsPaths + `,"include":["test"]}`,
				"test/lib.test.ts":   test,
			},
			want: append(slices.Clone(src), "test/lib.test.ts:1", "test/lib.test.ts:2"),
		},
		{
			name: "beside",
			files: map[string]string{
				"tsconfig.json":      `{"compilerOptions":{"module":"esnext","moduleResolution":"bundler"},"include":["src"]}`,
				"tsconfig.test.json": `{` + tsPaths + `,"include":["test"]}`,
				"test/lib.test.ts":   test,
			},
			want: src,
			said: "without the path aliases of tsconfig.test.json",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			files := maps.Clone(base)
			maps.Copy(files, tt.files)
			ws, _ := tsPlace(t, files, nil)
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
			defer cancel()
			m := tsManager(ctx, t, ws)
			at := Position{File: "src/lib.ts", Line: 1, Symbol: "greet"}
			refs, err := m.References(ctx, at, true)
			if err != nil || !refs.Answered || !slices.Equal(placeLines(refs.Locations), tt.want) || refs.Truncated != (tt.said != "") || (tt.said == "") != (refs.Message == "") || !strings.Contains(refs.Message, tt.said) {
				t.Errorf("references = %v (%+v), %v", placeLines(refs.Locations), refs.Meta, err)
			}
			ren, err := m.Rename(ctx, at, "hello")
			if err != nil || !ren.Answered || !slices.Equal(editedLines(ren.Files), tt.want) || ren.Truncated != (tt.said != "") {
				t.Errorf("rename = %v (%+v), %v", editedLines(ren.Files), ren.Meta, err)
			}
			diags, err := m.Diagnostics(ctx, "test/lib.test.ts")
			switch {
			case err != nil || !diags.Answered || !diags.Settled:
				t.Errorf("diagnostics = %+v, %v", diags, err)
			case tt.said == "" && (diags.Message != "" || len(diags.Diagnostics) != 0):
				t.Errorf("diagnostics = %+v", diags)
			case tt.said != "" && strings.Count(diags.Message, tt.said) != 1:
				t.Errorf("diagnostics = %q, want %q once", diags.Message, tt.said)
			}
		})
	}
}

// Files that no project holds, under a config with path aliases, are
// searched without them. Where one imports through an alias the answer is
// cut short and says so, a rename's before anything else.
func TestTypeScriptSaysWhenAliasesAreNotFollowed(t *testing.T) {
	needTypeScript(t)
	const baseURL = `{"compilerOptions":{"baseUrl":".","module":"esnext","moduleResolution":"bundler","ignoreDeprecations":"6.0"},"include":["src"]}`
	for _, tt := range []struct {
		name, config, from string
		hides              bool
	}{
		{"an alias", `{` + tsPaths + `,"include":["src"]}`, "@/lib", true},
		{"a relative import", `{` + tsPaths + `,"include":["src"]}`, "../src/lib", false},
		{"a file under baseUrl", baseURL, "src/lib", true},
		{"a package beside baseUrl", baseURL, "react", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ws, _ := tsPlace(t, map[string]string{
				"tsconfig.json": tt.config,
				"src/lib.ts":    "export const greet = 1;\n",
				"test/a.ts":     "import { greet } from \"" + tt.from + "\";\ngreet;\n",
			}, nil)
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
			defer cancel()
			m := tsManager(ctx, t, ws)
			at := Position{File: "src/lib.ts", Line: 1, Symbol: "greet"}
			check := func(what string, meta Meta, want string) {
				t.Helper()
				if !meta.Answered || meta.Truncated != tt.hides || tt.hides && !strings.Contains(meta.Message, want) || !tt.hides && meta.Message != "" {
					t.Errorf("%s = %+v", what, meta)
				}
			}
			const why = "test/a.ts: in no project, searched without the path aliases of tsconfig.json"
			refs, err := m.References(ctx, at, true)
			if err != nil {
				t.Fatal(err)
			}
			check("references", refs.Meta, "uses may be missing in "+why)
			syms, err := m.WorkspaceSymbols(ctx, "greet")
			if err != nil {
				t.Fatal(err)
			}
			check("symbols", syms.Meta, "uses may be missing in "+why)
			ren, err := m.Rename(ctx, at, "hello")
			if err != nil {
				t.Fatal(err)
			}
			check("rename", ren.Meta, "uses may be left unrenamed in "+why)
			if tt.hides && !strings.HasPrefix(ren.Message, "uses may be left unrenamed in ") {
				t.Errorf("rename says it %q, not first", ren.Message)
			}
		})
	}
}

// A config TypeScript cannot read all of is named, since its project may
// lack files or aliases; an option that is only deprecated is not.
func TestTypeScriptNamesBadConfigs(t *testing.T) {
	needTypeScript(t)
	for _, tt := range []struct{ name, config, want string }{
		{"syntax", `{ nope`, "w/tsconfig.json (line 1:"},
		{"extends itself", `{"extends":"./tsconfig.json"}`, "w/tsconfig.json (extends itself)"},
		{"a cycle", `{"extends":"./other.json"}`, "w/tsconfig.json (extends itself)"},
		{"no base", `{"extends":"./gone.json"}`, "w/tsconfig.json (extends ./gone.json, which is not there)"},
		{"wrong type", `{"include":5}`, "w/tsconfig.json (line 1: Compiler option 'include'"},
		{"no reference", `{"references":[{"path":"../nowhere"}]}`, "w/tsconfig.json (line 1: File"},
		{"deprecated", `{"compilerOptions":{"baseUrl":".","moduleResolution":"node10"}}`, ""},
		{"sound", "{/* all */ \"include\": [\".\",],}", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ws, _ := tsPlace(t, map[string]string{
				"tsconfig.json": `{"include":["src"]}`, "src/lib.ts": "export const greet = 1;\n",
				"w/tsconfig.json": tt.config, "w/other.json": `{"extends":"./tsconfig.json"}`,
				"w/w.ts": "import { greet } from \"../src/lib\";\ngreet;\n",
			}, nil)
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
			defer cancel()
			m := tsManager(ctx, t, ws)
			refs, err := m.References(ctx, Position{File: "src/lib.ts", Line: 1, Symbol: "greet"}, true)
			if err != nil || !refs.Answered {
				t.Fatalf("references = %+v, %v", refs, err)
			}
			if bad := tt.want != ""; bad != refs.Truncated || bad != (refs.Message != "") || !strings.Contains(refs.Message, tt.want) {
				t.Errorf("references = %v (%+v), want %q", placeLines(refs.Locations), refs.Meta, tt.want)
			}
		})
	}
}

// Without git the build output directories are not searched, and the answer
// says so.
func TestTypeScriptWithoutGitSaysWhatIsNotSearched(t *testing.T) {
	needTypeScript(t)
	ws, _ := tsFolder(t, map[string]string{
		"tsconfig.json": `{"include":["src"]}`, "src/lib.ts": "export const greet = 1;\n",
		"build/gen.ts": "import { greet } from \"../src/lib\";\ngreet;\n",
		"out/x.js":     "",
	})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	m := tsManager(ctx, t, ws)
	for range 2 {
		refs, err := m.References(ctx, Position{File: "src/lib.ts", Line: 1, Symbol: "greet"}, true)
		const want = "what is in build/, out/ directories is taken for build output and not searched"
		if err != nil || !refs.Answered || !refs.Truncated || refs.Behind || !strings.Contains(refs.Message, want) {
			t.Errorf("references = %v (%+v), %v", placeLines(refs.Locations), refs.Meta, err)
		}
	}
}
