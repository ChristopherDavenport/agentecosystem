package lsp

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChristopherDavenport/agentworkspace"
)

// A pnpm workspace: app imports lib through the link pnpm makes, scripts/
// is in no tsconfig.json, and nothing needs the network.
var tsFiles = map[string]string{
	".gitignore":                  "node_modules/\n",
	"package.json":                `{"name":"root","private":true}`,
	"pnpm-workspace.yaml":         "packages:\n  - \"packages/*\"\n",
	"packages/lib/package.json":   `{"name":"@t/lib","type":"module","types":"src/index.ts","main":"src/index.ts"}`,
	"packages/lib/tsconfig.json":  tsConfig,
	"packages/lib/src/index.ts":   "/** Says hello. */\nexport function greet(name: string): string {\n  return \"hello \" + name;\n}\n",
	"packages/lib/src/extra.ts":   "import { greet } from \"./index.ts\";\nexport const inLib = greet(\"lib\");\n",
	"packages/app/package.json":   `{"name":"@t/app","type":"module","dependencies":{"@t/lib":"workspace:*"}}`,
	"packages/app/tsconfig.json":  tsConfig,
	"packages/app/src/main.ts":    "import { greet } from \"@t/lib\";\n\nconst s: string = greet(\"x\");\nconsole.log(s);\n",
	"packages/app/src/jsx.d.ts":   "declare namespace JSX {\n  interface IntrinsicElements { div: { title?: string; children?: unknown } }\n  interface Element {}\n}\n",
	"packages/app/src/view.tsx":   "export function View(props: { name: string }) {\n  return <div title={props.name}>{props.name}</div>;\n}\n\nexport const one = () => <View name=\"x\" />;\n",
	"packages/app/src/widget.jsx": "import { View } from \"./view.tsx\";\n\nexport const two = () => <View name=\"y\" />;\n",
	"scripts/run.mts":             "import { greet } from \"../packages/lib/src/index.ts\";\ngreet(\"s\");\n",
}

const tsConfig = `{"compilerOptions":{"strict":true,"module":"nodenext","moduleResolution":"nodenext","target":"es2022","noEmit":true,"allowImportingTsExtensions":true,"jsx":"preserve","allowJs":true},"include":["src"]}`

// needTypeScript skips the test when typescript-language-server does not
// run.
func needTypeScript(t *testing.T) {
	t.Helper()
	if err := exec.Command("typescript-language-server", "--version").Run(); err != nil {
		t.Skipf("typescript-language-server --version does not run: %v", err)
	}
}

// tsPlace is a git repository holding files, committed, with the links made
// after, since node_modules is ignored.
func tsPlace(t *testing.T, files, links map[string]string) (*agentworkspace.Local, string) {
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
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "init"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	for name, target := range links {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
	}
	ws, err := agentworkspace.NewLocal(dir, []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
		"GIT_CONFIG_GLOBAL=/dev/null",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.Close() })
	return ws, dir
}

// tsManager runs the shipped typescript pair over ws, started. It skips the
// test when the server finds no TypeScript to run.
func tsManager(ctx context.Context, t *testing.T, ws *agentworkspace.Local) *Manager {
	t.Helper()
	m, err := NewManager(ws, []Pair{Shipped()["typescript"]}, Options{
		Allow:        AllowAll,
		StartTimeout: 60 * time.Second,
		QueryTimeout: 60 * time.Second,
	})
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
	return m
}

