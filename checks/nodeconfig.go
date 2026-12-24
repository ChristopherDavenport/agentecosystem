package checks

import (
	"errors"
	"fmt"
	"path"
)

// A runner's config is read as text, and only what is written out as it
// stands is taken: a value that a function, a variable or a spread gives
// could be anything.

type litKind byte

const (
	litOther litKind = iota // what cannot be told
	litString
	litBool
	litArray
	litObject
	litDefaults // "...configDefaults.exclude" in an array
)

// A jsLit is a value of a config.
type jsLit struct {
	kind  litKind
	str   string
	truth bool
	items []jsLit
	props map[string]jsLit
	// spread says that the object or array holds what could be anything.
	spread bool
}

// defaultExclude stands in a list for what vitest excludes by default, which
// depends on its version. No pattern holds a NUL.
const defaultExclude = "\x00configDefaults.exclude"

// excludeList is stringList for vitest's exclude, which may take in the
// defaults.
func (v jsLit) excludeList() ([]string, bool) {
	if v.kind != litArray || v.spread {
		return nil, false
	}
	out := make([]string, 0, len(v.items))
	for _, e := range v.items {
		switch e.kind {
		case litString:
			out = append(out, e.str)
		case litDefaults:
			out = append(out, defaultExclude)
		default:
			return nil, false
		}
	}
	return out, true
}

// stringList gives an array of strings written out.
func (v jsLit) stringList() ([]string, bool) {
	if v.kind != litArray || v.spread {
		return nil, false
	}
	out := make([]string, 0, len(v.items))
	for _, e := range v.items {
		if e.kind != litString {
			return nil, false
		}
		out = append(out, e.str)
	}
	return out, true
}

// oneOrMore gives a string or an array of them.
func (v jsLit) oneOrMore() ([]string, bool) {
	if v.kind == litString {
		return []string{v.str}, true
	}
	return v.stringList()
}

// untyped gives where a value ends without the type said of it, which does
// not change it.
func (a *jsAnalysis) untyped(from, to int) int {
	for i := from; i < to; i = a.after(i) {
		if i > from && (a.is(i, "as") || a.is(i, "satisfies")) {
			return i
		}
	}
	return to
}

// literal reads the value written between from and to.
func (a *jsAnalysis) literal(from, to, depth int) jsLit {
	to = a.untyped(from, to)
	if from >= to || depth > maxTomlDepth {
		return jsLit{}
	}
	t := a.toks[from]
	whole := a.after(from) == to
	switch {
	case !whole:
	case t.kind == jsString:
		return jsLit{kind: litString, str: t.text}
	case a.is(from, "true") || a.is(from, "false"):
		return jsLit{kind: litBool, truth: t.text == "true"}
	case a.is(from, "["):
		out := jsLit{kind: litArray}
		for _, e := range a.arguments(from) {
			if a.spreadsDefaults(e[0], e[1]) {
				out.items = append(out.items, jsLit{kind: litDefaults})
				continue
			}
			out.spread = out.spread || a.is(e[0], "...")
			out.items = append(out.items, a.literal(e[0], e[1], depth+1))
		}
		return out
	case a.is(from, "{"):
		return a.object(from, depth)
	}
	return jsLit{}
}

// spreadsDefaults says whether an element is "...configDefaults.exclude",
// with configDefaults vitest's.
func (a *jsAnalysis) spreadsDefaults(from, to int) bool {
	return a.defaults && to-from == 4 && a.is(from, "...") && a.is(from+1, "configDefaults") && a.is(from+2, ".") && a.is(from+3, "exclude")
}

// importsDefaults says whether the file takes configDefaults, by that name,
// from vitest.
func (a *jsAnalysis) importsDefaults() bool {
	for i := 0; i < len(a.toks); i = a.after(i) {
		if !a.is(i, "import") {
			continue
		}
		end, module, ok := a.from(i + 1)
		if !ok || module != "vitest/config" && module != "vitest" {
			continue
		}
		for j := i + 1; j < end; j++ {
			if a.is(j, "configDefaults") && !a.is(j+1, "as") {
				return true
			}
		}
	}
	return false
}

func (a *jsAnalysis) object(open, depth int) jsLit {
	out := jsLit{kind: litObject, props: map[string]jsLit{}}
	for _, e := range a.arguments(open) {
		i := e[0]
		if a.is(i, "async") || a.is(i, "get") || a.is(i, "set") {
			if i+1 < e[1] && a.isName(i+1) {
				i++
			}
		}
		key := a.toks[i]
		switch {
		case key.kind != jsIdent && key.kind != jsString:
			out.spread = true // a spread, or a key that is computed
		case a.is(i+1, ":"):
			out.props[key.text] = a.literal(i+2, e[1], depth+1)
		case i+1 == e[1] || a.is(i+1, "("):
			out.props[key.text] = jsLit{} // a name alone, or a method
		default:
			out.spread = true
		}
	}
	return out
}

