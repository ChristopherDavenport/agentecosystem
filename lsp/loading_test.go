package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChristopherDavenport/agentecosystem/lsp/internal/jsonrpc"
)

var waitingPair = Pair{
	Ecosystem:             "go",
	Command:               []string{"gopls"},
	Globs:                 []string{"**/*.go"},
	LanguageID:            "go",
	AwaitQuiescent:        true,
	InitializationOptions: json.RawMessage(`{"checkOnSave":false}`),
}

// loadingEnv is a place with a waiting pair and a server that answers
// definition with one location in b.go. The query bound passes only when
// the test sends on expire, which one running query takes.
type loadingEnv struct {
	t      *testing.T
	ws     *fakeWS
	m      *Manager
	expire chan time.Time
}

func newLoadingEnv(t *testing.T, opts Options, configure func(ws *fakeWS, f *fakeServer), pairs ...Pair) *loadingEnv {
	t.Helper()
	e := &loadingEnv{t: t, ws: newEnv(t, basicFiles, true), expire: make(chan time.Time)}
	e.ws.configure = func(f *fakeServer) {
		f.on("textDocument/definition", func(context.Context, jsonRaw) (any, error) {
			return loc(e.ws.uri("b.go"), 2, 5, 6), nil
		})
		if configure != nil {
			configure(e.ws, f)
		}
	}
	opts.Allow = AllowAll
	opts.QueryTimeout = time.Hour
	opts.after = func(d time.Duration) <-chan time.Time {
		if d == time.Hour {
			return e.expire
		}
		return time.After(d)
	}
	if pairs == nil {
		pairs = []Pair{waitingPair}
	}
	e.m = newManager(t, e.ws, opts, pairs...)
	return e
}

// pass makes the bound of a running query pass.
func (e *loadingEnv) pass() {
	e.t.Helper()
	select {
	case e.expire <- time.Time{}:
	case <-time.After(testWait):
		e.t.Fatal("no query has a bound that can pass")
	}
}

// start starts the server and returns it, having said nothing yet.
func (e *loadingEnv) start() *fakeServer {
	e.t.Helper()
	res, err := e.m.Start(tctx(e.t), "go", "")
	if err != nil || res.Status.State != StateReady {
		e.t.Fatalf("start = %+v, %v", res, err)
	}
	return e.ws.server(0)
}

// say sends a status and waits until the manager has it.
func (e *loadingEnv) say(quiescent bool, health, message string) {
	e.t.Helper()
	s := e.m.list()[0]
	s.mu.Lock()
	l := s.load
	s.mu.Unlock()
	l.mu.Lock()
	changed := l.changed
	l.mu.Unlock()
	e.ws.server(0).status(quiescent, health, message)
	select {
	case <-changed:
	case <-time.After(testWait):
		e.t.Fatal("the status did not arrive")
	}
}

type answered struct {
	res LocationsResult
	err error
}

func (e *loadingEnv) define(ctx context.Context) <-chan answered {
	ch := make(chan answered, 1)
	go func() {
		res, err := e.m.Definition(ctx, Position{File: "a.go", Line: 3, Column: 6})
		ch <- answered{res, err}
	}()
	return ch
}

// waiting returns once a query has sent its file and, since the server is
// loading, cannot go on.
func (e *loadingEnv) waiting(ch <-chan answered) {
	e.t.Helper()
	f := e.ws.server(0)
	eventually(e.t, "didOpen", func() bool { return len(f.calls("textDocument/didOpen")) > 0 })
	select {
	case a := <-ch:
		e.t.Fatalf("the query did not wait: %+v, %v", a.res, a.err)
	case <-time.After(20 * time.Millisecond):
	}
	if n := len(f.calls("textDocument/definition")); n != 0 {
		e.t.Fatalf("asked %d times while loading", n)
	}
}

func got(t *testing.T, ch <-chan answered) LocationsResult {
	t.Helper()
	select {
	case a := <-ch:
		if a.err != nil {
			t.Fatalf("query: %v", a.err)
		}
		return a.res
	case <-time.After(testWait):
		t.Fatal("the query did not return")
		return LocationsResult{}
	}
}

func wantAnswer(t *testing.T, res LocationsResult) {
	t.Helper()
	if !res.Answered || len(res.Locations) != 1 || res.Locations[0].File != "b.go" {
		t.Fatalf("res = %+v", res)
	}
}

func wantUnanswered(t *testing.T, res LocationsResult, words string) {
	t.Helper()
	if res.Answered || len(res.Locations) != 0 || !strings.Contains(res.Message, words) {
		t.Fatalf("res = %+v, want unanswered with %q", res, words)
	}
}

func TestLoadingBoundPasses(t *testing.T) {
	tests := []struct {
		name  string
		say   bool // whether the server says it is loading, or nothing
		words string
	}{
		{"never any status", false, "has not said that it loaded the project; ask again"},
		{"loading", true, "still loading the project; ask again"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newLoadingEnv(t, Options{}, nil)
			e.start()
			if tt.say {
				e.say(false, "ok", "")
			}
			ch := e.define(tctx(t))
			e.waiting(ch)
			// Nothing else waits on the query that waits.
			if st := e.m.Status()[0]; st.State != StateReady {
				t.Fatalf("status = %+v", st)
			}
			e.pass()
			res := got(t, ch)
			wantUnanswered(t, res, tt.words)
			if res.State != StateReady || res.Server.State != StateReady || res.Server.Starts != 1 {
				t.Fatalf("meta = %+v", res.Meta)
			}
			e.say(true, "ok", "")
			wantAnswer(t, got(t, e.define(tctx(t))))
		})
	}
}

