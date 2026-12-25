package checks

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ChristopherDavenport/agentecosystem/reader"
)

// listed is what a tree's check expects: "file" for Any alone, "file: a, b?"
// for names, "?" marking one that may skip and "!" a file not held by Any.
func listed(t *testing.T, files map[string]string) ([]string, Default) {
	t.Helper()
	ds, rep, err := Discover(context.Background(), mapTree(files), Options{Enabled: []string{"typescript"}})
	if err != nil || len(ds) == 0 || ds[0].Dir != "" {
		t.Fatalf("checks = %s, %+v, %v", names(ds), rep, err)
	}
	var out []string
	for _, e := range ds[0].Default.Expect {
		var tests []string
		for _, name := range e.Tests {
			if slices.Contains(e.MaySkip, name) {
				name += "?"
			}
			tests = append(tests, name)
		}
		line := e.Package
		if !e.Any {
			line += "!"
		}
		if len(tests) > 0 {
			line += ": " + strings.Join(tests, ", ")
		}
		out = append(out, line)
	}
	return out, ds[0].Default
}

func TestNodeExpectedFiles(t *testing.T) {
	const one = "import { it } from 'vitest';\nit('a', () => {});\n"
	const bare = "it('a', () => {});\n"
	vitest := func(script, config string, more map[string]string) map[string]string {
		m := map[string]string{"package.json": pkg(script), "package-lock.json": `{"packages":{"node_modules/vitest":{"version":"3.2.4"}}}`}
		if config != "" {
			m["vitest.config.ts"] = config
		}
		for k, v := range more {
			m[k] = v
		}
		return m
	}
	jest := func(script, config string, more map[string]string) map[string]string {
		m := map[string]string{"package.json": pkg(script), "package-lock.json": `{"packages":{"node_modules/jest":{"version":"29.7.0"}}}`}
		if config != "" {
			m["jest.config.js"] = config
		}
		for k, v := range more {
			m[k] = v
		}
		return m
	}
	node := func(script string, more map[string]string) map[string]string {
		m := map[string]string{"package.json": pkg(script)}
		for k, v := range more {
			m[k] = v
		}
		return m
	}
	config := func(body string) string {
		return "import { defineConfig } from 'vitest/config';\nexport default defineConfig(" + body + ");\n"
	}
	places := map[string]string{
		"a.test.ts": one, "src/b.spec.jsx": one, "src/c.test.mts": one, "d.js": one, "e.test.txt": one,
		"__tests__/f.js": one, "node_modules/p/g.test.js": one, "dist/h.test.js": one, ".hid/i.test.js": one,
		"cypress/j.test.js": one, "sub/package.json": pkg("vitest"), "sub/package-lock.json": npmLock(), "sub/k.test.js": one,
		"mod/.git": "", "mod/l.test.js": one, "vite.config.test.ts": one,
	}
	tests := []struct {
		name     string
		files    map[string]string
		want     []string
		unproven string
	}{
		{
			name:  "vitest's own files",
			files: map[string]string{},
			want:  []string{"a.test.ts: a", "src/b.spec.jsx: a", "src/c.test.mts: a"},
		},
		{
			name: "include and exclude",
			files: vitest("vitest run", config("{ test: { include: ['**/*.js'], exclude: ['src', '**/node_modules/**'] } }"), map[string]string{
				"d.js": one, "a.test.ts": one, "src/e.js": one, "lib/f.js": one}),
			want: []string{"d.js: a", "lib/f.js: a"},
		},
		{
			name: "dir and a filter",
			files: vitest("vitest run --dir test unit", "", map[string]string{
				"test/unit.test.js": one, "test/other.test.js": one, "unit.test.js": one}),
			want: []string{"test/unit.test.js: a"},
		},
		{
			name:  "root",
			files: vitest("vitest run --root app", "", map[string]string{"app/a.test.js": one, "b.test.js": one}),
			want:  []string{"app/a.test.js: a"},
		},
		{
			name:  "globals",
			files: vitest("vitest run", config("{ test: { globals: true }, plugins: [x()], resolve: { alias } }"), map[string]string{"a.test.js": bare}),
			want:  []string{"a.test.js: a"},
		},
		{
			name:  "no globals",
			files: vitest("vitest run", "", map[string]string{"a.test.js": bare}),
			want:  []string{"a.test.js"},
		},
		{
			name:  "passWithNoTests holds no file that may declare none",
			files: vitest("vitest run --passWithNoTests", "", map[string]string{"a.test.js": "", "b.test.js": "import { it } from 'vitest'; if (x) it('c', f)", "c.test.js": one}),
			want:  []string{"c.test.js: a"},
		},
		{
			name:  "an empty file fails vitest",
			files: vitest("vitest run", "", map[string]string{"a.test.js": "// gone\n", "b.test.js": "'open"}),
			want:  []string{"a.test.js", "b.test.js"},
		},
		{
			name:  "playwright's",
			files: vitest("vitest run", "", map[string]string{"a.test.js": "import { test } from '@playwright/test'; test('a', f)", "b.test.js": one}),
			want:  []string{"b.test.js: a"},
		},
		{
			name:  "projects that are directories",
			files: vitest("vitest run", config("{ test: { projects: ['packages/*'] } }"), map[string]string{"packages/a/x.test.js": one, "packages/b/y.js": one, "packages/b/vitest.config.ts": config("{ test: { include: ['y.js'] } }"), "z.test.js": one}),
			want:  []string{"packages/a/x.test.js: a", "packages/b/y.js: a"},
		},
		{
			name:  "projects written out",
			files: vitest("vitest run", config("{ test: { projects: [{ resolve: { alias }, test: { name: 'u', include: ['unit/**/*.js'] } }, { test: { include: ['e2e/*.js'], browser: { provider: p() } } }] } }"), map[string]string{"unit/a.js": one, "e2e/b.js": one, "z.test.js": one}),
			want:  []string{"e2e/b.js: a", "unit/a.js: a"},
		},
		{
			name:     "a project that extends",
			files:    vitest("vitest run", config("{ test: { projects: [{ extends: true, test: {} }] } }"), map[string]string{"a.test.js": one}),
			unproven: "test.projects",
		},
		{
			name:     "unhandled errors ignored",
			files:    vitest("vitest run", config("{ test: { dangerouslyIgnoreUnhandledErrors: true } }"), map[string]string{"a.test.js": one}),
			want:     []string{"a.test.js: a"},
			unproven: "ignore unhandled errors",
		},
		{
			name:  "unhandled errors not ignored",
			files: vitest("vitest run", config("{ test: { dangerouslyIgnoreUnhandledErrors: false } }"), map[string]string{"a.test.js": one}),
			want:  []string{"a.test.js: a"},
		},
		{name: "mergeConfig", files: vitest("vitest run", "export default mergeConfig(base, defineConfig({ test: {} }))", map[string]string{"a.test.js": one}), unproven: "not written out"},
		{name: "a function", files: vitest("vitest run", config("({ mode }) => ({ test: {} })"), nil), unproven: "not written out"},
		{name: "a variable", files: vitest("vitest run", "let c = {}; export default c", nil), unproven: "not written out"},
		{name: "a const changed afterwards", files: vitest("vitest run", "const c = { test: {} }; c.test.include = x; export default c", nil), unproven: "not written out"},
		{name: "a const of a const", files: vitest("vitest run", "const a = {}; const c = a; export default c", nil), unproven: "not written out"},
		{name: "a const imported", files: vitest("vitest run", "import c from './base'; export default c", nil), unproven: "not written out"},
		{
			name:  "a const",
			files: vitest("vitest run", "import type { C } from 'x';\nconst config: C<{ a: string }> = { test: { include: ['a.js'] } };\nexport default config;\n", map[string]string{"a.js": one, "b.test.js": one}),
			want:  []string{"a.js: a"},
		},
		{
			name:  "a const given to defineConfig",
			files: vitest("vitest run", config("config satisfies C")+"const config = { test: { include: ['a.js'] } } as const\n", map[string]string{"a.js": one, "b.test.js": one}),
			want:  []string{"a.js: a"},
		},
		{
			name: "a const that is defineConfig's",
			files: vitest("vitest run", "import { defineConfig } from 'vitest/config'\nconst config = defineConfig({ test: { include: ['a.js'] } })\nexport default config\n",
				map[string]string{"a.js": one, "b.test.js": one}),
			want: []string{"a.js: a"},
		},
		{
			name:  "a const of jest's",
			files: jest("jest", "/** @type {import('jest').Config} */\nconst config = { testMatch: ['**/*.x.js'] };\nmodule.exports = config;\n", map[string]string{"a.x.js": bare, "b.test.js": bare}),
			want:  []string{"a.x.js: a"},
		},
		{
			name: "vitest's defaults and more",
			files: vitest("vitest run", "import { configDefaults, defineConfig } from 'vitest/config'\nexport default defineConfig({ test: { exclude: [...configDefaults.exclude, 'e2e/**'] } })\n",
				map[string]string{"a.test.js": one, "e2e/b.test.js": one, "dist/c.test.js": one, "cypress/d.test.js": one, "src/e.test.js": one}),
			want: []string{"a.test.js: a", "src/e.test.js: a"},
		},
		{
			name: "directories and projects written out",
			files: vitest("vitest run", config("{ test: { projects: ['packages/*', { test: { include: ['unit/*.js'] } }] } }"),
				map[string]string{"packages/a/x.test.js": one, "unit/y.js": one, "z.test.js": one}),
			want: []string{"packages/a/x.test.js: a", "unit/y.js: a"},
		},
		{name: "a spread", files: vitest("vitest run", config("{ ...base }"), nil), unproven: "not written out"},
		{name: "a spread in test", files: vitest("vitest run", config("{ test: { ...base } }"), nil), unproven: "test options"},
		{name: "another list's spread", files: vitest("vitest run", "import { configDefaults } from 'vitest/config'; export default { test: { exclude: [...configDefaults.include] } }", nil), unproven: "test.exclude"},
		{name: "defaults that are not vitest's", files: vitest("vitest run", "import { configDefaults } from './base'; export default { test: { exclude: [...configDefaults.exclude] } }", nil), unproven: "test.exclude"},
		{name: "a list with a spread", files: vitest("vitest run", config("{ test: { exclude: [...configDefaults.exclude, 'e2e'] } }"), nil), unproven: "test.exclude"},
		{name: "include in a variable", files: vitest("vitest run", config("{ test: { include } }"), nil), unproven: "test.include"},
		{name: "a root", files: vitest("vitest run", config("{ root: 'src' }"), nil), unproven: "sets root"},
		{name: "a name pattern", files: vitest("vitest run", config("{ test: { testNamePattern: 'x' } }"), nil), unproven: "testNamePattern"},
		{name: "a project by name", files: vitest("vitest run --project a", "", nil), unproven: "--project"},
		{name: "a workspace file", files: vitest("vitest run", "", map[string]string{"vitest.workspace.ts": "export default ['a']"}), unproven: "workspace"},
		{
			name: "jest's own files",
			files: jest("jest", "", map[string]string{"a.test.js": bare, "test.ts": bare, "__tests__/b.js": bare, "__tests__/c.mjs": bare,
				"d.test.mjs": bare, "src/e.spec.tsx": bare, "node_modules/p/f.test.js": bare, "g.js": bare}),
			want: []string{"__tests__/b.js: a", "a.test.js: a", "src/e.spec.tsx: a", "test.ts: a"},
		},
		{
			name: "jest's lists",
			files: jest("jest", "module.exports = { preset: 'ts-jest', roots: ['<rootDir>/src'], testMatch: ['**/*.it.[jt]s', '<rootDir>/src/x/*.js'], testPathIgnorePatterns: ['/skip/', '<rootDir>/src/no'] };", map[string]string{
				"src/a.it.ts": bare, "src/x/b.js": bare, "src/skip/c.it.js": bare, "src/no/d.it.js": bare, "e.it.js": bare, "src/f.test.js": bare}),
			want: []string{"src/a.it.ts: a", "src/x/b.js: a"},
		},
		{
			name:  "jest's regex and a filter",
			files: jest("jest UNIT", "module.exports = { testRegex: '\\\\.check\\\\.js$' }", map[string]string{"unit/a.check.js": bare, "e2e/b.check.js": bare, "unit/c.test.js": bare}),
			want:  []string{"unit/a.check.js: a"},
		},
		{
			name: "jest's config in package.json",
			files: map[string]string{"package.json": pkg("jest", `"jest":{"testMatch":["**/*.x.js"],"injectGlobals":false}`), "package-lock.json": `{"packages":{"node_modules/jest":{"version":"30.0.0"}}}`,
				"a.x.js": bare, "b.test.js": bare},
			want: []string{"a.x.js"},
		},
		{name: "another preset", files: jest("jest", "module.exports = { preset: 'react-native' }", nil), unproven: "preset"},
		{name: "projects of jest", files: jest("jest", "module.exports = { projects: ['a'] }", nil), unproven: "projects"},
		{name: "a negation", files: jest("jest", "module.exports = { testMatch: ['**/*.js', '!**/x.js'] }", nil), unproven: "pattern"},
		{name: "two configs", files: jest("jest", "module.exports = {}", map[string]string{"jest.config.json": "{}"}), unproven: "more than one"},
		{name: "a config made", files: jest("jest", "module.exports = async () => ({})", nil), unproven: "not written out"},
		{
			name: "node's own files",
			files: node("node --test", map[string]string{"a.test.js": nimp + "it('a', () => {})", "test/helper.js": "export const x = 1", "test/b.mjs": nimp + "it('b', () => {})",
				"c.test.ts": nimp + "it('c', () => {})", "d.js": nimp + "it('d', () => {})", "e_test.cjs": "const test = require('node:test'); test('e', () => {})"}),
			want: []string{"a.test.js: a", "e_test.cjs: e", "test/b.mjs: b"},
		},
		{
			name:  "node strips types",
			files: node("node --experimental-strip-types --test", map[string]string{"c.test.ts": nimp + "it('c', () => {})"}),
			want:  []string{"c.test.ts: c"},
		},
		{
			name: "node's arguments",
			files: node("node --test 'spec/**/*.{js,ts}' one.js dir", map[string]string{"spec/x/a.ts": nimp + "it('a', () => {})", "spec/b.js": nimp + "it('b', () => {})",
				"one.js": nimp + "it('o', () => {})", "dir/c.test.js": nimp + "it('c', () => {})", "d.test.js": nimp + "it('d', () => {})"}),
			want: []string{"one.js: o", "spec/b.js: b", "spec/x/a.ts: a"},
		},
		{
			name: "node holds only what runs",
			files: node("node --test", map[string]string{
				"skipped.test.js":  nimp + "describe.skip('s', () => { it('a', () => {}) })",
				"todo.test.js":     nimp + "describe.todo('s', () => { it('a', () => {}) })",
				"looped.test.js":   nimp + "for (const c of x) it(c, () => {})",
				"computed.test.js": nimp + "it(name, () => {})",
				"lost.test.js":     nimp + "'open",
				"test/lost.js":     "'open",
			}),
			want: []string{"computed.test.js", "lost.test.js", "todo.test.js!: s > a?"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := tt.files
			if len(files) == 0 {
				files = vitest("vitest run", "", places)
			}
			got, d := listed(t, files)
			if !slices.Equal(got, tt.want) {
				t.Errorf("expect = %q, want %q\nnotes %q", got, tt.want, d.ExpectNotes)
			}
			all := strings.Join(d.Unproven, "\n")
			if (tt.unproven == "") != (all == "") || !strings.Contains(all, tt.unproven) {
				t.Errorf("unproven = %q, want %q", d.Unproven, tt.unproven)
			}
			if len(got) == 0 && (len(d.ExpectNotes) == 0 || !strings.HasPrefix(d.ExpectNotes[0], "the guard")) {
				t.Errorf("notes = %q", d.ExpectNotes)
			}
		})
	}
}

