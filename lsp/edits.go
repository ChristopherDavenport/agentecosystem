package lsp

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// What a server says to change is checked before it is passed on: an edit
// applied where it does not fit corrupts the file.

// distinctEdits puts one file's edits in order and drops those given twice,
// as typescript-language-server gives the one of `export { a as b } from`.
// ok is false when two of those left overlap.
func distinctEdits(edits []rawTextEdit) (out []rawTextEdit, ok bool) {
	sorted := slices.Clone(edits)
	before := func(a, b rawPosition) int {
		if a.Line != b.Line {
			return a.Line - b.Line
		}
		return a.Character - b.Character
	}
	// Stably: inserts at one place apply in the order given.
	slices.SortStableFunc(sorted, func(a, b rawTextEdit) int {
		if d := before(a.Range.Start, b.Range.Start); d != 0 {
			return d
		}
		return before(a.Range.End, b.Range.End)
	})
	seen := map[rawTextEdit]bool{}
	var end rawPosition // the furthest any edit so far reaches
	for _, e := range sorted {
		if seen[e] {
			continue
		}
		seen[e] = true
		if len(out) > 0 && before(e.Range.Start, end) < 0 {
			return nil, false
		}
		if before(e.Range.End, end) > 0 {
			end = e.Range.End
		}
		out = append(out, e)
	}
	return out, true
}

// byteOffset is where an offset in UTF-16 units lies in a line.
func byteOffset(line string, units int) (int, bool) {
	n := 0
	for i, r := range line {
		if n >= units {
			return i, n == units
		}
		n += max(1, utf16Len(r))
	}
	return len(line), n == units
}

func utf16Len(r rune) int {
	if r >= 0x10000 {
		return 2
	}
	return 1
}

// rangeText is what a range of a file's lines holds; false when the file
// has no such range.
func rangeText(lines []string, r rawRange) (string, bool) {
	a, b := r.Start, r.End
	if a.Line < 0 || b.Line >= len(lines) || a.Line > b.Line {
		return "", false
	}
	from, ok1 := byteOffset(strings.TrimRight(lines[a.Line], "\r"), a.Character)
	to, ok2 := byteOffset(strings.TrimRight(lines[b.Line], "\r"), b.Character)
	switch {
	case !ok1 || !ok2 || a.Line == b.Line && from > to:
		return "", false
	case a.Line == b.Line:
		return lines[a.Line][from:to], true
	}
	parts := append([]string{lines[a.Line][from:]}, lines[a.Line+1:b.Line]...)
	return strings.Join(append(parts, lines[b.Line][:to]), "\n"), true
}

func isNameRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '$' ||
		unicode.In(r, unicode.Mn, unicode.Mc, unicode.Pc) || r == '\u200c' || r == '\u200d'
}

// wordAt is the name that holds, or ends at, an offset of a line; empty when
// there is none.
func wordAt(line string, units int) string {
	at, _ := byteOffset(line, units)
	start, end := at, at
	for start > 0 {
		r, n := utf8.DecodeLastRuneInString(line[:start])
		if !isNameRune(r) {
			break
		}
		start -= n
	}
	for end < len(line) {
		r, n := utf8.DecodeRuneInString(line[end:])
		if !isNameRune(r) {
			break
		}
		end += n
	}
	return line[start:end]
}