func TestLoadingEndsLate(t *testing.T) {
	e := newLoadingEnv(t, Options{}, nil)
	f := e.start()
	ch := e.define(tctx(t))
	e.waiting(ch)
	f.status(false, "ok", "")
	f.status(true, "ok", "")
	wantAnswer(t, got(t, ch))

	// A reload later on: the next query waits again.
	e.say(false, "ok", "")
	ch = e.define(tctx(t))
	select {
	case a := <-ch:
		t.Fatalf("the query did not wait for the reload: %+v", a.res)
	case <-time.After(50 * time.Millisecond):
	}
	if n := len(f.calls("textDocument/definition")); n != 1 {
		t.Fatalf("definition calls = %d", n)
	}
	f.status(true, "ok", "")
	wantAnswer(t, got(t, ch))
}

// The server's answer to the question it is asked first, and whether it
// begins to load again before answering, as rust-analyzer does when a
// change it has not yet taken up makes it reload.
func TestLoadingAsksAgain(t *testing.T) {
	gone := &jsonrpc.Error{Code: codeContentModified, Message: "content modified"}
	cancelled := &jsonrpc.Error{Code: codeServerCancelled, Message: "server cancelled the request"}
	tests := []struct {
		name    string
		reloads int     // the calls before which the server says it loads
		errs    []error // the errors of the first calls
		calls   int
		words   string // of the message when unanswered
	}{
		{name: "content modified once", errs: []error{gone}, calls: 2},
		{name: "server cancelled once", errs: []error{cancelled}, calls: 2},
		{name: "content modified twice", errs: []error{gone, gone}, calls: 2, words: "ask again"},
		{name: "reload during the query", reloads: 1, calls: 2},
		{name: "reload during both", reloads: 2, calls: 2, words: "still loading"},
		{name: "reload and content modified", reloads: 1, errs: []error{gone}, calls: 2},
		{name: "another error is not asked again", errs: []error{&jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "boom"}}, calls: 1, words: "returned an error: boom"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var n atomic.Int32
			e := newLoadingEnv(t, Options{}, func(ws *fakeWS, f *fakeServer) {
				f.on("textDocument/definition", func(context.Context, jsonRaw) (any, error) {
					i := int(n.Add(1)) - 1
					if i < tt.reloads {
						f.status(false, "ok", "")
						go func() {
							time.Sleep(10 * time.Millisecond)
							f.status(true, "ok", "")
						}()
					}
					if i < len(tt.errs) {
						return nil, tt.errs[i]
					}
					return loc(ws.uri("b.go"), 2, 5, 6), nil
				})
			})
			e.start()
			e.say(true, "ok", "")
			res := got(t, e.define(tctx(t)))
			if tt.words == "" {
				wantAnswer(t, res)
			} else {
				wantUnanswered(t, res, tt.words)
			}
			if int(n.Load()) != tt.calls || res.Server.State != StateReady {
				t.Fatalf("calls = %d, want %d; %+v", n.Load(), tt.calls, res.Server)
			}
		})
	}
}

func TestLoadingHealth(t *testing.T) {
	tests := []struct {
		name, health, message, want string
	}{
		{name: "ok", health: "ok"},
		{name: "a warning is not said beside an answer that holds something", health: "warning", message: "proc macros are off"},
		{name: "error", health: "error", message: "cargo metadata failed", want: "reports an error, so the answer may be incomplete: cargo metadata failed"},
		{name: "a long error is clipped", health: "error", message: strings.Repeat("x", 100), want: ": " + strings.Repeat("x", 40) + "..."},
		{name: "an error is said on one line", health: "error", message: "no:\n\n  metadata", want: ": no: metadata"},
		{name: "an error with no text", health: "error", want: "so the answer may be incomplete"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newLoadingEnv(t, Options{MaxFailureBytes: 40}, nil)
			e.start()
			e.say(true, tt.health, tt.message)
			res := got(t, e.define(tctx(t)))
			wantAnswer(t, res)
			if tt.want == "" && res.Message != "" || !strings.HasSuffix(res.Message, tt.want) {
				t.Fatalf("message = %q, want %q", res.Message, tt.want)
			}
		})
	}
}

