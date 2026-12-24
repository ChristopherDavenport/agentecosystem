package lsp

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

var (
	// Two pairs that load after they start, and one that does not.
	firstLoader  = Pair{Ecosystem: "first", Command: []string{"a"}, Globs: []string{"**/*.a"}, AwaitQuiescent: true}
	plainPair    = Pair{Ecosystem: "plain", Command: []string{"b"}, Globs: []string{"**/*.b"}}
	secondLoader = Pair{Ecosystem: "second", Command: []string{"c"}, Globs: []string{"**/*.c"}, AwaitQuiescent: true}
)

// acrossEnv starts the pairs in order. Each server's workspace symbol is
// named after its pair; a loading one has said nothing yet.
func acrossEnv(t *testing.T, pairs ...Pair) *loadingEnv {
	t.Helper()
	e := newLoadingEnv(t, Options{}, nil, pairs...)
	for i, p := range pairs {
		if _, err := e.m.Start(tctx(t), p.Ecosystem, ""); err != nil {
			t.Fatal(err)
		}
		e.ws.server(i).on("workspace/symbol", func(context.Context, jsonRaw) (any, error) {
			return []any{map[string]any{"name": p.Ecosystem, "kind": 12, "location": loc(e.ws.uri("b.go"), 2, 5, 6)}}, nil
		})
	}
	return e
}

// load has server i say that it has loaded, and waits until the manager
// has it.
func (e *loadingEnv) load(i int) {
	e.t.Helper()
	e.ws.server(i).status(true, "ok", "")
	eventually(e.t, "the status", func() bool { return !e.m.servers[i].isLoading() })
}

func (e *loadingEnv) symbols(ctx context.Context) <-chan SymbolsResult {
	ch := make(chan SymbolsResult, 1)
	go func() {
		res, err := e.m.WorkspaceSymbols(ctx, "x")
		if err != nil {
			e.t.Error(err)
		}
		ch <- res
	}()
	return ch
}

func names(res SymbolsResult) string {
	var out []string
	for _, s := range res.Symbols {
		out = append(out, s.Name)
	}
	return strings.Join(out, ",")
}

// An answer in hand is not held for a server that is loading. Nothing
// passes the query bound here, so a wait would fail the test.
func TestAcrossDoesNotWaitWithAnAnswer(t *testing.T) {
	e := acrossEnv(t, firstLoader, plainPair, secondLoader)
	res := <-e.symbols(tctx(t))
	if !res.Answered || names(res) != "plain" || strings.Count(res.Message, "has not said that it loaded") != 2 {
		t.Fatalf("res = %+v", res)
	}
	if i, j := strings.Index(res.Message, "the first"), strings.Index(res.Message, "the second"); i < 0 || j < i {
		t.Fatalf("message = %q", res.Message)
	}
	diags, err := e.m.Diagnostics(tctx(t), "")
	if err != nil || !diags.Answered || strings.Count(diags.Message, "has not said that it loaded") != 2 {
		t.Fatalf("diagnostics = %+v, %v", diags, err)
	}
	for _, i := range []int{0, 2} {
		if n := len(e.ws.server(i).calls("workspace/symbol")); n != 0 {
			t.Fatalf("server %d was asked %d times while loading", i, n)
		}
	}
	// Loaded, each answers, in the order of the pairs.
	e.load(0)
	e.load(2)
	res = <-e.symbols(tctx(t))
	if !res.Answered || names(res) != "first,plain,second" || res.Message != "" {
		t.Fatalf("res = %+v", res)
	}
}

// With nothing else to hand over, the loading servers are waited for side
// by side: the second is asked while the first is still loading.
func TestAcrossWaitsSideBySide(t *testing.T) {
	e := acrossEnv(t, firstLoader, secondLoader)
	ch := e.symbols(tctx(t))
	select {
	case res := <-ch:
		t.Fatalf("the query did not wait: %+v", res)
	case <-time.After(50 * time.Millisecond):
	}
	second := e.ws.server(1)
	second.status(true, "ok", "")
	eventually(t, "the second to be asked", func() bool { return len(second.calls("workspace/symbol")) == 1 })
	eventually(t, "the second's query to end", func() bool {
		s := e.m.servers[1]
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.inflight == 0
	})
	e.pass() // so the first's bound takes it
	res := <-ch
	if !res.Answered || names(res) != "second" || !strings.Contains(res.Message, "the first language server") {
		t.Fatalf("res = %+v", res)
	}
}

// A server that is not loading but did not answer is no reason to leave a
// loading one.
func TestAcrossWaitsWithoutAnAnswer(t *testing.T) {
	e := acrossEnv(t, firstLoader, plainPair)
	e.ws.server(1).on("workspace/symbol", func(context.Context, jsonRaw) (any, error) { return nil, context.Canceled })
	ch := e.symbols(tctx(t))
	eventually(t, "the plain server to be asked", func() bool { return len(e.ws.server(1).calls("workspace/symbol")) == 1 })
	select {
	case res := <-ch:
		t.Fatalf("the query did not wait: %+v", res)
	case <-time.After(50 * time.Millisecond):
	}
	e.load(0)
	res := <-ch
	if !res.Answered || !slices.ContainsFunc(res.Symbols, func(s Symbol) bool { return s.Name == "first" }) || !strings.Contains(res.Message, "returned an error") {
		t.Fatalf("res = %+v", res)
	}
}

// The bound on symbols holds across the servers, in their order.
func TestAcrossSymbolsBound(t *testing.T) {
	e := acrossEnv(t, plainPair, firstLoader)
	e.load(1)
	e.m.opts.MaxLocations = 1
	res := <-e.symbols(tctx(t))
	if names(res) != "plain" || !res.Truncated || res.More != 1 {
		t.Fatalf("res = %+v", res)
	}
}
