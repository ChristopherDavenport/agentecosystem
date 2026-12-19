package lsp

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// ping asks a trivial question of the server covering file, so the
// state machine moves as a real query would move it.
func ping(ctx context.Context, m *Manager, file string) (Meta, error) {
	return m.ask(ctx, file, func(ctx context.Context, q *asked) error {
		return q.sess.conn.Call(ctx, "test/ping", nil, nil)
	})
}

func stateOf(m *Manager) PairStatus { return m.Status()[0] }

func allowAs(err error) func(context.Context, Pair) error {
	return func(context.Context, Pair) error { return err }
}

func TestStartPolicy(t *testing.T) {
	tests := []struct {
		name       string
		allow      func(context.Context, Pair) error
		wantAnswer bool
		wantMsg    string
		wantStarts int
	}{
		{"allowed", AllowAll, true, "", 1},
		{"refused with what would allow it", allowAs(errors.New("set lsp.allow to go")), false, "set lsp.allow to go", 0},
		{"no policy refuses", nil, false, "no Allow policy", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ws := newEnv(t, basicFiles, true)
			ws.configure = func(f *fakeServer) {
				f.on("test/ping", func(context.Context, jsonRaw) (any, error) { return nil, nil })
			}
			m := newManager(t, ws, Options{Allow: tt.allow})
			meta, err := ping(tctx(t), m, "a.go")
			if err != nil {
				t.Fatal(err)
			}
			if meta.Answered != tt.wantAnswer {
				t.Fatalf("answered = %v, message %q", meta.Answered, meta.Message)
			}
			if !strings.Contains(meta.Message, tt.wantMsg) {
				t.Fatalf("message %q lacks %q", meta.Message, tt.wantMsg)
			}
			if !tt.wantAnswer && !strings.Contains(meta.Message, "gopls") {
				t.Fatalf("message %q does not name the command", meta.Message)
			}
			if got := ws.startCount(); got != tt.wantStarts {
				t.Fatalf("processes started = %d, want %d", got, tt.wantStarts)
			}
			st := stateOf(m)
			wantState := StateReady
			if !tt.wantAnswer {
				wantState = StateOff
			}
			if st.State != wantState || st.Starts != tt.wantStarts || meta.State != wantState {
				t.Fatalf("status = %+v, meta state %q", st, meta.State)
			}
		})
	}
}

func TestNoPairCoversFile(t *testing.T) {
	ws := newEnv(t, basicFiles, true)
	m := newManager(t, ws, Options{Allow: AllowAll})
	meta, err := ping(tctx(t), m, "README.md")
	if err != nil {
		t.Fatal(err)
	}
	if meta.Answered || !strings.Contains(meta.Message, "no language server covers README.md") || len(meta.Pairs) != 1 {
		t.Fatalf("meta = %+v", meta)
	}
	if ws.startCount() != 0 {
		t.Fatal("a file no pair covers started a server")
	}
}

func TestPickDeepestDir(t *testing.T) {
	ws := newEnv(t, map[string]string{"x.go": "package x\n", "sub/y.go": "package y\n"}, true)
	sub := goPair
	sub.Ecosystem, sub.Dir = "go-sub", "sub"
	m := newManager(t, ws, Options{Allow: AllowAll}, goPair, sub)
	for file, want := range map[string]string{"x.go": "go", "sub/y.go": "go-sub"} {
		if got := m.pick(file).pair.Ecosystem; got != want {
			t.Errorf("pick(%s) = %s, want %s", file, got, want)
		}
	}
}

