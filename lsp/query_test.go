package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChristopherDavenport/agentworkspace"

	"github.com/ChristopherDavenport/agentecosystem/lsp/internal/jsonrpc"
)

// The file the position tests use: an emoji (two UTF-16 units) before
// the symbol, so a rune column and a server offset differ by one.
const uniFile = "package a\n\nvar s = \"😀\" + Name\n"

func queryEnv(t *testing.T, opts Options, configure func(ws *fakeWS, f *fakeServer)) (*fakeWS, *Manager) {
	t.Helper()
	files := map[string]string{"u.go": uniFile, "b.go": basicFiles["b.go"], "README.md": "x\n"}
	ws := newEnv(t, files, true)
	ws.configure = func(f *fakeServer) { configure(ws, f) }
	opts.Allow = AllowAll
	return ws, newManager(t, ws, opts)
}

func loc(uri string, line, c0, c1 int) map[string]any {
	return map[string]any{"uri": uri, "range": map[string]any{
		"start": map[string]any{"line": line, "character": c0},
		"end":   map[string]any{"line": line, "character": c1},
	}}
}

func requestParams(t *testing.T, f *fakeServer, method string) map[string]json.RawMessage {
	t.Helper()
	calls := f.calls(method)
	if len(calls) != 1 {
		t.Fatalf("%s calls = %d", method, len(calls))
	}
	var p map[string]json.RawMessage
	if err := json.Unmarshal(calls[0].Params, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDefinition(t *testing.T) {
	ws, m := queryEnv(t, Options{}, func(ws *fakeWS, f *fakeServer) {
		f.on("textDocument/definition", func(context.Context, jsonRaw) (any, error) {
			return []any{loc(ws.uri("u.go"), 2, 15, 19)}, nil
		})
	})
	res, err := m.Definition(tctx(t), Position{File: "u.go", Line: 3, Symbol: "Name"})
	if err != nil || !res.Answered {
		t.Fatalf("res = %+v, %v", res, err)
	}
	want := Location{File: "u.go", Line: 3, Column: 15, EndLine: 3, EndColumn: 19, Text: `var s = "😀" + Name`}
	if len(res.Locations) != 1 || res.Locations[0] != want {
		t.Fatalf("locations = %+v, want %+v", res.Locations, want)
	}
	// The server was asked at its own offset: one more than the column.
	var pos rawPosition
	_ = json.Unmarshal(requestParams(t, ws.server(0), "textDocument/definition")["position"], &pos)
	if pos.Line != 2 || pos.Character != 15 {
		t.Fatalf("server position = %+v", pos)
	}
	// By column: the same.
	res, err = m.Definition(tctx(t), Position{File: "u.go", Line: 3, Column: 15})
	if err != nil || !res.Answered {
		t.Fatalf("res = %+v, %v", res, err)
	}
}

func TestDefinitionShapes(t *testing.T) {
	tests := []struct {
		name   string
		answer func(uri string) any
		want   int
	}{
		{"null", func(string) any { return nil }, 0},
		{"one location", func(u string) any { return loc(u, 0, 0, 7) }, 1},
		{"link", func(u string) any {
			return []any{map[string]any{"targetUri": u, "targetRange": loc(u, 0, 0, 9)["range"], "targetSelectionRange": loc(u, 2, 4, 5)["range"]}}
		}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, m := queryEnv(t, Options{}, func(ws *fakeWS, f *fakeServer) {
				f.on("textDocument/definition", func(context.Context, jsonRaw) (any, error) {
					return tt.answer(ws.uri("u.go")), nil
				})
			})
			res, err := m.Definition(tctx(t), Position{File: "u.go", Line: 3, Column: 1})
			if err != nil || !res.Answered || len(res.Locations) != tt.want {
				t.Fatalf("res = %+v, %v", res, err)
			}
		})
	}
}

func TestReferences(t *testing.T) {
	ws, m := queryEnv(t, Options{MaxLocations: 3}, func(ws *fakeWS, f *fakeServer) {
		f.on("textDocument/references", func(context.Context, jsonRaw) (any, error) {
			return []any{
				loc(ws.uri("u.go"), 2, 15, 19),
				loc(ws.uri("b.go"), 2, 5, 6),
				loc("file:///usr/lib/go/src/x.go", 9, 0, 1),
				loc(ws.uri("b.go"), 0, 0, 1),
			}, nil
		})
	})
	res, err := m.References(tctx(t), Position{File: "u.go", Line: 3, Symbol: "Name"}, true)
	if err != nil || !res.Answered {
		t.Fatalf("res = %+v, %v", res, err)
	}
	if !res.Truncated || res.More != 1 || len(res.Locations) != 3 {
		t.Fatalf("locations = %+v, truncated %v", res.Locations, res.Truncated)
	}
	if got := res.Locations[1]; got.File != "b.go" || got.Line != 3 || got.Column != 6 || got.Text != "func B() {}" {
		t.Fatalf("b.go location = %+v", got)
	}
	if got := res.Locations[2]; !got.Outside || got.File != "/usr/lib/go/src/x.go" || got.Line != 10 || got.Column != 1 {
		t.Fatalf("outside location = %+v", got)
	}
	var ctxParam struct {
		IncludeDeclaration bool `json:"includeDeclaration"`
	}
	_ = json.Unmarshal(requestParams(t, ws.server(0), "textDocument/references")["context"], &ctxParam)
	if !ctxParam.IncludeDeclaration {
		t.Fatal("includeDeclaration was not sent")
	}
}

func TestLocationTextIsClipped(t *testing.T) {
	long := "package a\n\nvar x = \"" + strings.Repeat("é", 300) + "\"\n"
	ws := newEnv(t, map[string]string{"l.go": long}, true)
	ws.configure = func(f *fakeServer) {
		f.on("textDocument/definition", func(context.Context, jsonRaw) (any, error) {
			return loc(ws.uri("l.go"), 2, 0, 3), nil
		})
	}
	m := newManager(t, ws, Options{Allow: AllowAll, MaxLineBytes: 51})
	res, err := m.Definition(tctx(t), Position{File: "l.go", Line: 3, Column: 1})
	if err != nil || len(res.Locations) != 1 {
		t.Fatalf("res = %+v, %v", res, err)
	}
	if got := res.Locations[0].Text; len(got) > 51 || !strings.HasPrefix(long[len("package a\n\n"):], got) {
		t.Fatalf("text = %q (%d bytes)", got, len(got))
	}
}

func TestHover(t *testing.T) {
	tests := []struct {
		name     string
		contents any
		max      int
		want     string
		cut      bool
	}{
		{"markup", map[string]any{"kind": "markdown", "value": "```go\nfunc A()\n```"}, 0, "```go\nfunc A()\n```", false},
		{"plain string", "just text", 0, "just text", false},
		{"marked strings", []any{map[string]any{"language": "go", "value": "func A()"}, "docs"}, 0, "func A()\n\ndocs", false},
		{"clipped", map[string]any{"kind": "plaintext", "value": strings.Repeat("é", 40)}, 11, strings.Repeat("é", 5), true},
		{"nothing", nil, 0, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, m := queryEnv(t, Options{MaxHoverBytes: tt.max}, func(ws *fakeWS, f *fakeServer) {
				f.on("textDocument/hover", func(context.Context, jsonRaw) (any, error) {
					if tt.contents == nil {
						return nil, nil
					}
					return map[string]any{"contents": tt.contents}, nil
				})
			})
			res, err := m.Hover(tctx(t), Position{File: "u.go", Line: 3, Column: 1})
			if err != nil || !res.Answered || res.Text != tt.want || res.Truncated != tt.cut {
				t.Fatalf("res = %+v, %v", res, err)
			}
		})
	}
}

