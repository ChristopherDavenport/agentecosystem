package project

import (
	"context"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func validated(f File) (string, error) {
	_, err := f.Validate(Options{})
	if err == nil {
		return "", nil
	}
	return err.Error(), err
}

func TestNestedRemoveMustStayUnderItsDirectory(t *testing.T) {
	c := okCheck("lint")
	c.Remove = []string{"**/*_test.go"}
	msg, err := validated(File{Path: "web/workspace.md", Checks: []Check{c}})
	if err == nil {
		t.Fatal("a wide remove in a nested file is allowed")
	}
	for _, w := range []string{"web/workspace.md", "checks.lint.remove"} {
		if !strings.Contains(msg, w) {
			t.Errorf("error lacks %q: %s", w, msg)
		}
	}
	if strings.Contains(msg, "_test.go") {
		t.Errorf("error quotes the value: %s", msg)
	}
	// A wide restore, an anchored remove and the root file stay allowed.
	r := okCheck("lint")
	r.Restore = []string{"**/*_test.go"}
	r.Remove = []string{"go.work", "gen/**"}
	if msg, err := validated(File{Path: "web/workspace.md", Checks: []Check{r}}); err != nil {
		t.Errorf("nested: %s", msg)
	}
	if msg, err := validated(File{Path: "workspace.md", Checks: []Check{c}}); err != nil {
		t.Errorf("root: %s", msg)
	}
}

func TestDefinitiveIsNotReadFromThePlan(t *testing.T) {
	c := okCheck("lint")
	if c.Definitive() {
		t.Error("a check with no restore is definitive")
	}
	if p := c.Plan(""); !slices.Equal(p.Restore, []string{"**/workspace.md"}) {
		t.Errorf("restore = %v", p.Restore)
	}
}

func TestDescription(t *testing.T) {
	for name, d := range map[string]string{
		"newline": "a\nb", "esc": "a\x1bb", "bidi": "a\u202eb", "zero width": "a\u200bb", "line sep": "a\u2028b",
		"long": strings.Repeat("x", 201),
	} {
		c := okCheck("lint")
		c.Description = d
		msg, err := validated(File{Path: "workspace.md", Checks: []Check{c}})
		if err == nil {
			t.Errorf("%s: allowed", name)
			continue
		}
		if !strings.Contains(msg, "workspace.md: checks.lint.description") {
			t.Errorf("%s: %s", name, msg)
		}
	}
	c := okCheck("lint")
	c.Description = strings.Repeat("é", 100) // 200 bytes
	if msg, err := validated(File{Path: "workspace.md", Checks: []Check{c}}); err != nil {
		t.Errorf("fine description: %s", msg)
	}
}

func TestReservedEnv(t *testing.T) {
	for _, k := range []string{"GOFLAGS", "GOTOOLCHAIN", "GOPROXY", "GONOPROXY", "GOENV", "GOSUMDB", "GONOSUMDB",
		"GONOSUMCHECK", "GOPRIVATE", "GOINSECURE", "GOWORK", "CARGO_HOME", "RUSTUP_TOOLCHAIN", "NPM_CONFIG_REGISTRY",
		"PIP_INDEX_URL", "UV_INDEX_URL", "NPM_CONFIG_CACHE", "npm_config_cache", "npm_config_registry"} {
		c := okCheck("lint")
		c.Env = map[string]string{k: "x"}
		msg, err := validated(File{Path: "workspace.md", Checks: []Check{c}})
		if err == nil {
			t.Errorf("%s allowed", k)
			continue
		}
		if !strings.Contains(msg, "checks.lint.env."+k) || strings.Contains(msg, "x\n") {
			t.Errorf("%s: %s", k, msg)
		}
	}
	c := okCheck("lint")
	c.Env = map[string]string{"CI": "1", "GOMAXPROCS": "2"}
	if msg, err := validated(File{Path: "workspace.md", Checks: []Check{c}}); err != nil {
		t.Errorf("fine env: %s", msg)
	}
}

func TestFindBounds(t *testing.T) {
	ctx := context.Background()
	big := strings.Repeat("x", 300<<10)
	fsys := fstest.MapFS{
		"workspace.md":   {Data: []byte("x")},
		"a/workspace.md": {Data: []byte(big)},
		"b/workspace.md": {Data: []byte("x"), Mode: fs.ModeSymlink},
		"c/workspace.md": {Data: []byte("x")},
		"d/workspace.md": {Data: []byte("x")},
	}
	paths, rep, err := Find(ctx, fsys, FindOptions{MaxFiles: 2})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"workspace.md", "c/workspace.md"}; !slices.Equal(paths, want) {
		t.Fatalf("paths = %v", paths)
	}
	reasons := map[string]string{}
	for _, s := range rep.Skipped {
		reasons[s.Path] = s.Reason
	}
	if reasons["a/workspace.md"] != "larger than the size bound" || reasons["d/workspace.md"] != "more files than the bound" {
		t.Fatalf("skipped %+v", rep.Skipped)
	}
	if _, ok := reasons["b/workspace.md"]; ok {
		t.Fatal("a symbolic link is reported as a file")
	}
	for _, p := range paths {
		if p == "b/workspace.md" {
			t.Fatal("a symbolic link is returned")
		}
	}
}