func TestNodeExpectBounds(t *testing.T) {
	files := map[string]string{"package.json": pkg("node --test")}
	for i := range maxTestFiles + 1 {
		files["a"+strconv.Itoa(i)+".test.js"] = ""
	}
	got, d := listed(t, files)
	if got != nil || !strings.Contains(strings.Join(d.ExpectNotes, "\n"), "too many test files") {
		t.Fatalf("expect = %d, notes = %q", len(got), d.ExpectNotes)
	}
	var b strings.Builder
	b.WriteString(nimp)
	for i := range maxExpectedNames + 1 {
		b.WriteString("it('t" + strconv.Itoa(i) + "', f);\n")
	}
	got, d = listed(t, map[string]string{"package.json": pkg("node --test"), "a.test.js": b.String()})
	if got != nil || !strings.Contains(strings.Join(d.ExpectNotes, "\n"), "too many tests") {
		t.Fatalf("expect = %d, notes = %q", len(got), d.ExpectNotes)
	}
}

func FuzzNodeScan(f *testing.F) {
	for _, s := range []string{
		vimp + "describe('a', () => { it(`b ${c}`, () => {}); test.each`x`('d', () => {}) })",
		nimp + "const x = <a b='c' d={e}>f<g/></a>; if (h) /i[/]/.test(j); it.skip('k', { skip: 1 }, async (t) => t.skip())",
		"const { it: x } = require('node:test'); x('\\u{41}', function () { return })",
		"export default defineConfig({ test: { include: ['a'], ...b }, root: '.' } as const)",
		"`${`${`${", "<<<<", "((((", "a.b?.c", "import", "const", "function", "it(", "describe.skip(", "module.exports =",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > 1<<16 {
			return
		}
		for _, jsx := range []bool{true, false} {
			toks, err := scanJS([]byte(src), jsx)
			if err != nil {
				continue
			}
			for _, runner := range []string{runnerVitest, runnerJest, runnerNode} {
				findTests(toks, runner, true)
				findTests(toks, runner, false)
			}
		}
		for _, name := range []string{"c.ts", "c.json"} {
			_, _ = exported([]byte(src), name)
		}
		_, _ = readScript(src)
		_, _ = globExpr(src)
		_, _ = readPnpmLock([]byte(src))
	})
}

