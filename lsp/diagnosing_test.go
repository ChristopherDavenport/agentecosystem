package lsp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// asGopls has f report its diagnosing as gopls does: each notification of a
// change begins one before a later request is answered, and it ends when look,
// which may publish, returns.
func asGopls(f *fakeServer, look func(method string, p docParams)) {
	var tokens atomic.Int32
	f.told = func(method string, raw jsonRaw) {
		if method != "initialized" && method != "workspace/didChangeWatchedFiles" && !strings.HasPrefix(method, "textDocument/did") {
			return
		}
		var p docParams
		_ = json.Unmarshal(raw, &p)
		token := int(tokens.Add(1))
		f.progress(token, "begin", "diagnosing what it was told")
		go func() {
			if look != nil {
				look(method, p)
			}
			f.progress(token, "end", "")
		}()
	}
}

// lateness is how long after a change these servers publish what it broke in a
// file they were not sent.
const lateness = 200 * time.Millisecond

// answerSent answers, as a server does at once, for the document it was sent.
func answerSent(f *fakeServer, method string, p docParams) {
	if method == "textDocument/didOpen" || method == "textDocument/didChange" {
		f.publish(p.TextDocument.URI, &p.TextDocument.Version)
	}
}

// silentServer answers and reports no diagnosing.
func silentServer(_ *fakeWS, f *fakeServer) {
	f.told = func(method string, raw jsonRaw) {
		var p docParams
		_ = json.Unmarshal(raw, &p)
		answerSent(f, method, p)
	}
}

// unreportingPair's server is not asked to report its diagnosing.
var unreportingPair = Pair{Ecosystem: "plain", Command: []string{"b"}, Globs: goPair.Globs, LanguageID: "go"}

const notSeen = "has not said that it looked at every change"

// A command changed or removed files, and what that broke is published late: the
// list waits for the server to say it has looked, or is not settled.
func TestDiagnosticsWaitForWhatACommandChanged(t *testing.T) {
	change := func(ws *fakeWS) { ws.write(t, "b.go", "package a\n\nfunc B() int {}\n") }
	remove := func(ws *fakeWS) { _ = os.Remove(filepath.Join(ws.dir, "b.go")) }
	other := func(ws *fakeWS) { ws.write(t, "README.md", "y\n") }
	// gopls publishes what broke elsewhere late, in broken.
	late := func(broken string) func(*fakeWS, *fakeServer) {
		return func(ws *fakeWS, f *fakeServer) {
			asGopls(f, func(method string, p docParams) {
				answerSent(f, method, p)
				if method == "workspace/didChangeWatchedFiles" {
					time.Sleep(lateness) // the server at work
					f.publish(ws.uri(broken), nil, diag(0, 0, 1, 1, "E", "broken"))
				}
			})
		}
	}
	unending := func(ws *fakeWS, f *fakeServer) {
		f.told = func(method string, raw jsonRaw) {
			var p docParams
			_ = json.Unmarshal(raw, &p)
			answerSent(f, method, p)
			if method == "workspace/didChangeWatchedFiles" {
				f.progress(1, "begin", "diagnosing files changed on disk")
			}
		}
	}
	for _, tt := range []struct {
		name    string
		pair    Pair
		server  func(*fakeWS, *fakeServer)
		command func(*fakeWS)
		file    string // asked about
		settled bool
		found   int
	}{
		{"changed", goPair, late("c.go"), change, "", true, 1},
		{"removed", goPair, late("c.go"), remove, "", true, 1},
		{"the file asked about, broken from beside it", goPair, late("u.go"), change, "u.go", true, 1},
		{"it does not finish", goPair, unending, change, "", false, 0},
		{"it says nothing, and nothing it serves changed", unreportingPair, silentServer, other, "", true, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bound := testWait / 2
			if !tt.settled {
				bound = 500 * time.Millisecond
			}
			ws := newEnv(t, map[string]string{"u.go": uniFile, "b.go": basicFiles["b.go"], "README.md": "x\n"}, true)
			ws.configure = func(f *fakeServer) { tt.server(ws, f) }
			m := newManager(t, ws, Options{Allow: AllowAll, SettleTimeout: bound}, tt.pair)
			if res, err := m.Diagnostics(tctx(t), "u.go"); err != nil || !res.Settled {
				t.Fatalf("res = %+v, %v", res, err)
			}
			tt.command(ws)
			res, err := m.Diagnostics(tctx(t), tt.file)
			if err != nil || !res.Answered || res.Settled != tt.settled || len(res.Diagnostics) != tt.found || len(res.Unsettled) != 0 {
				t.Fatalf("after the command: %+v, %v", res, err)
			}
			if strings.Contains(res.Message, notSeen) == tt.settled {
				t.Errorf("message = %q", res.Message)
			}
			// No document is sent again to find out.
			if n := len(docCalls(t, ws.server(0), "textDocument/didChange")); n != 0 {
				t.Errorf("%d documents sent again", n)
			}
		})
	}
}