var errConfig = errors.New("what it exports is not written out")

// exported gives what a config file exports: an object or array written out,
// or one given to defineConfig or the like.
func exported(src []byte, name string) (jsLit, error) {
	toks, err := scanJS(src, false)
	if err != nil {
		return jsLit{}, err
	}
	a := &jsAnalysis{toks: toks}
	a.defaults = a.importsDefaults()
	at, err := a.exportAt(path.Ext(name) == ".json")
	if err != nil {
		return jsLit{}, err
	}
	end, ok := a.expressionEnd(at)
	if !ok {
		return jsLit{}, errConfig
	}
	return a.written(a.configValue(at, end, true))
}

// defines says whether the call that wraps a config begins at i.
func (a *jsAnalysis) defines(i int) bool {
	return (a.is(i, "defineConfig") || a.is(i, "defineProject") || a.is(i, "defineWorkspace")) && a.is(i+1, "(")
}

// expressionEnd gives where the expression at i ends, when it is one value
// and nothing is done with it.
func (a *jsAnalysis) expressionEnd(i int) (int, bool) {
	if i >= len(a.toks) {
		return 0, false
	}
	end := a.after(i)
	if a.defines(i) {
		end = a.after(i + 1)
	}
	return end, a.ends(end)
}

// configValue reads a config between from and to: written out, given to
// defineConfig, or, where follow allows, a const that is one of those.
func (a *jsAnalysis) configValue(from, to int, follow bool) jsLit {
	to = a.untyped(from, to)
	switch {
	case a.defines(from) && a.after(from+1) == to:
		if args := a.arguments(from + 1); len(args) == 1 {
			return a.configValue(args[0][0], args[0][1], follow)
		}
		return jsLit{}
	case follow && to == from+1 && a.isName(from):
		if value, end, ok := a.constant(a.toks[from].text); ok {
			return a.configValue(value, end, false)
		}
		return jsLit{}
	}
	return a.literal(from, to, 0)
}

// constant finds the value of a const of the file's top that is named where
// it is declared and in one other place, the export: what is named elsewhere
// too may be changed there.
func (a *jsAnalysis) constant(name string) (from, to int, ok bool) {
	uses := 0
	for i, t := range a.toks {
		if t.kind == jsIdent && t.text == name && !a.member(i) && !(a.is(i+1, ":") && (a.is(i-1, "{") || a.is(i-1, ","))) {
			uses++
		}
	}
	if uses != 2 {
		return 0, 0, false
	}
	for i := 0; i < len(a.toks); i = a.after(i) {
		if !a.is(i, "const") || !a.is(i+1, name) {
			continue
		}
		eq := i + 2
		if a.is(eq, ":") { // a type, as TypeScript says it
			for eq < len(a.toks) && eq < i+maxReturnType && !a.is(eq, "=") && !a.is(eq, ";") {
				eq = a.after(eq)
			}
		}
		if !a.is(eq, "=") {
			return 0, 0, false
		}
		end, ok := a.expressionEnd(eq + 1)
		return eq + 1, end, ok
	}
	return 0, 0, false
}

func (a *jsAnalysis) written(v jsLit) (jsLit, error) {
	if v.kind != litObject && v.kind != litArray || v.spread {
		return jsLit{}, errConfig
	}
	return v, nil
}

// ends says whether an expression may end before i.
func (a *jsAnalysis) ends(i int) bool {
	return i >= len(a.toks) || a.toks[i].nl && a.isName(i) || a.is(i, ";") || a.is(i, "as") || a.is(i, "satisfies") || a.toks[i].nl && a.statement(i, 0)
}

// exportAt finds where the one exported expression begins. A JSON file is
// one.
func (a *jsAnalysis) exportAt(json bool) (int, error) {
	if json {
		return 0, nil
	}
	found := -1
	for i := 0; i < len(a.toks); i++ {
		at := -1
		switch {
		case a.is(i, "export") && a.is(i+1, "default"):
			at = i + 2
		case a.is(i, "module") && a.is(i+1, ".") && a.is(i+2, "exports"):
			if !a.is(i+3, "=") {
				return 0, fmt.Errorf("it changes module.exports after writing it")
			}
			at = i + 4
		case a.is(i, "exports") && !a.member(i):
			return 0, errConfig
		default:
			continue
		}
		if found >= 0 {
			return 0, errConfig
		}
		found = at
		i = at - 1
	}
	if found < 0 {
		return 0, errConfig
	}
	return found, nil
}