func TestSymbols(t *testing.T) {
	rng := func(l int) map[string]any { return loc("", l, 0, 1)["range"].(map[string]any) }
	_, m := queryEnv(t, Options{}, func(ws *fakeWS, f *fakeServer) {
		f.on("textDocument/documentSymbol", func(context.Context, jsonRaw) (any, error) {
			return []any{
				map[string]any{"name": "T", "kind": 23, "range": rng(0), "selectionRange": rng(0), "children": []any{
					map[string]any{"name": "F", "kind": 8, "detail": "int", "range": rng(1), "selectionRange": rng(1)},
					map[string]any{"name": "M", "kind": 6, "range": rng(2), "selectionRange": rng(2)},
				}},
				map[string]any{"name": "Run", "kind": 12, "range": rng(5), "selectionRange": rng(5)},
			}, nil
		})
		f.on("workspace/symbol", func(context.Context, jsonRaw) (any, error) {
			return []any{
				map[string]any{"name": "Run", "kind": 12, "containerName": "pkg", "location": loc(ws.uri("b.go"), 4, 0, 3)},
				map[string]any{"name": "NoRange", "kind": 13, "location": map[string]any{"uri": ws.uri("u.go")}},
			}, nil
		})
	})
	res, err := m.Symbols(tctx(t), "u.go")
	if err != nil || !res.Answered {
		t.Fatalf("res = %+v, %v", res, err)
	}
	var got []string
	for _, s := range res.Symbols {
		got = append(got, s.Kind+" "+strings.TrimPrefix(s.Container+"."+s.Name, "."))
	}
	want := []string{"struct T", "field T.F", "method T.M", "function Run"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("symbols = %v, want %v", got, want)
	}
	if res.Symbols[1].Line != 2 || res.Symbols[1].Detail != "int" || res.Symbols[1].File != "u.go" {
		t.Fatalf("field = %+v", res.Symbols[1])
	}

	// Workspace symbols: the server is ready now.
	ws, err := m.WorkspaceSymbols(tctx(t), "Run")
	if err != nil || !ws.Answered || len(ws.Symbols) != 2 {
		t.Fatalf("workspace symbols = %+v, %v", ws, err)
	}
	if s := ws.Symbols[0]; s.File != "b.go" || s.Line != 5 || s.Container != "pkg" {
		t.Fatalf("symbol = %+v", s)
	}
	if s := ws.Symbols[1]; s.Line != 0 || s.File != "u.go" {
		t.Fatalf("symbol with no range = %+v", s)
	}
}

