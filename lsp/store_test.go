package lsp

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func storedURIs(m *Manager) []string {
	s := m.servers[0]
	s.dmu.Lock()
	defer s.dmu.Unlock()
	var out []string
	for u := range s.diags {
		out = append(out, u)
	}
	return out
}

func storeEnv(t *testing.T, opts Options, n int) (*fakeWS, *Manager) {
	files := map[string]string{}
	for i := 1; i <= n; i++ {
		files[fmt.Sprintf("f%d.go", i)] = "package a\n\nvar X int\n"
	}
	ws := newEnv(t, files, true)
	ws.configure = func(f *fakeServer) {}
	opts.Allow = AllowAll
	opts.SettleTimeout = 200 * time.Millisecond
	m := newManager(t, ws, opts)
	if _, err := m.Start(tctx(t), "go", ""); err != nil {
		t.Fatal(err)
	}
	return ws, m
}

// publishedAll publishes an error for each uri and waits until the
// client has handled n of the publishes that name files under the root
// (notifications are handled in order).
func publishedAll(t *testing.T, ws *fakeWS, m *Manager, n int, uris ...string) {
	t.Helper()
	srv := ws.server(0)
	for _, u := range uris {
		srv.publish(u, nil, diag(0, 0, 1, 1, nil, "x"))
	}
	eventually(t, "the publishes to arrive", func() bool {
		s := m.servers[0]
		s.dmu.Lock()
		defer s.dmu.Unlock()
		return s.pubSeq >= n
	})
}

func TestStoredDiagnosticsAreOnlyFilesUnderTheRoot(t *testing.T) {
	ws, m := storeEnv(t, Options{}, 1)
	publishedAll(t, ws, m, 1,
		"untitled:Untitled-1",
		"file:///usr/lib/go/src/os/file.go",
		"file://"+ws.dir+"x/other.go", // a sibling whose name starts with the root's
		ws.uri("f1.go"),
	)
	got := storedURIs(m)
	if len(got) != 1 {
		t.Fatalf("stored = %v", got)
	}
}

func TestFilesKeptAreBoundedAndTheCutIsReported(t *testing.T) {
	ws, m := storeEnv(t, Options{MaxFilesKept: 3}, 6)
	var uris []string
	for i := 1; i <= 6; i++ {
		uris = append(uris, ws.uri(fmt.Sprintf("f%d.go", i)))
	}
	publishedAll(t, ws, m, len(uris), uris...)
	if n := len(storedURIs(m)); n != 3 {
		t.Fatalf("stored %d files, want 3", n)
	}
	res, err := m.Diagnostics(tctx(t), "")
	if err != nil || !res.Answered {
		t.Fatalf("res = %+v, %v", res, err)
	}
	if res.FilesNotKept != 3 || !res.Truncated || res.Message != "the server reported more files than are kept" {
		t.Fatalf("res = %+v", res)
	}
	// A file already kept can still be republished.
	ws.server(0).publish(uris[0], nil, diag(0, 0, 1, 1, nil, "again"))
	eventually(t, "the republish", func() bool {
		s := m.servers[0]
		s.dmu.Lock()
		defer s.dmu.Unlock()
		p := s.diags[uris[0]]
		return p != nil && len(p.items) == 1 && p.items[0].Message == "again"
	})
}

func TestItemsKeptPerFileAreBoundedErrorsFirst(t *testing.T) {
	ws, m := storeEnv(t, Options{MaxItemsKept: 2}, 1)
	uri := ws.uri("f1.go")
	ws.server(0).publish(uri, nil,
		diag(0, 0, 1, 4, nil, "hint"), diag(1, 0, 1, 1, nil, "error1"),
		diag(2, 0, 1, 2, nil, "warning"), diag(3, 0, 1, 1, nil, "error2"))
	eventually(t, "the publish", func() bool { return len(storedURIs(m)) == 1 })
	res, err := m.Diagnostics(tctx(t), "")
	if err != nil || !res.Answered {
		t.Fatalf("res = %+v, %v", res, err)
	}
	var msgs []string
	for _, d := range res.Diagnostics {
		msgs = append(msgs, d.Message)
	}
	if strings.Join(msgs, ",") != "error1,error2" || res.NotKept != 2 || !res.Truncated || res.Total != 2 {
		t.Fatalf("msgs = %v, res = %+v", msgs, res)
	}
}

func TestNoFileIsReadBeyondTheCut(t *testing.T) {
	ws, m := storeEnv(t, Options{MaxDiagnostics: 3}, 8)
	var uris []string
	for i := 1; i <= 8; i++ {
		uris = append(uris, ws.uri(fmt.Sprintf("f%d.go", i)))
	}
	publishedAll(t, ws, m, len(uris), uris...)
	res, err := m.Diagnostics(tctx(t), "")
	if err != nil || !res.Answered || len(res.Diagnostics) != 3 {
		t.Fatalf("res = %+v, %v", res, err)
	}
	// Ordered by name before any file is read: f1, f2 and f3 survive.
	for i := 1; i <= 8; i++ {
		name := fmt.Sprintf("f%d.go", i)
		reads := ws.opened(name)
		if i <= 3 && reads == 0 {
			t.Errorf("%s survived the cut and was not read", name)
		}
		if i > 3 && reads != 0 {
			t.Errorf("%s was cut and read %d times", name, reads)
		}
	}
	if res.Omitted != 5 || res.Total != 8 {
		t.Fatalf("omitted = %d, total = %d", res.Omitted, res.Total)
	}
}

func TestHugeDiagnosticTextIsClippedWhenItArrives(t *testing.T) {
	ws, m := storeEnv(t, Options{}, 1)
	uri := ws.uri("f1.go")
	huge := strings.Repeat("é", 1<<20) // 2 MiB
	ws.server(0).publish(uri, nil, map[string]any{
		"range":    loc("", 0, 0, 1)["range"],
		"severity": 1,
		"source":   strings.Repeat("s", 10000),
		"code":     strings.Repeat("c", 10000),
		"message":  huge,
	})
	eventually(t, "the publish", func() bool { return len(storedURIs(m)) == 1 })
	s := m.servers[0]
	s.dmu.Lock()
	d := s.diags[uri].items[0]
	s.dmu.Unlock()
	if len(d.Message) > maxDiagnosticMessageBytes+3 || !strings.HasSuffix(d.Message, "...") || !utf8.ValidString(d.Message) {
		t.Fatalf("message is %d bytes", len(d.Message))
	}
	if len(d.Source) > 256 || len(codeText(d.Code)) > 256 || !utf8.ValidString(d.Source) {
		t.Fatalf("source %d bytes, code %d bytes", len(d.Source), len(codeText(d.Code)))
	}
	res, err := m.Diagnostics(tctx(t), "")
	if err != nil || len(res.Diagnostics) != 1 || len(res.Diagnostics[0].Message) > maxDiagnosticMessageBytes+3 {
		t.Fatalf("res = %+v, %v", res, err)
	}
}
