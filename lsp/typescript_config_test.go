package lsp

import (
	"slices"
	"testing"
)

func TestStripJSON(t *testing.T) {
	for _, tt := range []struct{ name, in, want string }{
		{"plain", `{"a":1}`, `{"a":1}`},
		{"line comment", "{// c\n\"a\":1}", "{\n\"a\":1}"},
		{"block comment", `{/* c, */"a":1}`, `{ "a":1}`},
		{"trailing commas", `{"a":[1,],}`, `{"a":[1 ] }`},
		{"a comment before the end", "[1, // c\n]", "[1  \n]"},
		{"in a string", `{"a//":"/*,}","b":"\",]"}`, `{"a//":"/*,}","b":"\",]"}`},
		{"not closed", `{"a":"x`, `{"a":"x`},
		{"comment not closed", `{/* x`, `{ `},
	} {
		if got := string(stripJSON([]byte(tt.in))); got != tt.want {
			t.Errorf("%s: stripJSON(%q) = %q, want %q", tt.name, tt.in, got, tt.want)
		}
	}
}

func TestTSNearest(t *testing.T) {
	names := []string{"z/tsconfig.json", "a/b/c/tsconfig.json", "a/tsconfig.json", "tsconfig.json", "a/b/tsconfig.json", "a/x/tsconfig.json"}
	for _, tt := range []struct {
		file string
		want []string
	}{
		{"a/b/f.ts", []string{"a/b/tsconfig.json", "a/b/c/tsconfig.json", "a/tsconfig.json", "a/x/tsconfig.json", "tsconfig.json", "z/tsconfig.json"}},
		{"", []string{"tsconfig.json", "a/tsconfig.json", "z/tsconfig.json", "a/b/tsconfig.json", "a/x/tsconfig.json", "a/b/c/tsconfig.json"}},
	} {
		got := slices.SortedFunc(slices.Values(names), tsNearest(tt.file))
		if !slices.Equal(got, tt.want) {
			t.Errorf("nearest %q = %v, want %v", tt.file, got, tt.want)
		}
	}
}

func TestTSListingNames(t *testing.T) {
	for _, tt := range []struct {
		rel           string
		git           bool
		foreign, skip bool
	}{
		{"src/a.ts", true, false, false},
		{"node_modules/x/a.ts", true, true, true},
		{".storybook/a.ts", true, true, true},
		{"dist/a.ts", true, false, true},
		{"build/a.ts", true, false, false},
		{"build/a.ts", false, false, true},
		{"build.ts", false, false, false},
	} {
		if tsForeign(tt.rel) != tt.foreign || tsSkipped(tt.rel, tt.git) != tt.skip {
			t.Errorf("%s (git %v): foreign %v, skipped %v", tt.rel, tt.git, tsForeign(tt.rel), tsSkipped(tt.rel, tt.git))
		}
	}
	have := map[string]bool{"a.ts": true, "a.js": true, "b.mts": true, "c.d.ts": true, "d.js": true}
	for rel, want := range map[string]bool{"a.js": true, "a.d.ts": true, "a.ts": false, "b.mjs": true, "c.d.ts": false, "d.js": false} {
		if tsCompiled(rel, have) != want {
			t.Errorf("compiled %s = %v", rel, !want)
		}
	}
}

func TestTSBuiltEntry(t *testing.T) {
	for entry, want := range map[string]bool{
		`"dist/index.js"`: true, `"./build/i.js"`: true, `"index.d.ts"`: true, `{"types":"./out/i.d.mts"}`: true,
		`"src/index.ts"`: false, `"./index.js"`: false, `"src/distance.ts"`: false,
	} {
		if tsBuilt.MatchString(entry) != want {
			t.Errorf("built %s = %v", entry, !want)
		}
	}
}
