package lsp

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func threePairs() []Pair {
	var out []Pair
	for _, n := range []string{"a", "b", "c"} {
		p := goPair
		p.Ecosystem, p.Dir = "go-"+n, n
		out = append(out, p)
	}
	return out
}

// tickClock is a clock that moves one second at each reading, so the
// order of queries is the order of times.
func tickClock() func() time.Time {
	var n atomic.Int64
	base := time.Unix(1_700_000_000, 0)
	return func() time.Time { return base.Add(time.Duration(n.Add(1)) * time.Second) }
}

func runningEnv(t *testing.T, opts Options) (*fakeWS, *Manager) {
	t.Helper()
	ws := newEnv(t, map[string]string{"a/x.go": "package a\n", "b/y.go": "package b\n", "c/z.go": "package c\n"}, true)
	ws.configure = func(f *fakeServer) {
		f.on("test/ping", func(context.Context, jsonRaw) (any, error) { return nil, nil })
	}
	opts.Allow = AllowAll
	opts.now = tickClock()
	return ws, newManager(t, ws, opts, threePairs()...)
}

func status(m *Manager, eco string) PairStatus {
	for _, st := range m.Status() {
		if st.Ecosystem == eco {
			return st
		}
	}
	return PairStatus{}
}

func TestMaxRunningStopsTheOldestAndSaysSo(t *testing.T) {
	_, m := runningEnv(t, Options{MaxRunning: 2})
	for _, f := range []string{"a/x.go", "b/y.go"} {
		if meta, err := ping(tctx(t), m, f); err != nil || !meta.Answered || len(meta.Stopped) != 0 {
			t.Fatalf("%s: %+v, %v", f, meta, err)
		}
	}
	meta, err := ping(tctx(t), m, "c/z.go")
	if err != nil || !meta.Answered {
		t.Fatalf("meta = %+v, %v", meta, err)
	}
	if len(meta.Stopped) != 1 || meta.Stopped[0] != "go-a in a" || !strings.Contains(meta.Message, "stopped go-a in a to start go-c in c; at most 2 run at once") {
		t.Fatalf("meta = %+v", meta)
	}
	if st := status(m, "go-a"); st.State != StateOff || st.StoppedFor != "go-c in c" || st.Starts != 1 {
		t.Fatalf("a = %+v", st)
	}
	if st := status(m, "go-b"); st.State != StateReady || st.StoppedFor != "" {
		t.Fatalf("b = %+v", st)
	}

	// Asking a again starts it, stops the oldest of the others (b), and
	// clears its own mark.
	meta, err = ping(tctx(t), m, "a/x.go")
	if err != nil || !meta.Answered || len(meta.Stopped) != 1 || meta.Stopped[0] != "go-b in b" {
		t.Fatalf("meta = %+v, %v", meta, err)
	}
	if st := status(m, "go-a"); st.State != StateReady || st.StoppedFor != "" || st.Starts != 2 {
		t.Fatalf("a = %+v", st)
	}
	if st := status(m, "go-b"); st.State != StateOff || st.StoppedFor != "go-a in a" || st.Starts != 1 {
		t.Fatalf("b = %+v", st)
	}
	if st := status(m, "go-c"); st.State != StateReady || st.Starts != 1 {
		t.Fatalf("c = %+v", st)
	}
}

func TestMaxRunningNeverStopsAServerWithAQueryInFlight(t *testing.T) {
	ws := newEnv(t, map[string]string{"a/x.go": "package a\n", "b/y.go": "package b\n", "c/z.go": "package c\n"}, true)
	busy := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	ws.configure = func(f *fakeServer) {
		f.on("test/ping", func(ctx context.Context, _ jsonRaw) (any, error) {
			// The first server's first ping is held.
			if f == ws.server(0) {
				once.Do(func() {
					close(busy)
					select {
					case <-release:
					case <-ctx.Done():
					}
				})
			}
			return nil, nil
		})
	}
	m := newManager(t, ws, Options{Allow: AllowAll, MaxRunning: 1, now: tickClock()}, threePairs()...)
	first := make(chan Meta, 1)
	go func() { meta, _ := ping(tctx(t), m, "a/x.go"); first <- meta }()
	<-busy

	meta, err := ping(tctx(t), m, "b/y.go")
	if err != nil || meta.Answered || !strings.Contains(meta.Message, "1 language servers are running, the cap; stop one with language_server stop") {
		t.Fatalf("meta = %+v, %v", meta, err)
	}
	if st := status(m, "go-b"); st.State != StateOff || st.Starts != 0 {
		t.Fatalf("b = %+v", st)
	}
	res, err := m.Start(tctx(t), "go-b", "b")
	if err != nil || res.Started || !strings.Contains(res.Message, "the cap") || len(res.Stopped) != 0 {
		t.Fatalf("start = %+v, %v", res, err)
	}
	if st := status(m, "go-a"); st.State != StateReady || st.StoppedFor != "" {
		t.Fatalf("a = %+v", st)
	}

	close(release)
	if meta := <-first; !meta.Answered {
		t.Fatalf("first = %+v", meta)
	}
	// Idle now: b's query stops a.
	meta, err = ping(tctx(t), m, "b/y.go")
	if err != nil || !meta.Answered || len(meta.Stopped) != 1 || meta.Stopped[0] != "go-a in a" {
		t.Fatalf("meta = %+v, %v", meta, err)
	}
}

