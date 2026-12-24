package checks

import (
	"errors"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// A scanner of JavaScript and TypeScript text, as much of it as finding the
// tests of a file takes: the standard library has no parser of it. It tells
// words, strings, templates, regular expressions, JSX and brackets apart and
// no more. Where it cannot follow the text it says so rather than guess,
// since a test expected under a wrong name fails a good run.

type jsKind byte

const (
	jsIdent    jsKind = iota // a name or keyword
	jsString                 // a string, or a template without a substitution; text is its value
	jsTemplate               // a template with a substitution
	jsNumber
	jsRegexp
	jsPunct
	jsElement // a whole JSX element
)

// A jsToken is one token. match is the index of the other bracket of a pair.
type jsToken struct {
	kind  jsKind
	text  string
	nl    bool // a line ends before it
	match int
}

const (
	maxJSDepth   = 200 // brackets open at once
	maxJSNested  = 40  // templates and elements inside each other
	maxJSRetries = 50  // "<" taken for JSX and found not to be
)

var errJSLost = errors.New("it has text the scanner cannot follow")

type jsLexer struct {
	s       string
	i       int
	jsx     bool // the file may hold JSX
	toks    []jsToken
	open    []int // the brackets that are open, as indexes into toks
	nl      bool
	nested  int
	retries int
}

// scanJS reads the tokens of a source file. jsx says that "<" may begin an
// element, which it may not in a .ts file.
func scanJS(src []byte, jsx bool) ([]jsToken, error) {
	if !utf8.Valid(src) {
		return nil, errors.New("it is not UTF-8")
	}
	l := &jsLexer{s: strings.TrimPrefix(string(src), "\ufeff"), jsx: jsx}
	if strings.HasPrefix(l.s, "#!") {
		l.toLineEnd()
	}
	if err := l.run(0); err != nil {
		return nil, err
	}
	return l.toks, nil
}

// run reads tokens to the end of the text, or, with base above zero, to the
// bracket that closes the base'th one open.
func (l *jsLexer) run(base int) error {
	for {
		if err := l.space(); err != nil {
			return err
		}
		if l.i >= len(l.s) {
			if base > 0 || len(l.open) > 0 {
				return errJSLost
			}
			return nil
		}
		done, err := l.token(base)
		if err != nil || done {
			return err
		}
	}
}

func (l *jsLexer) emit(kind jsKind, text string) {
	l.toks = append(l.toks, jsToken{kind: kind, text: text, nl: l.nl})
	l.nl = false
}

func (l *jsLexer) token(base int) (done bool, err error) {
	switch c := l.s[l.i]; {
	case c == '"' || c == '\'':
		v, err := l.quoted()
		l.emit(jsString, v)
		return false, err
	case c == '`':
		return false, l.template()
	case c >= '0' && c <= '9' || c == '.' && l.i+1 < len(l.s) && l.s[l.i+1] >= '0' && l.s[l.i+1] <= '9':
		l.number()
	case c == '_' || c == '$' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= utf8.RuneSelf:
		l.ident()
	case c == '/' && l.expression():
		return false, l.regexp()
	case c == '<' && l.jsx && l.expression() && l.startsElement():
		l.element()
		if l.retries > maxJSRetries {
			return false, errJSLost
		}
	case c == '(' || c == '[' || c == '{':
		if len(l.open) >= maxJSDepth {
			return false, errJSLost
		}
		l.open = append(l.open, len(l.toks))
		l.emit(jsPunct, l.s[l.i:l.i+1])
		l.i++
	case c == ')' || c == ']' || c == '}':
		return l.close(base, c)
	case c == '\\':
		return false, errJSLost // a name written with escapes
	default:
		l.punct()
	}
	return false, nil
}

func (l *jsLexer) close(base int, c byte) (done bool, err error) {
	n := len(l.open)
	if n == 0 {
		return false, errJSLost
	}
	o := l.open[n-1]
	if want := map[byte]string{')': "(", ']': "[", '}': "{"}[c]; l.toks[o].text != want {
		return false, errJSLost
	}
	l.open = l.open[:n-1]
	l.toks[o].match = len(l.toks)
	l.emit(jsPunct, l.s[l.i:l.i+1])
	l.toks[len(l.toks)-1].match = o
	l.i++
	return base > 0 && n == base, nil
}

// inside reads what is between a brace and its partner, as in a template's
// substitution or an element's braces, and forgets it: no test is declared
// there. l.i is at the brace.
func (l *jsLexer) inside() error {
	if l.nested++; l.nested > maxJSNested || len(l.open) >= maxJSDepth {
		return errJSLost
	}
	defer func() { l.nested-- }()
	toks, open, nl := len(l.toks), len(l.open), l.nl
	l.open = append(l.open, len(l.toks))
	l.emit(jsPunct, "{")
	l.i++
	err := l.run(len(l.open))
	l.toks, l.open, l.nl = l.toks[:toks], l.open[:open], nl
	return err
}

// lineEnd gives the length of a line end at i, or 0.
func (l *jsLexer) lineEnd(i int) int {
	switch {
	case i >= len(l.s):
		return 0
	case l.s[i] == '\n' || l.s[i] == '\r':
		return 1
	case strings.HasPrefix(l.s[i:], "\u2028") || strings.HasPrefix(l.s[i:], "\u2029"):
		return 3
	}
	return 0
}

func (l *jsLexer) toLineEnd() {
	for l.i < len(l.s) && l.lineEnd(l.i) == 0 {
		l.i++
	}
}

// space passes over space, line ends and comments.
func (l *jsLexer) space() error {
	for l.i < len(l.s) {
		if n := l.lineEnd(l.i); n > 0 {
			l.i, l.nl = l.i+n, true
			continue
		}
		switch r, n := utf8.DecodeRuneInString(l.s[l.i:]); {
		case unicode.IsSpace(r) || r == '\ufeff':
			l.i += n
		case strings.HasPrefix(l.s[l.i:], "//"):
			l.toLineEnd()
		case strings.HasPrefix(l.s[l.i:], "/*"):
			end := strings.Index(l.s[l.i+2:], "*/")
			if end < 0 {
				return errJSLost
			}
			comment := l.s[l.i+2 : l.i+2+end]
			l.nl = l.nl || strings.ContainsAny(comment, "\n\r\u2028\u2029")
			l.i += end + 4
		default:
			return nil
		}
	}
	return nil
}

func isIdentPart(r rune) bool {
	return r == '_' || r == '$' || r == '\u200c' || r == '\u200d' || unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r)
}

