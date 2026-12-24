package checks

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// scanned is what one source gives: the names, each with "?" where it may be
// skipped.
func scannedNames(t *testing.T, src, runner string, globals bool) ([]string, jsFound) {
	t.Helper()
	toks, err := scanJS([]byte(src), true)
	if err != nil {
		t.Fatalf("%v\n%s", err, src)
	}
	f := findTests(toks, runner, globals)
	var out []string
	for _, name := range f.tests {
		if f.maySkip[name] {
			name += "?"
		}
		out = append(out, name)
	}
	return out, f
}

const vimp = "import { describe, it, test, expect } from 'vitest';\n"
const nimp = "import { describe, it, test } from 'node:test';\n"

func TestFindTests(t *testing.T) {
	tests := []struct {
		name, src string
		runner    string // vitest when empty
		globals   bool
		want      []string
		left      int
	}{
		{name: "plain", src: vimp + "test('a', () => {});\nit(\"b\", function () {});\nit(`c`, async () => {});", want: []string{"a", "b", "c"}},
		{name: "describes", src: vimp + "describe('o', () => { describe(`i`, function () { it('d', () => {}) }) ; it('e', () => {}) });", want: []string{"o > i > d", "o > e"}},
		{name: "no semicolons", src: vimp + "const x = 1\ntest('a', () => {})\nfoo()\ntest('b', () => {})\nlet y = [1]\nit('c', () => {})\n", want: []string{"a", "b", "c"}},
		{name: "an escaped quote", src: vimp + `test('it\'s "fine"', () => {}); test("say \"hi\"", () => {})`, want: []string{`it's "fine"`, `say "hi"`}},
		{name: "unicode escapes", src: vimp + `test('caf\u00e9 \u{1F600} \uD83D\uDE00 \x41 \ud800', () => {})`, want: []string{"café 😀 😀 A �"}},
		{name: "other escapes", src: vimp + `test('a\tb\nc\\d\/e\0', () => {})`, want: []string{"a\tb\nc\\d/e\x00"}},
		{name: "a line continued", src: vimp + "test('one \\\ntwo', () => {});\ntest('three \\\r\nfour', () => {})", want: []string{"one two", "three four"}},
		{name: "CRLF", src: strings.ReplaceAll(vimp+"test(`two\nlines`, () => {})\ntest('b', () => {})\n", "\n", "\r\n"), want: []string{"two\nlines", "b"}},
		{name: "a BOM and a hashbang", src: "\ufeff#!/usr/bin/env node\n" + vimp + "test('a', () => {})", want: []string{"a"}},
		{name: "whitespace in a title", src: vimp + "test('  a  b ', () => {})", want: []string{"  a  b "}},
		{name: "comments", src: vimp + "// describe('no', () => {\n/* it('no', () => {})\n */\ntest('a', () => {}) // }\n", want: []string{"a"}},
		{name: "describe in a string and a template", src: vimp + "const s = \"describe('no', () => {})\";\nconst u = `it('no') ${'}'} ${`nested ${`twice ${1}`} }`}`;\ntest('a', () => {})", want: []string{"a"}},
		{name: "regexes with quotes and braces", src: vimp + "const r = /['\"`{(\\[]/g; const s = x.replace(/\\//g, '/');\nif (a) /}/.test(b);\ntest('a', () => { expect(x).toMatch(/it\\('/) })\ntest('b', () => {})", want: []string{"a", "b"}},
		{name: "division", src: vimp + "const a = (1 + 2) / 3 / b[0] / c; const d = e++ / 2; const f = g! / 2; const h = { i: 1 }\ntest('a', () => {}); const j = `x` / 1", want: []string{"a"}},
		{name: "JSX with a closing script tag in it", src: vimp + "const page = <div title='a\"b' on={() => '}'}>\n  don't {\"</script>\"} <br/> <>{`x`}</> {/* } */}\n</div>;\ntest('a', () => { render(<A b=\"'\" {...p}>it's</A>) });\ntest('b', () => {})", want: []string{"a", "b"}},
		{name: "generics", src: vimp + "const f = <T,>(x: T) => x;\nconst g = <T extends object>(x: T) => x;\nconst h: <T>(x: T) => T = f;\nconst i = useState<string>('');\nif (a < b && c > d) {}\ntest('a', () => {})", want: []string{"a"}},
		{name: "decorators and types", src: vimp + "@sealed\nclass A<T = string> { @log() m(): void {} #p = 1 }\ninterface B { test(): void; it: number }\ntype C = { describe(x: string): void }\ntest('a', () => {})", want: []string{"a"}},
		{name: "a template with a substitution", src: vimp + "test(`a ${b}`, () => {}); describe(`c ${d}`, () => { it('e', () => {}) }); test('f', () => {})", want: []string{"f"}, left: 2},
		{name: "computed titles", src: vimp + "test('a' + b, () => {}); test(name, () => {}); describe(Thing, () => { it('x', () => {}) }); describe(Thing.name, () => {}); test('', () => {})", left: 4},
		{name: "each", src: vimp + "test.each([1, 2])('n %i', (n) => {}); it.each`\n a | b\n ${1} | ${2}\n`('$a', () => {}); describe.each(cases)('c %s', () => { it('x', () => {}) }); test.for([1])('f', () => {}); test('a', () => {})", want: []string{"a"}, left: 4},
		{name: "loops, conditions and functions", src: vimp + "for (const c of cases) { it('l', () => {}) }\nfor (;;)\n  it('l2', () => {})\nif (x) test('c', () => {})\nif (x)\n  test('c2', () => {})\nelse\n  test('c3', () => {})\ncases.forEach((c) => it('m', () => {}))\nfunction later() { it('f', () => {}) }\nconst run = () => { it('g', () => {}) }\nx && it('h', () => {})\ny ? it('i', () => {}) : 0\ndescribe('d', () => { if (x) { it('j', () => {}) } })\nwhile (x) it('k', () => {})\n", left: 12},
		{name: "a return in a function with a type", src: vimp + "describe('d', () => { function mock(): Thing { return x }\n const other = (a: string): { b: number } => { return a }\n function f<T>(x: T): Promise<{ a: T }> { return x }\n class C { m(): string | null { return null } }\n const o = { read(p: string): void { return } }\n it('a', () => {}) })", want: []string{"d > a"}},
		{name: "data with the words", src: vimp + "plan(x, { only: ['a'], skip: 1, todo: [] }); it('a', () => {})", want: []string{"a"}},
		{name: "only in options", src: vimp + "for (const c of x) it(c, { only: true }, () => {}); it('a', () => {})", want: []string{"a?"}},
		{name: "a parameter of a typed arrow", src: vimp + "const f = (it: Item): string => it.name; it('a', () => {}); test('b', () => {})", want: []string{"b"}},
		{name: "a function kept or wrapped elsewhere", src: vimp + "it('a', check); it('b', withDb(async () => {})); it('c', check, 5000); it('d', opts, () => {}); it('e', a, b)", want: []string{"a", "b", "c", "d?", "e?"}},
		{name: "a return", src: vimp + "describe('d', () => { it('a', () => {}); if (!ready) return; it('b', () => {}) })\ndescribe('e', () => { const f = () => { return 1 }; function g() { return 2 } it('c', () => { return }) })", want: []string{"d > a", "e > c"}, left: 1},
		{name: "skips", src: vimp + "it.skip('a', () => {}); it.todo('b'); test.skipIf(x)('c', () => {}); test.runIf(y)('d', () => {}); test.fails('e', () => {}); describe.skip('f', () => { it('g', () => {}) }); describe.skipIf(z)('h', () => { it('i', () => {}) }); test('j', (ctx) => { ctx.skip() }); test('k', ({ skip }) => { skip() }); test('l', { skip: true }, () => {}); test('m', opts, () => {}); test('n'); test('o', () => {}); test.concurrent('p', () => {})",
			want: []string{"a?", "b?", "c?", "d?", "e?", "f > g?", "h > i?", "j?", "k?", "l?", "m?", "n?", "o", "p"}},
		{name: "only", src: vimp + "it.only('a', () => {}); it('b', () => {}); describe('c', () => { it('d', () => {}) })", want: []string{"a?", "b?", "c > d?"}},
		{name: "a hook that skips", src: vimp + "beforeEach((ctx) => ctx.skip()); test('a', () => {})", want: []string{"a?"}},
		{name: "a todo suite, which vitest 2 reports as not run", src: vimp + "describe.todo('d', () => { it('a', () => {}) }); test('b', () => {})", want: []string{"b"}},
		{name: "no import and no globals", src: "test('a', () => {})"},
		{name: "globals", src: "describe('d', () => { it('a', () => {}) })", globals: true, want: []string{"d > a"}},
		{name: "jest's globals", src: "describe('d', () => { it('a', () => {}); xit('b', () => {}); xdescribe('e', () => { test('c', () => {}) }) })", runner: "jest", globals: true, want: []string{"d > a", "d > b?", "d > e > c?"}},
		{name: "jest's fit", src: "fit('a', () => {}); it('b', () => {})", runner: "jest", globals: true, want: []string{"a?", "b?"}},
		{name: "from @jest/globals", src: "import { it as when } from '@jest/globals';\nwhen('a', () => {})", runner: "jest", want: []string{"a"}},
		{name: "renamed", src: "import { test as t, describe as d } from 'vitest';\nd('x', () => { t('a', () => {}) })", want: []string{"x > a"}},
		{name: "a type import", src: "import type { Test } from 'vitest';\ntest('a', () => {})"},
		{name: "another module's test", src: "import { test } from './fixtures';\nimport { it } from 'vitest';\ntest('a', () => {}); it('b', () => {})", globals: true, want: []string{"b"}},
		{name: "extended", src: vimp + "const mine = test.extend({}); mine('a', () => {}); test.extend({})('b', () => {}); it('c', () => {})", want: []string{"c"}},
		{name: "a local of the name", src: vimp + "const test = setup(); test('a', () => {}); it('b', () => {})", want: []string{"b"}, globals: true},
		{name: "a parameter of the name", src: vimp + "function run(it) { it('x') }\nit('a', () => {}); test('b', () => {})", want: []string{"b"}},
		{name: "a parameter of an arrow", src: vimp + "xs.map((test) => test); test('a', () => {}); it('b', () => {})", want: []string{"b"}},
		{name: "a pattern", src: vimp + "const { it } = thing(); it('a', () => {}); test('b', () => {})", want: []string{"b"}},
		{name: "properties of the name", src: vimp + "const o = { test: 1, it() {} }; o.test('x'); /a/.test('y'); o?.it('z'); test('a', () => {})", want: []string{"a"}},
		{name: "node's default", src: "import test from 'node:test';\ntest('a', () => {}); test.describe('d', () => { test.it('b', () => {}) })", runner: "node", want: []string{"a", "d > b"}},
		{name: "node's require", src: "const test = require('node:test');\nconst { describe: d } = require('node:test')\ntest('a', () => {}); d('x', () => { test('b', () => {}) })", runner: "node", want: []string{"a", "x > b"}},
		{name: "node, awaited", src: nimp + "await test('a', async (t) => { await t.test('sub', () => {}) });", runner: "node", want: []string{"a"}},
		{name: "node knows no globals", src: "test('a', () => {})", runner: "node", globals: false},
		{name: "node's skipped suite is not reported", src: nimp + "describe.skip('s', () => { it('a', () => {}) }); describe('t', { skip: true }, () => { it('b', () => {}) }); describe('u', opts, () => { it('c', () => {}) }); it('d', () => {})", runner: "node", want: []string{"d"}},
		{name: "node's todo suite is", src: nimp + "describe.todo('s', () => { it('a', () => {}) }); describe('t', { todo: true }, () => { it('b', () => {}) })", runner: "node", want: []string{"s > a?", "t > b?"}},
		{name: "node ignores only", src: nimp + "it.only('a', () => {}); it('b', { only: true }, () => {})", runner: "node", want: []string{"a", "b"}},
		{name: "the same name twice", src: vimp + "test('a', () => {}); test.skip('a', () => {})", want: []string{"a?"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner := tt.runner
			if runner == "" {
				runner = runnerVitest
			}
			got, f := scannedNames(t, tt.src, runner, tt.globals)
			if !slices.Equal(got, tt.want) {
				t.Errorf("tests = %q, want %q", got, tt.want)
			}
			if tt.left != 0 && f.leftOut != tt.left {
				t.Errorf("left out %d, want %d", f.leftOut, tt.left)
			}
		})
	}
}

