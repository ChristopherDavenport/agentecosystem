package checks

import (
	"slices"
	"strings"
)

// Which tests a file declares, read from its tokens. A test is named only
// when the runner's own function is called with a plain title, at the top of
// the file or directly inside such a describe: whatever a loop, a condition
// or a function declares may not be there on a good run.

const (
	maxJSTitle = 4096 // the reader cuts a longer name
	maxJSSuite = 32   // describes inside each other
	// How far a clause is followed, so that a file of nothing but openings
	// of one is not read over and over.
	maxImportClause = 2000 // tokens
	maxReturnType   = 64
)

// The roles of a runner's functions.
const (
	roleTest = iota + 1
	roleDescribe
)

// A jsBinding is a name that stands for a runner's function.
type jsBinding struct {
	role       int
	skip, only bool // xit, fdescribe and the like
	whole      bool // node's default export, which has the others as members
}

// The modules each runner's functions are imported from.
var runnerModules = map[string][]string{
	runnerVitest: {"vitest"},
	runnerJest:   {"@jest/globals"},
	runnerNode:   {"node:test", "test"},
}

var runnerNames = map[string]jsBinding{
	"test": {role: roleTest}, "it": {role: roleTest}, "describe": {role: roleDescribe}, "suite": {role: roleDescribe},
	"xit": {role: roleTest, skip: true}, "xtest": {role: roleTest, skip: true}, "xdescribe": {role: roleDescribe, skip: true},
	"fit": {role: roleTest, only: true}, "fdescribe": {role: roleDescribe, only: true},
}

// The names a runner puts in every file without an import.
var runnerGlobals = map[string][]string{
	runnerVitest: {"test", "it", "describe", "suite"},
	runnerJest:   {"test", "it", "describe", "xit", "xtest", "xdescribe", "fit", "fdescribe"},
}

// A jsFound is what a test file declares.
type jsFound struct {
	tests   []string // full names, in the order of the file
	maySkip map[string]bool
	leftOut int // test calls that are not named
	// sure says a test is declared that runs and is not skipped, and
	// certain that one is declared at all, whatever the file's values.
	sure, certain bool
	mayAllSkip    bool // something in the file skips
	playwright    bool // its tests are Playwright's
}

type jsAnalysis struct {
	toks     []jsToken
	runner   string
	bound    map[string]jsBinding
	hasOnly  bool // the file has an .only that the runner heeds
	skipsAll bool // a hook or a helper may skip any test of the file
	found    jsFound
	listed   map[string]bool // the names in found.tests
	bodies   map[int]bool    // the "{" of each function's body
	defaults bool            // a config's configDefaults is vitest's
	named    int
	sureOnly bool
}

// A jsScope is what a describe gives the calls inside it.
type jsScope struct {
	titles     []string
	skip, only bool
	// unnamed says the names inside cannot be told, tabled that the suite is
	// one of a table that may be empty, and absent that the runner may not
	// report the tests at all.
	unnamed, tabled, absent bool
}

// findTests reads the tests of a file's tokens. globals says the runner's
// names are there without an import.
func findTests(toks []jsToken, runner string, globals bool) jsFound {
	a := &jsAnalysis{toks: toks, runner: runner, bound: map[string]jsBinding{}, listed: map[string]bool{}, found: jsFound{maySkip: map[string]bool{}}}
	if globals {
		for _, name := range runnerGlobals[runner] {
			a.bound[name] = runnerNames[name]
		}
	}
	a.imports()
	for name := range a.declared() {
		delete(a.bound, name)
	}
	a.functions()
	a.marks()
	a.block(0, len(a.toks), jsScope{}, 0)
	a.found.leftOut = a.calls() - a.named
	// Where one test is run alone, or any may be skipped, only the one that
	// is run alone is sure.
	if a.hasOnly {
		a.found.sure = a.sureOnly
	}
	if a.skipsAll {
		a.found.sure = false
	}
	if a.hasOnly || a.skipsAll {
		a.found.mayAllSkip = true
		for _, name := range a.found.tests {
			a.found.maySkip[name] = true
		}
	}
	return a.found
}