func (l *jsLexer) ident() {
	start := l.i
	for l.i < len(l.s) {
		r, n := utf8.DecodeRuneInString(l.s[l.i:])
		if !isIdentPart(r) && (l.i > start || r < utf8.RuneSelf || unicode.IsSpace(r)) {
			break
		}
		l.i += n
	}
	l.emit(jsIdent, l.s[start:l.i])
}

func (l *jsLexer) number() {
	start := l.i
	for l.i < len(l.s) {
		c := l.s[l.i]
		sign := (c == '+' || c == '-') && (l.s[l.i-1] == 'e' || l.s[l.i-1] == 'E') && !strings.HasPrefix(l.s[start:], "0x")
		if !(isBareKeyByte(c) && c != '-' || c == '.' || sign) {
			break
		}
		l.i++
	}
	l.emit(jsNumber, l.s[start:l.i])
}

// punct reads a punctuator. Those of more than one byte are the ones that
// would otherwise be taken for another.
func (l *jsLexer) punct() {
	for _, p := range []string{"...", "===", "!==", "=>", "==", "!=", "<=", ">=", "&&", "||", "??", "?.", "++", "--", "+=", "-=", "*=", "/=", "**"} {
		if strings.HasPrefix(l.s[l.i:], p) {
			l.emit(jsPunct, p)
			l.i += len(p)
			return
		}
	}
	l.emit(jsPunct, l.s[l.i:l.i+1])
	l.i++
}

// words after which an expression begins, not an operator.
var jsBeforeExpression = map[string]bool{
	"return": true, "typeof": true, "delete": true, "void": true, "throw": true, "new": true, "in": true, "of": true,
	"instanceof": true, "yield": true, "await": true, "case": true, "do": true, "else": true, "default": true,
}

// expression says whether a value may begin here, which tells a regular
// expression from a division and an element from a comparison.
func (l *jsLexer) expression() bool { return expressionAfter(l.toks, len(l.toks)-1) }

func expressionAfter(toks []jsToken, i int) bool {
	if i < 0 {
		return true
	}
	switch t := toks[i]; t.kind {
	case jsIdent:
		return jsBeforeExpression[t.text] && !(i > 0 && toks[i-1].text == ".")
	case jsString, jsTemplate, jsNumber, jsRegexp, jsElement:
		return false
	}
	switch toks[i].text {
	case "]":
		return false
	case ")":
		return afterCondition(toks, i)
	case "++", "--", "!":
		// After a value these follow it: a++ / 2, a! / 2.
		return expressionAfter(toks, i-1)
	}
	return true
}

// afterCondition says whether the ")" at i ends the head of an if, a loop or
// the like, after which a statement begins.
func afterCondition(toks []jsToken, i int) bool {
	j := toks[i].match - 1
	if j >= 0 && toks[j].text == "await" {
		j--
	}
	if j < 0 || j > 0 && toks[j-1].text == "." {
		return false
	}
	switch toks[j].text {
	case "if", "while", "for", "with":
		return true
	}
	return false
}