func TestStartTimeoutThenFailedUntilStart(t *testing.T) {
	ws := newEnv(t, basicFiles, true)
	attempt := 0
	ws.configure = func(f *fakeServer) {
		attempt++
		if attempt == 1 {
			f.on("initialize", func(ctx context.Context, _ jsonRaw) (any, error) {
				f.log("loading the workspace failed")
				<-ctx.Done()
				return nil, ctx.Err()
			})
		}
		f.on("test/ping", func(context.Context, jsonRaw) (any, error) { return nil, nil })
	}
	m := newManager(t, ws, Options{Allow: AllowAll, StartTimeout: 100 * time.Millisecond})
	meta, err := ping(tctx(t), m, "a.go")
	if err != nil {
		t.Fatal(err)
	}
	if meta.Answered || meta.State != StateFailed || !strings.Contains(meta.Message, "did not answer initialize") {
		t.Fatalf("meta = %+v", meta)
	}
	if !strings.Contains(stateOf(m).Failure, "loading the workspace failed") {
		t.Fatalf("failure %q lacks what the server printed", stateOf(m).Failure)
	}
	eventually(t, "the process to be closed", func() bool { return ws.proc(0).closed() })

	// A second query answers failed and names Start; nothing restarts it.
	meta, err = ping(tctx(t), m, "a.go")
	if err != nil {
		t.Fatal(err)
	}
	if meta.Answered || meta.State != StateFailed || !strings.Contains(meta.Message, "Start") {
		t.Fatalf("meta = %+v", meta)
	}
	if ws.startCount() != 1 {
		t.Fatalf("starts = %d; a failed server was restarted", ws.startCount())
	}

	res, err := m.Start(tctx(t), "go", "")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Started || res.Status.State != StateReady || res.Status.Starts != 2 {
		t.Fatalf("start = %+v", res)
	}
	if meta, _ = ping(tctx(t), m, "a.go"); !meta.Answered {
		t.Fatalf("meta = %+v", meta)
	}
}

func TestProcessDiesWhileReady(t *testing.T) {
	ws := newEnv(t, basicFiles, true)
	ws.configure = func(f *fakeServer) {
		f.on("test/ping", func(context.Context, jsonRaw) (any, error) { return nil, nil })
	}
	m := newManager(t, ws, Options{Allow: AllowAll})
	if meta, _ := ping(tctx(t), m, "a.go"); !meta.Answered {
		t.Fatalf("meta = %+v", meta)
	}
	ws.server(0).log("panic: out of cheese")
	eventually(t, "the log line to arrive", func() bool {
		s := m.servers[0]
		s.mu.Lock()
		defer s.mu.Unlock()
		return strings.Contains(string(s.printed), "cheese")
	})
	ws.server(0).die()
	eventually(t, "failed", func() bool { return stateOf(m).State == StateFailed })
	if !strings.Contains(stateOf(m).Failure, "out of cheese") {
		t.Fatalf("failure = %q", stateOf(m).Failure)
	}
	meta, err := ping(tctx(t), m, "a.go")
	if err != nil {
		t.Fatal(err)
	}
	if meta.Answered || meta.State != StateFailed || !strings.Contains(meta.Message, "Start") {
		t.Fatalf("meta = %+v", meta)
	}
	if ws.startCount() != 1 {
		t.Fatalf("a dead server was restarted: %d starts", ws.startCount())
	}
	res, err := m.Start(tctx(t), "go", "")
	if err != nil || res.Status.State != StateReady || res.Status.Starts != 2 {
		t.Fatalf("start = %+v, %v", res, err)
	}
}

func TestProcessDiesDuringQuery(t *testing.T) {
	ws := newEnv(t, basicFiles, true)
	asked := make(chan struct{})
	ws.configure = func(f *fakeServer) {
		f.on("test/ping", func(ctx context.Context, _ jsonRaw) (any, error) {
			close(asked)
			<-ctx.Done()
			return nil, ctx.Err()
		})
	}
	m := newManager(t, ws, Options{Allow: AllowAll})
	type result struct {
		meta Meta
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		meta, err := ping(tctx(t), m, "a.go")
		ch <- result{meta, err}
	}()
	<-asked
	ws.server(0).die()
	r := <-ch
	if r.err != nil || r.meta.Answered || r.meta.State != StateFailed || !strings.Contains(r.meta.Message, "ended") {
		t.Fatalf("result = %+v, %v", r.meta, r.err)
	}
}