func (a *jsAnalysis) is(i int, text string) bool {
	return i >= 0 && i < len(a.toks) && a.toks[i].text == text && (a.toks[i].kind == jsPunct || a.toks[i].kind == jsIdent)
}

func (a *jsAnalysis) isName(i int) bool {
	return i >= 0 && i < len(a.toks) && a.toks[i].kind == jsIdent
}

// member says whether the word at i is a member of something: x.name.
func (a *jsAnalysis) member(i int) bool { return a.is(i-1, ".") || a.is(i-1, "?.") }

// after is the index past the token at i, or past what it opens.
func (a *jsAnalysis) after(i int) int {
	if t := a.toks[i]; t.kind == jsPunct && (t.text == "(" || t.text == "[" || t.text == "{") {
		return t.match + 1
	}
	return i + 1
}

// imports binds the names that the file takes from the runner's module, by
// import or by require.
func (a *jsAnalysis) imports() {
	for i := 0; i < len(a.toks); i = a.after(i) {
		switch {
		case a.is(i, "import") && !a.member(i):
			a.importClause(i + 1)
		case a.is(i, "const") || a.is(i, "let") || a.is(i, "var"):
			a.requireClause(i + 1)
		}
	}
}

// importClause reads "X, { a, b as c } from 'm'" from i.
func (a *jsAnalysis) importClause(i int) {
	end, module, ok := a.from(i)
	if !ok {
		return
	}
	if module == "@playwright/test" {
		a.found.playwright = true
	}
	if !slices.Contains(runnerModules[a.runner], module) || a.is(i, "type") && !a.is(i+1, "from") {
		return
	}
	for ; i < end; i = a.after(i) {
		switch {
		case a.is(i, "{"):
			a.bindList(i, "as")
		case a.isName(i) && !a.is(i-1, "as") && !a.is(i+1, "as") && a.runner == runnerNode:
			a.bound[a.toks[i].text] = jsBinding{role: roleTest, whole: true}
		}
	}
}

// from finds the "from" of an import's clause that begins at i, and the
// module it names. It is not one for import('m'), a call.
func (a *jsAnalysis) from(i int) (end int, module string, ok bool) {
	// No clause holds "import", so the next one ends it.
	for end = i; end < len(a.toks) && end < i+maxImportClause && !a.is(end, "from") && !a.is(end, "import") && !a.is(end, ";") && !a.is(end, "(") && a.toks[end].kind != jsString; {
		end = a.after(end)
	}
	if !a.is(end, "from") || end+1 >= len(a.toks) || a.toks[end+1].kind != jsString {
		return 0, "", false
	}
	return end, a.toks[end+1].text, true
}

// bindList binds the names of "{ a, b as c }" or "{ a, b: c }".
func (a *jsAnalysis) bindList(open int, rename string) {
	for i := open + 1; i < a.toks[open].match; i++ {
		if !a.isName(i) {
			continue
		}
		from, local := a.toks[i].text, a.toks[i].text
		if a.is(i+1, rename) && a.isName(i+2) {
			local, i = a.toks[i+2].text, i+2
		}
		if from == "default" && a.runner == runnerNode {
			a.bound[local] = jsBinding{role: roleTest, whole: true}
		} else if b, ok := runnerNames[from]; ok {
			a.bound[local] = b
		}
	}
}

// requireClause reads "pattern = require('m')", or "= await import('m')".
func (a *jsAnalysis) requireClause(i int) {
	if i >= len(a.toks) {
		return
	}
	eq := a.after(i)
	if !a.is(eq, "=") {
		return
	}
	j := eq + 1
	if a.is(j, "await") {
		j++
	}
	if !(a.is(j, "require") || a.is(j, "import")) || !a.is(j+1, "(") || a.toks[j+1].match != j+3 || a.toks[j+2].kind != jsString {
		return
	}
	module := a.toks[j+2].text
	if module == "@playwright/test" {
		a.found.playwright = true
	}
	if !slices.Contains(runnerModules[a.runner], module) || a.is(j+4, ".") {
		return
	}
	switch {
	case a.is(i, "{"):
		a.bindList(i, ":")
	case a.isName(i) && a.runner == runnerNode && a.is(j, "require"):
		a.bound[a.toks[i].text] = jsBinding{role: roleTest, whole: true}
	}
}