// A warning is said beside an answer that holds nothing, beside a refused
// rename and beside every list of diagnostics, on one line and clipped.
func TestLoadingWarning(t *testing.T) {
	const warned = "loaded the project with a warning, so problems may be missed and symbols may not be found: "
	long := "no crate\nsearched:\n\n  " + strings.Repeat("x", 500)
	clipped := ("no crate searched: " + strings.Repeat("x", 500))[:maxNoteBytes] + "..."
	where := map[string]any{"start": map[string]any{"line": 2, "character": 5}, "end": map[string]any{"line": 2, "character": 6}}
	symbol := func(uri string) []any {
		return []any{map[string]any{"name": "A", "kind": 12, "range": where, "location": map[string]any{"uri": uri, "range": where}}}
	}
	at := Position{File: "a.go", Line: 3, Column: 6}
	definition := func(ctx context.Context, m *Manager) (Meta, error) {
		r, err := m.Definition(ctx, at)
		return r.Meta, err
	}
	references := func(ctx context.Context, m *Manager) (Meta, error) {
		r, err := m.References(ctx, at, true)
		return r.Meta, err
	}
	hover := func(ctx context.Context, m *Manager) (Meta, error) {
		r, err := m.Hover(ctx, at)
		return r.Meta, err
	}
	symbols := func(ctx context.Context, m *Manager) (Meta, error) {
		r, err := m.Symbols(ctx, "a.go")
		return r.Meta, err
	}
	workspaceSymbols := func(ctx context.Context, m *Manager) (Meta, error) {
		r, err := m.WorkspaceSymbols(ctx, "A")
		return r.Meta, err
	}
	rename := func(ctx context.Context, m *Manager) (Meta, error) {
		r, err := m.Rename(ctx, at, "C")
		return r.Meta, err
	}
	diagnostics := func(ctx context.Context, m *Manager) (Meta, error) {
		r, err := m.Diagnostics(ctx, "a.go")
		return r.Meta, err
	}
	everyDiagnostics := func(ctx context.Context, m *Manager) (Meta, error) {
		r, err := m.Diagnostics(ctx, "")
		return r.Meta, err
	}
	nothing := func(string) (any, error) { return nil, nil }
	tests := []struct {
		name     string
		method   string
		answer   func(uri string) (any, error)
		ask      func(context.Context, *Manager) (Meta, error)
		answered bool
		warned   bool
	}{
		{"no definition", "textDocument/definition", nothing, definition, true, true},
		{"a definition", "textDocument/definition", func(u string) (any, error) { return loc(u, 2, 5, 6), nil }, definition, true, false},
		{"no references", "textDocument/references", nothing, references, true, true},
		{"empty hover", "textDocument/hover", nothing, hover, true, true},
		{"a hover", "textDocument/hover", func(string) (any, error) { return map[string]any{"contents": "func A()"}, nil }, hover, true, false},
		{"no symbols", "textDocument/documentSymbol", nothing, symbols, true, true},
		{"symbols", "textDocument/documentSymbol", func(u string) (any, error) { return symbol(u), nil }, symbols, true, false},
		{"no workspace symbols", "workspace/symbol", nothing, workspaceSymbols, true, true},
		{"workspace symbols", "workspace/symbol", func(u string) (any, error) { return symbol(u), nil }, workspaceSymbols, true, false},
		{"a rename answered null", "textDocument/rename", nothing, rename, false, true},
		{"a rename answered with an error", "textDocument/rename", func(string) (any, error) {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "No references found at position"}
		}, rename, false, true},
		{"a rename with no edits", "textDocument/rename", func(string) (any, error) { return map[string]any{}, nil }, rename, true, true},
		{"a rename", "textDocument/rename", func(u string) (any, error) {
			return map[string]any{"changes": map[string]any{u: []any{map[string]any{"range": where, "newText": "C"}}}}, nil
		}, rename, true, false},
		{"no diagnostics", "textDocument/diagnostic", func(string) (any, error) { return full(), nil }, diagnostics, true, true},
		{"diagnostics", "textDocument/diagnostic", func(string) (any, error) { return full("bad"), nil }, diagnostics, true, true},
		{"diagnostics of every document", "textDocument/diagnostic", func(string) (any, error) { return full(), nil }, everyDiagnostics, true, true},
		{"another error is not doubted", "textDocument/definition", func(string) (any, error) {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "boom"}
		}, definition, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newLoadingEnv(t, Options{}, func(ws *fakeWS, f *fakeServer) {
				pulling(func(*fakeServer, int) (any, error) { return full(), nil })(ws, f)
				f.on(tt.method, func(context.Context, jsonRaw) (any, error) { return tt.answer(ws.uri("a.go")) })
			})
			e.start()
			e.say(true, "warning", long)
			meta, err := tt.ask(tctx(t), e.m)
			if err != nil || meta.Answered != tt.answered {
				t.Fatalf("meta = %+v, %v", meta, err)
			}
			if tt.warned && !strings.HasSuffix(meta.Message, warned+clipped) || !tt.warned && strings.Contains(meta.Message, "warning") {
				t.Fatalf("message = %q", meta.Message)
			}
			// A refusal's own words stay in front of the warning.
			if !tt.answered && strings.HasPrefix(meta.Message, "the go language server (gopls) in the workspace root loaded") {
				t.Fatalf("message = %q", meta.Message)
			}
		})
	}
}

// A warning with no text says nothing.
func TestLoadingWarningWithoutMessage(t *testing.T) {
	e := newLoadingEnv(t, Options{}, func(_ *fakeWS, f *fakeServer) {
		f.on("textDocument/definition", func(context.Context, jsonRaw) (any, error) { return nil, nil })
	})
	e.start()
	e.say(true, "warning", " \n ")
	res := got(t, e.define(tctx(t)))
	if !res.Answered || res.Message != "" {
		t.Fatalf("res = %+v", res)
	}
}

// A message already on the answer is kept beside the server's.
func TestLoadingHealthJoinsMessage(t *testing.T) {
	other := waitingPair
	other.Ecosystem, other.Globs = "other", []string{"**/*.md"}
	e := newLoadingEnv(t, Options{MaxRunning: 1}, nil, waitingPair, other)
	if _, err := e.m.Start(tctx(t), "other", ""); err != nil {
		t.Fatal(err)
	}
	ch := e.define(tctx(t))
	eventually(t, "the second server", func() bool { return e.ws.startCount() == 2 && e.m.Status()[0].State == StateReady })
	e.ws.server(1).status(true, "error", "no metadata")
	res := got(t, ch)
	wantAnswer(t, res)
	if !strings.HasPrefix(res.Message, "stopped other to start go") || !strings.HasSuffix(res.Message, "incomplete: no metadata") {
		t.Fatalf("message = %q", res.Message)
	}
}

