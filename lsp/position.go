package lsp

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// utf16Units returns how many UTF-16 code units the runes of s take.
func utf16Units(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// utf16Offset returns the UTF-16 offset of a 1-based rune column on a
// line. The column just past the last rune is allowed.
func utf16Offset(line string, col int) (int, error) {
	if col < 1 {
		return 0, fmt.Errorf("column %d is before the start of the line", col)
	}
	units, i := 0, 1
	for _, r := range line {
		if i == col {
			return units, nil
		}
		units += utf16.RuneLen(r)
		i++
	}
	if i == col {
		return units, nil
	}
	return 0, fmt.Errorf("column %d is past the end of a line of %d characters", col, i-1)
}

// runeColumn returns the 1-based rune column of a UTF-16 offset on a
// line. An offset inside a surrogate pair is the column of the pair; one
// past the end is the column after the last rune.
func runeColumn(line string, units int) int {
	u, col := 0, 1
	for _, r := range line {
		n := utf16.RuneLen(r)
		if u+n > units {
			return col
		}
		u += n
		col++
	}
	return col
}

// symbolColumn returns the 1-based rune column where the occurrence'th
// (1-based; 0 means the first) occurrence of symbol starts on the line.
func symbolColumn(line, symbol string, occurrence int) (int, error) {
	if symbol == "" {
		return 0, errors.New("no symbol to look for")
	}
	if occurrence < 1 {
		occurrence = 1
	}
	at := 0
	for n := 1; ; n++ {
		i := strings.Index(line[at:], symbol)
		if i < 0 {
			if n == 1 {
				return 0, fmt.Errorf("%q is not on that line", symbol)
			}
			return 0, fmt.Errorf("%q occurs %d times on that line, not %d", symbol, n-1, occurrence)
		}
		start := at + i
		if n == occurrence {
			return utf8.RuneCountInString(line[:start]) + 1, nil
		}
		_, size := utf8.DecodeRuneInString(line[start:])
		at = start + size
	}
}

// splitLines splits text into lines at \n, \r\n and a lone \r, as the
// protocol does.
func splitLines(text string) []string {
	if !strings.ContainsAny(text, "\r") {
		return strings.Split(text, "\n")
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return strings.Split(text, "\n")
}

// clipBytes cuts s to at most n bytes at a rune boundary and says
// whether it cut.
func clipBytes(s string, n int) (string, bool) {
	if len(s) <= n {
		return s, false
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n], true
}

// fileURI is the URI of a path in the place.
func fileURI(abs string) string {
	return (&url.URL{Scheme: "file", Path: abs}).String()
}

// uriPath is the path a file URI names.
func uriPath(uri string) (string, bool) {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" {
		return "", false
	}
	return u.Path, true
}

// placeFile names a file from a server as the place sees it: relative to
// the workspace root when it is inside, the absolute path when not.
func placeFile(root, abs string) (name string, outside bool) {
	root = path.Clean(root)
	abs = path.Clean(abs)
	if abs == root {
		return ".", false
	}
	prefix := root
	if prefix != "/" {
		prefix += "/"
	}
	if rest, ok := strings.CutPrefix(abs, prefix); ok {
		return rest, false
	}
	return abs, true
}

// matchGlob reports whether name matches the pattern. A "**" segment
// matches any number of directories; "{a,b}" alternates; the other
// segments are matched as path.Match does.
func matchGlob(pattern, name string) bool {
	for _, p := range expandBraces(pattern) {
		if matchSegments(strings.Split(p, "/"), strings.Split(name, "/")) {
			return true
		}
	}
	return false
}

func expandBraces(p string) []string {
	open := strings.IndexByte(p, '{')
	if open < 0 {
		return []string{p}
	}
	depth, end := 0, -1
	for i := open; i < len(p); i++ {
		switch p[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				end = i
			}
		}
		if end >= 0 {
			break
		}
	}
	if end < 0 {
		return []string{p}
	}
	var alts []string
	depth, start := 0, open+1
	for i := open + 1; i < end; i++ {
		switch p[i] {
		case '{':
			depth++
		case '}':
			depth--
		case ',':
			if depth == 0 {
				alts = append(alts, p[start:i])
				start = i + 1
			}
		}
	}
	alts = append(alts, p[start:end])
	var out []string
	for _, a := range alts {
		out = append(out, expandBraces(p[:open]+a+p[end+1:])...)
	}
	return out
}

func matchSegments(pat, name []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			for len(pat) > 1 && pat[1] == "**" {
				pat = pat[1:]
			}
			for i := 0; i <= len(name); i++ {
				if matchSegments(pat[1:], name[i:]) {
					return true
				}
			}
			return false
		}
		if len(name) == 0 {
			return false
		}
		if ok, err := path.Match(pat[0], name[0]); err != nil || !ok {
			return false
		}
		pat, name = pat[1:], name[1:]
	}
	return len(name) == 0
}