// declared gives the bound names that the file declares as something else:
// a variable, function or parameter of the name hides the runner's.
func (a *jsAnalysis) declared() map[string]bool {
	out := map[string]bool{}
	hide := func(i int) {
		if a.isName(i) && !a.member(i) {
			if _, ok := a.bound[a.toks[i].text]; ok {
				out[a.toks[i].text] = true
			}
		}
	}
	for i, t := range a.toks {
		switch {
		case t.kind == jsIdent && (t.text == "const" || t.text == "let" || t.text == "var"):
			if !a.fromRunner(i + 1) {
				a.pattern(i+1, hide)
			}
		case t.kind == jsIdent && (t.text == "function" || t.text == "class"):
			j := i + 1
			if a.is(j, "*") {
				j++
			}
			hide(j)
		case t.kind == jsIdent && t.text == "import" && !a.member(i):
			a.otherImport(i+1, hide)
		case t.kind == jsIdent && a.is(i+1, "=>"):
			hide(i)
		// A declaration is the case above: it may take the runner's.
		case t.kind == jsIdent && a.is(i+1, "=") && !a.is(i-1, "const") && !a.is(i-1, "let") && !a.is(i-1, "var"):
			hide(i)
		case t.kind == jsPunct && t.text == "(" && a.parameters(i):
			for j := i + 1; j < t.match; j++ {
				// A function's parameters inside these are read by themselves.
				if a.is(j, "(") && a.parameters(j) {
					j = a.toks[j].match
				} else if !a.is(j+1, "(") && !a.is(j+1, ".") {
					hide(j)
				}
			}
		}
	}
	return out
}

// fromRunner says whether the declaration at i takes its names from the
// runner's module.
func (a *jsAnalysis) fromRunner(i int) bool {
	if i >= len(a.toks) {
		return false
	}
	eq := a.after(i)
	j := eq + 1
	if a.is(j, "await") {
		j++
	}
	return a.is(eq, "=") && (a.is(j, "require") || a.is(j, "import")) && a.is(j+1, "(") && j+2 < len(a.toks) &&
		a.toks[j+2].kind == jsString && slices.Contains(runnerModules[a.runner], a.toks[j+2].text)
}

// pattern hides what a declaration names: a name, or those of a pattern.
func (a *jsAnalysis) pattern(i int, hide func(int)) {
	if !a.is(i, "{") && !a.is(i, "[") {
		hide(i)
		return
	}
	for j := i + 1; j < a.toks[i].match; j++ {
		if !a.is(j+1, ":") && !a.is(j+1, "(") {
			hide(j)
		}
	}
}

// otherImport hides the names taken from another module.
func (a *jsAnalysis) otherImport(i int, hide func(int)) {
	end, module, ok := a.from(i)
	if !ok || slices.Contains(runnerModules[a.runner], module) {
		return
	}
	for j := i; j < end; j++ {
		if !a.is(j+1, "as") {
			hide(j)
		}
	}
}

// bodyAfter finds what follows parameters that end at end: the "{" of a
// body, or "=>", past a type said of what the function returns. It is -1
// for neither.
func (a *jsAnalysis) bodyAfter(end int) int {
	if a.is(end+1, "{") || a.is(end+1, "=>") {
		return end + 1
	}
	if !a.is(end+1, ":") {
		return -1
	}
	for i := end + 2; i < len(a.toks) && i < end+maxReturnType; i = a.after(i) {
		switch {
		// A "{" of the type itself follows one of these; the body's does not.
		case a.is(i, "{") && !(a.is(i-1, ":") || a.is(i-1, "|") || a.is(i-1, "&") || a.is(i-1, "<") || a.is(i-1, ",")):
			return i
		case a.is(i, "=>"):
			return i
		case a.is(i, ";") || a.is(i, "=") || a.is(i, ")") || a.is(i, "]") || a.is(i, "}"):
			return -1
		}
	}
	return -1
}