// The tests below hold the list to what the runners report.

// awkward is source whose names are easy to get wrong, for any runner; the
// functions are the runner's, however the file gets them.
const awkward = `
// describe('not one', () => {
const quote = /['"` + "`" + `{(\[]/g;
const half = quote.source.length / 2 / 1;
function helper(value) { return value }
const arrow = (a) => { return a }
const text = ` + "`" + `it('not one') ${'}'} ${` + "`" + `nested ${1}` + "`" + `}` + "`" + `;

test('it\'s "quoted"', () => {});
test("caf\u00e9 \u{1F600} \x41 half \ud800", () => {});
test('a\tb\nc', () => {})
test('one \
two', () => {})
test(` + "`" + `a template
of two lines` + "`" + `, () => {})
test('  spaced  out ', () => {})
test('%s $name > more', () => {})
describe('outer', () => {
  function local() { return 1 }
  describe(` + "`" + `inner` + "`" + `, function () { it('deep', () => {}) })
  it('after', () => { local(); return })
})
for (const n of [1, 2]) { it('looped ' + n, () => {}) }
if (helper(false)) { test('never', () => {}) }
test('computed ' + half, () => {})
it.skip('skipped', () => {})
it.todo('to do')
describe.skip('a skipped suite', () => { it('inside', () => {}) })
test('twice', () => {})
test('twice', () => {})
test('last', () => {})
`