func TestMaxRunningStartReportsWhatItStopped(t *testing.T) {
	_, m := runningEnv(t, Options{MaxRunning: 1})
	if res, err := m.Start(tctx(t), "go-a", "a"); err != nil || !res.Started || len(res.Stopped) != 0 {
		t.Fatalf("start a = %+v, %v", res, err)
	}
	res, err := m.Start(tctx(t), "go-b", "b")
	if err != nil || !res.Started || len(res.Stopped) != 1 || res.Stopped[0] != "go-a in a" ||
		!strings.Contains(res.Message, "stopped go-a in a to start go-b in b; at most 1 run at once") || res.Status.State != StateReady {
		t.Fatalf("start b = %+v, %v", res, err)
	}
	if st := status(m, "go-a"); st.StoppedFor != "go-b in b" {
		t.Fatalf("a = %+v", st)
	}
}

func TestMaxRunningNegativeIsNoCapAndZeroIsFour(t *testing.T) {
	_, m := runningEnv(t, Options{MaxRunning: -1})
	for _, f := range []string{"a/x.go", "b/y.go", "c/z.go"} {
		if meta, _ := ping(tctx(t), m, f); !meta.Answered || len(meta.Stopped) != 0 {
			t.Fatalf("%s: %+v", f, meta)
		}
	}
	for _, st := range m.Status() {
		if st.State != StateReady || st.Starts != 1 || st.StoppedFor != "" {
			t.Fatalf("status = %+v", st)
		}
	}
	if got := (Options{}).withDefaults().MaxRunning; got != 4 {
		t.Fatalf("default = %d", got)
	}
	if got := (Options{MaxRunning: -1}).withDefaults().MaxRunning; got != -1 {
		t.Fatalf("negative = %d", got)
	}
}

func TestMaxRunningUnderConcurrentQueriesNeverPassesTheCap(t *testing.T) {
	_, m := runningEnv(t, Options{MaxRunning: 2})
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f := []string{"a/x.go", "b/y.go", "c/z.go"}[i%3]
			_, _ = ping(tctx(t), m, f)
			n := 0
			for _, st := range m.Status() {
				if st.State == StateStarting || st.State == StateReady {
					n++
				}
			}
			if n > 2 {
				t.Errorf("%d servers running", n)
			}
		}()
	}
	wg.Wait()
}

func (w *fakeWS) live() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, p := range w.procs {
		if !p.closed() {
			n++
		}
	}
	return n
}

func TestCloseRacingStartsAndEvictionsLeavesNothingRunning(t *testing.T) {
	before := runtime.NumGoroutine()
	for round := range 50 {
		ws := newEnv(t, map[string]string{"a/x.go": "package a\n", "b/y.go": "package b\n", "c/z.go": "package c\n"}, false)
		ws.configure = func(f *fakeServer) {
			f.on("test/ping", func(context.Context, jsonRaw) (any, error) { return nil, nil })
		}
		m, err := NewManager(ws, threePairs(), Options{Allow: AllowAll, MaxRunning: 1, CloseTimeout: 2 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for i := range 6 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				f := []string{"a/x.go", "b/y.go", "c/z.go"}[i%3]
				if i%2 == 0 {
					_, _ = ping(tctx(t), m, f) // a start, evicting another
				} else {
					_, _ = m.Start(tctx(t), threePairs()[i%3].Ecosystem, threePairs()[i%3].Dir)
				}
			}()
		}
		time.Sleep(time.Duration(round%5) * time.Millisecond)
		if err := m.Close(); err != nil {
			t.Fatal(err)
		}
		wg.Wait()
		eventually(t, "no process left running", func() bool { return ws.live() == 0 })
		for _, st := range m.Status() {
			if st.State == StateStarting || st.State == StateReady {
				t.Fatalf("round %d: %+v after close", round, st)
			}
		}
		if _, err := m.Start(tctx(t), "go-a", "a"); !errors.Is(err, ErrClosed) {
			t.Fatalf("start after close: %v", err)
		}
	}
	eventually(t, "goroutines to end", func() bool { return runtime.NumGoroutine() <= before+30 })
}