func TestWorkspaceSymbolsStartsNothing(t *testing.T) {
	ws, m := queryEnv(t, Options{}, func(*fakeWS, *fakeServer) {})
	res, err := m.WorkspaceSymbols(tctx(t), "x")
	if err != nil || res.Answered || !strings.Contains(res.Message, "no language server is running") {
		t.Fatalf("res = %+v, %v", res, err)
	}
	if ws.startCount() != 0 {
		t.Fatal("a workspace symbol query started a server")
	}
}

func TestSymbolsOfInformationForm(t *testing.T) {
	_, m := queryEnv(t, Options{}, func(ws *fakeWS, f *fakeServer) {
		f.on("textDocument/documentSymbol", func(context.Context, jsonRaw) (any, error) {
			return []any{map[string]any{"name": "A", "kind": 12, "containerName": "pkg", "location": loc(ws.uri("u.go"), 1, 0, 1)}}, nil
		})
	})
	res, err := m.Symbols(tctx(t), "u.go")
	if err != nil || len(res.Symbols) != 1 || res.Symbols[0].Container != "pkg" || res.Symbols[0].Line != 2 {
		t.Fatalf("res = %+v, %v", res, err)
	}
}

func TestRenameReturnsEditsAndWritesNothing(t *testing.T) {
	ws, m := queryEnv(t, Options{}, func(ws *fakeWS, f *fakeServer) {
		f.on("textDocument/rename", func(context.Context, jsonRaw) (any, error) {
			return map[string]any{
				"changes": map[string]any{
					ws.uri("b.go"): []any{map[string]any{"range": loc("", 2, 5, 6)["range"], "newText": "Z"}},
				},
				"documentChanges": []any{
					map[string]any{
						"textDocument": map[string]any{"uri": ws.uri("u.go"), "version": 1},
						"edits": []any{
							map[string]any{"range": loc("", 2, 15, 19)["range"], "newText": "Other"},
							map[string]any{"range": loc("", 0, 8, 9)["range"], "newText": "q"},
						},
					},
					map[string]any{"kind": "create", "uri": ws.uri("new.go")},
					map[string]any{"kind": "rename", "oldUri": ws.uri("b.go"), "newUri": ws.uri("c.go")},
					map[string]any{"kind": "delete", "uri": ws.uri("README.md")},
				},
			}, nil
		})
	})
	before := map[string]string{}
	for _, name := range []string{"u.go", "b.go", "README.md"} {
		b, err := agentworkspace.Read(ws, name, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		before[name] = string(b)
	}
	res, err := m.Rename(tctx(t), Position{File: "u.go", Line: 3, Symbol: "Name"}, "Other")
	if err != nil || !res.Answered {
		t.Fatalf("res = %+v, %v", res, err)
	}
	if len(res.Files) != 2 || res.Files[0].File != "b.go" || res.Files[1].File != "u.go" {
		t.Fatalf("files = %+v", res.Files)
	}
	if e := res.Files[0].Edits[0]; e.Line != 3 || e.Column != 6 || e.NewText != "Z" || e.OldLine != "func B() {}" {
		t.Fatalf("b.go edit = %+v", e)
	}
	u := res.Files[1].Edits
	if len(u) != 2 || u[0].Line != 1 || u[1].Line != 3 || u[1].Column != 15 || u[1].EndColumn != 19 || u[1].OldLine != `var s = "😀" + Name` {
		t.Fatalf("u.go edits = %+v", u)
	}
	wantOps := []string{"create file new.go", "rename file b.go to c.go", "delete file README.md"}
	if strings.Join(res.Unsupported, "|") != strings.Join(wantOps, "|") {
		t.Fatalf("unsupported = %v", res.Unsupported)
	}
	for name, was := range before {
		b, err := agentworkspace.Read(ws, name, 1<<20)
		if err != nil || string(b) != was {
			t.Fatalf("%s changed on disk: %q, %v", name, b, err)
		}
	}
	if _, err := fs.Stat(ws.FS(), "new.go"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("new.go: %v", err)
	}
}

func TestRenameRefused(t *testing.T) {
	_, m := queryEnv(t, Options{}, func(ws *fakeWS, f *fakeServer) {
		f.on("textDocument/rename", func(context.Context, jsonRaw) (any, error) {
			return nil, &jsonrpc.Error{Code: -32803, Message: "cannot rename this"}
		})
	})
	res, err := m.Rename(tctx(t), Position{File: "u.go", Line: 3, Symbol: "Name"}, "X")
	if err != nil || res.Answered || !strings.Contains(res.Message, "cannot rename this") {
		t.Fatalf("res = %+v, %v", res, err)
	}
}

func TestQueryProblemsAreAnswersNotErrors(t *testing.T) {
	_, m := queryEnv(t, Options{QueryTimeout: 200 * time.Millisecond}, func(ws *fakeWS, f *fakeServer) {
		f.on("textDocument/hover", func(ctx context.Context, _ jsonRaw) (any, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})
	})
	tests := []struct {
		name string
		pos  Position
		want string
	}{
		{"line past the end", Position{File: "u.go", Line: 40, Column: 1}, "has 4 lines"},
		{"line zero", Position{File: "u.go", Line: 0, Column: 1}, "line 0"},
		{"symbol missing", Position{File: "u.go", Line: 3, Symbol: "Nope"}, "is not on that line"},
		{"no column or symbol", Position{File: "u.go", Line: 3}, "column or a symbol"},
		{"column past the end", Position{File: "u.go", Line: 3, Column: 99}, "past the end"},
		{"file missing", Position{File: "gone.go", Line: 1, Column: 1}, "cannot read gone.go"},
		{"outside", Position{File: "../x.go", Line: 1, Column: 1}, "inside the workspace"},
		{"timeout", Position{File: "u.go", Line: 3, Column: 1}, "did not answer within"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := m.Hover(tctx(t), tt.pos)
			if err != nil || res.Answered || !strings.Contains(res.Message, tt.want) {
				t.Fatalf("res = %+v, %v; want message with %q", res.Meta, err, tt.want)
			}
		})
	}
	// The timed-out query left the server ready.
	if st := m.Status()[0]; st.State != StateReady {
		t.Fatalf("status = %+v", st)
	}
	res, err := m.Hover(tctx(t), Position{File: "README.md", Line: 1, Column: 1})
	if err != nil || res.Answered || len(res.Pairs) != 1 {
		t.Fatalf("an uncovered file: %+v, %v", res.Meta, err)
	}
}