func TestStopFromEachState(t *testing.T) {
	t.Run("ready", func(t *testing.T) {
		ws := newEnv(t, basicFiles, true)
		ws.configure = func(f *fakeServer) {
			f.on("test/ping", func(context.Context, jsonRaw) (any, error) { return nil, nil })
		}
		m := newManager(t, ws, Options{Allow: AllowAll})
		if meta, _ := ping(tctx(t), m, "a.go"); !meta.Answered {
			t.Fatalf("meta = %+v", meta)
		}
		st, err := m.Stop(tctx(t), "go", "")
		if err != nil || st.State != StateOff || st.Starts != 1 {
			t.Fatalf("stop = %+v, %v", st, err)
		}
		eventually(t, "the process to be closed", func() bool { return ws.proc(0).closed() })
		// A query after a stop starts it again, as from any off.
		if meta, _ := ping(tctx(t), m, "a.go"); !meta.Answered || stateOf(m).Starts != 2 {
			t.Fatalf("meta = %+v, status %+v", meta, stateOf(m))
		}
	})
	t.Run("starting answers the waiting queries stopped", func(t *testing.T) {
		ws := newEnv(t, basicFiles, true)
		started := make(chan struct{})
		ws.configure = func(f *fakeServer) {
			f.on("initialize", func(ctx context.Context, _ jsonRaw) (any, error) {
				close(started)
				<-ctx.Done()
				return nil, ctx.Err()
			})
		}
		m := newManager(t, ws, Options{Allow: AllowAll})
		ch := make(chan Meta, 2)
		go func() { meta, _ := ping(tctx(t), m, "a.go"); ch <- meta }()
		<-started
		go func() { meta, _ := ping(tctx(t), m, "a.go"); ch <- meta }()
		time.Sleep(50 * time.Millisecond) // let the second query reach its wait
		st, err := m.Stop(tctx(t), "go", "")
		if err != nil || st.State != StateOff {
			t.Fatalf("stop = %+v, %v", st, err)
		}
		for range 2 {
			meta := <-ch
			if meta.Answered || !strings.Contains(meta.Message, "stopped") {
				t.Fatalf("meta = %+v", meta)
			}
		}
		if stateOf(m).State != StateOff {
			t.Fatalf("status = %+v", stateOf(m))
		}
	})
	t.Run("failed", func(t *testing.T) {
		ws := newEnv(t, basicFiles, true)
		ws.startErr = errors.New("no such program")
		m := newManager(t, ws, Options{Allow: AllowAll})
		meta, _ := ping(tctx(t), m, "a.go")
		if meta.Answered || meta.State != StateFailed || !strings.Contains(meta.Message, "no such program") {
			t.Fatalf("meta = %+v", meta)
		}
		st, err := m.Stop(tctx(t), "go", "")
		if err != nil || st.State != StateOff || st.Failure != "" {
			t.Fatalf("stop = %+v, %v", st, err)
		}
	})
	t.Run("off", func(t *testing.T) {
		m := newManager(t, newEnv(t, basicFiles, true), Options{Allow: AllowAll})
		st, err := m.Stop(tctx(t), "go", "")
		if err != nil || st.State != StateOff {
			t.Fatalf("stop = %+v, %v", st, err)
		}
	})
}

func TestStopEndsQueryInFlight(t *testing.T) {
	ws := newEnv(t, basicFiles, true)
	asked := make(chan struct{})
	ws.configure = func(f *fakeServer) {
		f.on("test/ping", func(ctx context.Context, _ jsonRaw) (any, error) {
			close(asked)
			<-ctx.Done()
			return nil, ctx.Err()
		})
	}
	m := newManager(t, ws, Options{Allow: AllowAll})
	ch := make(chan Meta, 1)
	go func() { meta, _ := ping(tctx(t), m, "a.go"); ch <- meta }()
	<-asked
	if _, err := m.Stop(tctx(t), "go", ""); err != nil {
		t.Fatal(err)
	}
	meta := <-ch
	if meta.Answered || !strings.Contains(meta.Message, "stopped") {
		t.Fatalf("meta = %+v", meta)
	}
}

