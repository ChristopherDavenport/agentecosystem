package lsp

import (
	"reflect"
	"testing"
)

func textEdit(line, from, to int, text string) rawTextEdit {
	return rawTextEdit{Range: rawRange{Start: rawPosition{line, from}, End: rawPosition{line, to}}, NewText: text}
}

func TestDistinctEdits(t *testing.T) {
	a, b := textEdit(0, 2, 5, "x"), textEdit(1, 0, 1, "y")
	in := textEdit(0, 2, 2, "i")
	for _, tt := range []struct {
		name     string
		in, want []rawTextEdit
		ok       bool
	}{
		{"in order", []rawTextEdit{b, a}, []rawTextEdit{a, b}, true},
		{"twice", []rawTextEdit{a, b, a}, []rawTextEdit{a, b}, true},
		{"beside", []rawTextEdit{a, textEdit(0, 5, 6, "z")}, []rawTextEdit{a, textEdit(0, 5, 6, "z")}, true},
		{"an insert before a replacement", []rawTextEdit{a, in}, []rawTextEdit{in, a}, true},
		{"two inserts keep their order", []rawTextEdit{in, textEdit(0, 2, 2, "j")}, []rawTextEdit{in, textEdit(0, 2, 2, "j")}, true},
		{"one range twice with other text", []rawTextEdit{a, textEdit(0, 2, 5, "w")}, nil, false},
		{"overlapping", []rawTextEdit{a, textEdit(0, 4, 6, "z")}, nil, false},
		{"one inside another", []rawTextEdit{textEdit(0, 0, 9, "o"), textEdit(0, 1, 2, "p"), textEdit(0, 3, 4, "q")}, nil, false},
		{"an insert within", []rawTextEdit{a, textEdit(0, 3, 3, "k")}, nil, false},
	} {
		got, ok := distinctEdits(tt.in)
		if ok != tt.ok || !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: %+v, %v", tt.name, got, ok)
		}
	}
}

func TestRangeTextAndWordAt(t *testing.T) {
	lines := []string{"const 𝒳y = greet(1);\r", "é $a_1()"}
	span := func(l1, c1, l2, c2 int) rawRange {
		return rawRange{Start: rawPosition{l1, c1}, End: rawPosition{l2, c2}}
	}
	for _, tt := range []struct {
		name string
		r    rawRange
		want string
		ok   bool
	}{
		{"after a pair of surrogates", span(0, 12, 0, 17), "greet", true},
		{"the pair", span(0, 6, 0, 8), "𝒳", true},
		{"within the pair", span(0, 7, 0, 8), "", false},
		{"past the line", span(0, 30, 0, 31), "", false},
		{"no such line", span(5, 0, 5, 1), "", false},
		{"backwards", span(0, 5, 0, 2), "", false},
		{"two lines", span(0, 18, 1, 1), "1);\r\né", true},
	} {
		if got, ok := rangeText(lines, tt.r); got != tt.want || ok != tt.ok {
			t.Errorf("%s: %q, %v", tt.name, got, ok)
		}
	}
	for _, tt := range []struct {
		line, at int
		want     string
	}{{0, 12, "greet"}, {0, 17, "greet"}, {0, 6, "𝒳y"}, {1, 3, "$a_1"}, {0, 10, ""}} {
		if got := wordAt(lines[tt.line], tt.at); got != tt.want {
			t.Errorf("wordAt(%d, %d) = %q, want %q", tt.line, tt.at, got, tt.want)
		}
	}
}

func TestTSIsName(t *testing.T) {
	for word, want := range map[string]bool{
		"a": true, "_a1": true, "$": true, "#x": true, "é𝒳": true, "greet": true,
		"": false, "1a": false, "a b": false, "a-b": false, "class": false, "new": false, "#": false,
	} {
		if tsIsName(word) != want {
			t.Errorf("tsIsName(%q) = %v", word, !want)
		}
	}
}