func TestCallerCancelIsAnError(t *testing.T) {
	_, m := queryEnv(t, Options{}, func(ws *fakeWS, f *fakeServer) {
		f.on("textDocument/hover", func(ctx context.Context, _ jsonRaw) (any, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})
	})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := m.Hover(ctx, Position{File: "u.go", Line: 3, Column: 1}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
}

func diag(line, c0, c1, severity int, code any, msg string) map[string]any {
	return map[string]any{
		"range":    loc("", line, c0, c1)["range"],
		"severity": severity,
		"source":   "fake",
		"code":     code,
		"message":  msg,
	}
}

func TestDiagnosticsOrderAndSettle(t *testing.T) {
	one := 1
	ws, m := queryEnv(t, Options{SettleTimeout: 500 * time.Millisecond}, func(_ *fakeWS, f *fakeServer) {
		f.on("test/ping", func(context.Context, jsonRaw) (any, error) { return nil, nil })
	})
	if _, err := ping(tctx(t), m, "u.go"); err != nil {
		t.Fatal(err)
	}
	srv := ws.server(0)
	srv.publish(ws.uri("u.go"), &one,
		diag(2, 15, 19, 2, "W1", "a warning"),
		diag(0, 0, 7, 1, 12, "an error"),
		diag(1, 0, 1, 4, nil, "a hint"))
	eventually(t, "the publish", func() bool {
		s := m.list()[0]
		s.dmu.Lock()
		defer s.dmu.Unlock()
		return s.diags[ws.uri("u.go")] != nil
	})

	// Settled: nothing changed since the version answered.
	res, err := m.Diagnostics(tctx(t), "u.go")
	if err != nil || !res.Answered || !res.Settled || len(res.Unsettled) != 0 {
		t.Fatalf("res = %+v, %v", res, err)
	}
	var words []string
	for _, d := range res.Diagnostics {
		words = append(words, d.Severity)
	}
	if strings.Join(words, ",") != "error,warning,hint" || res.Total != 3 {
		t.Fatalf("diagnostics = %+v", res.Diagnostics)
	}
	if d := res.Diagnostics[0]; d.Code != "12" || d.Source != "fake" || d.Line != 1 || d.Column != 1 || d.EndColumn != 8 {
		t.Fatalf("error = %+v", d)
	}
	if d := res.Diagnostics[1]; d.Code != "W1" || d.Column != 15 || d.EndColumn != 19 {
		t.Fatalf("warning = %+v", d)
	}

	// An edit the server does not answer for: listed unsettled, not final.
	ws.write(t, "u.go", uniFile+"var more int\n")
	res, err = m.Diagnostics(tctx(t), "u.go")
	if err != nil || !res.Answered || res.Settled {
		t.Fatalf("res = %+v, %v", res, err)
	}
	if len(res.Unsettled) != 1 || res.Unsettled[0].File != "u.go" || res.Unsettled[0].Version != 2 || res.Unsettled[0].Known != 3 {
		t.Fatalf("unsettled = %+v", res.Unsettled)
	}
	if len(res.Diagnostics) != 3 {
		t.Fatalf("what is known should still be listed: %+v", res.Diagnostics)
	}

	// The answer for the new version arrives while the call waits.
	ws.write(t, "u.go", uniFile+"var more2 int\n")
	two, three := 2, 3
	go func() {
		time.Sleep(50 * time.Millisecond)
		srv.publish(ws.uri("u.go"), &two) // older than the awaited version
		time.Sleep(50 * time.Millisecond)
		srv.publish(ws.uri("u.go"), &three, diag(3, 0, 3, 1, "E", "now broken"))
	}()
	res, err = m.Diagnostics(tctx(t), "u.go")
	if err != nil || !res.Settled || len(res.Diagnostics) != 1 || res.Diagnostics[0].Message != "now broken" {
		t.Fatalf("res = %+v, %v", res, err)
	}

	// With no file: every document the ready servers hold.
	res, err = m.Diagnostics(tctx(t), "")
	if err != nil || !res.Answered || !res.Settled || len(res.Diagnostics) != 1 {
		t.Fatalf("place diagnostics = %+v, %v", res, err)
	}
}

// A command changed or removed files no query has named, and the server says nothing
// of having looked: the list waits for what it broke, or is not settled.
func TestDiagnosticsWaitForWhatACommandChanged(t *testing.T) {
	for _, tt := range []struct {
		name    string
		command func(ws *fakeWS)
		answers bool
	}{
		{"changed", func(ws *fakeWS) { ws.write(t, "b.go", "package a\n\nfunc B() int {}\n") }, true},
		{"removed", func(ws *fakeWS) { _ = os.Remove(filepath.Join(ws.dir, "b.go")) }, true},
		{"not answered", func(ws *fakeWS) { ws.write(t, "b.go", "package a\n\nfunc B() int {}\n") }, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ws, m := queryEnv(t, Options{SettleTimeout: 500 * time.Millisecond}, func(ws *fakeWS, f *fakeServer) {
				f.told = func(method string, raw jsonRaw) {
					var p docParams
					if !strings.HasPrefix(method, "textDocument/did") || json.Unmarshal(raw, &p) != nil {
						return
					}
					if v := p.TextDocument.Version; v == 1 || tt.answers {
						go func() {
							f.publish(p.TextDocument.URI, &v)
							if v > 1 {
								f.publish(ws.uri("c.go"), nil, diag(0, 0, 1, 1, "E", "broken"))
							}
						}()
					}
				}
			})
			if res, err := m.Diagnostics(tctx(t), "u.go"); err != nil || !res.Settled {
				t.Fatalf("res = %+v, %v", res, err)
			}
			tt.command(ws)
			res, err := m.Diagnostics(tctx(t), "")
			if err != nil || !res.Answered || res.Settled != tt.answers || len(res.Diagnostics) == 1 != tt.answers {
				t.Fatalf("after the command: %+v, %v", res, err)
			}
			// Asked again with nothing changed since, it sends nothing more.
			if _, err := m.Diagnostics(tctx(t), ""); err != nil {
				t.Fatal(err)
			}
			if n := len(docCalls(t, ws.server(0), "textDocument/didChange")); n != 1 {
				t.Errorf("%d documents sent again, want 1", n)
			}
		})
	}
}