func TestHintsReplaceTheMethodNamesInMessages(t *testing.T) {
	opts := Options{StartHint: "the start tool", StopHint: "the stop tool", MaxRunning: 1}
	// A failed server.
	ws := newEnv(t, basicFiles, true)
	ws.startErr = errors.New("no such program")
	m := newManager(t, ws, Options{Allow: AllowAll, StartHint: opts.StartHint})
	meta, _ := ping(tctx(t), m, "a.go")
	if !strings.Contains(meta.Message, "Start it again with the start tool") {
		t.Fatalf("message = %q", meta.Message)
	}
	meta, _ = ping(tctx(t), m, "a.go")
	if !strings.Contains(meta.Message, "with the start tool;") || strings.Contains(meta.Message, "with Start") {
		t.Fatalf("message = %q", meta.Message)
	}
	// The cap's refusal, with every server busy.
	ws2 := newEnv(t, map[string]string{"a/x.go": "package a\n", "b/y.go": "package b\n"}, true)
	busy, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	ws2.configure = func(f *fakeServer) {
		f.on("test/ping", func(ctx context.Context, _ jsonRaw) (any, error) {
			once.Do(func() { close(busy); <-release })
			return nil, nil
		})
	}
	opts.Allow = AllowAll
	m2 := newManager(t, ws2, opts, threePairs()[:2]...)
	go func() { _, _ = ping(tctx(t), m2, "a/x.go") }()
	<-busy
	meta, _ = ping(tctx(t), m2, "b/y.go")
	close(release)
	if !strings.Contains(meta.Message, "stop one with the stop tool") {
		t.Fatalf("message = %q", meta.Message)
	}
	// The defaults keep today's wording.
	d := Options{}.withDefaults()
	if d.StartHint != "Start" || d.StopHint != "language_server stop" {
		t.Fatalf("defaults = %q, %q", d.StartHint, d.StopHint)
	}
}

func TestNoRunningServerAnswersWithHowToStartOne(t *testing.T) {
	ws := newEnv(t, basicFiles, true)
	m := newManager(t, ws, Options{Allow: AllowAll, StartHint: "the start tool"})
	d, err := m.Diagnostics(tctx(t), "")
	if err != nil || d.Answered || d.Settled || len(d.Pairs) != 1 || !strings.Contains(d.Message, "no language server is running") || !strings.Contains(d.Message, "the start tool") {
		t.Fatalf("diagnostics = %+v, %v", d, err)
	}
	if d.Diagnostics == nil || len(d.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %#v", d.Diagnostics)
	}
	s, err := m.WorkspaceSymbols(tctx(t), "x")
	if err != nil || s.Answered || len(s.Pairs) != 1 || !strings.Contains(s.Message, "the start tool") {
		t.Fatalf("symbols = %+v, %v", s, err)
	}
	if ws.startCount() != 0 {
		t.Fatal("something was started")
	}
}

func TestPairForAgreesWithWhatAQueryPicks(t *testing.T) {
	ws := newEnv(t, map[string]string{
		"x.go": "package x\n", "sub/y.go": "package y\n", "sub/deep/z.go": "package z\n",
		"web/app.tsx": "x\n", "web/app.py": "x\n", "notes.md": "x\n",
	}, true)
	ws.configure = func(f *fakeServer) {
		f.on("test/ping", func(context.Context, jsonRaw) (any, error) { return nil, nil })
	}
	sub, deep, web := goPair, goPair, Shipped()["typescript"]
	sub.Ecosystem, sub.Dir = "go-sub", "sub"
	deep.Ecosystem, deep.Dir = "go-deep", "sub/deep"
	web.Dir = "web"
	m := newManager(t, ws, Options{Allow: AllowAll}, goPair, sub, deep, web)
	for file, want := range map[string]string{
		"x.go": "go", "sub/y.go": "go-sub", "sub/deep/z.go": "go-deep",
		"web/app.tsx": "typescript", "web/app.py": "", "notes.md": "", "../x.go": "", "": "",
	} {
		st, ok := m.PairFor(file)
		if (want != "") != ok || st.Ecosystem != want {
			t.Errorf("PairFor(%q) = %q, %v; want %q", file, st.Ecosystem, ok, want)
		}
	}
	if ws.startCount() != 0 {
		t.Fatal("PairFor started something")
	}
	// A query picks the same pair, and then PairFor shows its state.
	meta, err := ping(tctx(t), m, "sub/deep/z.go")
	if err != nil || !meta.Answered || meta.Server.Ecosystem != "go-deep" {
		t.Fatalf("meta = %+v, %v", meta, err)
	}
	if st, _ := m.PairFor("sub/deep/z.go"); st.Ecosystem != "go-deep" || st.State != StateReady || st.Starts != 1 {
		t.Fatalf("status = %+v", st)
	}
	if len(ws.server(0).calls("textDocument/didOpen")) != 1 {
		t.Fatal("unexpected traffic to the server")
	}
	before := len(ws.server(0).calls("workspace/didChangeWatchedFiles"))
	m.PairFor("sub/deep/z.go")
	if len(ws.server(0).calls("workspace/didChangeWatchedFiles")) != before || ws.startCount() != 1 {
		t.Fatal("PairFor touched the server")
	}
}
