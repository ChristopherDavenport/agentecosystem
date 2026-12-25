package lsp

import (
	"slices"
	"strings"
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

func TestTSProjectFiles(t *testing.T) {
	for name, want := range map[string]bool{
		"package.json": true, "a/pnpm-lock.yaml": true, "yarn.lock": true, "tsconfig.app.json": true,
		"a/jsconfig.json": true, "data.json": false, "a.ts": false, "my-tsconfig.json": false,
	} {
		if tsProjectFile(name) != want {
			t.Errorf("project file %s = %v", name, !want)
		}
	}
}

func TestReadConfig(t *testing.T) {
	ws := newEnv(t, map[string]string{
		"plain.json":                `{}`,
		"aliased.json":              `{"compilerOptions":{"paths":{"@/*":["./*"]}},}`,
		"from-base.json":            `{"extends":["./plain","./aliased.json"]}`,
		"from-package.json":         `{"extends":"@c/base"}`,
		"node_modules/@c/base.json": `{"compilerOptions":{"baseUrl":"."}}`,
		"refs.json":                 `{"references":[{"path":"./dir"},{"path":"./plain.json"}]}`,
		"dir/tsconfig.json":         `{}`,
		"inherits-refs.json":        `{"extends":"./refs.json"}`,
		"self.json":                 `{"extends":"./self.json"}`,
		"a.json":                    `{"extends":"./b.json"}`,
		"b.json":                    `{"extends":"./a.json"}`,
		"gone.json":                 `{"extends":"./nothing.json"}`,
		"uninstalled.json":          `{"extends":"@no/such"}`,
		"noref.json":                `{"references":[{"path":"../x"}]}`,
		"bad.json":                  `{ nope`,
	}, false)
	m := newManager(t, ws, Options{}, goPair)
	for file, want := range map[string]struct {
		aliases bool
		refs    []string
		problem string
	}{
		"plain.json":         {},
		"aliased.json":       {aliases: true},
		"from-base.json":     {aliases: true},
		"from-package.json":  {aliases: true},
		"refs.json":          {refs: []string{"dir/tsconfig.json", "plain.json"}},
		"inherits-refs.json": {},
		"self.json":          {problem: "extends itself"},
		"a.json":             {problem: "extends itself"},
		"gone.json":          {problem: "extends ./nothing.json, which is not there"},
		"uninstalled.json":   {},
		"noref.json":         {problem: "references ../x, which is not there"},
		"bad.json":           {problem: "bad.json cannot be read"},
	} {
		c := m.servers[0].readConfig(file)
		if c.aliased() != want.aliases || !slices.Equal(c.refs, want.refs) || (c.problem == "") != (want.problem == "") || !strings.HasPrefix(c.problem, want.problem) {
			t.Errorf("%s: %+v", file, c)
		}
	}
}

// An edit that does not replace what tsserver said it renames, as one
// computed from older text does not, refuses the rename.
func TestTSFits(t *testing.T) {
	lines := []string{"const greet = 1;", "", "this.#greet", "h[\"greet\"]"}
	m := newManager(t, newEnv(t, nil, false), Options{}, goPair)
	q := &asked{s: m.servers[0]}
	name := tsRenaming{old: "greet"}
	for _, tt := range []struct {
		name string
		edit rawTextEdit
		as   tsRenaming
		said string
	}{
		{"the name", textEdit(0, 6, 11, "x"), name, ""},
		{"within quotes", textEdit(3, 3, 8, "x"), name, ""},
		{"a private name", textEdit(2, 5, 11, "x"), tsRenaming{old: "#greet"}, ""},
		{"beside it", textEdit(0, 0, 5, "x"), name, "line 1"},
		{"without its mark", textEdit(2, 6, 11, "x"), tsRenaming{old: "#greet"}, "line 3"},
		{"past a line that became shorter", textEdit(1, 6, 11, "x"), name, "line 2"},
		{"a free name within quotes", textEdit(3, 3, 8, "x-y"), tsRenaming{old: "greet", quoted: true, free: true}, ""},
		{"a free name without them", textEdit(0, 6, 11, "x-y"), tsRenaming{old: "greet", quoted: true, free: true}, "without quotes"},
	} {
		err := q.tsFits("a.ts", false, lines, []rawTextEdit{tt.edit}, tt.as)
		if (err == nil) != (tt.said == "") || err != nil && !strings.Contains(err.Error(), tt.said) {
			t.Errorf("%s: %v", tt.name, err)
		}
	}
}

func TestTSImportsThroughAliases(t *testing.T) {
	const source = "import a from \"@/a\";\nimport \"side\";\nexport * from 'star';\nconst b = require(\"req\");\nawait import(`dyn`);\nimport type { T } from\n\t\"types\";\nconst no = \"not one\";\n"
	var got []string
	for _, m := range tsImport.FindAllStringSubmatch(source, -1) {
		got = append(got, m[1])
	}
	if want := []string{"@/a", "side", "star", "req", "dyn", "types"}; !slices.Equal(got, want) {
		t.Errorf("imports = %q, want %q", got, want)
	}
	for _, tt := range []struct {
		spec, pattern string
		want          bool
	}{
		{"@/a", "@/*", true}, {"@x/a", "@/*", false}, {"@lib", "@lib", true}, {"@lib/a", "@lib", false},
		{"a.svg", "*.svg", true}, {"a.png", "*.svg", false}, {"react", "*", true},
	} {
		if tsAliased(tt.spec, tt.pattern) != tt.want {
			t.Errorf("tsAliased(%q, %q) = %v", tt.spec, tt.pattern, !tt.want)
		}
	}

	ws := newEnv(t, map[string]string{
		"src/lib.ts": "", "src/dir/index.ts": "", "src/d.d.ts": "",
		"a.ts": "import \"lib\";", "b.ts": "import \"dir\";", "c.ts": "import \"d\";", "d.ts": "import \"lib.js\";",
		"e.ts": "import \"react\"; import \"./lib\";", "f.ts": "import \"@/x\";",
	}, false)
	s := newManager(t, ws, Options{}, goPair).servers[0]
	for file, want := range map[string]bool{"a.ts": true, "b.ts": true, "c.ts": true, "d.ts": true, "e.ts": false, "f.ts": true, "gone.ts": true} {
		if got := s.tsMayHide(file, []string{"@/*"}, []string{"src"}, &tsAliasRead{}); got != want {
			t.Errorf("%s: may hide = %v", file, got)
		}
	}
	// Past the bound nothing is read, and a file is taken to.
	for _, read := range []tsAliasRead{{files: maxTSAliasReads}, {bytes: maxTSAliasBytes}} {
		if !s.tsMayHide("e.ts", nil, nil, &read) {
			t.Errorf("past %+v: may hide = false", read)
		}
	}
}