func TestDiagnosticsBounds(t *testing.T) {
	one := 1
	ws, m := queryEnv(t, Options{MaxDiagnosticsPerFile: 2, MaxDiagnostics: 3, SettleTimeout: 200 * time.Millisecond}, func(_ *fakeWS, f *fakeServer) {
		f.on("test/ping", func(context.Context, jsonRaw) (any, error) { return nil, nil })
	})
	for _, f := range []string{"u.go", "b.go"} {
		if _, err := ping(tctx(t), m, f); err != nil {
			t.Fatal(err)
		}
	}
	srv := ws.server(0)
	srv.publish(ws.uri("u.go"), &one,
		diag(0, 0, 1, 2, nil, "w1"), diag(1, 0, 1, 2, nil, "w2"), diag(2, 0, 1, 2, nil, "w3"), diag(3, 0, 1, 1, nil, "e1"))
	srv.publish(ws.uri("b.go"), &one,
		diag(0, 0, 1, 1, nil, "e2"), diag(1, 0, 1, 3, nil, "i1"), diag(2, 0, 1, 2, nil, "w4"))
	eventually(t, "both publishes", func() bool {
		s := m.list()[0]
		s.dmu.Lock()
		defer s.dmu.Unlock()
		return len(s.diags) == 2
	})
	res, err := m.Diagnostics(tctx(t), "")
	if err != nil || !res.Settled {
		t.Fatalf("res = %+v, %v", res, err)
	}
	var msgs []string
	for _, d := range res.Diagnostics {
		msgs = append(msgs, d.Message)
	}
	// Errors first (b.go before u.go), then warnings; at most 2 a file
	// and 3 in all.
	if strings.Join(msgs, ",") != "e2,e1,w4" || res.Total != 7 || res.Omitted != 4 || !res.Truncated {
		t.Fatalf("msgs = %v, total %d, omitted %d", msgs, res.Total, res.Omitted)
	}
}

