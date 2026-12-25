package lsp

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChristopherDavenport/agentworkspace"
)

// Two members, one using the other through a path dependency, with nothing
// to download.
//
// No call the test asks about is inside a macro, and its type error is
// between built-in types: offline, without the crates the standard library
// depends on, rust-analyzer resolves too little of it for either.
var rustFiles = map[string]string{
	".gitignore":         "/target\n",
	"Cargo.toml":         "[workspace]\nmembers = [\"greeter\", \"app\"]\nresolver = \"2\"\n",
	"greeter/Cargo.toml": "[package]\nname = \"greeter\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
	"scripts/stray.rs":   "fn main() {}\n", // in no crate
	"greeter/src/one.rs": "pub fn one() -> u32 {\n    1\n}\n",
	"greeter/src/two.rs": "pub fn two() -> u32 {\n    2\n}\n",
	"greeter/src/lib.rs": "/// Says hello.\npub fn greet(name: &str) -> String {\n    format!(\"hello {name}\")\n}\n\npub fn twice() -> String {\n    greet(\"a\") + &greet(\"b\")\n}\n\npub fn answer() -> u32 {\n    42\n}\n\nmod one;\nmod two;\n",
	"app/Cargo.toml":     "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\ngreeter = { path = \"../greeter\" }\n",
	"app/src/main.rs":    "use greeter::greet;\n\nfn main() {\n    let s = greet(\"x\");\n    println!(\"{s}\");\n}\n",
}

// needRust skips the test when cargo or rust-analyzer does not run: a
// rustup proxy for a component that is not installed is on PATH and fails.
func needRust(t *testing.T) {
	t.Helper()
	for _, bin := range []string{"cargo", "rust-analyzer"} {
		if err := exec.Command(bin, "--version").Run(); err != nil {
			t.Skipf("%s --version does not run: %v", bin, err)
		}
	}
}

// rustPlace is a git repository holding files, committed, as a place where
// cargo does not use the network. extra is added to its environment.
func rustPlace(t *testing.T, files map[string]string, extra ...string) *agentworkspace.Local {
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
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
		"CARGO_NET_OFFLINE=true",
		"GIT_CONFIG_GLOBAL=/dev/null",
	}
	for _, name := range []string{"CARGO_HOME", "RUSTUP_HOME"} {
		if v, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+v)
		}
	}
	env = append(env, extra...) // a later setting replaces an earlier one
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
	ws, err := agentworkspace.NewLocal(dir, env)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.Close() })
	return ws
}

