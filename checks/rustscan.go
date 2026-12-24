package checks

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The reading of a Rust test file: a lexer that knows enough to find where
// comments, literals and brackets end, and a walk of the items of the file
// and of the modules written inside it. Nothing is expanded or resolved, so
// a test is listed only when nothing around it could keep it out of a run.
// The source is project text.

const (
	maxRustDepth     = 64  // modules inside each other
	maxRustAttrs     = 64  // attributes on one item
	maxRustTestName  = 512 // bytes of a test's name, its modules included
	maxRustRawHashes = 255 // as rustc has it
)

const (
	rustIdent = iota
	rustPunct
	rustOpen
	rustClose
	rustOther // literals and lifetimes
)

type rustToken struct {
	kind       uint8
	start, end int32
	match      int32 // of an open bracket, the index of the token closing it
}

var errRustLex = errors.New("it does not read as Rust: an unclosed comment, literal or bracket")

// lexRust splits a source file into tokens, comments dropped, with each
// open bracket matched.
func lexRust(src []byte) ([]rustToken, error) {
	if !utf8.Valid(src) {
		return nil, errors.New("it is not UTF-8")
	}
	var (
		toks []rustToken
		open []int
	)
	i := 0
	if bytes.HasPrefix(src, []byte("\uFEFF")) {
		i = 3
	}
	// A shebang line, which "#![" is not.
	if bytes.HasPrefix(src[i:], []byte("#!")) && !bytes.HasPrefix(src[i:], []byte("#![")) {
		i = lineEnd(src, i)
	}
	emit := func(kind uint8, start int) {
		toks = append(toks, rustToken{kind: kind, start: int32(start), end: int32(i)})
	}
	for i < len(src) {
		start := i
		c := src[i]
		switch {
		case bytes.HasPrefix(src[i:], []byte("//")):
			i = lineEnd(src, i)
		case bytes.HasPrefix(src[i:], []byte("/*")):
			depth := 0
			for {
				switch {
				case i >= len(src):
					return nil, errRustLex
				case bytes.HasPrefix(src[i:], []byte("/*")):
					depth++
					i += 2
				case bytes.HasPrefix(src[i:], []byte("*/")):
					depth--
					i += 2
				default:
					i++
				}
				if depth == 0 {
					break
				}
			}
		case c == '"':
			if i = quotedEnd(src, i); i < 0 {
				return nil, errRustLex
			}
			emit(rustOther, start)
		case c == '\'':
			if i = tickEnd(src, i); i < 0 {
				return nil, errRustLex
			}
			emit(rustOther, start)
		case c == '(' || c == '[' || c == '{':
			i++
			open = append(open, len(toks))
			emit(rustOpen, start)
		case c == ')' || c == ']' || c == '}':
			i++
			if len(open) == 0 {
				return nil, errRustLex
			}
			o := open[len(open)-1]
			open = open[:len(open)-1]
			if first := src[toks[o].start]; c != closerOf(first) {
				return nil, errRustLex
			}
			toks[o].match = int32(len(toks))
			emit(rustClose, start)
		case c >= '0' && c <= '9':
			i = identEnd(src, i)
			emit(rustOther, start)
		default:
			r, size := utf8.DecodeRune(src[i:])
			switch {
			case unicode.IsSpace(r) || r == '\u200e' || r == '\u200f':
				i += size
			case r == '_' || unicode.IsLetter(r):
				i = identEnd(src, i)
				word := string(src[start:i])
				next := byte(0)
				if i < len(src) {
					next = src[i]
				}
				switch {
				case (word == "r" || word == "br" || word == "cr") && (next == '"' || next == '#'):
					hashes := 0
					for i+hashes < len(src) && src[i+hashes] == '#' && hashes <= maxRustRawHashes {
						hashes++
					}
					switch {
					case i+hashes < len(src) && src[i+hashes] == '"':
						if hashes > maxRustRawHashes {
							return nil, errRustLex
						}
						body := i + hashes + 1
						closing := append([]byte{'"'}, src[i:i+hashes]...)
						n := bytes.Index(src[body:], closing)
						if n < 0 {
							return nil, errRustLex
						}
						i = body + n + len(closing)
						emit(rustOther, start)
					case word == "r" && hashes == 1 && identEnd(src, i+1) > i+1:
						i = identEnd(src, i+1) // a raw identifier, kept with its r#
						emit(rustIdent, start)
					default:
						emit(rustIdent, start)
					}
				case (word == "b" || word == "c") && next == '"':
					if i = quotedEnd(src, i); i < 0 {
						return nil, errRustLex
					}
					emit(rustOther, start)
				case word == "b" && next == '\'':
					if i = tickEnd(src, i); i < 0 {
						return nil, errRustLex
					}
					emit(rustOther, start)
				default:
					emit(rustIdent, start)
				}
			default:
				i += size
				emit(rustPunct, start)
			}
		}
	}
	if len(open) > 0 {
		return nil, errRustLex
	}
	return toks, nil
}