func TestDiagnosticsOfAnUncoveredFileAndAnOffServer(t *testing.T) {
	ws, m := queryEnv(t, Options{}, func(*fakeWS, *fakeServer) {})
	res, err := m.Diagnostics(tctx(t), "README.md")
	if err != nil || res.Answered || res.Settled || len(res.Pairs) != 1 {
		t.Fatalf("res = %+v, %v", res, err)
	}
	res, err = m.Diagnostics(tctx(t), "")
	if err != nil || res.Answered || res.Settled || ws.startCount() != 0 {
		t.Fatalf("res = %+v, %v", res, err)
	}
}

func TestRenameBoundsBeforeReadingAndClips(t *testing.T) {
	names := []string{"r1.go", "r2.go", "r3.go", "r4.go", "r5.go"}
	changes := map[string]any{}
	ws, m := queryEnv(t, Options{MaxLocations: 3, MaxEditBytes: 5}, func(ws *fakeWS, f *fakeServer) {
		for _, n := range names {
			changes[ws.uri(n)] = []any{
				map[string]any{"range": loc("", 0, 0, 1)["range"], "newText": "abcdefghij"},
				map[string]any{"range": loc("", 1, 0, 1)["range"], "newText": "k"},
			}
		}
		f.on("textDocument/rename", func(context.Context, jsonRaw) (any, error) {
			return map[string]any{
				"changes": changes,
				"documentChanges": []any{
					map[string]any{"kind": "create", "uri": "https://example.com/" + strings.Repeat("x", 500)},
				},
			}, nil
		})
	})
	res, err := m.Rename(tctx(t), Position{File: "u.go", Line: 3, Symbol: "Name"}, "X")
	if err != nil || !res.Answered || !res.Truncated {
		t.Fatalf("res = %+v, %v", res, err)
	}
	var total int
	for _, f := range res.Files {
		total += len(f.Edits)
	}
	if res.More != 7 { // ten edits in five files, three kept
		t.Fatalf("more = %d", res.More)
	}
	if total != 3 || len(res.Files) != 2 || res.Files[0].File != "r1.go" || res.Files[1].File != "r2.go" || len(res.Files[1].Edits) != 1 {
		t.Fatalf("files = %+v", res.Files)
	}
	if e := res.Files[0].Edits[0]; e.NewText != "abcde" || !e.NewTextCut {
		t.Fatalf("edit = %+v", e)
	}
	if e := res.Files[0].Edits[1]; e.NewText != "k" || e.NewTextCut {
		t.Fatalf("edit = %+v", e)
	}
	// Files past the budget were never opened.
	for _, n := range []string{"r3.go", "r4.go", "r5.go"} {
		if got := ws.opened(n); got != 0 {
			t.Errorf("%s was read %d times", n, got)
		}
	}
	if len(res.Unsupported) != 1 || len(res.Unsupported[0]) > len("create file ")+200 {
		t.Fatalf("unsupported = %q", res.Unsupported)
	}
}

