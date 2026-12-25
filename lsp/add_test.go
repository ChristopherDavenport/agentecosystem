package lsp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
)

func goIn(dir string) Pair {
	p := goPair
	p.Dir = dir
	return p
}

// addDirs are the directories an addEnv holds: a, a/in and twenty more.
func addDirs() []string {
	out := []string{"a", "a/in"}
	for i := range 20 {
		out = append(out, fmt.Sprintf("p%02d", i))
	}
	return out
}

func addEnv(t *testing.T, opts Options, pairs ...Pair) (*fakeWS, *Manager) {
	t.Helper()
	files := map[string]string{}
	for _, d := range append(addDirs(), "b", "c") {
		files[d+"/x.go"] = "package x\n"
	}
	ws := newEnv(t, files, false)
	ws.configure = func(f *fakeServer) {
		f.on("test/ping", func(context.Context, jsonRaw) (any, error) { return nil, nil })
	}
	opts.Allow = AllowAll
	opts.now = tickClock()
	return ws, newManager(t, ws, opts, pairs...)
}

func dirs(m *Manager) string {
	var out []string
	for _, p := range m.Pairs() {
		out = append(out, p.Dir)
	}
	return strings.Join(out, ",")
}

func TestAdd(t *testing.T) {
	ws, m := addEnv(t, Options{}, goIn("a"))
	if err := m.Add(goIn("./b/")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []Pair{goIn("b"), goIn("a")} {
		if err := m.Add(p); err != nil {
			t.Fatalf("adding %q again: %v", p.Dir, err)
		}
	}
	if st := m.Status(); st[0].Added || !st[1].Added {
		t.Fatalf("status = %+v", st)
	}
	if got := dirs(m); got != "a,b" || ws.startCount() != 0 {
		t.Fatalf("pairs = %q, starts = %d", got, ws.startCount())
	}
	for _, p := range []Pair{goIn("../out"), {Ecosystem: "go", Dir: "c"}, {Ecosystem: "go", Dir: "c", Command: []string{"gopls"}}} {
		if err := m.Add(p); err == nil {
			t.Fatalf("Add(%+v) gave no error", p)
		}
	}
	if meta, err := ping(tctx(t), m, "b/x.go"); err != nil || !meta.Answered {
		t.Fatalf("a query on the added pair: %+v, %v", meta, err)
	}
	m.Close()
	if err := m.Add(goIn("c")); !errors.Is(err, ErrClosed) {
		t.Fatalf("Add after Close = %v", err)
	}
}

// A pair added inside another takes over the files below it, and the outer
// server keeps running for its own.
func TestAddInsideAKnownPair(t *testing.T) {
	ws, m := addEnv(t, Options{}, goIn("a"))
	if meta, err := ping(tctx(t), m, "a/in/x.go"); err != nil || !meta.Answered {
		t.Fatalf("%+v, %v", meta, err)
	}
	if err := m.Add(goIn("a/in")); err != nil {
		t.Fatal(err)
	}
	if st, ok := m.PairFor("a/in/x.go"); !ok || st.Dir != "a/in" || st.State != StateOff {
		t.Fatalf("below the added pair: %+v", st)
	}
	if st, ok := m.PairFor("a/x.go"); !ok || st.Dir != "a" || st.State != StateReady {
		t.Fatalf("outside it: %+v", st)
	}
	if meta, err := ping(tctx(t), m, "a/in/x.go"); err != nil || !meta.Answered {
		t.Fatalf("%+v, %v", meta, err)
	}
	if st := m.Status(); ws.startCount() != 2 || st[0].State != StateReady || st[1].State != StateReady {
		t.Fatalf("starts = %d, status = %+v", ws.startCount(), st)
	}
}

func TestAddBound(t *testing.T) {
	ws, m := addEnv(t, Options{MaxRunning: -1}, goIn("a"))
	add := func(dir string) {
		t.Helper()
		if err := m.Add(goIn(dir)); err != nil {
			t.Fatal(err)
		}
	}
	start := func(dir string) {
		t.Helper()
		if res, err := m.Start(tctx(t), "go", dir); err != nil || res.Status.State != StateReady {
			t.Fatalf("start %q: %+v, %v", dir, res, err)
		}
	}
	has := func(dir string) bool {
		_, err := m.find("go", dir)
		return err == nil
	}
	p := addDirs()[2:]
	for _, d := range p[:16] {
		add(d)
	}
	// p00 is running; p01 started and was stopped; p02 failed; p03 and on
	// never started. They go oldest first, whatever became of them.
	start(p[0])
	start(p[1])
	if _, err := m.Stop(tctx(t), "go", p[1]); err != nil {
		t.Fatal(err)
	}
	ws.startErr = errors.New("no such program")
	if res, err := m.Start(tctx(t), "go", p[2]); err != nil || res.Status.State != StateFailed {
		t.Fatalf("a failing start: %+v, %v", res, err)
	}
	ws.startErr = nil
	held, err := m.find("go", p[1])
	if err != nil {
		t.Fatal(err)
	}
	for i, gone := range []string{p[1], p[2], p[3]} {
		add(p[16+i])
		if has(gone) || !has(p[0]) || !has("a") || len(m.Pairs()) != 17 {
			t.Fatalf("add %d: pairs = %q, want %q gone", i, dirs(m), gone)
		}
	}
	// A caller that still holds a removed server cannot start it.
	if _, _, err := held.acquire(tctx(t)); err == nil || !strings.Contains(err.Error(), "was removed") {
		t.Fatalf("a removed server: %v", err)
	}
	// With every added server running there is none to remove, and the pair
	// given to NewManager, never started, is not one.
	for _, pair := range m.Pairs()[1:] {
		start(pair.Dir)
	}
	before := dirs(m)
	if err := m.Add(goIn("b")); err == nil || !strings.Contains(err.Error(), "the bound") || dirs(m) != before {
		t.Fatalf("%v, pairs = %q", err, dirs(m))
	}
	// A pair the manager has is still no error at the bound.
	add(p[0])
}

func TestRemove(t *testing.T) {
	ws, m := addEnv(t, Options{}, goIn("a"))
	for _, d := range []string{"b", "c"} {
		if err := m.Add(goIn(d)); err != nil {
			t.Fatal(err)
		}
	}
	if res, err := m.Start(tctx(t), "go", "c"); err != nil || res.Status.State != StateReady {
		t.Fatalf("%+v, %v", res, err)
	}
	for name, p := range map[string]Pair{
		"given to NewManager": goIn("a"),
		"running":             goIn("c"),
		"unknown directory":   goIn("p00"),
		"unknown ecosystem":   {Ecosystem: "rust", Dir: "b"},
	} {
		if m.Remove(p) || dirs(m) != "a,b,c" {
			t.Fatalf("%s: removed, pairs = %q", name, dirs(m))
		}
	}
	held, err := m.find("go", "b")
	if err != nil {
		t.Fatal(err)
	}
	// Off, by its ecosystem and Dir alone.
	if !m.Remove(Pair{Ecosystem: "go", Dir: "./b/"}) || dirs(m) != "a,c" || m.Remove(goIn("b")) {
		t.Fatalf("pairs = %q", dirs(m))
	}
	if _, _, err := held.acquire(tctx(t)); err == nil || !strings.Contains(err.Error(), "was removed") {
		t.Fatalf("a removed server: %v", err)
	}
	// Failed.
	if _, err := m.Stop(tctx(t), "go", "c"); err != nil {
		t.Fatal(err)
	}
	ws.startErr = errors.New("no such program")
	if res, err := m.Start(tctx(t), "go", "c"); err != nil || res.Status.State != StateFailed {
		t.Fatalf("a failing start: %+v, %v", res, err)
	}
	ws.startErr = nil
	if !m.Remove(goIn("c")) || dirs(m) != "a" {
		t.Fatalf("pairs = %q", dirs(m))
	}
	// Starting.
	if err := m.Add(goIn("b")); err != nil {
		t.Fatal(err)
	}
	ws.hang = make(chan struct{})
	started := make(chan error, 1)
	go func() {
		_, err := m.Start(tctx(t), "go", "b")
		started <- err
	}()
	eventually(t, "the start", func() bool {
		st, ok := m.PairFor("b/x.go")
		return ok && st.State == StateStarting
	})
	if m.Remove(goIn("b")) {
		t.Fatal("a starting pair was removed")
	}
	close(ws.hang)
	if err := <-started; err != nil {
		t.Fatal(err)
	}
	// Off again, but the manager is closed.
	m.Close()
	if m.Remove(goIn("b")) {
		t.Fatal("removed after Close")
	}
}

// Under the race detector: pairs are added past the bound, so some are
// removed, and removed by hand, while queries, starts and the reads of every
// pair run.
func TestAddWhileInUse(t *testing.T) {
	_, m := addEnv(t, Options{MaxRunning: 2}, goIn("a"))
	ctx := tctx(t)
	all := addDirs()[1:]
	var wg sync.WaitGroup
	run := func(f func(dir string)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 2 {
				for _, d := range all {
					f(d)
				}
			}
		}()
	}
	// Every error here is one a removed or refused pair gives.
	run(func(d string) { _ = m.Add(goIn(d)) })
	run(func(d string) { _ = m.Add(goIn(d)) })
	run(func(d string) { m.Remove(goIn(d)) })
	run(func(d string) { _, _ = ping(ctx, m, d+"/x.go") })
	run(func(d string) { _, _ = m.Start(ctx, "go", d) })
	run(func(d string) { _, _ = m.Stop(ctx, "go", d) })
	run(func(d string) {
		m.Status()
		m.PairFor(d + "/x.go")
		if !slices.ContainsFunc(m.Pairs(), func(p Pair) bool { return p.Dir == "a" }) {
			t.Error("the pair given to NewManager is gone")
		}
	})
	run(func(string) {
		if _, err := m.WorkspaceSymbols(ctx, "x"); err != nil {
			t.Error(err)
		}
		if _, err := m.Diagnostics(ctx, ""); err != nil {
			t.Error(err)
		}
	})
	wg.Wait()
	if n := len(m.Pairs()); n > 17 {
		t.Fatalf("pairs = %d, want at most the one given and 16 added", n)
	}
}