func closerOf(open byte) byte {
	switch open {
	case '(':
		return ')'
	case '[':
		return ']'
	}
	return '}'
}

func lineEnd(src []byte, i int) int {
	if n := bytes.IndexByte(src[i:], '\n'); n >= 0 {
		return i + n
	}
	return len(src)
}

func identEnd(src []byte, i int) int {
	for i < len(src) {
		r, size := utf8.DecodeRune(src[i:])
		if r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.Is(unicode.Mn, r) && !unicode.Is(unicode.Mc, r) {
			break
		}
		i += size
	}
	return i
}

// quotedEnd is the end of the string whose quote is at i, or -1.
func quotedEnd(src []byte, i int) int {
	for i++; i < len(src); i++ {
		switch src[i] {
		case '\\':
			i++
		case '"':
			return i + 1
		}
	}
	return -1
}

// tickEnd is the end of the character literal or lifetime at i, or -1.
func tickEnd(src []byte, i int) int {
	i++
	if i >= len(src) {
		return -1
	}
	if src[i] == '\\' {
		// The escaped character, then whatever else to the quote.
		for i += 2; i < len(src) && src[i] != '\n'; i++ {
			if src[i] == '\'' {
				return i + 1
			}
		}
		return -1
	}
	r, size := utf8.DecodeRune(src[i:])
	switch {
	case r != '\'' && i+size < len(src) && src[i+size] == '\'':
		return i + size + 1
	case r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r):
		return identEnd(src, i) // a lifetime or a label
	}
	return -1
}

// A rustTest is a test a file declares where nothing can keep it out of a
// run.
type rustTest struct {
	name    string // with the modules it is in: "outer::inner::name"
	ignored bool   // its own attributes say ignore
	bare    bool   // #[test], which an import can give another meaning
}

type rustFile struct {
	tests   []rustTest
	dropped int      // tests left out: an attribute, or their name
	sample  string   // the name of one of them
	outside []string // modules declared here and written in other files
}

type rustAttr struct {
	path string
	args bool // something follows the path
}

type rustParser struct {
	src      []byte
	toks     []rustToken
	out      rustFile
	shadowed bool // an import brings in another "test"
}

// scanRustTests lists the tests a test target's source file declares.
func scanRustTests(src []byte) (rustFile, error) {
	toks, err := lexRust(src)
	if err != nil {
		return rustFile{}, err
	}
	p := &rustParser{src: src, toks: toks}
	p.items(0, len(toks), 0, "", false)
	if p.shadowed {
		kept := p.out.tests[:0]
		for _, t := range p.out.tests {
			if t.bare {
				p.drop(t.name)
			} else {
				kept = append(kept, t)
			}
		}
		p.out.tests = kept
	}
	return p.out, nil
}

func (p *rustParser) drop(name string) {
	p.out.dropped++
	if p.out.sample == "" && len(name) <= maxRustTestName {
		p.out.sample = name
	}
}

// word is the text of the identifier at i, or "" when there is none before
// end.
func (p *rustParser) word(i, end int) string {
	if i >= end || p.toks[i].kind != rustIdent {
		return ""
	}
	return string(p.src[p.toks[i].start:p.toks[i].end])
}

// is reports whether the token at i, before end, is a punctuation mark or
// bracket c.
func (p *rustParser) is(i, end int, c byte) bool {
	if i >= end {
		return false
	}
	t := p.toks[i]
	return (t.kind == rustPunct || t.kind == rustOpen || t.kind == rustClose) && p.src[t.start] == c
}

