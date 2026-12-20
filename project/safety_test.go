package project

import (
	"strings"
	"testing"
	"unicode"
)

// hostile is text a project file could put in a key or a path.
var hostile = []string{"a\nb", "a\x1b[31mb", strings.Repeat("x", 2048)}

func plain(t *testing.T, what, s string) {
	t.Helper()
	if len(s) >= 300 {
		t.Errorf("%s: %d bytes", what, len(s))
	}
	if strings.ContainsRune(s, '\n') {
		t.Errorf("%s: holds a newline", what)
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			t.Errorf("%s: holds a control character %q", what, r)
		}
	}
}

func TestMessagesNeverHoldFileText(t *testing.T) {
	for _, h := range hostile {
		f := File{Path: h + "/workspace.md", Checks: []Check{
			{Name: h, Run: [][]string{{"x"}}},
			{Name: "ok", Run: [][]string{{"x"}}, Env: map[string]string{"PATH": "x"}},
		}, ServicesFile: "a"}
		notes, err := f.Validate(Options{})
		if err == nil {
			t.Fatal("no error")
		}
		for _, line := range strings.Split(err.Error(), "\n") { // errors.Join separates with newlines
			plain(t, "validate", line)
		}
		for _, n := range notes {
			plain(t, "note", n)
		}
		g := File{Path: h + "/workspace.md", Checks: []Check{{Name: "ok", Run: [][]string{{"x"}}, TimeoutSeconds: 1 << 20}}}
		notes, _ = g.Validate(Options{})
		for _, n := range notes {
			plain(t, "timeout note", n)
		}
		// Merge, with names not validated.
		_, notes = Merge([]File{
			{Path: h + "/workspace.md", Checks: []Check{{Name: h}, {Name: "go-test"}, {Name: "mine"}}},
		}, []string{"go-test-" + "x"}, []string{"mine"})
		_, n2 := Merge([]File{{Path: h + "/workspace.md", Checks: []Check{{Name: h}}}, {Path: "workspace.md", Checks: []Check{{Name: h}}}}, []string{}, []string{h})
		for _, n := range append(notes, n2...) {
			plain(t, "merge note", n)
		}
	}
}