func TestLoadingWaitEnds(t *testing.T) {
	tests := []struct {
		name  string
		end   func(t *testing.T, e *loadingEnv)
		words string
	}{
		{"stop", func(t *testing.T, e *loadingEnv) {
			if _, err := e.m.Stop(tctx(t), "go", ""); err != nil {
				t.Error(err)
			}
		}, "stopped or restarted"},
		{"close", func(t *testing.T, e *loadingEnv) {
			if err := e.m.Close(); err != nil {
				t.Error(err)
			}
		}, "stopped or restarted"},
		{"close of a server that does not answer shutdown", func(t *testing.T, e *loadingEnv) {
			release := make(chan struct{})
			e.ws.server(0).on("shutdown", func(context.Context, jsonRaw) (any, error) {
				<-release
				return nil, nil
			})
			closed := make(chan error, 1)
			go func() { closed <- e.m.Close() }()
			t.Cleanup(func() { // after the query has returned
				close(release)
				if err := <-closed; err != nil {
					t.Error(err)
				}
			})
		}, "stopped or restarted"},
		{"the server dies", func(_ *testing.T, e *loadingEnv) { e.ws.server(0).die() }, "ended"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newLoadingEnv(t, Options{CloseTimeout: time.Minute}, nil)
			e.start()
			ch := e.define(tctx(t))
			e.waiting(ch)
			tt.end(t, e)
			wantUnanswered(t, got(t, ch), tt.words)
		})
	}
}

func TestLoadingCallerEnds(t *testing.T) {
	e := newLoadingEnv(t, Options{}, nil)
	e.start()
	ctx, cancel := context.WithCancel(tctx(t))
	ch := e.define(ctx)
	e.waiting(ch)
	cancel()
	if a := <-ch; !errors.Is(a.err, context.Canceled) {
		t.Fatalf("res = %+v, %v", a.res, a.err)
	}
}

// A pair without the flag never waits, is told nothing new and reads no
// status; a pair with it asks for the statuses and sends its options.
func TestLoadingInitialize(t *testing.T) {
	tests := []struct {
		name string
		pair Pair
		want bool
	}{
		{"without", goPair, false},
		{"with", waitingPair, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newLoadingEnv(t, Options{}, nil, tt.pair)
			f := e.start()
			var p struct {
				Capabilities          map[string]json.RawMessage `json:"capabilities"`
				InitializationOptions json.RawMessage            `json:"initializationOptions"`
			}
			if err := json.Unmarshal(f.calls("initialize")[0].Params, &p); err != nil {
				t.Fatal(err)
			}
			experimental := string(p.Capabilities["experimental"])
			options := string(p.InitializationOptions)
			if tt.want {
				if experimental != `{"serverStatusNotification":true}` || options != `{"checkOnSave":false}` {
					t.Fatalf("initialize = %s, %s", experimental, options)
				}
				return
			}
			if experimental != "" || options != "" {
				t.Fatalf("initialize = %s, %s", experimental, options)
			}
			f.status(false, "error", "not for this pair")
			res := got(t, e.define(tctx(t)))
			wantAnswer(t, res)
			if res.Message != "" {
				t.Fatalf("message = %q", res.Message)
			}
		})
	}
}

// Without the flag an answer the server gave up on is its error, as ever.
func TestContentModifiedWithoutTheFlag(t *testing.T) {
	e := newLoadingEnv(t, Options{}, func(_ *fakeWS, f *fakeServer) {
		f.on("textDocument/definition", func(context.Context, jsonRaw) (any, error) {
			return nil, &jsonrpc.Error{Code: codeContentModified, Message: "content modified"}
		})
	}, goPair)
	f := e.start()
	wantUnanswered(t, got(t, e.define(tctx(t))), "returned an error: content modified")
	if n := len(f.calls("textDocument/definition")); n != 1 {
		t.Fatalf("calls = %d", n)
	}
}

func TestLoadingWorkspaceSymbols(t *testing.T) {
	var n atomic.Int32
	e := newLoadingEnv(t, Options{}, func(ws *fakeWS, f *fakeServer) {
		f.on("workspace/symbol", func(context.Context, jsonRaw) (any, error) {
			// The first answer is given while loading begins again.
			if n.Add(1) == 1 {
				f.status(false, "ok", "")
				f.status(true, "ok", "")
			}
			return []any{map[string]any{"name": "B", "kind": 12, "location": loc(ws.uri("b.go"), 2, 5, 6)}}, nil
		})
	})
	e.start()
	e.say(true, "ok", "")
	res, err := e.m.WorkspaceSymbols(tctx(t), "B")
	if err != nil || !res.Answered || len(res.Symbols) != 1 || n.Load() != 2 {
		t.Fatalf("res = %+v, %v after %d calls", res, err, n.Load())
	}
}

// pulling makes a fake server offer pull diagnostics and answer them.
func pulling(answer func(f *fakeServer, call int) (any, error)) func(*fakeWS, *fakeServer) {
	var n atomic.Int32
	return func(_ *fakeWS, f *fakeServer) {
		f.on("initialize", func(context.Context, jsonRaw) (any, error) {
			return map[string]any{"capabilities": map[string]any{"diagnosticProvider": map[string]any{}}}, nil
		})
		f.on("textDocument/diagnostic", func(context.Context, jsonRaw) (any, error) {
			return answer(f, int(n.Add(1))-1)
		})
	}
}