// parameters says whether the "(" at i opens a function's parameters.
func (a *jsAnalysis) parameters(i int) bool {
	body := a.bodyAfter(a.toks[i].match)
	switch {
	case body < 0:
		return false
	case a.is(body, "=>"):
		return true
	case i == 0 || !a.isName(i-1):
		return a.is(i-1, "*") || a.is(i-1, ">") // a generator, or <T>(x)
	}
	return !(a.is(i-1, "if") || a.is(i-1, "for") || a.is(i-1, "while") || a.is(i-1, "switch") || a.is(i-1, "with") || a.is(i-1, "await"))
}

// functions finds the bodies of the file's functions.
func (a *jsAnalysis) functions() {
	a.bodies = map[int]bool{}
	for i, t := range a.toks {
		if t.kind == jsPunct && t.text == "(" && a.parameters(i) {
			if body := a.bodyAfter(t.match); a.is(body, "{") {
				a.bodies[body] = true
			}
		}
	}
}

// A jsCall is a call of a runner's function, with the members between the
// name and the "(".
type jsCall struct {
	binding    jsBinding
	open       int // the "(" of the arguments
	each       bool
	skip, todo bool
	only       bool
}

// call reads a call of a runner's function that starts at i.
func (a *jsAnalysis) call(i int) (jsCall, bool) {
	if !a.isName(i) || a.member(i) {
		return jsCall{}, false
	}
	b, ok := a.bound[a.toks[i].text]
	if !ok {
		return jsCall{}, false
	}
	c := jsCall{binding: b, skip: b.skip, only: b.only}
	j := i + 1
	for a.is(j, ".") && a.isName(j+1) {
		name := a.toks[j+1].text
		j += 2
		switch name {
		case "skip", "fails", "failing":
			c.skip = true
		case "skipIf", "runIf":
			c.skip = true
			if !a.is(j, "(") {
				return c, false
			}
			j = a.after(j)
		case "todo":
			c.todo = true
		case "only":
			c.only = true
		case "concurrent", "sequential", "shuffle":
		case "each", "for":
			c.each = true
			switch {
			case a.is(j, "("):
				j = a.after(j)
			case j < len(a.toks) && (a.toks[j].kind == jsString || a.toks[j].kind == jsTemplate):
				j++ // a table written as a template
			default:
				return c, false
			}
		case "test", "it", "describe", "suite":
			if !c.binding.whole {
				return c, false
			}
			c.binding = runnerNames[name]
		default:
			return c, false // test.extend and what is not known
		}
	}
	c.open = j
	return c, a.is(j, "(")
}

// marks finds what skips in the file and whether it has an .only.
func (a *jsAnalysis) marks() {
	var inTests [][2]int // the arguments of test calls
	for i := range a.toks {
		c, ok := a.call(i)
		if !ok {
			continue
		}
		if c.binding.role == roleTest {
			inTests = append(inTests, [2]int{c.open, a.toks[c.open].match})
		}
		// Options written out, wherever the call stands.
		if args := a.arguments(c.open); len(args) > 1 {
			rest := a.rest(args[1:])
			a.found.mayAllSkip = a.found.mayAllSkip || rest.skip || rest.todo
			a.hasOnly = a.hasOnly || rest.only
		}
	}
	heeded := a.runner != runnerNode // node ignores .only without --test-only
	next := 0
	reach := 0 // the end of the test arguments that began before i
	for i, t := range a.toks {
		for next < len(inTests) && inTests[next][0] <= i {
			reach = max(reach, inTests[next][1])
			next++
		}
		if t.kind != jsIdent {
			continue
		}
		switch {
		case t.text == "skip" || t.text == "skipIf" || t.text == "runIf" || t.text == "todo":
			if a.member(i) || a.is(i+1, "(") {
				a.found.mayAllSkip = true
			}
			// A skip by a context outside any test: a hook or a helper.
			if i > reach && (t.text == "skip" || t.text == "todo") && a.is(i+1, "(") && !a.ofRunner(i) {
				a.skipsAll = true
			}
		case heeded && t.text == "only" && a.member(i) && a.ofRunner(i):
			a.hasOnly = true
		}
		if b, ok := a.bound[t.text]; ok && !a.member(i) {
			a.found.mayAllSkip = a.found.mayAllSkip || b.skip
			a.hasOnly = a.hasOnly || b.only
		}
	}
}