var awkwardNames = []string{
	"  spaced  out ", "%s $name > more", "a template\nof two lines", "a\tb\nc", "café 😀 A half �", `it's "quoted"`,
	"last", "one two", "outer > after", "outer > inner > deep", "twice",
}

// agrees runs a check and holds it to its own list, which must hold the
// names given.
func agrees(t *testing.T, root string, d Default, want map[string][]string) {
	t.Helper()
	got := map[string][]string{}
	for _, e := range d.Expect {
		got[e.Package] = e.Tests
	}
	for file, tests := range want {
		for _, name := range tests {
			if !slices.Contains(got[file], name) {
				t.Errorf("%s: %q is not expected", file, name)
			}
		}
	}
	res := runNode(t, root, d)
	var all reader.Summary
	for _, c := range d.Plan.Run {
		out, _ := runPlanCommand(root, c)
		s, err := reader.Read(d.Reader, strings.NewReader(out), reader.Options{Root: root})
		if err != nil {
			t.Fatal(err)
		}
		all.Ran = append(all.Ran, s.Ran...)
	}
	missing, failed, skipped := Judge(d.Expect, all)
	if res.exit || missing != nil || failed != nil || skipped != nil {
		t.Errorf("exit failed %v, missing %q, failed %q, skipped %q\n%s", res.exit, missing, failed, skipped, res.output)
	}
}

