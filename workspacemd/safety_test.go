package workspacemd

import (
	"strconv"
	"strings"
	"testing"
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
