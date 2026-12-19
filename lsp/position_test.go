package lsp

import "testing"

func TestUTF16Conversion(t *testing.T) {
	tests := []struct {
		name  string
		line  string
		col   int // 1-based rune column
		units int // UTF-16 offset
	}{
		{"ascii start", "hello", 1, 0},
		{"ascii middle", "hello", 3, 2},
		{"ascii end", "hello", 6, 5},
		{"accented", "café x", 6, 5},
		{"accented before", "é=1", 2, 1},
		{"cjk", "日本語x", 4, 3},
		{"emoji is two units", "a😀b", 3, 3},
		{"after two emoji", "😀😀x", 3, 4},
		{"end after emoji", "😀", 2, 2},
		{"empty line", "", 1, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := utf16Offset(tt.line, tt.col)
			if err != nil || got != tt.units {
				t.Fatalf("utf16Offset(%q, %d) = %d, %v; want %d", tt.line, tt.col, got, err, tt.units)
			}
			if back := runeColumn(tt.line, tt.units); back != tt.col {
				t.Fatalf("runeColumn(%q, %d) = %d; want %d", tt.line, tt.units, back, tt.col)
			}
		})
	}
}

func TestUTF16Edges(t *testing.T) {
	if _, err := utf16Offset("abc", 5); err == nil {
		t.Error("a column past the end was accepted")
	}
	if _, err := utf16Offset("abc", 0); err == nil {
		t.Error("column 0 was accepted")
	}
	// An offset inside a surrogate pair is the column of the pair.
	if got := runeColumn("a😀b", 2); got != 2 {
		t.Errorf("inside a pair: %d", got)
	}
	// Past the end clamps.
	if got := runeColumn("ab", 9); got != 3 {
		t.Errorf("past the end: %d", got)
	}
	if got := utf16Units("a😀日"); got != 4 {
		t.Errorf("utf16Units = %d", got)
	}
}

func TestSymbolColumn(t *testing.T) {
	tests := []struct {
		name       string
		line       string
		symbol     string
		occurrence int
		want       int
		wantErr    bool
	}{
		{"first", "x := foo(foo)", "foo", 0, 6, false},
		{"explicit first", "x := foo(foo)", "foo", 1, 6, false},
		{"second", "x := foo(foo)", "foo", 2, 10, false},
		{"after non-ascii", "é := 😀 + n", "n", 1, 10, false},
		{"overlapping", "aaa", "aa", 2, 2, false},
		{"missing", "x := 1", "foo", 1, 0, true},
		{"too many", "foo", "foo", 2, 0, true},
		{"empty symbol", "foo", "", 1, 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := symbolColumn(tt.line, tt.symbol, tt.occurrence)
			if (err != nil) != tt.wantErr || got != tt.want {
				t.Fatalf("symbolColumn = %d, %v; want %d, err %v", got, err, tt.want, tt.wantErr)
			}
		})
	}
}

func TestPlaceFile(t *testing.T) {
	tests := []struct {
		root, abs, want string
		outside         bool
	}{
		{"/w", "/w/a/b.go", "a/b.go", false},
		{"/w", "/w", ".", false},
		{"/w", "/wx/b.go", "/wx/b.go", true},
		{"/w", "/usr/lib/x.go", "/usr/lib/x.go", true},
		{"/", "/a.go", "a.go", false},
	}
	for _, tt := range tests {
		got, out := placeFile(tt.root, tt.abs)
		if got != tt.want || out != tt.outside {
			t.Errorf("placeFile(%q, %q) = %q, %v; want %q, %v", tt.root, tt.abs, got, out, tt.want, tt.outside)
		}
	}
}

func TestURIRoundTrip(t *testing.T) {
	for _, p := range []string{"/w/a.go", "/w/with space/é.go", "/w/#hash/x.go"} {
		got, ok := uriPath(fileURI(p))
		if !ok || got != p {
			t.Errorf("round trip of %q gave %q, %v", p, got, ok)
		}
	}
}

func TestClipBytes(t *testing.T) {
	tests := []struct {
		in   string
		n    int
		want string
		cut  bool
	}{
		{"abc", 5, "abc", false},
		{"abc", 2, "ab", true},
		{"aé", 2, "a", true}, // never inside a rune
		{"日本", 4, "日", true},
	}
	for _, tt := range tests {
		got, cut := clipBytes(tt.in, tt.n)
		if got != tt.want || cut != tt.cut {
			t.Errorf("clipBytes(%q, %d) = %q, %v", tt.in, tt.n, got, cut)
		}
	}
}