// ofRunner says whether the member at i is of a runner's function, as far
// back as a chain of its modifiers goes.
func (a *jsAnalysis) ofRunner(i int) bool {
	for range 8 {
		if !a.member(i) {
			break
		}
		i -= 2
		if a.is(i, ")") {
			i = a.toks[i].match - 1
		}
	}
	if !a.isName(i) {
		return false
	}
	_, ok := a.bound[a.toks[i].text]
	return ok
}

// calls counts the test calls anywhere in the file.
func (a *jsAnalysis) calls() int {
	n := 0
	for i := range a.toks {
		if c, ok := a.call(i); ok && c.binding.role == roleTest {
			n++
		}
	}
	return n
}

// statement says whether the token at i, in a block that begins at from,
// starts a statement of that block.
func (a *jsAnalysis) statement(i, from int) bool {
	if i == from {
		return true
	}
	p := a.toks[i-1]
	if p.kind == jsPunct && (p.text == ";" || p.text == "}" || p.text == "{") {
		return true
	}
	if !a.toks[i].nl {
		return false
	}
	// A line end ends a statement where what came before is whole.
	switch p.kind {
	case jsIdent:
		return a.member(i-1) || !jsBeforeExpression[p.text] && p.text != "export" && p.text != "async"
	case jsPunct:
		switch p.text {
		case "]", "++", "--":
			return true
		case ")":
			return !afterCondition(a.toks, i-1)
		}
		return false
	}
	return true
}

// returns gives the first return of a block that is not a nested
// function's: what follows it may not be reached.
func (a *jsAnalysis) returns(from, to int) int {
	for i := from; i < to; i++ {
		if a.is(i, "return") && !a.member(i) && !a.is(i+1, ":") {
			return i
		}
		if a.is(i, "{") && a.functionBody(i) {
			i = a.toks[i].match
		}
	}
	return to
}

// functionBody says whether the "{" at i opens a function's body.
func (a *jsAnalysis) functionBody(i int) bool { return a.is(i-1, "=>") || a.bodies[i] }

// block reads the statements between from and to.
func (a *jsAnalysis) block(from, to int, scope jsScope, depth int) {
	stop := a.returns(from, to)
	for i := from; i < to; {
		j := i
		if a.is(j, "await") {
			j++
		}
		if i < stop && a.statement(i, from) {
			if c, ok := a.call(j); ok {
				a.declare(c, scope, depth)
				i = a.toks[c.open].match + 1
				continue
			}
		}
		i = a.after(i)
	}
}

// arguments splits a call's arguments at its commas.
func (a *jsAnalysis) arguments(open int) [][2]int {
	var out [][2]int
	start := open + 1
	for i := start; i < a.toks[open].match; i = a.after(i) {
		if a.is(i, ",") {
			out = append(out, [2]int{start, i})
			start = i + 1
		}
	}
	if start < a.toks[open].match {
		out = append(out, [2]int{start, a.toks[open].match})
	}
	return out
}

// function says whether an argument is a function written here, and gives
// the "{" of its body, or -1.
func (a *jsAnalysis) function(arg [2]int) (body int, ok bool) {
	i := arg[0]
	if a.is(i, "async") {
		i++
	}
	if a.is(i, "function") {
		for i < arg[1] && !a.is(i, "{") {
			i = a.after(i)
		}
		if i < arg[1] {
			return i, true
		}
		return -1, true
	}
	for ; i < arg[1]; i = a.after(i) {
		if a.is(i, "=>") {
			if a.is(i+1, "{") {
				return i + 1, true
			}
			return -1, true
		}
	}
	return -1, false
}

// A jsArguments is what the arguments after a title say.
type jsArguments struct {
	body       int // the "{" of the function's body, or -1
	function   bool
	skip, todo bool
	only       bool
	other      bool // an argument that may say anything
}

