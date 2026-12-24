package checks

import (
	"strings"
	"testing"
)

// Where the scanner cannot follow, it says so.
func TestScanLoses(t *testing.T) {
	for _, src := range []string{
		"'open", "\"open\n\"", "`open", "`${`", "/* open", "a = /open", "(", ")", "([)]", "{ { }", "'\\x4'", "'\\1'", "a\\u0041 = 1",
		"\xff", strings.Repeat("(", maxJSDepth+1) + strings.Repeat(")", maxJSDepth+1),
		strings.Repeat("`${", maxJSNested+2) + strings.Repeat("}`", maxJSNested+2),
		strings.Repeat("x = <a>\n", maxJSRetries+2),
	} {
		if _, err := scanJS([]byte(src), true); err == nil {
			t.Errorf("%.40q was read", src)
		}
	}
	// With no JSX "<" is a sign, as in a .ts file.
	if _, err := scanJS([]byte("const x = <any>y; const z = <T>(a: T) => a"), false); err != nil {
		t.Error(err)
	}
}