// Whether a file can be held to having run a test at all.
func TestFindTestsSurety(t *testing.T) {
	tests := []struct {
		name, src                 string
		sure, certain, mayAllSkip bool
	}{
		{name: "a test", src: "it('a', () => {})", sure: true, certain: true},
		{name: "a computed title", src: "it(name, () => {})", sure: true, certain: true},
		{name: "in a suite of a computed title", src: "describe(name, () => { it('a', () => {}) })", sure: true, certain: true},
		{name: "in a loop", src: "for (const c of x) it(c, () => {})"},
		{name: "in a condition", src: "if (x) { it('a', () => {}) }"},
		{name: "each alone", src: "it.each(x)('a', () => {})"},
		{name: "in a suite of a table", src: "describe.each(x)('d', () => { it('a', () => {}) })"},
		{name: "all skipped", src: "it.skip(name, () => {})", certain: true, mayAllSkip: true},
		{name: "one skipped, one not", src: "it.skip(name, () => {}); it(other, () => {})", sure: true, certain: true, mayAllSkip: true},
		{name: "a skipped suite", src: "describe.skip('d', () => { it(name, () => {}) })", certain: true, mayAllSkip: true},
		{name: "a skip kept in a name", src: "const d = x ? describe : describe.skip; d('y', () => { it('a', () => {}) })", mayAllSkip: true},
		{name: "a hook that skips", src: "beforeEach((c) => c.skip()); it('a', () => {})", certain: true, mayAllSkip: true},
		{name: "only, not sure to run", src: "for (const c of x) it.only(c, () => {}); it('a', () => {})", certain: true, mayAllSkip: true},
		{name: "only", src: "it.only(name, () => {}); it('a', () => {})", sure: true, certain: true, mayAllSkip: true},
		{name: "nothing", src: "// it('a')"},
		{name: "a word that skips nothing", src: "const skip = 1; const todo = []; it('a', () => {})", sure: true, certain: true},
	}
	for _, tt := range tests {
		_, f := scannedNames(t, "import { describe, it, beforeEach } from 'vitest';\n"+tt.src, runnerVitest, false)
		if f.sure != tt.sure || f.certain != tt.certain || f.mayAllSkip != tt.mayAllSkip {
			t.Errorf("%s: sure %v, certain %v, mayAllSkip %v", tt.name, f.sure, f.certain, f.mayAllSkip)
		}
	}
}

