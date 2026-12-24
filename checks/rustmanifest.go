package checks

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// What the lister of Rust's tests needs of a Cargo.toml, read with a
// scanner of as much TOML as that takes: the standard library has none.
// Everything else is passed over. The manifest is project text.

const (
	maxTomlDepth   = 16   // arrays and inline tables inside each other
	maxTomlStrings = 1000 // strings kept of one array
)

// A cargoManifest is what is read of a Cargo.toml.
type cargoManifest struct {
	hasPackage   bool
	hasProject   bool // the old name of [package]
	name         string
	autotestsOff bool // autotests is given, and is not true
	hasTest      bool // a test target is declared

	hasWorkspace     bool
	members, exclude []string
	// Given, but not in a form that is read here.
	packageUnread, workspaceUnread bool
	membersUnread, excludeUnread   bool
}

type tomlScanner struct {
	s string
	i int
}

var errToml = errors.New("it is not TOML the lister can read")

// A tomlValue is a value as far as the lister looks at it.
type tomlValue struct {
	isString, isTrue bool
	str              string
	isStrings        bool // an array of strings alone
	strings          []string
}

func parseCargoManifest(src []byte) (cargoManifest, error) {
	var m cargoManifest
	if !utf8.Valid(src) {
		return m, errToml
	}
	t := &tomlScanner{s: strings.TrimPrefix(string(src), "\uFEFF")}
	var table []string
	for {
		t.blank()
		if t.i >= len(t.s) {
			return m, nil
		}
		if t.eat("[") {
			array := t.eat("[")
			t.space()
			key, err := t.key()
			if err != nil {
				return m, err
			}
			t.space()
			if !t.eat("]") || array && !t.eat("]") {
				return m, errToml
			}
			if err := t.endLine(); err != nil {
				return m, err
			}
			table = key
			m.sawTable(key)
			continue
		}
		key, err := t.key()
		if err != nil {
			return m, err
		}
		t.space()
		if !t.eat("=") {
			return m, errToml
		}
		t.space()
		v, err := t.value(0)
		if err != nil {
			return m, err
		}
		if err := t.endLine(); err != nil {
			return m, err
		}
		m.set(slices.Concat(table, key), v)
	}
}

// sawTable notes which of the parts needed a table header or a key is of.
func (m *cargoManifest) sawTable(key []string) {
	switch key[0] {
	case "package":
		m.hasPackage = true
	case "project":
		m.hasProject = true
	case "test":
		m.hasTest = true
	case "workspace":
		m.hasWorkspace = true
	}
}

func (m *cargoManifest) set(key []string, v tomlValue) {
	m.sawTable(key)
	if len(key) == 1 {
		// The whole table as an inline table is not read.
		switch key[0] {
		case "package":
			m.packageUnread = true
		case "workspace":
			m.workspaceUnread = true
		}
		return
	}
	if len(key) != 2 {
		return
	}
	switch key[0] + "." + key[1] {
	case "package.name":
		if v.isString {
			m.name = v.str
		}
	case "package.autotests":
		m.autotestsOff = !v.isTrue
	case "workspace.members":
		m.members, m.membersUnread = v.strings, !v.isStrings
	case "workspace.exclude":
		m.exclude, m.excludeUnread = v.strings, !v.isStrings
	}
}

func (t *tomlScanner) eat(prefix string) bool {
	if strings.HasPrefix(t.s[t.i:], prefix) {
		t.i += len(prefix)
		return true
	}
	return false
}

// space passes over the space within a line.
func (t *tomlScanner) space() {
	for t.i < len(t.s) && (t.s[t.i] == ' ' || t.s[t.i] == '\t' || t.s[t.i] == '\r') {
		t.i++
	}
}

func (t *tomlScanner) comment() {
	if t.i < len(t.s) && t.s[t.i] == '#' {
		if n := strings.IndexByte(t.s[t.i:], '\n'); n >= 0 {
			t.i += n
		} else {
			t.i = len(t.s)
		}
	}
}

// blank passes over space, comments and line ends.
func (t *tomlScanner) blank() {
	for {
		t.space()
		t.comment()
		if !t.eat("\n") {
			return
		}
	}
}

func (t *tomlScanner) endLine() error {
	t.space()
	t.comment()
	if t.i < len(t.s) && !t.eat("\n") {
		return errToml
	}
	return nil
}