// items walks the items between two tokens: a file, or the inside of a
// module written in it. dead is set inside a module whose tests may not
// run.
func (p *rustParser) items(i, end, depth int, prefix string, dead bool) {
	first := len(p.out.tests)
	var attrs []rustAttr
	many := false // more attributes than are kept
	done := func() { attrs, many = attrs[:0], false }
	for i < end {
		switch {
		case p.is(i, end, '#'):
			j, inner := i+1, false
			if p.is(j, end, '!') {
				j, inner = j+1, true
			}
			if !p.is(j, end, '[') {
				i++
				continue
			}
			a := p.attr(j)
			switch {
			case inner:
				dead = dead || !inertInner(a.path)
			case len(attrs) < maxRustAttrs:
				attrs = append(attrs, a)
			default:
				many = true
			}
			i = int(p.toks[j].match) + 1
		case p.toks[i].kind == rustOpen:
			// A body in braces ends its item. Every body, of a function,
			// an impl or a macro call, is passed over.
			if p.is(i, end, '{') {
				done()
			}
			i = int(p.toks[i].match) + 1
		case p.is(i, end, ';'):
			done()
			i++
		case p.word(i, end) == "use":
			i = p.use(i+1, end)
			done()
		case p.word(i, end) == "mod" && p.word(i+1, end) != "":
			name := p.word(i+1, end)
			switch {
			case p.is(i+2, end, '{'):
				close := int(p.toks[i+2].match)
				if depth < maxRustDepth && len(prefix)+len(name) <= maxRustTestName {
					p.items(i+3, close, depth+1, prefix+name+"::", dead || len(attrs) > 0 || many)
				} else {
					p.drop(name)
				}
				i = close + 1
				done()
			case p.is(i+2, end, ';'):
				if len(p.out.outside) < 5 {
					p.out.outside = append(p.out.outside, prefix+name)
				}
				i += 2
			default:
				i += 2
			}
		case p.word(i, end) == "fn" && p.word(i+1, end) != "":
			p.function(prefix+p.word(i+1, end), attrs, many)
			done()
			i += 2
		default:
			i++
		}
	}
	// An inner attribute holds for the whole of what it is in.
	if dead {
		for _, t := range p.out.tests[first:] {
			p.drop(t.name)
		}
		p.out.tests = p.out.tests[:first]
	}
}

// inertInner reports whether an inner attribute leaves the tests of a file
// or module as they are. #![cfg], #![no_main], #![test_runner] and what is
// not known may not.
func inertInner(path string) bool {
	switch path {
	case "allow", "warn", "deny", "forbid", "expect", "doc", "recursion_limit", "type_length_limit", "no_std", "crate_name":
		return true
	}
	return strings.HasPrefix(path, "clippy::") || strings.HasPrefix(path, "rustfmt::")
}

// attr reads the attribute whose "[" is at i.
func (p *rustParser) attr(i int) rustAttr {
	end := int(p.toks[i].match)
	k := i + 1
	if p.is(k, end, ':') && p.is(k+1, end, ':') {
		k += 2
	}
	var a rustAttr
	a.path = p.word(k, end)
	if a.path != "" {
		k++
	}
	for p.is(k, end, ':') && p.is(k+1, end, ':') && p.word(k+2, end) != "" && len(a.path) < maxRustTestName {
		a.path += "::" + p.word(k+2, end)
		k += 3
	}
	a.args = k < end
	return a
}

// function takes a function item and its attributes, and keeps it if it is
// a test that a run of its file reports.
func (p *rustParser) function(name string, attrs []rustAttr, many bool) {
	t := rustTest{name: name}
	tests, unknown, like := 0, many, false
	for _, a := range attrs {
		switch a.path {
		case "test":
			tests++
			t.bare = true
			unknown = unknown || a.args
		case "tokio::test", "async_std::test", "actix_rt::test":
			tests++
		case "ignore":
			t.ignored = true
		case "should_panic", "allow", "warn", "deny", "expect", "doc", "inline", "must_use":
		default:
			unknown = true
			like = like || strings.Contains(a.path, "test") || strings.Contains(a.path, "case")
		}
	}
	switch {
	case tests == 1 && !unknown && printableTestName(name):
		p.out.tests = append(p.out.tests, t)
	case tests > 0 || like:
		p.drop(name)
	}
}

// printableTestName reports whether a test's name is printed as it is
// written. A raw identifier, and one beyond ASCII that rustc normalizes,
// may not be.
func printableTestName(name string) bool {
	return len(name) <= maxRustTestName && !strings.Contains(name, "#") &&
		!slices.ContainsFunc([]byte(name), func(c byte) bool { return c >= utf8.RuneSelf })
}

// use reads an import from i to its ";", and notes one that brings in a
// "test" other than those known to run: #[test] would then mean that.
func (p *rustParser) use(i, end int) int {
	if p.is(i, end, '<') {
		return i // "impl Trait + use<'a>" imports nothing
	}
	root := ""
	for ; i < end && !p.is(i, end, ';'); i++ {
		w := p.word(i, end)
		if w == "" {
			continue
		}
		if root == "" {
			root = w
		}
		if w != "test" || !(p.is(i+1, end, ';') || p.is(i+1, end, ',') || p.is(i+1, end, '}')) {
			continue
		}
		renamed := p.word(i-1, end) == "as"
		switch root {
		case "tokio", "async_std", "actix_rt", "std", "core":
			p.shadowed = p.shadowed || renamed
		default:
			p.shadowed = true
		}
	}
	return i + 1
}