// A file is project text: however it is made, reading it stays quick.
func TestScanIsBounded(t *testing.T) {
	fill := func(unit string) string { return strings.Repeat(unit, maxTestFileBytes/len(unit)) }
	long := strings.Repeat("x", maxJSTitle)
	for name, src := range map[string]string{
		"imports":        fill("import "),
		"return types":   fill("():"),
		"chains":         "it" + fill(".skip") + "('a', f)",
		"members":        "x" + fill(".only"),
		"elements":       fill("<a>"),
		"deep names":     strings.Repeat("describe('"+long+"', () => {\n", maxJSSuite) + fill("it('a', () => {})\n")[:maxTestFileBytes/2] + strings.Repeat("})", maxJSSuite),
		"many tests":     fill("it('a', () => {})\n"),
		"many names":     fill("const it = 1\n"),
		"nested callers": strings.Repeat("it('a', ", maxJSDepth-1) + fill("x,") + strings.Repeat(")", maxJSDepth-1),
		"nested params":  strings.Repeat("(a, ", maxJSDepth-1) + fill("x,") + strings.Repeat(") => 1", maxJSDepth-1),
	} {
		start := time.Now()
		if toks, err := scanJS([]byte(src), true); err == nil {
			for _, runner := range []string{runnerVitest, runnerNode} {
				findTests(toks, runner, true)
			}
		}
		// Far above what it takes, and far below what a square would.
		if took := time.Since(start); took > 20*time.Second {
			t.Errorf("%s: %v", name, took)
		} else if took > time.Second {
			t.Logf("%s: %v", name, took)
		}
	}
}