// escape reads what follows a backslash in a string or template.
func (l *jsLexer) escape(b *strings.Builder) error {
	if l.i >= len(l.s) {
		return errJSLost
	}
	if n := l.lineEnd(l.i); n > 0 { // a line continued
		if strings.HasPrefix(l.s[l.i:], "\r\n") {
			n = 2
		}
		l.i += n
		return nil
	}
	c := l.s[l.i]
	l.i++
	switch c {
	case 'n':
		b.WriteByte('\n')
	case 't':
		b.WriteByte('\t')
	case 'r':
		b.WriteByte('\r')
	case 'b':
		b.WriteByte('\b')
	case 'f':
		b.WriteByte('\f')
	case 'v':
		b.WriteByte('\v')
	case 'x':
		r, err := l.hex(2)
		b.WriteRune(r)
		return err
	case 'u':
		return l.unicodeEscape(b)
	case '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		if c != '0' || l.i < len(l.s) && l.s[l.i] >= '0' && l.s[l.i] <= '9' {
			return errJSLost // an octal escape
		}
		b.WriteByte(0)
	default:
		l.i--
		r, n := utf8.DecodeRuneInString(l.s[l.i:])
		b.WriteRune(r)
		l.i += n
	}
	return nil
}

func (l *jsLexer) hex(digits int) (rune, error) {
	if l.i+digits > len(l.s) {
		return 0, errJSLost
	}
	n, err := strconv.ParseUint(l.s[l.i:l.i+digits], 16, 32)
	if err != nil {
		return 0, errJSLost
	}
	l.i += digits
	return rune(n), nil
}

func (l *jsLexer) unicodeEscape(b *strings.Builder) error {
	if l.i < len(l.s) && l.s[l.i] == '{' {
		end := strings.IndexByte(l.s[l.i:], '}')
		if end < 2 || end > 7 {
			return errJSLost
		}
		n, err := strconv.ParseUint(l.s[l.i+1:l.i+end], 16, 32)
		if err != nil || n > unicode.MaxRune {
			return errJSLost
		}
		l.i += end + 1
		b.WriteRune(rune(n))
		return nil
	}
	r, err := l.hex(4)
	if err != nil {
		return err
	}
	// Two escapes may write the halves of one character.
	if utf16.IsSurrogate(r) && strings.HasPrefix(l.s[l.i:], `\u`) {
		back := l.i
		l.i += 2
		if low, err := l.hex(4); err == nil && utf16.DecodeRune(r, low) != unicode.ReplacementChar {
			b.WriteRune(utf16.DecodeRune(r, low))
			return nil
		}
		l.i = back
	}
	b.WriteRune(r) // half a character is written as the unknown one
	return nil
}

func (l *jsLexer) quoted() (string, error) {
	quote := l.s[l.i]
	l.i++
	var b strings.Builder
	for l.i < len(l.s) {
		switch c := l.s[l.i]; c {
		case quote:
			l.i++
			return b.String(), nil
		case '\n', '\r':
			return "", errJSLost
		case '\\':
			l.i++
			if err := l.escape(&b); err != nil {
				return "", err
			}
		default:
			b.WriteByte(c)
			l.i++
		}
	}
	return "", errJSLost
}

func (l *jsLexer) template() error {
	l.i++
	nl := l.nl
	var b strings.Builder
	kind := jsString
	for l.i < len(l.s) {
		switch c := l.s[l.i]; {
		case c == '`':
			l.i++
			l.nl = nl
			l.emit(kind, b.String())
			return nil
		case c == '\\':
			l.i++
			if err := l.escape(&b); err != nil {
				// A tagged template may hold what is no escape.
				kind = jsTemplate
			}
		case c == '$' && strings.HasPrefix(l.s[l.i:], "${"):
			kind = jsTemplate
			l.i++
			if err := l.inside(); err != nil {
				return err
			}
		case c == '\r': // a line end in a template is read as "\n"
			b.WriteByte('\n')
			l.i++
			if l.i < len(l.s) && l.s[l.i] == '\n' {
				l.i++
			}
		default:
			b.WriteByte(c)
			l.i++
		}
	}
	return errJSLost
}

func (l *jsLexer) regexp() error {
	start := l.i
	class := false
	for l.i++; l.i < len(l.s); l.i++ {
		if l.lineEnd(l.i) > 0 {
			return errJSLost
		}
		switch l.s[l.i] {
		case '\\':
			l.i++
			if l.lineEnd(l.i) > 0 {
				return errJSLost
			}
		case '[':
			class = true
		case ']':
			class = false
		case '/':
			if !class {
				for l.i++; l.i < len(l.s) && l.s[l.i] >= 'a' && l.s[l.i] <= 'z'; l.i++ {
				}
				l.emit(jsRegexp, l.s[start:l.i])
				return nil
			}
		}
	}
	return errJSLost
}