func full(messages ...string) map[string]any {
	items := []map[string]any{}
	for _, m := range messages {
		items = append(items, map[string]any{"severity": 1, "message": m, "range": map[string]any{
			"start": map[string]any{"line": 2, "character": 0}, "end": map[string]any{"line": 2, "character": 1},
		}})
	}
	return map[string]any{"kind": "full", "items": items}
}

func TestPullDiagnostics(t *testing.T) {
	gone := &jsonrpc.Error{Code: codeServerCancelled, Message: "server cancelled the request"}
	tests := []struct {
		name      string
		answer    func(f *fakeServer, call int) (any, error)
		file      string
		answered  bool
		settled   bool
		messages  []string
		unsettled int
		second    bool // whether a second document is open
	}{
		{name: "one file", file: "a.go", answered: true, settled: true, messages: []string{"bad"},
			answer: func(*fakeServer, int) (any, error) { return full("bad"), nil }},
		{name: "every open document", answered: true, settled: true, messages: []string{"bad"},
			answer: func(*fakeServer, int) (any, error) { return full("bad"), nil }},
		{name: "what was pulled replaces what was published", file: "a.go", answered: true, settled: true,
			answer: func(f *fakeServer, _ int) (any, error) {
				var p struct {
					TextDocument struct {
						URI string `json:"uri"`
					} `json:"textDocument"`
				}
				_ = json.Unmarshal(f.calls("textDocument/diagnostic")[0].Params, &p)
				f.publish(p.TextDocument.URI, nil, full("old")["items"].([]map[string]any)...)
				return full(), nil
			}},
		{name: "cancelled once", file: "a.go", answered: true, settled: true, messages: []string{"bad"},
			answer: func(_ *fakeServer, call int) (any, error) {
				if call == 0 {
					return nil, gone
				}
				return full("bad"), nil
			}},
		{name: "cancelled twice", file: "a.go",
			answer: func(*fakeServer, int) (any, error) { return nil, gone }},
		{name: "an error is the document's alone", file: "a.go", answered: true, unsettled: 1,
			answer: func(*fakeServer, int) (any, error) {
				return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "boom"}
			}},
		{name: "one document fails and the next is asked", answered: true, unsettled: 1, messages: []string{"bad"}, second: true,
			answer: func(_ *fakeServer, call int) (any, error) {
				if call == 0 {
					return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "boom"}
				}
				return full("bad"), nil
			}},
		{name: "an answer with nothing in it", file: "a.go", answered: true, unsettled: 1,
			answer: func(*fakeServer, int) (any, error) { return map[string]any{"kind": "unchanged"}, nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newLoadingEnv(t, Options{}, pulling(tt.answer))
			e.start()
			e.say(true, "ok", "")
			// One document is open for the query with no file.
			wantAnswer(t, got(t, e.define(tctx(t))))
			if tt.second {
				if r, err := e.m.Hover(tctx(t), Position{File: "b.go", Line: 3, Column: 6}); err != nil {
					t.Fatalf("hover = %+v, %v", r, err)
				}
			}
			res, err := e.m.Diagnostics(tctx(t), tt.file)
			if err != nil || res.Answered != tt.answered || res.Settled != tt.settled || len(res.Unsettled) != tt.unsettled {
				t.Fatalf("res = %+v, %v", res, err)
			}
			var messages []string
			for _, d := range res.Diagnostics {
				messages = append(messages, d.Message)
			}
			if strings.Join(messages, ",") != strings.Join(tt.messages, ",") || res.Total != len(tt.messages) {
				t.Fatalf("diagnostics = %+v", res.Diagnostics)
			}
		})
	}
}

func TestPullDiagnosticsUnanswered(t *testing.T) {
	t.Run("loading", func(t *testing.T) {
		e := newLoadingEnv(t, Options{}, pulling(func(*fakeServer, int) (any, error) { return full(), nil }))
		f := e.start()
		e.say(false, "ok", "")
		ch := make(chan DiagnosticsResult, 1)
		ctx := tctx(t)
		go func() {
			res, _ := e.m.Diagnostics(ctx, "a.go")
			ch <- res
		}()
		eventually(t, "didOpen", func() bool { return len(f.calls("textDocument/didOpen")) == 1 })
		e.pass()
		res := <-ch
		if res.Answered || res.Settled || !strings.Contains(res.Message, "still loading") || len(f.calls("textDocument/diagnostic")) != 0 {
			t.Fatalf("res = %+v", res)
		}
	})
	t.Run("slower than the settle bound", func(t *testing.T) {
		release := make(chan struct{})
		e := newLoadingEnv(t, Options{SettleTimeout: 50 * time.Millisecond}, pulling(func(*fakeServer, int) (any, error) {
			<-release
			return full(), nil
		}))
		t.Cleanup(func() { close(release) })
		e.start()
		e.say(true, "ok", "")
		res, err := e.m.Diagnostics(tctx(t), "a.go")
		if err != nil || !res.Answered || res.Settled || len(res.Unsettled) != 1 || res.Unsettled[0].File != "a.go" {
			t.Fatalf("res = %+v, %v", res, err)
		}
	})
}

