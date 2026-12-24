package lsp

import "testing"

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

func TestTSConfigHolds(t *testing.T) {
	for _, tt := range []struct {
		name   string
		config tsConfigFile
		file   string
		want   bool
	}{
		{"every file below it", tsConfigFile{rel: "a/tsconfig.x.json"}, "a/b/c.ts", true},
		{"none above it", tsConfigFile{rel: "a/tsconfig.x.json"}, "c.ts", false},
		{"a directory", tsConfigFile{given: true, include: []string{"test"}}, "test/a/b.ts", true},
		{"a pattern", tsConfigFile{given: true, include: []string{"src/**/*.test.ts"}}, "src/a.ts", false},
		{"excluded", tsConfigFile{given: true, include: []string{"src"}, exclude: []string{"src/**/*.test.ts"}}, "src/a.test.ts", false},
		{"named though excluded", tsConfigFile{given: true, files: []string{"src/a.ts"}, exclude: []string{"src"}}, "src/a.ts", true},
		{"a bracket is a name's", tsConfigFile{given: true, include: []string{"app/[id]/*"}}, "app/[id]/page.tsx", true},
		{"names none", tsConfigFile{given: true, empty: true}, "a.ts", false},
	} {
		if got := tt.config.holds(tt.file); got != tt.want {
			t.Errorf("%s: holds(%q) = %v", tt.name, tt.file, got)
		}
	}
}
