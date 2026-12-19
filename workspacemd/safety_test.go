package workspacemd

import (
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"
)

func TestErrorsNeverHoldFileText(t *testing.T) {
	for _, h := range []string{"a\nb", "a\x1b[31mb", strings.Repeat("x", 2048)} {
		q := strconv.Quote(h)
		for name, src := range map[string]string{
			"unknown top key":   "---\n" + q + ": 1\n---\n",
			"unknown check key": "---\nchecks:\n  " + q + ":\n    " + q + ": 1\n---\n",
			"check name":        "---\nchecks:\n  " + q + ": 5\n---\n",
			"language server":   "---\nlanguage_servers:\n  " + q + ":\n    " + q + ": 1\n---\n",
			"services":          "---\nservices:\n  " + q + ": 1\n---\n",
			"env":               "---\nchecks:\n  ok:\n    run: [x]\n    env: {" + q + ": [1]}\n---\n",
		} {
			_, _, err := Read("a"+h+"/workspace.md", []byte(src))
			if err == nil {
				t.Errorf("%s: no error", name)
				continue
			}
			for _, s := range strings.Split(err.Error(), "\n") { // errors.Join separates with newlines
				if len(s) >= 300 {
					t.Errorf("%s: %d bytes", name, len(s))
				}
				for _, r := range s {
					if unicode.IsControl(r) {
						t.Errorf("%s: control character %q in %q", name, r, s)
						break
					}
				}
			}
		}
	}
}

func TestByteOrderMarkBeforeTheFrontMatter(t *testing.T) {
	f, _, err := Read("workspace.md", []byte("\ufeff---\nchecks:\n  a:\n    run: [x]\n---\nbody\n"))
	if err != nil || len(f.Checks) != 1 || f.Body != "body" {
		t.Fatalf("f = %+v, err = %v", f, err)
	}
}

func TestOpeningLineWithTrailingSpace(t *testing.T) {
	for _, open := range []string{"--- ", "---\t", "---  \t"} {
		_, _, err := Read("workspace.md", []byte(open+"\nchecks: {}\n---\nbody\n"))
		if err == nil || !strings.Contains(err.Error(), "front matter opening line has trailing space") {
			t.Errorf("%q: err = %v", open, err)
		}
	}
	// Text that merely starts with dashes is a body.
	f, _, err := Read("workspace.md", []byte("----\nbody\n"))
	if err != nil || f.Body != "----\nbody" {
		t.Errorf("f = %+v, err = %v", f, err)
	}
}

func TestEnvValueKinds(t *testing.T) {
	src := func(v string) []byte { return fm("checks:\n  a:\n    run: [x]\n    env: {A: " + v + "}") }
	for _, v := range []string{"2001-12-14", "2001-12-14T21:59:43Z", "!!binary aGVsbG8=", "!!timestamp 2001-12-14", "!!set {a}", "~"} {
		if _, _, err := Read("workspace.md", src(v)); err == nil {
			t.Errorf("env value %q is read", v)
		}
	}
	// Pinned: an integer, a float and a boolean are read as their text.
	for v, want := range map[string]string{"5": "5", "true": "true", "1.5": "1.5", `"x"`: "x"} {
		f, _, err := Read("workspace.md", src(v))
		if err != nil || f.Checks[0].Env["A"] != want {
			t.Errorf("env value %q: %+v, %v", v, f.Checks, err)
		}
	}
}

func TestTimestampAndBinaryAreNotStrings(t *testing.T) {
	for _, v := range []string{"2001-12-14", "!!binary aGVsbG8="} {
		_, _, err := Read("workspace.md", fm("checks:\n  a:\n    run: [x]\n    description: "+v))
		if err == nil {
			t.Errorf("description %q is read", v)
		}
	}
}

func TestVeryDeepFrontMatterIsRefusedQuickly(t *testing.T) {
	deep := strings.Repeat("[", 10000) + strings.Repeat("]", 10000)
	start := time.Now()
	_, _, err := Read("workspace.md", fm("checks: "+deep))
	if err == nil {
		t.Fatal("deep front matter is read")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %v", d)
	}
}