func TestExpectedAgreesWithNode(t *testing.T) {
	const imports = "import { describe, it, test } from 'node:test';\n"
	root := nodeDir(t, map[string]string{
		"package.json": pkg("node --test", `"type":"module"`),
		"awkward.test.js": imports + awkward +
			"describe.todo('a todo suite', () => { it('still reported', () => {}) })\n" +
			"describe('by option', { skip: true }, () => { it('gone', () => {}) })\n" +
			"test('parent', async (t) => { await t.test('child', () => {}) })\n" +
			"test('context skip', (t) => t.skip())\n",
		"test/helper.js":  "export const help = () => 1;\n",
		"skipped.test.js": imports + "describe.skip('all', () => { it('gone', () => {}) })\n",
		"only.test.js":    imports + "it.only('one', () => {}); it('other', () => {})\n",
	})
	d := derivedNode(t, root)
	agrees(t, root, d, map[string][]string{
		"awkward.test.js": append([]string{"a todo suite > still reported", "parent", "context skip", "skipped", "to do"}, awkwardNames...),
		"only.test.js":    {"one", "other"},
	})

	// Source that ends the process ends a file's tests: node calls it a
	// pass, and the list does not.
	writeFile(t, root, "awkward.test.js", imports+"process.exit(0);\n"+awkward)
	res := runNode(t, root, d)
	var all reader.Summary
	s, _ := reader.Read(d.Reader, strings.NewReader(res.output), reader.Options{Root: root})
	all.Ran = s.Ran
	if missing, _, _ := Judge(d.Expect, all); res.exit || !slices.Contains(missing, "awkward.test.js") {
		t.Errorf("exit failed %v, missing %q", res.exit, missing)
	}
}

