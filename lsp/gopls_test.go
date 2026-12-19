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

var goplsFiles = map[string]string{
	"go.mod": "module example.com/m\n\ngo 1.22\n",
	"a.go":   "package m\n\n// Greet says hello.\nfunc Greet(name string) string {\n\treturn \"hello \" + name\n}\n",
	"b.go":   "package m\n\nfunc Run() string {\n\treturn Greet(\"x\")\n}\n",
	"c.go":   "package m\n\nvar Msg = Greet(\"y\")\n",
}

// TestGopls runs the package against the real gopls over a local place.
// It is skipped when gopls is not on PATH.
func TestGopls(t *testing.T) {
	if _, err := exec.LookPath("gopls"); err != nil {
		t.Skip("gopls is not on PATH")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not on PATH")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range goplsFiles {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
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
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
		"GOTOOLCHAIN=local",
		"GOPROXY=off",
		"GOFLAGS=-mod=mod",
		"GOWORK=off",
		"GIT_CONFIG_GLOBAL=/dev/null",
	}
	ws, err := agentworkspace.NewLocal(dir, env)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	m, err := NewManager(ws, []Pair{Shipped()["go"]}, Options{
		Allow:         AllowAll,
		StartTimeout:  40 * time.Second,
		QueryTimeout:  40 * time.Second,
		SettleTimeout: 20 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	readA := func() string {
		b, err := agentworkspace.Read(ws, "a.go", 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	def, err := m.Definition(ctx, Position{File: "b.go", Line: 4, Symbol: "Greet"})
	if err != nil || !def.Answered {
		t.Fatalf("definition = %+v, %v", def, err)
	}
	if len(def.Locations) != 1 || def.Locations[0].File != "a.go" || def.Locations[0].Line != 4 || def.Locations[0].Column != 6 || !strings.Contains(def.Locations[0].Text, "func Greet") {
		t.Fatalf("definition = %+v", def.Locations)
	}

	refs, err := m.References(ctx, Position{File: "a.go", Line: 4, Symbol: "Greet"}, true)
	if err != nil || !refs.Answered {
		t.Fatalf("references = %+v, %v", refs, err)
	}
	var files []string
	for _, l := range refs.Locations {
		files = append(files, l.File)
	}
	slices.Sort(files)
	if strings.Join(files, ",") != "a.go,b.go,c.go" {
		t.Fatalf("references = %+v", refs.Locations)
	}

	hov, err := m.Hover(ctx, Position{File: "b.go", Line: 4, Symbol: "Greet"})
	if err != nil || !hov.Answered || !strings.Contains(hov.Text, "func Greet(name string) string") {
		t.Fatalf("hover = %+v, %v", hov, err)
	}

	syms, err := m.Symbols(ctx, "a.go")
	if err != nil || !syms.Answered {
		t.Fatalf("symbols = %+v, %v", syms, err)
	}
	if !slices.ContainsFunc(syms.Symbols, func(s Symbol) bool { return s.Name == "Greet" && s.Kind == "function" && s.Line == 4 }) {
		t.Fatalf("symbols = %+v", syms.Symbols)
	}
	wsyms, err := m.WorkspaceSymbols(ctx, "Greet")
	if err != nil || !wsyms.Answered {
		t.Fatalf("workspace symbols = %+v, %v", wsyms, err)
	}
	if !slices.ContainsFunc(wsyms.Symbols, func(s Symbol) bool { return strings.HasSuffix(s.Name, "Greet") && s.File == "a.go" }) {
		t.Fatalf("workspace symbols = %+v", wsyms.Symbols)
	}

	before := readA()
	ren, err := m.Rename(ctx, Position{File: "a.go", Line: 4, Symbol: "Greet"}, "Hello")
	if err != nil || !ren.Answered {
		t.Fatalf("rename = %+v, %v", ren, err)
	}
	renamed := map[string]int{}
	for _, f := range ren.Files {
		for _, e := range f.Edits {
			if e.NewText != "Hello" {
				t.Errorf("edit = %+v", e)
			}
			renamed[f.File]++
		}
	}
	if renamed["a.go"] != 2 || renamed["b.go"] != 1 || renamed["c.go"] != 1 || len(renamed) != 3 {
		t.Fatalf("rename edits = %v (%+v)", renamed, ren.Files)
	}
	if readA() != before {
		t.Fatal("rename wrote to the file")
	}

	// (gopls also renames the mention in the doc comment, so a.go has two edits.)
	// A type error written through the workspace is reported, settled.
	broken := strings.Replace(before, `return "hello " + name`, "return 1", 1)
	if err := ws.WriteFile(ctx, "a.go", []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}
	diags, err := m.Diagnostics(ctx, "a.go")
	if err != nil || !diags.Answered || !diags.Settled {
		t.Fatalf("diagnostics = %+v, %v", diags, err)
	}
	if len(diags.Diagnostics) == 0 || diags.Diagnostics[0].Severity != "error" || diags.Diagnostics[0].File != "a.go" || diags.Diagnostics[0].Line != 5 {
		t.Fatalf("diagnostics = %+v", diags.Diagnostics)
	}
	t.Logf("error reported: %+v", diags.Diagnostics[0])

	// Fixing it empties the list.
	if err := ws.WriteFile(ctx, "a.go", []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	diags, err = m.Diagnostics(ctx, "a.go")
	if err != nil || !diags.Answered || !diags.Settled || len(diags.Diagnostics) != 0 {
		t.Fatalf("diagnostics after the fix = %+v, %v", diags, err)
	}

	if st := m.Status()[0]; st.State != StateReady || st.Starts != 1 {
		t.Fatalf("status = %+v", st)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
}