// placeLines lists locations as "file:line", sorted.
func placeLines(locs []Location) []string {
	var out []string
	for _, l := range locs {
		out = append(out, l.File+":"+strconv.Itoa(l.Line))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func editedLines(files []FileEdits) []string {
	var out []string
	for _, f := range files {
		for _, e := range f.Edits {
			out = append(out, f.File+":"+strconv.Itoa(e.Line))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// TestTypeScript runs the package against the real
// typescript-language-server over a local place. It is skipped when the
// server does not run.
func TestTypeScript(t *testing.T) {
	needTypeScript(t)
	ws, dir := tsPlace(t, tsFiles, map[string]string{"packages/app/node_modules/@t/lib": "../../../lib"})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Second)
	defer cancel()
	m := tsManager(ctx, t, ws)
	write := func(name, content string) {
		if err := ws.WriteFile(ctx, name, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const (
		index  = "packages/lib/src/index.ts"
		extra  = "packages/lib/src/extra.ts"
		main   = "packages/app/src/main.ts"
		view   = "packages/app/src/view.tsx"
		widget = "packages/app/src/widget.jsx"
		run    = "scripts/run.mts"
	)

	// With no file opened, every project's symbols are found, and no
	// import of one is taken for it.
	wsyms, err := m.WorkspaceSymbols(ctx, "inLib")
	if err != nil || !wsyms.Answered || len(wsyms.Symbols) != 1 || wsyms.Symbols[0].File != extra || wsyms.Symbols[0].Line != 2 || wsyms.Symbols[0].Kind != "constant" {
		t.Errorf("workspace symbols before a file was opened = %+v, %v", wsyms, err)
	}
	wsyms, err = m.WorkspaceSymbols(ctx, "greet")
	if err != nil || !wsyms.Answered || len(wsyms.Symbols) != 1 || wsyms.Symbols[0].File != index || wsyms.Symbols[0].Kind != "function" {
		t.Errorf("workspace symbols = %+v, %v", wsyms, err)
	}

	// Into the other package, and into the file of no project, neither of
	// which was opened.
	all := []string{main + ":1", main + ":3", extra + ":1", extra + ":2", index + ":2", run + ":1", run + ":2"}
	refs, err := m.References(ctx, Position{File: index, Line: 2, Symbol: "greet"}, true)
	if err != nil || !refs.Answered || !slices.Equal(placeLines(refs.Locations), all) {
		t.Errorf("references = %v (%+v), %v", placeLines(refs.Locations), refs.Meta, err)
	}

	def, err := m.Definition(ctx, Position{File: main, Line: 3, Symbol: "greet"})
	if err != nil || !def.Answered || len(def.Locations) != 1 || def.Locations[0].File != index || def.Locations[0].Line != 2 || def.Locations[0].Column != 17 {
		t.Errorf("definition = %+v, %v", def, err)
	}
	hov, err := m.Hover(ctx, Position{File: main, Line: 3, Symbol: "greet"})
	if err != nil || !hov.Answered || !strings.Contains(hov.Text, "greet(name: string): string") {
		t.Errorf("hover = %+v, %v", hov, err)
	}
	syms, err := m.Symbols(ctx, index)
	if err != nil || !syms.Answered || !slices.ContainsFunc(syms.Symbols, func(s Symbol) bool { return s.Name == "greet" && s.Kind == "function" && s.Line == 2 }) {
		t.Errorf("symbols = %+v, %v", syms, err)
	}

	ren, err := m.Rename(ctx, Position{File: index, Line: 2, Symbol: "greet"}, "hello")
	if err != nil || !ren.Answered || !slices.Equal(editedLines(ren.Files), all) || ren.Message != "" {
		t.Errorf("rename = %v (%+v), %v", editedLines(ren.Files), ren, err)
	}
	// At a use of an import, TypeScript renames the local name alone.
	ren, err = m.Rename(ctx, Position{File: main, Line: 3, Symbol: "greet"}, "hello")
	if err != nil || !ren.Answered || !slices.Equal(editedLines(ren.Files), []string{main + ":1", main + ":3"}) || !strings.Contains(ren.Message, "only a local name") {
		t.Errorf("rename of an import = %+v, %v", ren, err)
	}

	// JSX is read as JSX.
	for _, name := range []string{view, widget} {
		diags, err := m.Diagnostics(ctx, name)
		if err != nil || !diags.Answered || !diags.Settled || len(diags.Diagnostics) != 0 {
			t.Errorf("diagnostics of %s = %+v, %v", name, diags, err)
		}
	}

	// A type error written through the workspace is reported, settled;
	// fixing it empties the list; and an edit that leaves the list empty,
	// for which the server publishes nothing, is settled too.
	before := tsFiles[index]
	check := func(content string, errorLines ...int) {
		t.Helper()
		write(index, content)
		diags, err := m.Diagnostics(ctx, index)
		if err != nil || !diags.Answered || !diags.Settled {
			t.Fatalf("diagnostics = %+v, %v", diags, err)
		}
		var lines []int
		for _, d := range diags.Diagnostics {
			if d.Severity == "error" {
				lines = append(lines, d.Line)
			}
		}
		if !slices.Equal(slices.Compact(lines), errorLines) {
			t.Errorf("diagnostics of %q = %+v", content, diags.Diagnostics)
		}
	}
	check(strings.Replace(before, `"hello " + name`, "5", 1), 3)
	check(before)
	check(before + "// more\n")
	check(before+"const = 1;\n", 5)
	check(before + "const unused = 1;\n") // a hint, not an error
	check(before)

	// A new file in no project is searched at once, and gone at once.
	write("scripts/new.ts", "import { greet } from \"../packages/lib/src/index.ts\";\ngreet(\"n\");\n")
	refs, err = m.References(ctx, Position{File: index, Line: 2, Symbol: "greet"}, true)
	if err != nil || !slices.Contains(placeLines(refs.Locations), "scripts/new.ts:2") {
		t.Errorf("references after a new file = %v, %v", placeLines(refs.Locations), err)
	}
	// So is a change to a file that is not open.
	write("scripts/new.ts", "import { greet } from \"../packages/lib/src/index.ts\";\n\n\ngreet(\"n\");\n")
	refs, err = m.References(ctx, Position{File: index, Line: 2, Symbol: "greet"}, true)
	if err != nil || !slices.Contains(placeLines(refs.Locations), "scripts/new.ts:4") {
		t.Errorf("references after a change = %v, %v", placeLines(refs.Locations), err)
	}
	if err := os.Remove(filepath.Join(dir, "scripts/new.ts")); err != nil {
		t.Fatal(err)
	}
	refs, err = m.References(ctx, Position{File: index, Line: 2, Symbol: "greet"}, true)
	if err != nil || !slices.Equal(placeLines(refs.Locations), all) {
		t.Errorf("references after the file was removed = %v, %v", placeLines(refs.Locations), err)
	}

	// Errors in files no query has named are found with no file named.
	write("packages/lib/src/one.ts", "export const one: number = \"1\";\n")
	write("packages/app/src/two.ts", "export const two: number = \"2\";\n")
	diags, err := m.Diagnostics(ctx, "")
	var reported []string
	for _, d := range diags.Diagnostics {
		if d.Severity == "error" {
			reported = append(reported, d.File)
		}
	}
	if err != nil || !diags.Answered || !diags.Settled || !slices.Equal(reported, []string{"packages/app/src/two.ts", "packages/lib/src/one.ts"}) {
		t.Errorf("diagnostics with no file = %+v, %v", diags, err)
	}

	// Queries at once take turns at the server, and each is answered as it
	// is alone: a search does not change what another is told.
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := m.References(ctx, Position{File: index, Line: 2, Symbol: "greet"}, true)
			if err != nil || !r.Answered || !slices.Contains(placeLines(r.Locations), run+":2") {
				t.Errorf("references beside other queries = %v (%+v), %v", placeLines(r.Locations), r.Meta, err)
			}
			d, err := m.Diagnostics(ctx, run)
			if err != nil || !d.Answered || !d.Settled || len(d.Diagnostics) != 0 {
				t.Errorf("diagnostics beside other queries = %+v, %v", d, err)
			}
		}()
	}
	wg.Wait()

	// A tsconfig.json with an error is said beside the diagnostics, which
	// it makes doubtful.
	write("packages/app/tsconfig.json", strings.Replace(tsConfig, `"strict":true`, `"strict":true,"noSuchOption":1`, 1))
	diags, err = m.Diagnostics(ctx, main)
	if err != nil || !diags.Answered || !strings.Contains(diags.Message, "packages/app/tsconfig.json has errors") || !strings.Contains(diags.Message, "noSuchOption") {
		t.Errorf("diagnostics under a broken tsconfig = %+v, %v", diags, err)
	}

	// Nothing was written into the project.
	out, err := exec.Command("git", "-C", dir, "status", "--porcelain", "--untracked-files=all", "--ignored").Output()
	if err != nil {
		t.Fatal(err)
	}
	want := " M packages/app/tsconfig.json\n?? packages/app/src/two.ts\n?? packages/lib/src/one.ts\n!! packages/app/node_modules/@t/lib\n"
	if string(out) != want {
		t.Errorf("git status = %q, want %q", out, want)
	}
	if st := m.Status()[0]; st.State != StateReady || st.Starts != 1 {
		t.Errorf("status = %+v", st)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestTypeScriptPlainJavaScript has no tsconfig.json: a file that imports
// another is found from the one imported, which tsserver alone would not.
func TestTypeScriptPlainJavaScript(t *testing.T) {
	needTypeScript(t)
	ws, _ := tsPlace(t, map[string]string{
		"package.json": `{"name":"j","type":"module"}`,
		"src/greet.js": "export function greet(name) {\n  return \"hello \" + name;\n}\n",
		"src/main.js":  "import { greet } from \"./greet.js\";\n\nconsole.log(greet(\"x\"));\n",
		"src/other.js": "import { greet } from \"./greet.js\";\nexport const o = greet(\"o\");\n",
	}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	m := tsManager(ctx, t, ws)
	refs, err := m.References(ctx, Position{File: "src/greet.js", Line: 1, Symbol: "greet"}, true)
	want := []string{"src/greet.js:1", "src/main.js:1", "src/main.js:3", "src/other.js:1", "src/other.js:2"}
	if err != nil || !refs.Answered || !slices.Equal(placeLines(refs.Locations), want) {
		t.Errorf("references = %v (%+v), %v", placeLines(refs.Locations), refs.Meta, err)
	}
	ren, err := m.Rename(ctx, Position{File: "src/greet.js", Line: 1, Symbol: "greet"}, "hi")
	if err != nil || !ren.Answered || !slices.Equal(editedLines(ren.Files), want) {
		t.Errorf("rename = %+v, %v", ren, err)
	}
	wsyms, err := m.WorkspaceSymbols(ctx, "greet")
	if err != nil || !wsyms.Answered || len(wsyms.Symbols) != 1 || wsyms.Symbols[0].File != "src/greet.js" {
		t.Errorf("workspace symbols = %+v, %v", wsyms, err)
	}
	diags, err := m.Diagnostics(ctx, "src/main.js")
	if err != nil || !diags.Answered || !diags.Settled || len(diags.Diagnostics) != 0 {
		t.Errorf("diagnostics = %+v, %v", diags, err)
	}
}

// TestTypeScriptSaysWhatItCannotSee has dependencies that are not
// installed, a TypeScript with no tsserver as 7 has none, and a package
// imported through its build output.
func TestTypeScriptSaysWhatItCannotSee(t *testing.T) {
	needTypeScript(t)
	ws, _ := tsPlace(t, map[string]string{
		".gitignore":            "node_modules/\n",
		"package.json":          `{"name":"r","private":true}`,
		"a/package.json":        `{"name":"a","dependencies":{"ms":"2.1.3"},"devDependencies":{"typescript":"7.0.0"}}`,
		"a/tsconfig.json":       tsConfig,
		"a/src/main.ts":         "import ms from \"ms\";\nexport const d = ms(\"1d\");\n",
		"lib/package.json":      `{"name":"lib","types":"dist/index.d.ts","main":"dist/index.js"}`,
		"lib/tsconfig.json":     tsConfig,
		"lib/src/index.ts":      "export const v = 1;\n",
		"user/package.json":     `{"name":"user","dependencies":{"lib":"workspace:*"}}`,
		"user/node_modules/.ok": "",
	}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	m := tsManager(ctx, t, ws)

	diags, err := m.Diagnostics(ctx, "a/src/main.ts")
	if err != nil || !diags.Answered || !diags.Settled || !strings.Contains(diags.Message, "a/package.json lists dependencies and there is no node_modules") {
		t.Errorf("diagnostics = %+v, %v", diags, err)
	}
	if !slices.ContainsFunc(diags.Diagnostics, func(d Diagnostic) bool { return d.Code == "2307" }) {
		t.Errorf("diagnostics = %+v", diags.Diagnostics)
	}

	refs, err := m.References(ctx, Position{File: "lib/src/index.ts", Line: 1, Symbol: "v"}, true)
	if err != nil || !refs.Answered || !strings.Contains(refs.Message, "other packages import lib through its built files (dist/index.d.ts)") {
		t.Errorf("references = %+v, %v", refs, err)
	}
	if strings.Contains(refs.Message, "node_modules") {
		t.Errorf("a package with no dependencies = %q", refs.Message)
	}
}

// TestTypeScriptSeven has a project whose TypeScript has no tsserver, as
// TypeScript 7 has none: another answers, and each answer says so.
func TestTypeScriptSeven(t *testing.T) {
	needTypeScript(t)
	ws, _ := tsPlace(t, map[string]string{
		".gitignore":    "node_modules/\n",
		"package.json":  `{"name":"p","devDependencies":{"typescript":"7.0.0"}}`,
		"tsconfig.json": tsConfig,
		"src/a.ts":      "export const a = 1;\n",
	}, nil)
	for name, content := range map[string]string{
		"node_modules/typescript/package.json": `{"name":"typescript","version":"7.0.0"}`,
		"node_modules/typescript/lib/tsc.js":   "",
	} {
		if err := ws.WriteFile(context.Background(), name, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	m := tsManager(ctx, t, ws)
	hov, err := m.Hover(ctx, Position{File: "src/a.ts", Line: 1, Symbol: "a"})
	if err != nil || !hov.Answered || !strings.Contains(hov.Message, "does not answer with the project's TypeScript") || !strings.Contains(hov.Message, "7.0.0") {
		t.Errorf("hover = %+v, %v", hov, err)
	}
}