func TestSymbolsMoreCountsWhatWasCut(t *testing.T) {
	rng := loc("", 0, 0, 1)["range"]
	_, m := queryEnv(t, Options{MaxLocations: 2}, func(ws *fakeWS, f *fakeServer) {
		f.on("textDocument/documentSymbol", func(context.Context, jsonRaw) (any, error) {
			return []any{
				map[string]any{"name": "T", "kind": 23, "range": rng, "selectionRange": rng, "children": []any{
					map[string]any{"name": "F", "kind": 8, "range": rng, "selectionRange": rng},
					map[string]any{"name": "G", "kind": 8, "range": rng, "selectionRange": rng},
				}},
				map[string]any{"name": "Run", "kind": 12, "range": rng, "selectionRange": rng},
			}, nil
		})
		f.on("workspace/symbol", func(context.Context, jsonRaw) (any, error) {
			return []any{
				map[string]any{"name": "A", "kind": 12, "location": loc(ws.uri("b.go"), 0, 0, 1)},
				map[string]any{"name": "B", "kind": 12, "location": loc(ws.uri("b.go"), 0, 0, 1)},
				map[string]any{"name": "C", "kind": 12, "location": loc(ws.uri("b.go"), 0, 0, 1)},
				map[string]any{"name": "D", "kind": 12, "location": loc(ws.uri("b.go"), 0, 0, 1)},
			}, nil
		})
	})
	res, err := m.Symbols(tctx(t), "u.go")
	if err != nil || !res.Truncated || res.More != 2 || len(res.Symbols) != 2 {
		t.Fatalf("res = %+v, %v", res, err)
	}
	ws, err := m.WorkspaceSymbols(tctx(t), "x")
	if err != nil || !ws.Truncated || ws.More != 2 || len(ws.Symbols) != 2 {
		t.Fatalf("ws = %+v, %v", ws, err)
	}
}