// startsElement says whether the "<" here may open an element: a name or ">"
// follows, and it is not the type parameters of a function, as <T,>(x) and
// <T extends U>(x) are.
func (l *jsLexer) startsElement() bool {
	rest := l.s[l.i+1:]
	if strings.HasPrefix(rest, ">") {
		return true
	}
	r, _ := utf8.DecodeRuneInString(rest)
	if r != '_' && r != '$' && !unicode.IsLetter(r) {
		return false
	}
	end := strings.IndexFunc(rest, func(r rune) bool { return !isIdentPart(r) && r != '-' && r != '.' && r != ':' })
	if end < 0 {
		return false
	}
	after := strings.TrimLeft(rest[end:], " \t\r\n")
	return !strings.HasPrefix(after, ",") && !strings.HasPrefix(after, "=") && !strings.HasPrefix(after, "extends ")
}

// element reads a JSX element as one token. Where what follows "<" turns out
// to be none, "<" is read as a punctuator.
func (l *jsLexer) element() {
	start, toks, open, nl := l.i, len(l.toks), len(l.open), l.nl
	if err := l.jsxElement(); err != nil {
		l.i, l.toks, l.open, l.nl = start, l.toks[:toks], l.open[:open], nl
		l.retries++
		l.punct()
		return
	}
	l.nl = nl
	l.emit(jsElement, "")
}

// jsxName reads an element's or attribute's name.
func (l *jsLexer) jsxName() string {
	start := l.i
	for l.i < len(l.s) {
		r, n := utf8.DecodeRuneInString(l.s[l.i:])
		if !isIdentPart(r) && r != '-' && r != '.' && r != ':' {
			break
		}
		l.i += n
	}
	return l.s[start:l.i]
}

func (l *jsLexer) jsxElement() error {
	if l.nested++; l.nested > maxJSNested {
		return errJSLost
	}
	defer func() { l.nested-- }()
	l.i++ // "<"
	name := l.jsxName()
	closed, err := l.jsxAttributes()
	if err != nil || closed {
		return err
	}
	return l.jsxChildren(name)
}

// jsxAttributes reads to the end of an opening tag, and says whether the tag
// closed the element too.
func (l *jsLexer) jsxAttributes() (closed bool, err error) {
	for {
		if err := l.space(); err != nil {
			return false, err
		}
		switch {
		case l.i >= len(l.s):
			return false, errJSLost
		case strings.HasPrefix(l.s[l.i:], "/>"):
			l.i += 2
			return true, nil
		case l.s[l.i] == '>':
			l.i++
			return false, nil
		case l.s[l.i] == '{': // spread
			if err := l.inside(); err != nil {
				return false, err
			}
			continue
		}
		if l.jsxName() == "" {
			return false, errJSLost
		}
		if err := l.jsxValue(); err != nil {
			return false, err
		}
	}
}

// jsxValue reads "=" and an attribute's value, where there is one.
func (l *jsLexer) jsxValue() error {
	if err := l.space(); err != nil {
		return err
	}
	if l.i >= len(l.s) || l.s[l.i] != '=' {
		return nil
	}
	l.i++
	if err := l.space(); err != nil {
		return err
	}
	if l.i >= len(l.s) {
		return errJSLost
	}
	switch c := l.s[l.i]; c {
	case '"', '\'': // no escapes, and it may run over lines
		end := strings.IndexByte(l.s[l.i+1:], c)
		if end < 0 {
			return errJSLost
		}
		l.i += end + 2
		return nil
	case '{':
		return l.inside()
	case '<':
		return l.jsxElement()
	}
	return errJSLost
}

// jsxChildren reads the text, expressions and elements of an element, to its
// closing tag.
func (l *jsLexer) jsxChildren(name string) error {
	for l.i < len(l.s) {
		var err error
		switch {
		case strings.HasPrefix(l.s[l.i:], "</"):
			l.i += 2
			if err := l.space(); err != nil {
				return err
			}
			closing := l.jsxName()
			if err := l.space(); err != nil {
				return err
			}
			if closing != name || l.i >= len(l.s) || l.s[l.i] != '>' {
				return errJSLost
			}
			l.i++
			return nil
		case l.s[l.i] == '<':
			err = l.jsxElement()
		case l.s[l.i] == '{':
			err = l.inside()
		default:
			l.i++
		}
		if err != nil {
			return err
		}
	}
	return errJSLost
}
