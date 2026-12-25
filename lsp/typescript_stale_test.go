package lsp

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// errorsOf is a file's diagnostics as "line:code", hints too.
func errorsOf(ctx context.Context, t *testing.T, m *Manager, file string) []string {
	t.Helper()
	res, err := m.Diagnostics(ctx, file)
	if err != nil || !res.Answered || !res.Settled {
		t.Fatalf("diagnostics of %s = %+v, %v", file, res, err)
	}
	var out []string
	for _, d := range res.Diagnostics {
		out = append(out, strconv.Itoa(d.Line)+":"+d.Code)
	}
	slices.Sort(out)
	return out
}

// editsAt lists a rename's edits as "file:line:column".
func editsAt(files []FileEdits) []string {
	var out []string
	for _, f := range files {
		for _, e := range f.Edits {
			out = append(out, f.File+":"+strconv.Itoa(e.Line)+":"+strconv.Itoa(e.Column))
		}
	}
	slices.Sort(out)
	return out
}

// Vite's layout: a search of the whole project leaves what is said of each
// file as it was, and reaches the referenced configs' files without cutting
// anything for a script that is in no project.
func TestTypeScriptSearchSpoilsNoLaterAnswer(t *testing.T) {
	needTypeScript(t)
	const options = `"strict":true,"module":"esnext","moduleResolution":"bundler","noEmit":true,"noUnusedLocals":true`
	ws, _ := tsPlace(t, map[string]string{
		"tsconfig.json":      `{"files":[],"references":[{"path":"./tsconfig.app.json"},{"path":"./tsconfig.node.json"}]}`,
		"tsconfig.app.json":  `{"compilerOptions":{` + options + `,"paths":{"@/*":["./src/*"]}},"include":["src"]}`,
		"tsconfig.node.json": `{"compilerOptions":{` + options + `},"include":["vite.config.ts"]}`,
		"src/lib.ts":         "export function greet(): number {\n  return 1;\n}\n",
		"src/a.ts":           "import { greet } from \"@/lib\";\nfunction unused(p) { return p; }\nexport const a: number = greet();\n",
		"vite.config.ts":     "import { greet } from \"./src/lib\";\nexport default { n: greet() };\n",
		"scripts/s.mts":      "import { greet } from \"../src/lib.ts\";\ngreet();\n",
	}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	m := tsManager(ctx, t, ws)
	before := errorsOf(ctx, t, m, "src/a.ts")
	if !slices.Equal(before, []string{"2:6133", "2:7006"}) {
		t.Fatalf("diagnostics = %v", before)
	}
	same := func(step string) {
		t.Helper()
		if got := errorsOf(ctx, t, m, "src/a.ts"); !slices.Equal(got, before) {
			t.Errorf("diagnostics after %s = %v, want %v", step, got, before)
		}
	}
	all := []string{"scripts/s.mts:1", "scripts/s.mts:2", "src/a.ts:1", "src/a.ts:3", "src/lib.ts:1", "vite.config.ts:1", "vite.config.ts:2"}
	at := Position{File: "src/lib.ts", Line: 1, Symbol: "greet"}
	refs, err := m.References(ctx, at, true)
	// The script is searched; only an alias could hide a use in it.
	if err != nil || !slices.Equal(placeLines(refs.Locations), all) || refs.Truncated {
		t.Errorf("references = %v (%+v), %v", placeLines(refs.Locations), refs.Meta, err)
	}
	same("references")
	if ren, err := m.Rename(ctx, at, "hello"); err != nil || !slices.Equal(editedLines(ren.Files), all) || ren.Truncated {
		t.Errorf("rename = %v (%+v), %v", editedLines(ren.Files), ren.Meta, err)
	}
	same("rename")
	if syms, err := m.WorkspaceSymbols(ctx, "greet"); err != nil || len(syms.Symbols) != 1 || syms.Truncated {
		t.Errorf("symbols = %+v, %v", syms, err)
	}
	same("workspace symbols")
}

// A source git does not list, once named, is compared with the place before
// the next answer all the same: one git ignores, one of a repository within
// the place and one of a submodule.
func TestTypeScriptSeesWhatGitDoesNotList(t *testing.T) {
	needTypeScript(t)
	const use = "import { greet } from \"../lib/lib\";\nexport const n: number = greet();\n"
	ws, dir := tsPlace(t, map[string]string{
		".gitignore": "ignored/\n",
		"lib/lib.ts": tsLib, "lib/tsconfig.json": "{}",
		"src/a.ts":          "import { n } from \"./local\";\nexport const a: number = n;\n",
		"src/tsconfig.json": "{}",
	}, nil)
	write := func(name, content string) {
		if err := ws.WriteFile(context.Background(), name, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	// An ignored source in a project, a repository of its own, a commit of
	// one recorded as a submodule's is, and an ignored directory.
	if err := os.WriteFile(filepath.Join(dir, ".git", "info", "exclude"), []byte("src/local.ts\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	write("src/local.ts", "import { greet } from \"../lib/lib\";\nexport const n: number = greet();\n")
	for _, repo := range []string{"inner", "sub"} {
		write(repo+"/x.ts", use)
		write(repo+"/tsconfig.json", "{}")
		git("-C", repo, "init", "-q")
		git("-C", repo, "add", "-A")
		git("-C", repo, "commit", "-q", "-m", "one")
	}
	git("add", "sub")
	git("commit", "-q", "-m", "link")
	write("ignored/x.ts", use)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	m := tsManager(ctx, t, ws)
	at := Position{File: "lib/lib.ts", Line: 1, Symbol: "greet"}
	rename := func(step string, down int) {
		t.Helper()
		ren, err := m.Rename(ctx, at, "hello")
		var want []string
		for _, f := range []string{"inner/x.ts", "src/local.ts", "sub/x.ts"} {
			want = append(want, f+":"+strconv.Itoa(1+down)+":10", f+":"+strconv.Itoa(2+down)+":26")
		}
		want = append(want, "lib/lib.ts:1:17")
		slices.Sort(want)
		if err != nil || !ren.Answered || !slices.Equal(editsAt(ren.Files), want) {
			t.Errorf("%s: rename = %v (%+v), %v", step, editsAt(ren.Files), ren.Meta, err)
		}
		if !ren.Truncated || !strings.Contains(ren.Message, "files git ignores are not searched, as in ignored/") {
			t.Errorf("%s: meta = %+v", step, ren.Meta)
		}
	}
	rename("first", 0)
	for _, name := range []string{"inner/x.ts", "sub/x.ts", "src/local.ts"} {
		errorsOf(ctx, t, m, name) // named, and so open
	}
	for _, name := range []string{"inner/x.ts", "sub/x.ts", "src/local.ts"} {
		write(name, "\n\n\n"+use)
	}
	rename("shifted, at once", 3)
	write("src/local.ts", "export const n: string = \"\";\n")
	if got := errorsOf(ctx, t, m, "src/a.ts"); !slices.Equal(got, []string{"2:2322"}) {
		t.Errorf("diagnostics of an importer = %v", got)
	}
}

// typescript-language-server gives the edit of `export { a as b } from`
// twice where the name is exported as the default too; a new name that is none is refused before the server is asked.
func TestTypeScriptRenameGivesEachEditOnceAndRefusesNoName(t *testing.T) {
	needTypeScript(t)
	ws, _ := tsPlace(t, map[string]string{
		"tsconfig.json": "{}",
		"lib.ts":        "export function greet(): number {\n  return 1;\n}\nexport interface Opts { greet: number }\nexport default greet;\n",
		"short.ts":      "import { greet } from \"./lib\";\nexport const o = { greet };\nexport { greet };\nexport { greet as hi } from \"./lib\";\n",
	}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	m := tsManager(ctx, t, ws)
	at := Position{File: "lib.ts", Line: 1, Symbol: "greet"}
	ren, err := m.Rename(ctx, at, "hello")
	if err != nil || !ren.Answered || !slices.Equal(editsAt(ren.Files), []string{"lib.ts:1:17", "lib.ts:5:16", "short.ts:1:10", "short.ts:2:20", "short.ts:3:10", "short.ts:4:10"}) {
		t.Errorf("rename = %v (%+v), %v", editsAt(ren.Files), ren.Meta, err)
	}
	for _, name := range []string{"class", "a b", "1x", ""} {
		ren, err := m.Rename(ctx, at, name)
		if err != nil || ren.Answered || len(ren.Files) != 0 || !strings.Contains(ren.Message, "is not a name TypeScript can give") {
			t.Errorf("rename to %q = %+v, %v", name, ren, err)
		}
	}
}
