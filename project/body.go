package project

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// BodyBlock is the file's body as it is to be shown under a line that says
// it is the project's text: cleaned of control and bidirectional and
// invisible characters, clipped to max bytes at a line end, and every line
// prefixed with "  | " so no line can pass for a line of the statement
// around it. An empty body gives "".
func BodyBlock(f File, max int) string {
	s := clean(f.Body)
	s = clipLines(s, max)
	s = strings.Trim(s, "\n")
	if strings.TrimSpace(s) == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = "  | " + strings.TrimRight(l, " ")
	}
	return strings.Join(lines, "\n")
}

// clean turns CRLF into LF, a tab into a space, and drops what is not
// printable text: other control characters, invalid UTF-8, the
// bidirectional controls, zero-width and byte-order characters.
func clean(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	var b strings.Builder
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		i += n
		switch {
		case r == utf8.RuneError && n == 1:
		case r == '\n':
			b.WriteByte('\n')
		case r == '\t':
			b.WriteByte(' ')
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), r == '\u2028', r == '\u2029':
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// clipLines cuts s to at most max bytes at a line end (the last newline
// within the bound); a first line longer than max is cut at a character.
func clipLines(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := s[:max]
	if s[max] == '\n' {
		return cut
	}
	if i := strings.LastIndexByte(cut, '\n'); i > 0 {
		return cut[:i]
	}
	for !utf8.ValidString(cut) && len(cut) > 0 {
		cut = cut[:len(cut)-1]
	}
	return cut
}
