package lsp

import (
	"context"
	"testing"
)

// No answer is marked short or behind without a word of why.
func TestBehindAndTruncatedHaveAMessage(t *testing.T) {
	for _, tt := range []struct {
		name string
		meta Meta
		want string
	}{
		{"neither", Meta{}, ""},
		{"behind", Meta{Behind: true}, "the language server may not have seen the latest changes"},
		{"truncated", Meta{Truncated: true}, "the answer was cut to a bound and does not hold everything"},
		{"both", Meta{Behind: true, Truncated: true}, "the language server may not have seen the latest changes; the answer was cut to a bound and does not hold everything"},
		{"already said", Meta{Truncated: true, Message: "why"}, "why"},
	} {
		tt.meta.explain()
		if tt.meta.Message != tt.want {
			t.Errorf("%s: message = %q, want %q", tt.name, tt.meta.Message, tt.want)
		}
	}

	// Through the queries: without git an answer is behind, and past a
	// bound it is truncated.
	for _, git := range []bool{false, true} {
		ws := newEnv(t, map[string]string{"a.go": "package a\n"}, git)
		ws.configure = func(f *fakeServer) {
			f.on("textDocument/definition", func(context.Context, jsonRaw) (any, error) {
				at := map[string]any{"uri": fileURI(ws.Root() + "/a.go"), "range": rawRange{}}
				return []any{at, at}, nil
			})
		}
		m := newManager(t, ws, Options{Allow: AllowAll, MaxLocations: 1}, goPair)
		res, err := m.Definition(tctx(t), Position{File: "a.go", Line: 1, Column: 1})
		if err != nil || !res.Answered || !res.Truncated || res.Behind == git || res.Message == "" {
			t.Errorf("git %v: definition = %+v, %v", git, res.Meta, err)
		}
		diags, err := m.Diagnostics(tctx(t), "a.go")
		if err != nil || (diags.Behind || diags.Truncated) && diags.Message == "" {
			t.Errorf("git %v: diagnostics = %+v, %v", git, diags.Meta, err)
		}
	}
}