// rustManager runs the shipped rust pair over ws.
func rustManager(t *testing.T, ws *agentworkspace.Local) *Manager {
	t.Helper()
	m, err := NewManager(ws, []Pair{Shipped()["rust"]}, Options{
		Allow:         AllowAll,
		StartTimeout:  60 * time.Second,
		QueryTimeout:  90 * time.Second,
		SettleTimeout: 30 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	return m
}

// TestRustAnalyzer runs the package against the real rust-analyzer over a
// local place. It is skipped when cargo or rust-analyzer does not run.
func TestRustAnalyzer(t *testing.T) {
	needRust(t)
	ws := rustPlace(t, rustFiles)
	m := rustManager(t, ws)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	read := func(name string) string {
		b, err := agentworkspace.Read(ws, name, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	const lib, main = "greeter/src/lib.rs", "app/src/main.rs"

	// The very first query, straight after the start, from one member into
	// the other.
	began := time.Now()
	def, err := m.Definition(ctx, Position{File: main, Line: 4, Symbol: "greet"})
	t.Logf("the first query took %s", time.Since(began))
	if err != nil || !def.Answered {
		t.Fatalf("definition = %+v, %v", def, err)
	}
	if len(def.Locations) != 1 || def.Locations[0].File != lib || def.Locations[0].Line != 2 || def.Locations[0].Column != 8 || !strings.Contains(def.Locations[0].Text, "pub fn greet") {
		t.Errorf("definition = %+v", def.Locations)
	}

	refs, err := m.References(ctx, Position{File: lib, Line: 2, Symbol: "greet"}, true)
	if err != nil || !refs.Answered {
		t.Fatalf("references = %+v, %v", refs, err)
	}
	var files []string
	for _, l := range refs.Locations {
		files = append(files, l.File)
	}
	slices.Sort(files)
	// The declaration and two uses in lib, the import and the use in main.
	if want := []string{main, main, lib, lib, lib}; !slices.Equal(files, want) {
		t.Errorf("references = %+v", refs.Locations)
	}

	hov, err := m.Hover(ctx, Position{File: main, Line: 4, Symbol: "greet"})
	if err != nil || !hov.Answered || !strings.Contains(hov.Text, "pub fn greet(name: &str) -> String") {
		t.Errorf("hover = %+v, %v", hov, err)
	}

	syms, err := m.Symbols(ctx, lib)
	if err != nil || !syms.Answered || !slices.ContainsFunc(syms.Symbols, func(s Symbol) bool { return s.Name == "greet" && s.Kind == "function" && s.Line == 2 }) {
		t.Errorf("symbols = %+v, %v", syms, err)
	}
	wsyms, err := m.WorkspaceSymbols(ctx, "greet")
	if err != nil || !wsyms.Answered || !slices.ContainsFunc(wsyms.Symbols, func(s Symbol) bool { return s.Name == "greet" && s.File == lib }) {
		t.Errorf("workspace symbols = %+v, %v", wsyms, err)
	}

	before := read(lib)
	ren, err := m.Rename(ctx, Position{File: lib, Line: 2, Symbol: "greet"}, "hello")
	if err != nil || !ren.Answered {
		t.Errorf("rename = %+v, %v", ren, err)
	}
	renamed := map[string]int{}
	for _, f := range ren.Files {
		for _, e := range f.Edits {
			if e.NewText != "hello" {
				t.Errorf("edit = %+v", e)
			}
			renamed[f.File]++
		}
	}
	if renamed[lib] != 3 || renamed[main] != 2 || len(renamed) != 2 {
		t.Errorf("rename edits = %v (%+v)", renamed, ren.Files)
	}
	if read(lib) != before {
		t.Fatal("rename wrote to the file")
	}

	// A module's name is its file's, so renaming it moves one.
	moved, err := m.Rename(ctx, Position{File: lib, Line: 14, Symbol: "one"}, "first")
	if err != nil || moved.Answered || len(moved.Files) != 0 || !strings.Contains(moved.Message, "needs a file moved, which is not done here") {
		t.Errorf("rename of a module = %+v, %v", moved, err)
	}

	// A type error written through the workspace is reported, settled.
	broken := strings.Replace(before, "    42\n", "    true\n", 1)
	if err := ws.WriteFile(ctx, lib, []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}
	diags, err := m.Diagnostics(ctx, lib)
	if err != nil || !diags.Answered || !diags.Settled {
		t.Errorf("diagnostics = %+v, %v", diags, err)
	}
	if len(diags.Diagnostics) == 0 || diags.Diagnostics[0].Severity != "error" || diags.Diagnostics[0].File != lib || diags.Diagnostics[0].Line != 11 {
		t.Errorf("diagnostics = %+v", diags.Diagnostics)
	} else {
		t.Logf("error reported: %+v", diags.Diagnostics)
	}

	// Fixing it empties the list.
	if err := ws.WriteFile(ctx, lib, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	diags, err = m.Diagnostics(ctx, lib)
	if err != nil || !diags.Answered || !diags.Settled || len(diags.Diagnostics) != 0 {
		t.Errorf("diagnostics after the fix = %+v, %v", diags, err)
	}

	// So does an edit that leaves the diagnostics as they were, for which
	// rust-analyzer publishes nothing.
	if err := ws.WriteFile(ctx, lib, []byte(before+"// more\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	diags, err = m.Diagnostics(ctx, lib)
	if err != nil || !diags.Answered || !diags.Settled || len(diags.Diagnostics) != 0 {
		t.Errorf("diagnostics after an edit with no problem = %+v, %v", diags, err)
	}

	// A new member and a dependency on it make the server load again; a
	// query straight after waits for that.
	for name, content := range map[string]string{
		"third/Cargo.toml": "[package]\nname = \"third\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
		"third/src/lib.rs": "pub fn three() -> u8 {\n    3\n}\n",
		"Cargo.toml":       "[workspace]\nmembers = [\"greeter\", \"app\", \"third\"]\nresolver = \"2\"\n",
		"app/Cargo.toml":   rustFiles["app/Cargo.toml"] + "third = { path = \"../third\" }\n",
		main:               "fn main() {\n    third::three();\n}\n",
	} {
		if err := ws.WriteFile(ctx, name, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	def, err = m.Definition(ctx, Position{File: main, Line: 2, Symbol: "three"})
	if err != nil || !def.Answered || len(def.Locations) != 1 || def.Locations[0].File != "third/src/lib.rs" {
		t.Errorf("definition after a reload = %+v, %v", def, err)
	}

	// Errors in two files no query has named are found with no file named.
	const one, two = "greeter/src/one.rs", "greeter/src/two.rs"
	write := func(name, content string) {
		if err := ws.WriteFile(ctx, name, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{one, two} {
		write(name, "pub fn broken() -> u32 {\n    true\n}\n")
	}
	diags, err = m.Diagnostics(ctx, "")
	var reported []string
	for _, d := range diags.Diagnostics {
		if d.Severity == "error" && d.Line == 2 {
			reported = append(reported, d.File)
		}
	}
	if err != nil || !diags.Answered || !diags.Settled || !slices.Equal(reported, []string{one, two}) || diags.Total != 2 {
		t.Errorf("diagnostics with no file = %+v, %v", diags, err)
	}
	// Fixed, and still changed since the commit, so still looked at.
	for _, name := range []string{one, two} {
		write(name, "pub fn mended() -> u32 {\n    3\n}\n")
	}
	diags, err = m.Diagnostics(ctx, "")
	if err != nil || !diags.Answered || !diags.Settled || len(diags.Diagnostics) != 0 {
		t.Errorf("diagnostics with no file after the fix = %+v, %v", diags, err)
	}
	// A changed file in no crate, about which rust-analyzer may say
	// anything or fail, does not cost the answer about the others.
	write("scripts/stray.rs", "fn main() {\n    let _x = 1;\n}\n")
	write(one, "pub fn broken() -> u32 {\n    false\n}\n")
	diags, err = m.Diagnostics(ctx, "")
	if err != nil || !diags.Answered || !slices.ContainsFunc(diags.Diagnostics, func(d Diagnostic) bool { return d.File == one && d.Severity == "error" }) {
		t.Errorf("diagnostics beside a file in no crate = %+v, %v", diags, err)
	}
	t.Logf("beside a file in no crate: settled=%v unsettled=%v of %d diagnostics", diags.Settled, diags.Unsettled, diags.Total)

	if st := m.Status()[0]; st.State != StateReady || st.Starts != 1 {
		t.Errorf("status = %+v", st)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestRustAnalyzerWithoutStdCrates has no crate the standard library
// depends on, offline: rust-analyzer says so with a warning alone and
// reports no error for a wrong String, so the empty, settled list must say
// what it does not prove. See Shipped for the command that fetches them.
func TestRustAnalyzerWithoutStdCrates(t *testing.T) {
	needRust(t)
	sysroot, err := exec.Command("rustc", "--print", "sysroot").Output()
	if err != nil {
		t.Skipf("rustc --print sysroot does not run: %v", err)
	}
	if _, err := os.Stat(filepath.Join(strings.TrimSpace(string(sysroot)), "lib/rustlib/src/rust/library/Cargo.toml")); err != nil {
		t.Skipf("the standard library's sources are not installed: %v", err)
	}
	const main = "src/main.rs"
	ws := rustPlace(t, map[string]string{
		".gitignore": "/target\n",
		"Cargo.toml": "[package]\nname = \"p\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
		main:         "fn greet(name: &str) -> String {\n    format!(\"hello {name}\")\n}\n\nfn main() {\n    println!(\"{}\", greet(\"x\"));\n}\n",
	}, "CARGO_HOME="+t.TempDir())
	m := rustManager(t, ws)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	const warned = "loaded the project with a warning, so problems may be missed"

	// Inside println!, the answer is empty and says why it may be.
	def, err := m.Definition(ctx, Position{File: main, Line: 6, Symbol: "greet"})
	if err != nil || !def.Answered || len(def.Locations) == 0 != strings.Contains(def.Message, warned) {
		t.Fatalf("definition = %+v, %v", def, err)
	}
	t.Logf("definition inside println!: %d locations", len(def.Locations))

	broken := "fn greet(name: &str) -> String {\n    1\n}\n\nfn main() {\n    println!(\"{}\", greet(\"x\"));\n}\n"
	if err := ws.WriteFile(ctx, main, []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}
	diags, err := m.Diagnostics(ctx, main)
	if err != nil || !diags.Answered || !diags.Settled || !strings.Contains(diags.Message, warned) {
		t.Fatalf("diagnostics = %+v, %v", diags, err)
	}
	t.Logf("%d diagnostics, %s", len(diags.Diagnostics), diags.Message)
}