func TestExpectedAgreesWithVitest(t *testing.T) {
	const imports = "import { describe, it, test } from 'vitest';\n"
	root := installTree(t, "vitest", map[string]string{
		"package.json": manifest(t, "vitest", "vitest run"),
		"vitest.config.ts": "import { configDefaults, defineConfig } from 'vitest/config';\nconst config = { test: { projects: [\n  'pkgs/*',\n" +
			"  { test: { name: 'a', include: ['test/**/*.test.{js,ts}'], exclude: [...configDefaults.exclude, 'test/out/**'] } },\n" +
			"  { test: { name: 'b', globals: true, include: ['globals/*.js'] } },\n] } };\nexport default defineConfig(config);\n",
		"pkgs/one/p.test.js":  imports + "it('of a directory', () => {})\n",
		"test/out/no.test.js": "throw new Error('excluded')\n",
		"test/awkward.test.js": imports + awkward +
			"test.skipIf(true)('skip if', () => {})\ntest.runIf(false)('run if', () => {})\ntest.fails('fails', () => { throw new Error() })\n" +
			"test.each([1])('each %i', () => {})\ntest('context skip', ({ skip }) => skip())\ntest('options', { skip: true }, () => {})\ntest('no function')\n" +
			"describe.todo('a todo suite', () => { it('not reported by all', () => {}) })\n",
		"test/typed.test.ts": imports + "type T = { a: number };\nconst id = <X,>(x: X): X => x;\nfunction make(): { a: number } { return { a: 1 } }\n" +
			"class C<Y = string> { private y?: Y; get(): Y | undefined { return this.y } }\n" +
			"describe('typed', (): void => {\n  const n = <number>(<unknown>1);\n  function local<Z>(z: Z): Promise<Z> { return Promise.resolve(z) }\n  it('generic', () => { id<T>(make()) })\n})\n",
		"test/only.test.js": imports + "it.only('one', () => {}); it('other', () => {})\n",
		"globals/g.js":      "describe('g', () => { it('global', () => {}) })\n",
	})
	d := derivedNode(t, root)
	setUp(t, root, d)
	if d.Unproven != nil {
		t.Fatalf("unproven = %q", d.Unproven)
	}
	// vitest refuses .only where CI is set.
	for _, c := range d.Plan.Run {
		if c.Env == nil {
			d.Plan.Run[0].Env = map[string]string{"CI": ""}
		}
	}
	agrees(t, root, d, map[string][]string{
		"test/awkward.test.js": append([]string{"skip if", "run if", "fails", "context skip", "options", "no function", "skipped", "to do", "a skipped suite > inside"}, awkwardNames...),
		"test/typed.test.ts":   {"typed > generic"},
		"test/only.test.js":    {"one", "other"},
		"globals/g.js":         {"g > global"},
		"pkgs/one/p.test.js":   {"of a directory"},
	})
}

