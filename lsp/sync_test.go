package lsp

import (
	"context"
	"encoding/json"
	"slices"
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
	want := map[string]int{ws.uri("b.go"): 2, ws.uri("c.go"): 2, ws.uri("README.md"): 3}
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
