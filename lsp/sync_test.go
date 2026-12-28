package lsp

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

type docParams struct {
	TextDocument struct {
		URI     string `json:"uri"`
		Version int    `json:"version"`
		Text    string `json:"text"`
	} `json:"textDocument"`
	ContentChanges []struct {
		Text string `json:"text"`
	} `json:"contentChanges"`
}

func docCalls(t *testing.T, f *fakeServer, method string) []docParams {
	t.Helper()
	var out []docParams
	for _, c := range f.calls(method) {
		var p docParams
		if err := json.Unmarshal(c.Params, &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

type watchedParams struct {
	Changes []struct {
		URI  string `json:"uri"`
		Type int    `json:"type"`
	} `json:"changes"`
}

func watchedCalls(t *testing.T, f *fakeServer) []map[string]int {
	t.Helper()
	var out []map[string]int
	for _, c := range f.calls("workspace/didChangeWatchedFiles") {
		var p watchedParams
		if err := json.Unmarshal(c.Params, &p); err != nil {
			t.Fatal(err)
		}
		m := map[string]int{}
		for _, ch := range p.Changes {
			m[ch.URI] = ch.Type
		}
		out = append(out, m)
	}
	return out
}

func syncEnv(t *testing.T, opts Options, repo bool) (*fakeWS, *Manager) {
	ws := newEnv(t, basicFiles, repo)
	ws.configure = func(f *fakeServer) {
		f.on("test/ping", func(context.Context, jsonRaw) (any, error) { return nil, nil })
	}
	opts.Allow = AllowAll
	return ws, newManager(t, ws, opts)
}

func mustPing(t *testing.T, m *Manager, file string) Meta {
	t.Helper()
	meta, err := ping(tctx(t), m, file)
	if err != nil || !meta.Answered {
		t.Fatalf("ping %s = %+v, %v", file, meta, err)
	}
	return meta
}

func TestSyncEditedFileIsResentWithHigherVersion(t *testing.T) {
	ws, m := syncEnv(t, Options{}, true)
	mustPing(t, m, "a.go")
	srv := ws.server(0)
	opens := docCalls(t, srv, "textDocument/didOpen")
	if len(opens) != 1 || opens[0].TextDocument.Version != 1 || opens[0].TextDocument.URI != ws.uri("a.go") || opens[0].TextDocument.Text != basicFiles["a.go"] {
		t.Fatalf("didOpen = %+v", opens)
	}

	mustPing(t, m, "a.go") // unchanged: nothing is sent
	if n := len(docCalls(t, srv, "textDocument/didChange")); n != 0 {
		t.Fatalf("didChange sent for an unchanged file: %d", n)
	}

	edited := "package a\n\nfunc A() { println(1) }\n"
	ws.write(t, "a.go", edited)
	mustPing(t, m, "a.go")
	changes := docCalls(t, srv, "textDocument/didChange")
	if len(changes) != 1 || changes[0].TextDocument.Version != 2 || changes[0].ContentChanges[0].Text != edited {
		t.Fatalf("didChange = %+v", changes)
	}
	if n := len(docCalls(t, srv, "textDocument/didOpen")); n != 1 {
		t.Fatalf("didOpen count = %d", n)
	}

	ws.write(t, "a.go", edited+"// more\n")
	mustPing(t, m, "a.go")
	changes = docCalls(t, srv, "textDocument/didChange")
	if len(changes) != 2 || changes[1].TextDocument.Version != 3 {
		t.Fatalf("didChange = %+v", changes)
	}
	if got := len(watchedCalls(t, srv)); got != 0 {
		t.Fatalf("an open file went in didChangeWatchedFiles too: %v", watchedCalls(t, srv))
	}
}

func TestSyncChangedUnopenedFilesAreWatched(t *testing.T) {
	ws, m := syncEnv(t, Options{}, true)
	mustPing(t, m, "a.go")
	srv := ws.server(0)
	if got := watchedCalls(t, srv); len(got) != 0 {
		t.Fatalf("a clean tree produced %v", got)
	}

	ws.write(t, "b.go", "package a\n\nfunc B() { println() }\n") // modified
	ws.write(t, "c.go", "package a\n")                           // new
	if err := ws.Remove(context.Background(), "README.md"); err != nil {
		t.Fatal(err)
	}
	mustPing(t, m, "a.go")
	got := watchedCalls(t, srv)
	// Modified is changed, new is created, gone is deleted.
	want := map[string]int{ws.uri("b.go"): 2, ws.uri("c.go"): 1, ws.uri("README.md"): 3}
	if len(got) != 1 || len(got[0]) != len(want) {
		t.Fatalf("watched = %v, want %v", got, want)
	}
	for u, typ := range want {
		if got[0][u] != typ {
			t.Errorf("%s: type %d, want %d", u, got[0][u], typ)
		}
	}
	// None of them was opened.
	if n := len(docCalls(t, srv, "textDocument/didOpen")); n != 1 {
		t.Fatalf("didOpen count = %d", n)
	}

	mustPing(t, m, "a.go") // nothing new
	if got := watchedCalls(t, srv); len(got) != 1 {
		t.Fatalf("watched = %v", got)
	}

	// A further edit of one of them is told again.
	ws.write(t, "c.go", "package a\n\nvar C int\n")
	mustPing(t, m, "a.go")
	got = watchedCalls(t, srv)
	if len(got) != 2 || len(got[1]) != 1 || got[1][ws.uri("c.go")] != 2 {
		t.Fatalf("watched = %v", got)
	}
}

func TestSyncOpenDocumentChangedByListingGetsDidChange(t *testing.T) {
	ws, m := syncEnv(t, Options{}, true)
	mustPing(t, m, "b.go")
	mustPing(t, m, "a.go")
	srv := ws.server(0)
	edited := "package a\n\nfunc B() { println(2) }\n"
	ws.write(t, "b.go", edited)
	mustPing(t, m, "a.go") // asks about a.go; b.go changed under an open document
	changes := docCalls(t, srv, "textDocument/didChange")
	if len(changes) != 1 || changes[0].TextDocument.URI != ws.uri("b.go") || changes[0].TextDocument.Version != 2 {
		t.Fatalf("didChange = %+v", changes)
	}
	if len(watchedCalls(t, srv)) != 0 {
		t.Fatalf("watched = %v", watchedCalls(t, srv))
	}
}

func TestSyncOpenDocumentRevertedToCommitted(t *testing.T) {
	ws, m := syncEnv(t, Options{}, true)
	ws.write(t, "a.go", "package a\n\nvar X int\n")
	mustPing(t, m, "a.go") // opened with the edited content
	srv := ws.server(0)
	ws.write(t, "a.go", basicFiles["a.go"]) // clean again: it leaves the listing
	mustPing(t, m, "b.go")
	changes := docCalls(t, srv, "textDocument/didChange")
	if len(changes) != 1 || changes[0].ContentChanges[0].Text != basicFiles["a.go"] {
		t.Fatalf("didChange = %+v", changes)
	}
}

func TestSyncDeletedOpenDocumentIsClosed(t *testing.T) {
	ws, m := syncEnv(t, Options{}, true)
	mustPing(t, m, "b.go")
	srv := ws.server(0)
	if err := ws.Remove(context.Background(), "b.go"); err != nil {
		t.Fatal(err)
	}
	mustPing(t, m, "a.go")
	if n := len(srv.calls("textDocument/didClose")); n != 1 {
		t.Fatalf("didClose count = %d", n)
	}
	if got := watchedCalls(t, srv); len(got) != 1 || got[0][ws.uri("b.go")] != 3 {
		t.Fatalf("watched = %v", got)
	}
}

func TestSyncListingBounds(t *testing.T) {
	tests := []struct {
		name       string
		opts       Options
		repo       bool
		edit       func(t *testing.T, ws *fakeWS)
		wantBehind bool
		wantSent   bool
	}{
		{"within the bound", Options{MaxSyncFiles: 3}, true, func(t *testing.T, ws *fakeWS) {
			ws.write(t, "b.go", "package a\n// 1\n")
		}, false, true},
		{"too many files", Options{MaxSyncFiles: 2}, true, func(t *testing.T, ws *fakeWS) {
			ws.write(t, "b.go", "package a\n// 1\n")
			ws.write(t, "c.go", "package a\n")
			ws.write(t, "d.go", "package a\n")
		}, true, false},
		{"not a repository", Options{}, false, func(t *testing.T, ws *fakeWS) {
			ws.write(t, "b.go", "package a\n// 1\n")
		}, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ws, m := syncEnv(t, tt.opts, tt.repo)
			mustPing(t, m, "a.go")
			tt.edit(t, ws)
			meta := mustPing(t, m, "a.go")
			if meta.Behind != tt.wantBehind {
				t.Fatalf("behind = %v, want %v", meta.Behind, tt.wantBehind)
			}
			if sent := len(watchedCalls(t, ws.server(0))) > 0; sent != tt.wantSent {
				t.Fatalf("sent = %v, want %v", sent, tt.wantSent)
			}
		})
	}
}

func TestSyncTheNamedFileIsReadFromThePlaceWhetherOrNotGitSeesIt(t *testing.T) {
	ws, m := syncEnv(t, Options{}, false)
	meta := mustPing(t, m, "a.go")
	if !meta.Behind {
		t.Fatal("no repository should say behind")
	}
	if n := len(docCalls(t, ws.server(0), "textDocument/didOpen")); n != 1 {
		t.Fatalf("didOpen count = %d", n)
	}
}

func TestSyncMissingNamedFile(t *testing.T) {
	_, m := syncEnv(t, Options{}, true)
	meta, err := ping(tctx(t), m, "nope.go")
	if err != nil || meta.Answered || meta.Message == "" {
		t.Fatalf("meta = %+v, %v", meta, err)
	}
}

func TestGlobs(t *testing.T) {
	tests := []struct {
		pattern, name string
		want          bool
	}{
		{"**/*.go", "a.go", true},
		{"**/*.go", "x/y/z.go", true},
		{"**/*.go", "a.rs", false},
		{"**/*.{ts,tsx,js,jsx}", "src/app.tsx", true},
		{"**/*.{ts,tsx,js,jsx}", "src/app.py", false},
		{"*.go", "x/a.go", false},
		{"src/**/*.go", "src/a.go", true},
		{"src/**/*.go", "lib/a.go", false},
		{"**", "anything/at/all", true},
	}
	for _, tt := range tests {
		if got := matchGlob(tt.pattern, tt.name); got != tt.want {
			t.Errorf("matchGlob(%q, %q) = %v, want %v", tt.pattern, tt.name, got, tt.want)
		}
	}
	if got := expandBraces("a.{b,c{d,e}}"); !slices.Equal(got, []string{"a.b", "a.cd", "a.ce"}) {
		t.Errorf("expandBraces = %v", got)
	}
}

func TestSettleWaitsForTheVersionJustSent(t *testing.T) {
	one, two := 1, 2
	tests := []struct {
		name string
		// publish is run once the second version has been sent.
		publish func(srv *fakeServer, uri string)
		want    bool // settled
	}{
		{"older version then the awaited one", func(srv *fakeServer, uri string) {
			srv.publish(uri, &one)
			time.Sleep(30 * time.Millisecond)
			srv.publish(uri, &two)
		}, true},
		{"only an older version", func(srv *fakeServer, uri string) { srv.publish(uri, &one) }, false},
		{"a newer version also settles", func(srv *fakeServer, uri string) {
			three := 3
			srv.publish(uri, &three)
		}, true},
		{"never answered", func(*fakeServer, string) {}, false},
		{"no version, after the send", func(srv *fakeServer, uri string) { srv.publish(uri, nil) }, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ws, m := syncEnv(t, Options{SettleTimeout: 300 * time.Millisecond}, true)
			mustPing(t, m, "a.go")
			srv := ws.server(0)
			uri := ws.uri("a.go")
			srv.publish(uri, &one) // the first version was answered
			ws.write(t, "a.go", "package a\n\nvar Changed int\n")
			var open []string
			meta, err := m.ask(tctx(t), "a.go", func(ctx context.Context, q *asked) error {
				go tt.publish(srv, uri)
				open = q.s.waitSettled(ctx, q.sess, []string{uri})
				return nil
			})
			if err != nil || !meta.Answered {
				t.Fatalf("meta = %+v, %v", meta, err)
			}
			if settled := len(open) == 0; settled != tt.want {
				t.Fatalf("unsettled = %v, want settled %v", open, tt.want)
			}
		})
	}
}

func TestSettleEndsWhenTheServerDies(t *testing.T) {
	ws, m := syncEnv(t, Options{SettleTimeout: 30 * time.Second}, true)
	mustPing(t, m, "a.go")
	srv := ws.server(0)
	ws.write(t, "a.go", "package a\n\nvar Changed int\n")
	start := time.Now()
	_, err := m.ask(tctx(t), "a.go", func(ctx context.Context, q *asked) error {
		go srv.die()
		if open := q.s.waitSettled(ctx, q.sess, []string{ws.uri("a.go")}); len(open) != 1 {
			t.Errorf("open = %v", open)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("the wait did not end with the server")
	}
}

// gitEnv is a repository with a second branch, "other", whose b.go
// differs, and whose working tree is on the main branch.
func gitEnv(t *testing.T, opts Options) (*fakeWS, *Manager) {
	t.Helper()
	files := map[string]string{
		"a.go":       basicFiles["a.go"],
		"b.go":       basicFiles["b.go"],
		"README.md":  "hello\n",
		".gitignore": "gen.go\n",
	}
	ws := newEnv(t, files, true)
	ws.git(t, "checkout", "-q", "-b", "other")
	ws.write(t, "b.go", "package a\n\nfunc B() { other() }\n")
	ws.git(t, "commit", "-q", "-am", "other")
	ws.git(t, "checkout", "-q", "-")
	ws.configure = func(f *fakeServer) {
		f.on("test/ping", func(context.Context, jsonRaw) (any, error) { return nil, nil })
	}
	opts.Allow = AllowAll
	return ws, newManager(t, ws, opts)
}

func TestSyncSeesWhatGitSeesAgainstHead(t *testing.T) {
	otherB := "package a\n\nfunc B() { other() }\n"
	tests := []struct {
		name string
		// act changes the place after the server started (the first
		// query has not run yet unless open says so).
		act       func(t *testing.T, ws *fakeWS)
		open      string // a file a first query opens before act
		wantWatch map[string]int
		wantOpen  []string // open documents that get a didChange
		wantNone  bool
	}{
		{"an edit that was staged", func(t *testing.T, ws *fakeWS) {
			ws.write(t, "b.go", "package a\n\nfunc B() { 1 }\n")
			ws.git(t, "add", "b.go")
		}, "", map[string]int{"b.go": 2}, nil, false},
		{"checkout of a file from another branch", func(t *testing.T, ws *fakeWS) {
			ws.git(t, "checkout", "-q", "other", "--", "b.go")
		}, "", map[string]int{"b.go": 2}, nil, false},
		{"a branch switch that leaves the tree clean", func(t *testing.T, ws *fakeWS) {
			ws.git(t, "checkout", "-q", "other")
		}, "", map[string]int{"b.go": 2}, nil, false},
		{"a branch switch under an open document", func(t *testing.T, ws *fakeWS) {
			ws.git(t, "checkout", "-q", "other")
		}, "b.go", nil, []string{"b.go"}, false},
		{"a commit that changes nothing in the tree", func(t *testing.T, ws *fakeWS) {
			ws.git(t, "commit", "-q", "-am", "same tree")
		}, "", nil, nil, true},
		{"an ignored generated file", func(t *testing.T, ws *fakeWS) {
			ws.write(t, "gen.go", "package a\n")
		}, "", nil, nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ws, m := gitEnv(t, Options{})
			if tt.name == "a commit that changes nothing in the tree" {
				ws.write(t, "b.go", "package a\n\nfunc B() { 2 }\n")
			}
			if tt.open != "" {
				mustPing(t, m, tt.open)
			} else if _, err := m.Start(tctx(t), "go", ""); err != nil {
				t.Fatal(err)
			}
			srv := ws.server(0)
			tt.act(t, ws)
			meta := mustPing(t, m, "a.go")
			if meta.Behind {
				t.Fatalf("meta = %+v", meta)
			}
			got := map[string]int{}
			for _, w := range watchedCalls(t, srv) {
				for u, typ := range w {
					got[strings.TrimPrefix(u, "file://"+ws.dir+"/")] = typ
				}
			}
			if len(got) != len(tt.wantWatch) {
				t.Fatalf("watched = %v, want %v", got, tt.wantWatch)
			}
			for f, typ := range tt.wantWatch {
				if got[f] != typ {
					t.Errorf("watched %s = %d, want %d", f, got[f], typ)
				}
			}
			changes := docCalls(t, srv, "textDocument/didChange")
			if len(changes) != len(tt.wantOpen) {
				t.Fatalf("didChange = %+v, want %v", changes, tt.wantOpen)
			}
			for i, f := range tt.wantOpen {
				if changes[i].TextDocument.URI != ws.uri(f) {
					t.Errorf("didChange for %s, want %s", changes[i].TextDocument.URI, f)
				}
			}
			if tt.name == "a branch switch under an open document" && changes[0].ContentChanges[0].Text != otherB {
				t.Errorf("sent %q", changes[0].ContentChanges[0].Text)
			}
			if tt.wantNone && (len(got) != 0 || len(changes) != 0) {
				t.Fatalf("something was sent: %v %v", got, changes)
			}
		})
	}
}

func TestSyncListingOverTheBoundIsAFreshBaseline(t *testing.T) {
	ws, m := gitEnv(t, Options{MaxSyncFiles: 2})
	mustPing(t, m, "a.go")
	srv := ws.server(0)
	for _, f := range []string{"x.go", "y.go", "z.go"} {
		ws.write(t, f, "package a\n")
	}
	meta := mustPing(t, m, "a.go")
	if !meta.Behind || !strings.Contains(meta.Message, "may be behind") || !strings.Contains(meta.Message, "stopping it and starting it again") {
		t.Fatalf("meta = %+v", meta)
	}
	if len(watchedCalls(t, srv)) != 0 {
		t.Fatal("a listing over the bound was sent")
	}
	// Still over: still behind, as it was said.
	if meta := mustPing(t, m, "a.go"); !meta.Behind {
		t.Fatalf("meta = %+v", meta)
	}
	// Back within the bound: the files left are sent once, not behind.
	for _, f := range []string{"y.go", "z.go"} {
		if err := ws.Remove(context.Background(), f); err != nil {
			t.Fatal(err)
		}
	}
	meta = mustPing(t, m, "a.go")
	if meta.Behind || meta.Message != "" {
		t.Fatalf("meta = %+v", meta)
	}
	got := watchedCalls(t, srv)
	// x.go is sent once; the two that went are told gone.
	if len(got) != 1 || len(got[0]) != 3 || got[0][ws.uri("x.go")] != 2 || got[0][ws.uri("y.go")] != 3 || got[0][ws.uri("z.go")] != 3 {
		t.Fatalf("watched = %v", got)
	}
	mustPing(t, m, "a.go")
	if len(watchedCalls(t, srv)) != 1 {
		t.Fatal("sent again")
	}
}

func TestSyncHeadMovedWhileOverTheBoundIsToldOnceBackUnder(t *testing.T) {
	ws, m := gitEnv(t, Options{MaxSyncFiles: 2})
	mustPing(t, m, "a.go")
	srv := ws.server(0)
	for _, f := range []string{"x.go", "y.go", "z.go"} {
		ws.write(t, f, "package a\n")
	}
	ws.git(t, "checkout", "-q", "other") // HEAD moves; b.go differs
	if meta := mustPing(t, m, "a.go"); !meta.Behind {
		t.Fatalf("meta = %+v", meta)
	}
	for _, f := range []string{"y.go", "z.go"} {
		if err := ws.Remove(context.Background(), f); err != nil {
			t.Fatal(err)
		}
	}
	meta := mustPing(t, m, "a.go")
	if meta.Behind {
		t.Fatalf("meta = %+v", meta)
	}
	got := watchedCalls(t, srv)
	if len(got) != 1 || got[0][ws.uri("b.go")] != 2 || got[0][ws.uri("x.go")] != 2 {
		t.Fatalf("watched = %v", got)
	}
}

func TestSyncOldHeadGitNoLongerHasIsOneBehindThenNormal(t *testing.T) {
	ws, m := gitEnv(t, Options{})
	mustPing(t, m, "a.go")
	srv := ws.server(0)
	s := m.list()[0]
	s.syncMu.Lock()
	s.heads = map[string]string{"": strings.Repeat("ab", 20)} // an object id git does not have
	s.syncMu.Unlock()
	ws.git(t, "checkout", "-q", "other") // HEAD differs from it now
	meta := mustPing(t, m, "a.go")
	if !meta.Behind || !strings.Contains(meta.Message, "history was rewritten") || !strings.Contains(meta.Message, "stopping it and starting it again") {
		t.Fatalf("meta = %+v", meta)
	}
	if meta := mustPing(t, m, "a.go"); meta.Behind || meta.Message != "" {
		t.Fatalf("the next sync should be normal: %+v", meta)
	}
	// And it follows HEAD again.
	ws.git(t, "checkout", "-q", "-")
	mustPing(t, m, "a.go")
	got := watchedCalls(t, srv)
	if len(got) != 1 || got[0][ws.uri("b.go")] != 2 {
		t.Fatalf("watched = %v", got)
	}
}

func TestSyncAFileThatIsGoneAfterABranchSwitchIsDeleted(t *testing.T) {
	ws, m := gitEnv(t, Options{})
	ws.git(t, "checkout", "-q", "-b", "del")
	ws.git(t, "rm", "-q", "b.go")
	ws.git(t, "commit", "-q", "-m", "del")
	ws.git(t, "checkout", "-q", "-")
	if _, err := m.Start(tctx(t), "go", ""); err != nil {
		t.Fatal(err)
	}
	ws.git(t, "checkout", "-q", "del")
	mustPing(t, m, "a.go")
	got := watchedCalls(t, ws.server(0))
	if len(got) != 1 || len(got[0]) != 1 || got[0][ws.uri("b.go")] != 3 {
		t.Fatalf("watched = %v", got)
	}
}