func TestExpectedAgreesWithJest(t *testing.T) {
	root := installTree(t, "jest", map[string]string{
		"package.json": manifest(t, "jest", "jest"),
		"test/awkward.test.js": awkward + "xit('x', () => {})\nxdescribe('xd', () => { it('in', () => {}) })\ntest.failing('failing', () => { throw new Error() })\n" +
			"test.each([1])('each %i', () => {})\nit.concurrent('concurrent', async () => {})\n",
		"test/only.test.js":   "fit('one', () => {}); it('other', () => {})\n",
		"__tests__/more.js":   "const { describe: group, it: check } = require('@jest/globals');\ngroup('required', () => { check('by name', () => {}) })\n",
		"test/support/x.json": "{}",
		"ignored/no.test.js":  "throw new Error('ignored')\n",
		"jest.config.js":      "const config = { testPathIgnorePatterns: ['/node_modules/', '<rootDir>/ignored/'] };\nmodule.exports = config;\n",
	})
	d := derivedNode(t, root)
	setUp(t, root, d)
	agrees(t, root, d, map[string][]string{
		"test/awkward.test.js": append([]string{"x", "xd > in", "failing", "concurrent", "a skipped suite > inside"}, awkwardNames...),
		"test/only.test.js":    {"one", "other"},
		"__tests__/more.js":    {"required > by name"},
	})
}

// A report longer than a pipe holds comes out whole, however much the tests
// log: the log goes to stderr, which shares the pipe.
func TestLongJestReportIsReadForReal(t *testing.T) {
	root := installTree(t, "jest", map[string]string{
		"package.json": manifest(t, "jest", "jest"),
		"loud.test.js": "test('loud', () => { console.log('x'.repeat(3 << 20)) })\n",
		"many.test.js": "for (let i = 0; i < 3000; i++) { test('number ' + i, () => {}) }\n",
	})
	d := derivedNode(t, root)
	setUp(t, root, d)
	if r := runNode(t, root, d); r.exit || r.failed != 0 || r.passed != 3001 {
		t.Fatalf("exit failed %v, %d passed, %d failed", r.exit, r.passed, r.failed)
	}
}