// A waiting server with no pull diagnostics is waited on for its publish.
func TestLoadingPublishedDiagnostics(t *testing.T) {
	e := newLoadingEnv(t, Options{}, nil)
	f := e.start()
	e.say(true, "ok", "")
	ch := make(chan DiagnosticsResult, 1)
	ctx := tctx(t)
	go func() {
		res, _ := e.m.Diagnostics(ctx, "a.go")
		ch <- res
	}()
	eventually(t, "didOpen", func() bool { return len(f.calls("textDocument/didOpen")) == 1 })
	one := 1
	f.publish(e.ws.uri("a.go"), &one, full("bad")["items"].([]map[string]any)...)
	if res := <-ch; !res.Answered || !res.Settled || len(res.Diagnostics) != 1 {
		t.Fatalf("res = %+v", res)
	}
	if n := len(f.calls("textDocument/diagnostic")); n != 0 {
		t.Fatalf("pulled %d times", n)
	}
}

func TestPairCarriesLoadingFields(t *testing.T) {
	ws := newEnv(t, map[string]string{"Cargo.toml": "[package]\n"}, false)
	pairs, _, err := Discover(tctx(t), ws, DiscoverOptions{Ecosystems: []string{"rust"}, Overrides: map[string][]string{"rust": {"ra"}}})
	if err != nil || len(pairs) != 1 || !pairs[0].AwaitQuiescent || !json.Valid(pairs[0].InitializationOptions) {
		t.Fatalf("pairs = %+v, %v", pairs, err)
	}
	want := string(pairs[0].InitializationOptions)
	m := newManager(t, ws, Options{}, pairs...)
	pairs[0].InitializationOptions[0] = 'x' // the caller's copy
	m.Pairs()[0].InitializationOptions[0] = 'y'
	p := m.Pairs()[0]
	if !p.AwaitQuiescent || string(p.InitializationOptions) != want {
		t.Fatalf("pair = %+v", p)
	}
	b, err := json.Marshal(p)
	if err != nil || !strings.Contains(string(b), `"awaitQuiescent":true,"initializationOptions":{`) {
		t.Fatalf("json = %s, %v", b, err)
	}
	p.InitializationOptions = json.RawMessage("{")
	if _, err := NewManager(ws, []Pair{p}, Options{}); err == nil {
		t.Fatal("options that are not JSON were accepted")
	}
}

// The query's own bound running out while documents are asked about leaves
// them unsettled, as the settle bound does.
func TestPullDiagnosticsQueryBoundPasses(t *testing.T) {
	release := make(chan struct{})
	e := newLoadingEnv(t, Options{SettleTimeout: time.Minute}, pulling(func(*fakeServer, int) (any, error) {
		<-release
		return full(), nil
	}))
	t.Cleanup(func() { close(release) })
	f := e.start()
	e.say(true, "ok", "")
	ch := make(chan DiagnosticsResult, 1)
	ctx := tctx(t)
	go func() {
		res, _ := e.m.Diagnostics(ctx, "a.go")
		ch <- res
	}()
	eventually(t, "the pull", func() bool { return len(f.calls("textDocument/diagnostic")) == 1 })
	e.pass()
	if res := <-ch; !res.Answered || res.Settled || len(res.Unsettled) != 1 || res.Unsettled[0].File != "a.go" {
		t.Fatalf("res = %+v", res)
	}
}

func TestPullDiagnosticsNothingOpen(t *testing.T) {
	e := newLoadingEnv(t, Options{}, pulling(func(*fakeServer, int) (any, error) { return full(), nil }))
	e.start()
	e.say(true, "ok", "")
	res, err := e.m.Diagnostics(tctx(t), "")
	if err != nil || !res.Answered || !strings.Contains(res.Message, "looked at no file: none it covers has changed since the last commit") {
		t.Fatalf("res = %+v, %v", res, err)
	}
	// With one open there is nothing to say.
	wantAnswer(t, got(t, e.define(tctx(t))))
	res, err = e.m.Diagnostics(tctx(t), "")
	if err != nil || !res.Answered || res.Message != "" {
		t.Fatalf("res = %+v, %v", res, err)
	}
}

func TestStillLoadingSaysWhy(t *testing.T) {
	const loading = "is still loading the project; ask again"
	tests := []struct{ name, health, message, want string }{
		{"ok", "ok", "indexing", loading},
		{"warning", "warning", "a crate\nis missing", loading + ". It says: a crate is missing"},
		{"error", "error", strings.Repeat("x", 500), loading + ". It says: " + strings.Repeat("x", maxNoteBytes) + "..."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newLoadingEnv(t, Options{}, nil)
			e.start()
			e.say(false, tt.health, tt.message)
			ch := e.define(tctx(t))
			e.waiting(ch)
			e.pass()
			if res := got(t, ch); res.Answered || !strings.HasSuffix(res.Message, tt.want) {
				t.Fatalf("message = %q", res.Message)
			}
		})
	}
}

// The second try waits for the loading that spoiled the first to end.
func TestLoadingSecondTryWaits(t *testing.T) {
	var n atomic.Int32
	release := make(chan struct{})
	e := newLoadingEnv(t, Options{}, func(ws *fakeWS, f *fakeServer) {
		f.on("textDocument/definition", func(context.Context, jsonRaw) (any, error) {
			if n.Add(1) == 1 {
				f.status(false, "ok", "")
				go func() {
					<-release
					f.status(true, "ok", "")
				}()
			}
			return loc(ws.uri("b.go"), 2, 5, 6), nil
		})
	})
	e.start()
	e.say(true, "ok", "")
	ch := e.define(tctx(t))
	eventually(t, "the first try", func() bool { return n.Load() == 1 })
	select {
	case a := <-ch:
		t.Fatalf("the query did not wait: %+v", a.res)
	case <-time.After(50 * time.Millisecond):
	}
	if n.Load() != 1 {
		t.Fatalf("asked %d times while loading", n.Load())
	}
	close(release)
	wantAnswer(t, got(t, ch))
}