// key reads a bare, quoted or dotted key.
func (t *tomlScanner) key() ([]string, error) {
	var parts []string
	for {
		t.space()
		var part string
		if t.i < len(t.s) && (t.s[t.i] == '"' || t.s[t.i] == '\'') {
			s, err := t.str()
			if err != nil {
				return nil, err
			}
			part = s
		} else {
			start := t.i
			for t.i < len(t.s) && isBareKeyByte(t.s[t.i]) {
				t.i++
			}
			if part = t.s[start:t.i]; part == "" {
				return nil, errToml
			}
		}
		if parts = append(parts, part); len(parts) > maxTomlDepth {
			return nil, errToml
		}
		t.space()
		if !t.eat(".") {
			return parts, nil
		}
	}
}

func isBareKeyByte(c byte) bool {
	return c == '_' || c == '-' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func (t *tomlScanner) value(depth int) (tomlValue, error) {
	var v tomlValue
	if t.i >= len(t.s) || depth > maxTomlDepth {
		return v, errToml
	}
	switch t.s[t.i] {
	case '"', '\'':
		s, err := t.str()
		return tomlValue{isString: true, str: s}, err
	case '{':
		return v, t.skipInline()
	case '[':
		t.i++
		v.isStrings = true
		for {
			t.blank()
			if t.eat("]") {
				return v, nil
			}
			e, err := t.value(depth + 1)
			if err != nil {
				return v, err
			}
			if !e.isString || len(v.strings) >= maxTomlStrings {
				v.isStrings = false
			} else {
				v.strings = append(v.strings, e.str)
			}
			t.blank()
			if !t.eat(",") {
				if !t.eat("]") {
					return v, errToml
				}
				return v, nil
			}
		}
	}
	// A boolean, number or date: to the end of what holds it.
	n := strings.IndexAny(t.s[t.i:], "\n,]}#")
	if n < 0 {
		n = len(t.s) - t.i
	}
	bare := strings.TrimSpace(t.s[t.i : t.i+n])
	if bare == "" {
		return v, errToml
	}
	t.i += n
	v.isTrue = bare == "true"
	return v, nil
}

// skipInline passes over an inline table, with what is in it.
func (t *tomlScanner) skipInline() error {
	depth := 0
	for t.i < len(t.s) {
		switch t.s[t.i] {
		case '"', '\'':
			if _, err := t.str(); err != nil {
				return err
			}
			continue
		case '#':
			t.comment()
			continue
		case '{', '[':
			depth++
		case '}', ']':
			depth--
		}
		t.i++
		if depth == 0 {
			return nil
		}
	}
	return errToml
}

// str reads a string of any of the four kinds. What a multi-line one holds
// is not needed, so it is passed over and reads as "".
func (t *tomlScanner) str() (string, error) {
	quote := t.s[t.i]
	escapes := quote == '"'
	if long := strings.Repeat(string(quote), 3); t.eat(long) {
		for t.i < len(t.s) {
			if escapes && t.s[t.i] == '\\' {
				t.i += 2
				continue
			}
			if t.eat(long) {
				// Up to two more quotes are the string's last characters.
				for range 2 {
					t.eat(string(quote))
				}
				return "", nil
			}
			t.i++
		}
		return "", errToml
	}
	t.i++
	var b strings.Builder
	for t.i < len(t.s) {
		c := t.s[t.i]
		t.i++
		switch {
		case c == quote:
			return b.String(), nil
		case c == '\n':
			return "", errToml
		case c == '\\' && escapes:
			r, err := t.escape()
			if err != nil {
				return "", err
			}
			b.WriteRune(r)
		default:
			b.WriteByte(c)
		}
	}
	return "", errToml
}

// escape reads what follows a backslash in a basic string.
func (t *tomlScanner) escape() (rune, error) {
	if t.i >= len(t.s) {
		return 0, errToml
	}
	c := t.s[t.i]
	t.i++
	digits := 0
	switch c {
	case 'b':
		return '\b', nil
	case 't':
		return '\t', nil
	case 'n':
		return '\n', nil
	case 'f':
		return '\f', nil
	case 'r':
		return '\r', nil
	case 'e':
		return 0x1b, nil
	case '"', '\\':
		return rune(c), nil
	case 'x':
		digits = 2
	case 'u':
		digits = 4
	case 'U':
		digits = 8
	default:
		return 0, errToml
	}
	if t.i+digits > len(t.s) {
		return 0, errToml
	}
	n, err := strconv.ParseUint(t.s[t.i:t.i+digits], 16, 32)
	if err != nil || !utf8.ValidRune(rune(n)) {
		return 0, errToml
	}
	t.i += digits
	return rune(n), nil
}