// The command of a script that updates snapshots, stops at a failure and the
// like does neither: a changed snapshot fails and stays as it was, and the
// test after it runs. The kept switches are ones the runners take.
func TestChangedSnapshotFailsForReal(t *testing.T) {
	for _, tt := range []struct{ runner, script, imports, snapshot string }{
		{
			runner: "vitest", script: "vitest --watch=false --bail=1 --no-coverage --hideSkippedTests -u --no-file-parallelism",
			imports:  "import { expect, test } from 'vitest';\n",
			snapshot: "// Vitest Snapshot v1, https://vitest.dev/guide/snapshot.html\n\nexports[`shape 1`] = `\n{\n  \"a\": 1,\n}\n`;\n",
		},
		{
			runner: "jest", script: "cross-env TZ=UTC jest --ci --bail -u --forceExit --detectOpenHandles --no-cache --colors",
			snapshot: "// Jest Snapshot v1, https://goo.gl/fbAQLP\n\nexports[`shape 1`] = `\n{\n  \"a\": 1,\n}\n`;\n",
		},
	} {
		t.Run(tt.runner, func(t *testing.T) {
			const file = "test/__snapshots__/shape.test.js.snap"
			root := installTree(t, tt.runner, map[string]string{
				"package.json":       manifest(t, tt.runner, tt.script),
				"test/shape.test.js": tt.imports + "test('shape', () => expect({ a: 2 }).toMatchSnapshot());\ntest('after', () => {});\n",
				file:                 tt.snapshot,
			})
			d := derivedNode(t, root)
			setUp(t, root, d)
			runNode(t, root, d).want(t, true, "test/shape.test.js: after: pass", "test/shape.test.js: shape: fail")
			if left, err := os.ReadFile(filepath.Join(root, file)); err != nil || string(left) != tt.snapshot {
				t.Errorf("the snapshot is %q, %v", left, err)
			}
		})
	}
}

// Past what is scanned a file is held to having run a test, where it cannot
// be that all of its tests may be skipped.
func TestNodeScanIsBoundedInAll(t *testing.T) {
	files := map[string]string{"package.json": pkg("jest"), "package-lock.json": npmLock("node_modules/jest")}
	big := "it('a', () => {})\n//" + strings.Repeat("x", maxTestFileBytes-64) + "\n"
	const extra = 4
	for i := range maxScannedBytes/len(big) + extra {
		files[fmt.Sprintf("a%02d.test.js", i)] = big
	}
	files["z-skips.test.js"] = "it.skip('b', () => {})"
	files["z-plain.test.js"] = "it('c', () => {})"
	got, d := listed(t, files)
	named := 0
	for _, line := range got {
		if strings.HasSuffix(line, ": a") {
			named++
		}
	}
	if named != maxScannedBytes/len(big) || !slices.Contains(got, "z-plain.test.js") || slices.ContainsFunc(got, func(l string) bool { return strings.HasPrefix(l, "z-skips") }) {
		t.Errorf("%d named of %q", named, got)
	}
	if !strings.Contains(strings.Join(d.ExpectNotes, "\n"), "past the 32 MiB") {
		t.Errorf("notes = %q", d.ExpectNotes)
	}
}

// cancelling is a tree that ends the context when a test file is opened.
type cancelling struct {
	fstest.MapFS
	cancel context.CancelFunc
}

func (c cancelling) Open(name string) (fs.File, error) {
	if strings.HasSuffix(name, ".test.js") {
		c.cancel()
	}
	return c.MapFS.Open(name)
}

func TestNodeExpectHeedsTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tree := cancelling{mapTree(map[string]string{"package.json": pkg("node --test"), "a.test.js": "", "b.test.js": ""}), cancel}
	if ds, _, err := Discover(ctx, tree, Options{Enabled: []string{"typescript"}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("checks = %s, %v", names(ds), err)
	}
}