// What the first try noted on the answer is not left on the second's.
func TestLoadingSecondTryStartsAfresh(t *testing.T) {
	var n atomic.Int32
	e := newLoadingEnv(t, Options{MaxLocations: 1}, func(ws *fakeWS, f *fakeServer) {
		f.on("textDocument/definition", func(context.Context, jsonRaw) (any, error) {
			one := loc(ws.uri("b.go"), 2, 5, 6)
			if n.Add(1) > 1 {
				return one, nil
			}
			f.status(false, "ok", "")
			f.status(true, "ok", "")
			return []any{one, one, one}, nil
		})
	})
	e.start()
	e.say(true, "ok", "")
	res := got(t, e.define(tctx(t)))
	wantAnswer(t, res)
	if res.Truncated || res.More != 0 || n.Load() != 2 {
		t.Fatalf("res = %+v after %d calls", res, n.Load())
	}
}

// Diagnostics of a try that did not stand are not given when the next try
// fails.
func TestPullDiagnosticsUnansweredPartDropped(t *testing.T) {
	e := newLoadingEnv(t, Options{}, pulling(func(f *fakeServer, call int) (any, error) {
		if call == 0 {
			f.status(false, "ok", "")
			f.status(true, "ok", "")
			return full("stale"), nil
		}
		return nil, &jsonrpc.Error{Code: codeContentModified, Message: "content modified"}
	}))
	e.start()
	e.say(true, "ok", "")
	res, err := e.m.Diagnostics(tctx(t), "a.go")
	if err != nil || res.Answered || res.Settled || len(res.Diagnostics) != 0 || res.Total != 0 {
		t.Fatalf("res = %+v, %v", res, err)
	}
}

// changedPlace starts a pulling server over a place where a.go is as
// committed, b.go is edited, d.go is new and untracked, c.go is deleted and
// README.md, which the pair does not cover, is edited. answer gives the
// report on a file by its name.
func changedPlace(t *testing.T, opts Options, repo bool, answer func(name string) (any, error)) (*loadingEnv, *fakeServer, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var asked []string
	e := newLoadingEnv(t, opts, func(_ *fakeWS, f *fakeServer) {
		f.on("initialize", func(context.Context, jsonRaw) (any, error) {
			return map[string]any{"capabilities": map[string]any{"diagnosticProvider": map[string]any{}}}, nil
		})
		f.on("textDocument/diagnostic", func(_ context.Context, params jsonRaw) (any, error) {
			var p struct {
				TextDocument struct {
					URI string `json:"uri"`
				} `json:"textDocument"`
			}
			_ = json.Unmarshal(params, &p)
			name := path.Base(p.TextDocument.URI)
			mu.Lock()
			asked = append(asked, name)
			mu.Unlock()
			return answer(name)
		})
	})
	e.ws.write(t, "c.go", "package a\n")
	e.ws.git(t, "add", "c.go")
	e.ws.git(t, "commit", "-q", "-m", "c")
	if err := os.Remove(filepath.Join(e.ws.dir, "c.go")); err != nil {
		t.Fatal(err)
	}
	if !repo {
		if err := os.RemoveAll(filepath.Join(e.ws.dir, ".git")); err != nil {
			t.Fatal(err)
		}
	}
	f := e.start()
	e.say(true, "ok", "")
	e.ws.write(t, "b.go", "package a\n\nfunc B2() {}\n")
	e.ws.write(t, "d.go", "package a\n")
	e.ws.write(t, "README.md", "changed\n")
	return e, f, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(asked)
	}
}

func reportedFiles(res DiagnosticsResult) (reported, unsettled string) {
	var r, u []string
	for _, d := range res.Diagnostics {
		r = append(r, d.File)
	}
	for _, o := range res.Unsettled {
		u = append(u, o.File)
	}
	return strings.Join(r, ","), strings.Join(u, ",")
}