func (a *jsAnalysis) rest(args [][2]int) jsArguments {
	out := jsArguments{body: -1}
	unknown := 0
	for _, arg := range args {
		if body, ok := a.function(arg); ok {
			out.body, out.function = body, true
			continue
		}
		switch first := a.toks[arg[0]]; {
		case first.kind == jsNumber:
		case a.is(arg[0], "{") && a.toks[arg[0]].match == arg[1]-1:
			a.options(arg[0], &out)
		default:
			unknown++
		}
	}
	// One argument that is not written out is the function, kept or wrapped
	// elsewhere; beside a function it is options, which may say anything.
	if unknown > 0 {
		out.other = out.function || unknown > 1
		out.function = true
	}
	return out
}

// options reads an options object written here.
func (a *jsAnalysis) options(open int, out *jsArguments) {
	for i := open + 1; i < a.toks[open].match; i = a.after(i) {
		switch {
		case a.is(i, "skip"):
			out.skip = true
		case a.is(i, "todo"):
			out.todo = true
		case a.is(i, "only"):
			out.only = a.runner != runnerNode
		case a.is(i, "..."):
			out.other = true
		}
	}
}

// title is the plain title of a call's first argument.
func (a *jsAnalysis) title(args [][2]int) (string, bool) {
	if len(args) == 0 || args[0][1] != args[0][0]+1 {
		return "", false
	}
	t := a.toks[args[0][0]]
	return t.text, t.kind == jsString && t.text != "" && len(t.text) <= maxJSTitle
}

// declare takes one call of a runner's function that a block reaches.
func (a *jsAnalysis) declare(c jsCall, scope jsScope, depth int) {
	args := a.arguments(c.open)
	title, named := a.title(args)
	var rest jsArguments
	rest.body = -1
	if len(args) > 1 {
		rest = a.rest(args[1:])
	}
	named = named && !c.each && !scope.unnamed
	// The reader cuts a long name, so it would not be found.
	name := strings.Join(append(slices.Clone(scope.titles), title), " > ")
	named = named && len(name) <= maxJSTitle
	skip := scope.skip || c.skip || c.todo || rest.skip || rest.todo || rest.other
	only := scope.only || c.only || rest.only
	if rest.other {
		a.found.mayAllSkip = true
	}
	if c.binding.role == roleDescribe {
		if rest.body < 0 || depth >= maxJSSuite {
			return
		}
		inner := jsScope{titles: scope.titles, skip: skip, only: only, unnamed: !named, tabled: scope.tabled || c.each, absent: scope.absent}
		if named {
			inner.titles = append(slices.Clone(scope.titles), title)
		}
		inner.absent = inner.absent || a.unreported(c, rest)
		a.block(rest.body+1, a.toks[rest.body].match, inner, depth+1)
		return
	}
	a.test(c, scope, name, named, skip || !rest.function || a.skipsItself(c.open), only)
}

// unreported says whether the tests of a describe may be missing from the
// report. node says nothing of the tests of a suite it skips, though it
// reports those of a todo one; vitest 2 reports those of a todo suite as
// not having run.
func (a *jsAnalysis) unreported(c jsCall, rest jsArguments) bool {
	if a.runner == runnerNode {
		return c.skip || rest.skip || rest.other
	}
	return c.todo || rest.todo
}

// skipsItself says whether a test's own arguments call a skip of a context.
func (a *jsAnalysis) skipsItself(open int) bool {
	for i := open + 1; i < a.toks[open].match; i++ {
		if (a.is(i, "skip") || a.is(i, "todo")) && a.is(i+1, "(") {
			return true
		}
	}
	return false
}

func (a *jsAnalysis) test(c jsCall, scope jsScope, name string, named, skip, only bool) {
	if skip {
		a.found.mayAllSkip = true
	}
	if scope.absent {
		return
	}
	// A table may be empty, so .each promises nothing.
	if !c.each && !scope.tabled {
		a.found.certain = true
		if !skip {
			a.found.sure = true
			a.sureOnly = a.sureOnly || only
		}
	}
	if !named {
		return
	}
	a.named++
	if !a.listed[name] {
		a.listed[name] = true
		a.found.tests = append(a.found.tests, name)
	}
	if skip {
		a.found.maySkip[name] = true
	}
}
