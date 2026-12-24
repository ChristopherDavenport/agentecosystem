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

// literal reads the value written between from and to.
func (a *jsAnalysis) literal(from, to, depth int) jsLit {
	// A type said of a value does not change it.
	for i := from; i < to; i = a.after(i) {
		if i > from && (a.is(i, "as") || a.is(i, "satisfies")) {
			to = i
		}
	}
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
			out.spread = out.spread || a.is(e[0], "...")
			out.items = append(out.items, a.literal(e[0], e[1], depth+1))
		}
		return out
	case a.is(from, "{"):
		return a.object(from, depth)
	}
	return jsLit{}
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
	at, err := a.exportAt(path.Ext(name) == ".json")
	if err != nil {
		return jsLit{}, err
	}
	if a.is(at, "defineConfig") || a.is(at, "defineProject") || a.is(at, "defineWorkspace") {
		if !a.is(at+1, "(") {
			return jsLit{}, errConfig
		}
		args := a.arguments(at + 1)
		if len(args) != 1 || !a.ends(a.after(at+1)) {
			return jsLit{}, errConfig
		}
		return a.written(a.literal(args[0][0], args[0][1], 0))
	}
	if at >= len(a.toks) || !a.ends(a.after(at)) {
		return jsLit{}, errConfig
	}
	return a.written(a.literal(at, a.after(at), 0))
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