// A server that never reports a diagnosing is not waited for, whatever the
// settle bound: the answer comes at once. One file is settled by the server's
// answer for its text; the whole list when the bound has passed since the last
// change the server was told of.
func TestDiagnosticsOfAServerThatReportsNoDiagnosing(t *testing.T) {
	for _, tt := range []struct {
		name string
		pair Pair
	}{{"one not asked to", unreportingPair}, {"a gopls that does not", goPair}} {
		t.Run(tt.name, func(t *testing.T) {
			ws := newEnv(t, map[string]string{"u.go": uniFile, "b.go": basicFiles["b.go"]}, true)
			ws.configure = func(f *fakeServer) { silentServer(ws, f) }
			const bound = time.Hour // a query that waited it out would not end
			var passed atomic.Int64
			now := func() time.Time { return time.Unix(1_700_000_000, 0).Add(time.Duration(passed.Load())) }
			m := newManager(t, ws, Options{Allow: AllowAll, SettleTimeout: bound, now: now}, tt.pair)
			ask := func(step, file string, settled bool) {
				t.Helper()
				res, err := m.Diagnostics(tctx(t), file)
				if err != nil || !res.Answered || res.Settled != settled || len(res.Unsettled) != 0 || strings.Contains(res.Message, notSeen) == settled {
					t.Fatalf("%s: %+v, %v", step, res, err)
				}
			}
			ask("nothing changed", "u.go", true)
			ws.write(t, "b.go", "package a\n\nfunc B() int {}\n")
			ask("just changed", "", false)
			passed.Add(int64(bound))
			ask("the bound later", "", true)
			ws.write(t, "b.go", "package a\n")
			ask("changed again", "", false)
			ask("another file than the one changed", "u.go", true)
			ws.write(t, "u.go", uniFile+"\n")
			ask("the file itself changed", "u.go", true)
			ask("the list still", "", false)
		})
	}
}

// While gopls says it cannot load the workspace, or shows errors in what the
// workspace is loaded from, an empty list proves nothing.
func TestDiagnosticsOfAWorkspaceGoplsCannotLoad(t *testing.T) {
	ws := newEnv(t, map[string]string{"u.go": uniFile, "go.mod": "module m\n", "testdata/bad/go.mod": "nonsense\n"}, true)
	failure := func(f *fakeServer, kind, message string) {
		value := map[string]any{"kind": kind, "title": "Error loading workspace", "message": message}
		_ = f.conn.Notify(context.Background(), "$/progress", map[string]any{"token": "load", "value": value})
	}
	ws.configure = func(f *fakeServer) {
		asGopls(f, func(method string, p docParams) {
			answerSent(f, method, p)
			if method == "textDocument/didOpen" {
				failure(f, "begin", "no go.mod line 1")
			}
		})
	}
	m := newManager(t, ws, Options{Allow: AllowAll})
	for _, tt := range []struct {
		step    string
		server  func(*fakeServer)
		file    string
		caution string // "" for a settled answer
	}{
		{"it cannot load", nil, "u.go", "could not load the workspace: no go.mod line 1"},
		{"and says why anew", func(f *fakeServer) { failure(f, "report", "line 2") }, "", "could not load the workspace: line 2"},
		{"it loads", func(f *fakeServer) { failure(f, "end", "") }, "u.go", ""},
		{"an error in go.mod", func(f *fakeServer) { f.publish(ws.uri("go.mod"), nil, diag(0, 0, 1, 1, nil, "bad")) }, "", "reports errors in go.mod"},
		{"seen from another file", nil, "u.go", "reports errors in go.mod"},
		{"an error in another module's go.mod", func(f *fakeServer) {
			f.publish(ws.uri("go.mod"), nil)
			f.publish(ws.uri("testdata/bad/go.mod"), nil, diag(0, 0, 1, 1, nil, "bad"))
		}, "", ""},
		{"and it says it cannot load", func(f *fakeServer) { failure(f, "begin", "testdata/bad") }, "", ""},
		{"a warning in go.mod", func(f *fakeServer) {
			failure(f, "end", "")
			f.publish(ws.uri("testdata/bad/go.mod"), nil)
			f.publish(ws.uri("go.mod"), nil, diag(0, 0, 1, 2, nil, "unused"))
		}, "", ""},
	} {
		if tt.server != nil {
			tt.server(ws.server(0))
		}
		res, err := m.Diagnostics(tctx(t), tt.file)
		if err != nil || !res.Answered || res.Settled != (tt.caution == "") || len(res.Unsettled) != 0 {
			t.Fatalf("%s: %+v, %v", tt.step, res, err)
		}
		if tt.caution == "" && res.Message != "" || !strings.Contains(res.Message, tt.caution) {
			t.Errorf("%s: message = %q", tt.step, res.Message)
		}
	}
}

// gopls is asked to report its diagnosing and to begin it at once, where the
// pair's options say nothing of either.
func TestGoplsOptions(t *testing.T) {
	for _, tt := range []struct{ name, options, want string }{
		{"none", "", `{"diagnosticsDelay":"0s","verboseWorkDoneProgress":true}`},
		{"null", "null", `{"diagnosticsDelay":"0s","verboseWorkDoneProgress":true}`},
		{"others", `{"staticcheck":true}`, `{"diagnosticsDelay":"0s","staticcheck":true,"verboseWorkDoneProgress":true}`},
		{"the person's own", `{"diagnosticsDelay":"2s","verboseWorkDoneProgress":false}`, `{"diagnosticsDelay":"2s","verboseWorkDoneProgress":false}`},
		{"no object", `[1]`, `[1]`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := goPair
			if tt.options != "" {
				p.InitializationOptions = json.RawMessage(tt.options)
			}
			e := newLoadingEnv(t, Options{}, nil, p)
			var got struct {
				Capabilities struct {
					Window struct {
						WorkDoneProgress bool `json:"workDoneProgress"`
					} `json:"window"`
				} `json:"capabilities"`
				InitializationOptions json.RawMessage `json:"initializationOptions"`
			}
			if err := json.Unmarshal(e.start().calls("initialize")[0].Params, &got); err != nil {
				t.Fatal(err)
			}
			if string(got.InitializationOptions) != tt.want || !got.Capabilities.Window.WorkDoneProgress {
				t.Fatalf("initialize = %+v", got)
			}
		})
	}
}