func TestPullDiagnosticsChangedFiles(t *testing.T) {
	gone := &jsonrpc.Error{Code: codeServerCancelled, Message: "server cancelled the request"}
	bad := func(string) (any, error) { return full("bad"), nil }
	failing := func(of string, err error) func(string) (any, error) {
		return func(name string) (any, error) {
			if name == of {
				return nil, err
			}
			return full("bad"), nil
		}
	}
	tests := []struct {
		name      string
		opts      Options
		noGit     bool
		open      bool // whether a query named a.go
		answer    func(string) (any, error)
		asked     string
		reported  string
		unsettled string
		message   string // contained; empty means no message
		truncated bool
	}{
		{name: "changed and untracked, none opened", answer: bad, asked: "b.go,d.go", reported: "b.go,d.go"},
		{name: "changed first, then what is open", open: true, answer: bad, asked: "b.go,d.go,a.go", reported: "a.go,b.go,d.go"},
		{name: "a file the server knows nothing of", answer: failing("b.go", &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "file not found"}),
			asked: "b.go,d.go", reported: "d.go", unsettled: "b.go"},
		{name: "one given up both times leaves the others", answer: failing("d.go", gone),
			asked: "b.go,d.go,b.go,d.go", reported: "b.go", unsettled: "d.go"},
		{name: "past the bound on files", opts: Options{MaxFilesKept: 1}, open: true, answer: bad,
			asked: "b.go", reported: "b.go", unsettled: "a.go,d.go", truncated: true,
			message: "looks at no more than 1 files at once and left 2 unsettled"},
		{name: "without git, what was named", noGit: true, open: true, answer: bad, asked: "a.go", reported: "a.go",
			message: "could not tell which files changed (no git here, or git did not answer), so it looked only at the files earlier queries named"},
		{name: "without git, nothing named", noGit: true, answer: bad,
			message: "and no query has named one, so it looked at no file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f, asked := changedPlace(t, tt.opts, !tt.noGit, tt.answer)
			if tt.open {
				wantAnswer(t, got(t, e.define(tctx(t))))
			}
			opened := len(f.calls("textDocument/didOpen"))
			res, err := e.m.Diagnostics(tctx(t), "")
			if err != nil || !res.Answered {
				t.Fatalf("res = %+v, %v", res, err)
			}
			if got := strings.Join(asked(), ","); got != tt.asked {
				t.Errorf("asked %s, want %s", got, tt.asked)
			}
			reported, unsettled := reportedFiles(res)
			if reported != tt.reported || unsettled != tt.unsettled || res.Settled != (tt.unsettled == "") || res.Truncated != tt.truncated {
				t.Errorf("reported %q, unsettled %q: %+v", reported, unsettled, res)
			}
			if tt.message == "" && res.Message != "" || !strings.Contains(res.Message, tt.message) {
				t.Errorf("message = %q", res.Message)
			}
			if n := len(f.calls("textDocument/didOpen")); n != opened {
				t.Errorf("opened %d files to ask about them", n-opened)
			}
		})
	}
}

// The files the time bound leaves are unsettled, the unopened ones too.
func TestPullDiagnosticsChangedFilesBound(t *testing.T) {
	release := make(chan struct{})
	e, _, _ := changedPlace(t, Options{SettleTimeout: 100 * time.Millisecond}, true, func(name string) (any, error) {
		if name == "d.go" {
			<-release
		}
		return full("bad"), nil
	})
	t.Cleanup(func() { close(release) })
	res, err := e.m.Diagnostics(tctx(t), "")
	reported, unsettled := reportedFiles(res)
	if err != nil || !res.Answered || res.Settled || reported != "b.go" || unsettled != "d.go" || res.Unsettled[0].Version != 0 {
		t.Fatalf("res = %+v, %v", res, err)
	}
}

// A pair that is not pulled from is not asked about the files that changed. With
// no document open it is sent one of them, to answer for once it has looked.
func TestDiagnosticsChangedFilesNotPulled(t *testing.T) {
	e := newLoadingEnv(t, Options{}, func(_ *fakeWS, f *fakeServer) {
		f.told = func(method string, raw jsonRaw) {
			var p docParams
			if method == "textDocument/didOpen" && json.Unmarshal(raw, &p) == nil {
				go f.publish(p.TextDocument.URI, &p.TextDocument.Version)
			}
		}
	}, goPair)
	f := e.start()
	e.ws.write(t, "b.go", "package a\n\nfunc B2() {}\n")
	res, err := e.m.Diagnostics(tctx(t), "")
	if err != nil || !res.Answered || !res.Settled || res.Message != "" || len(f.calls("textDocument/diagnostic")) != 0 {
		t.Fatalf("res = %+v, %v", res, err)
	}
	if opened := docCalls(t, f, "textDocument/didOpen"); len(opened) != 1 || opened[0].TextDocument.URI != e.ws.uri("b.go") {
		t.Errorf("opened = %+v", opened)
	}
}

// However many files are left unsettled, the list of them is bounded and
// says how many it does not hold.
func TestDiagnosticsUnsettledBound(t *testing.T) {
	tests := []struct {
		name          string
		max           int
		listed        int
		omitted       int
		first, second string
	}{
		// b.go is asked about; d.go and the 60 new files are left.
		{name: "default", listed: 50, omitted: 11, first: "d.go", second: "n00.go"},
		{name: "set", max: 2, listed: 2, omitted: 59, first: "d.go", second: "n00.go"},
		{name: "not reached", max: 61, listed: 61, first: "d.go", second: "n00.go"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, _, _ := changedPlace(t, Options{MaxFilesKept: 1, MaxUnsettled: tt.max}, true, func(string) (any, error) { return full(), nil })
			for i := range 60 {
				e.ws.write(t, fmt.Sprintf("n%02d.go", i), "package a\n")
			}
			res, err := e.m.Diagnostics(tctx(t), "")
			if err != nil || !res.Answered || res.Settled || !res.Truncated {
				t.Fatalf("res = %+v, %v", res, err)
			}
			if len(res.Unsettled) != tt.listed || res.UnsettledOmitted != tt.omitted || res.Unsettled[0].File != tt.first || res.Unsettled[1].File != tt.second {
				t.Fatalf("listed %d, omitted %d: %+v", len(res.Unsettled), res.UnsettledOmitted, res.Unsettled)
			}
			b, err := json.Marshal(res)
			if err != nil || strings.Contains(string(b), `"unsettledOmitted":`) != (tt.omitted > 0) {
				t.Fatalf("json = %s, %v", b, err)
			}
		})
	}
}
