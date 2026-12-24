package checks

import "testing"

func TestGlobExpr(t *testing.T) {
	for _, tt := range []struct {
		glob    string
		yes, no []string
	}{
		{"**/*.{test,spec}.?(c|m)[jt]s?(x)", []string{"a.test.js", "x/y/a.spec.mtsx"}, []string{"a.js", "a.test.css", "atest.js"}},
		{"**/?(*.)+(spec|test).[tj]s?(x)", []string{"test.js", "a/spec.ts", "a.test.tsx"}, []string{"atest.js", "a.test.mjs"}},
		{"**/__tests__/**/*.[jt]s?(x)", []string{"__tests__/a.js", "x/__tests__/y/a.ts"}, []string{"x__tests__/a.js"}},
		{"src/**", []string{"src/a", "src/a/b"}, []string{"asrc/a"}},
		{"a/*/b?.js", []string{"a/x/b1.js"}, []string{"a/x/y/b1.js", "a/b1.js"}},
		{"[!a]*.js", []string{"b.js"}, []string{"a.js"}},
		{"a+b(1).js", []string{"a+b(1).js"}, []string{"ab1.js"}},
	} {
		res, err := globs("", []string{tt.glob})
		if err != nil {
			t.Errorf("%s: %v", tt.glob, err)
			continue
		}
		for _, s := range tt.yes {
			if !matchesAny(res, s) {
				t.Errorf("%s does not match %s", tt.glob, s)
			}
		}
		for _, s := range tt.no {
			if matchesAny(res, s) {
				t.Errorf("%s matches %s", tt.glob, s)
			}
		}
	}
	for _, bad := range []string{"!a", "!(a)", "{a", "a[", `a\b`} {
		if _, err := globExpr(bad); err == nil {
			t.Errorf("%q was read", bad)
		}
	}
}