func TestSecondQueryWhileStartingWaitsOnTheSameStart(t *testing.T) {
	ws := newEnv(t, basicFiles, true)
	release := make(chan struct{})
	started := make(chan struct{})
	ws.configure = func(f *fakeServer) {
		f.on("initialize", func(ctx context.Context, _ jsonRaw) (any, error) {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
			return map[string]any{"capabilities": map[string]any{}}, nil
		})
		f.on("test/ping", func(context.Context, jsonRaw) (any, error) { return nil, nil })
	}
	m := newManager(t, ws, Options{Allow: AllowAll})
	var wg sync.WaitGroup
	metas := make([]Meta, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			metas[i], _ = ping(tctx(t), m, "a.go")
		}()
		if i == 0 {
			<-started
		}
	}
	time.Sleep(50 * time.Millisecond)
	if stateOf(m).State != StateStarting {
		t.Fatalf("status = %+v", stateOf(m))
	}
	close(release)
	wg.Wait()
	for i, meta := range metas {
		if !meta.Answered {
			t.Fatalf("query %d: %+v", i, meta)
		}
	}
	if ws.startCount() != 1 || stateOf(m).Starts != 1 {
		t.Fatalf("starts = %d, status %+v", ws.startCount(), stateOf(m))
	}
}

func TestStartExplicit(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		m := newManager(t, newEnv(t, basicFiles, true), Options{Allow: allowAs(errors.New("config says no"))})
		res, err := m.Start(tctx(t), "go", "")
		if err != nil || res.Started || !strings.Contains(res.Message, "config says no") || res.Status.State != StateOff {
			t.Fatalf("start = %+v, %v", res, err)
		}
	})
	t.Run("ready is left alone", func(t *testing.T) {
		ws := newEnv(t, basicFiles, true)
		m := newManager(t, ws, Options{Allow: AllowAll})
		for i := range 2 {
			res, err := m.Start(tctx(t), "go", "")
			if err != nil || res.Started != (i == 0) || res.Status.State != StateReady || res.Status.Starts != 1 {
				t.Fatalf("start %d = %+v, %v", i, res, err)
			}
		}
	})
	t.Run("unknown pair", func(t *testing.T) {
		m := newManager(t, newEnv(t, basicFiles, true), Options{Allow: AllowAll})
		if _, err := m.Start(tctx(t), "rust", ""); !errors.Is(err, ErrNoPair) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestClose(t *testing.T) {
	ws := newEnv(t, basicFiles, true)
	ws.configure = func(f *fakeServer) {
		f.on("test/ping", func(context.Context, jsonRaw) (any, error) { return nil, nil })
	}
	m := newManager(t, ws, Options{Allow: AllowAll})
	if meta, _ := ping(tctx(t), m, "a.go"); !meta.Answered {
		t.Fatalf("meta = %+v", meta)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	srv := ws.server(0)
	if len(srv.calls("shutdown")) != 1 {
		t.Fatalf("shutdown calls = %d", len(srv.calls("shutdown")))
	}
	eventually(t, "exit", func() bool { return len(srv.calls("exit")) == 1 })
	if !ws.proc(0).closed() {
		t.Fatal("the process was not closed")
	}
	if _, err := ping(tctx(t), m, "a.go"); !errors.Is(err, ErrClosed) {
		t.Fatalf("err = %v", err)
	}
	if got := stateOf(m).State; got != StateOff {
		t.Fatalf("state = %s", got)
	}
}

func TestStatusListsEveryPair(t *testing.T) {
	ws := newEnv(t, map[string]string{"x.go": "package x\n", "sub/y.go": "package y\n"}, true)
	sub := goPair
	sub.Ecosystem, sub.Dir = "go-sub", "sub"
	m := newManager(t, ws, Options{Allow: AllowAll}, goPair, sub)
	if _, err := m.Start(tctx(t), "go-sub", "sub"); err != nil {
		t.Fatal(err)
	}
	got := m.Status()
	if len(got) != 2 || got[0].State != StateOff || got[0].Starts != 0 || got[1].State != StateReady || got[1].Starts != 1 {
		t.Fatalf("status = %+v", got)
	}
	if got[1].Command[0] != "gopls" {
		t.Fatalf("command = %v", got[1].Command)
	}
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if ws.starts[0].Dir != "sub" {
		t.Fatalf("started in %q, want the pair's Dir", ws.starts[0].Dir)
	}
}

func TestNewManagerRefusesBadPairs(t *testing.T) {
	ws := newEnv(t, basicFiles, false)
	tests := []struct {
		name  string
		pairs []Pair
	}{
		{"no command", []Pair{{Ecosystem: "go", Globs: []string{"*.go"}}}},
		{"no globs", []Pair{{Ecosystem: "go", Command: []string{"gopls"}}}},
		{"outside", []Pair{{Ecosystem: "go", Command: []string{"gopls"}, Globs: []string{"*.go"}, Dir: "../x"}}},
		{"duplicate", []Pair{goPair, goPair}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := NewManager(ws, tt.pairs, Options{}); err == nil {
				t.Fatal("no error")
			}
		})
	}
}

func TestAllowRunsWithoutHoldingTheLocks(t *testing.T) {
	ws := newEnv(t, basicFiles, true)
	ws.configure = func(f *fakeServer) {
		f.on("test/ping", func(context.Context, jsonRaw) (any, error) { return nil, nil })
	}
	inAllow := make(chan struct{}, 4)
	release := make(chan struct{})
	allow := func(ctx context.Context, _ Pair) error {
		inAllow <- struct{}{}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	m := newManager(t, ws, Options{Allow: allow})
	first := make(chan Meta, 1)
	go func() { meta, _ := ping(tctx(t), m, "a.go"); first <- meta }()
	<-inAllow

	// Meanwhile the pair is off, as machine 3 says, and nothing waits on
	// the policy but the call that asked it.
	done := make(chan struct{})
	go func() {
		defer close(done)
		if st := m.Status()[0]; st.State != StateOff || st.Starts != 0 {
			t.Errorf("status = %+v", st)
		}
		st, err := m.Stop(tctx(t), "go", "")
		if err != nil || st.State != StateOff {
			t.Errorf("stop = %+v, %v", st, err)
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Status or Stop waited on the policy")
	}
	// A query with a short context returns at its context, not at the
	// policy.
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := ping(ctx, m, "a.go"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	close(release)
	if meta := <-first; !meta.Answered {
		t.Fatalf("meta = %+v", meta)
	}
	if st := stateOf(m); st.State != StateReady || st.Starts != 1 {
		t.Fatalf("status = %+v", st)
	}
}

func TestStartThatHangsFailsAtTheStartBound(t *testing.T) {
	ws := newEnv(t, basicFiles, true)
	ws.hang = make(chan struct{})
	m := newManager(t, ws, Options{Allow: AllowAll, StartTimeout: 100 * time.Millisecond})
	meta, err := ping(tctx(t), m, "a.go")
	if err != nil {
		t.Fatal(err)
	}
	if meta.Answered || meta.State != StateFailed || !strings.Contains(meta.Message, "not started within") {
		t.Fatalf("meta = %+v", meta)
	}
	// The start that finishes late is ended, not leaked.
	close(ws.hang)
	eventually(t, "the late process to be closed", func() bool {
		ws.mu.Lock()
		defer ws.mu.Unlock()
		return len(ws.procs) == 1 && ws.procs[0].closed()
	})
}

func TestStartAndQueriesRaceWithClose(t *testing.T) {
	for range 20 {
		ws := newEnv(t, basicFiles, false)
		ws.configure = func(f *fakeServer) {
			f.on("test/ping", func(context.Context, jsonRaw) (any, error) { return nil, nil })
		}
		m, err := NewManager(ws, []Pair{goPair}, Options{Allow: AllowAll})
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(2)
			go func() {
				defer wg.Done()
				_, _ = ping(tctx(t), m, "a.go")
			}()
			go func() {
				defer wg.Done()
				_, _ = m.Start(tctx(t), "go", "")
			}()
		}
		time.Sleep(time.Millisecond)
		if err := m.Close(); err != nil {
			t.Fatal(err)
		}
		wg.Wait()
		eventually(t, "every process to be closed", func() bool {
			ws.mu.Lock()
			defer ws.mu.Unlock()
			for _, p := range ws.procs {
				if !p.closed() {
					return false
				}
			}
			return true
		})
		if st := stateOf(m); st.State != StateOff {
			t.Fatalf("status after close = %+v", st)
		}
		if _, err := m.Start(tctx(t), "go", ""); !errors.Is(err, ErrClosed) {
			t.Fatalf("start after close: %v", err)
		}
	}
}
