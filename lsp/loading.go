package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/ChristopherDavenport/agentecosystem/lsp/internal/jsonrpc"
)

// A server that loads its project after it has answered initialize, as
// rust-analyzer does, answers what it is asked meanwhile with null, empty
// lists or errors that look like real answers. Such a server says through
// experimental/serverStatus when it is loading, and a query of a pair with
// AwaitQuiescent waits until it is not.

// LSP's codes for a request the server gave up on because what it was
// asked about changed underneath it.
const (
	codeContentModified = -32801
	codeServerCancelled = -32802
)

// errStopped ends a wait when the manager ends the server.
var errStopped = errors.New("lsp: the server was stopped")

// loading is what one run of such a server has said about loading its
// project. Each start has its own, so a late message of a stopped server
// cannot be read as the new one's.
type loading struct {
	mu        sync.Mutex
	quiescent bool // false until a status says so
	reloads   int  // counts the statuses that said it is loading
	health    string
	message   string
	pulls     bool          // the server answers textDocument/diagnostic
	changed   chan struct{} // closed and replaced at each status
	stopped   chan struct{} // closed when the manager ends the server
	once      sync.Once
}

func newLoading() *loading {
	return &loading{changed: make(chan struct{}), stopped: make(chan struct{})}
}

// status records an experimental/serverStatus notification. messageBytes
// bounds the text kept.
func (l *loading) status(params json.RawMessage, messageBytes int) {
	var p struct {
		Health    string `json:"health"`
		Quiescent bool   `json:"quiescent"`
		Message   string `json:"message"`
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	msg, cut := clipBytes(p.Message, messageBytes)
	if cut {
		msg += "..."
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.quiescent, l.health, l.message = p.Quiescent, p.Health, msg
	if !p.Quiescent {
		l.reloads++
	}
	close(l.changed)
	l.changed = make(chan struct{})
}

// end ends every wait; the server is being stopped.
func (l *loading) end() { l.once.Do(func() { close(l.stopped) }) }

func (l *loading) reloadCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.reloads
}

func (l *loading) setPulls() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pulls = true
}

func (l *loading) pullsDiagnostics() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.pulls
}

// failing is the server's message when it says its health is "error", as
// when the project's metadata cannot be read. A warning is not one.
func (l *loading) failing() (string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.message, l.health == "error"
}

// await waits until the server says it is not loading, and returns how
// often it had said it was, as of that moment: a later count means it
// began again. It returns a *notAnswered when ctx's bound passes first, the context's error when the
// caller ended it, and another error when the server ended. It holds no
// lock while it waits.
func (s *server) await(ctx context.Context, sess session) (reloads int, err error) {
	l := sess.load
	for {
		l.mu.Lock()
		quiescent, changed := l.quiescent, l.changed
		reloads = l.reloads
		l.mu.Unlock()
		if quiescent {
			return reloads, nil
		}
		select {
		case <-changed:
		case <-l.stopped:
			return 0, errStopped
		case <-sess.conn.Done():
			return 0, sess.conn.Err()
		case <-ctx.Done():
			if timedOut(ctx) {
				return 0, s.stillLoading()
			}
			return 0, ctx.Err()
		}
	}
}

func (s *server) stillLoading() error {
	return &notAnswered{state: StateReady, msg: fmt.Sprintf("%s is still loading the project; ask again", s.describe())}
}

func superseded(err error) bool {
	var je *jsonrpc.Error
	return errors.As(err, &je) && (je.Code == codeContentModified || je.Code == codeServerCancelled)
}

// consult runs a query's body against the server. For a server that loads
// after it starts, it first waits for the loading to end. An answer the
// server gave up on, or one during which it began to load again, is asked
// for once more; a second such answer is no answer. rust-analyzer says it
// is loading before it answers a request that follows the change which
// made it load, so comparing the count before and after catches a status
// that was still the old one when the question was sent. fn may therefore
// run twice and must start its result afresh each time.
func (s *server) consult(ctx context.Context, sess session, meta *Meta, fn func(ctx context.Context, q *asked) error) error {
	q := &asked{s: s, sess: sess, meta: meta}
	l := sess.load
	if l == nil {
		return fn(ctx, q)
	}
	before := *meta
	for again := false; ; again = true {
		reloads, err := s.await(ctx, sess)
		if err != nil {
			return err
		}
		*meta = before
		err = fn(ctx, q)
		reloaded := l.reloadCount() != reloads
		if !reloaded && !superseded(err) {
			if msg, failing := l.failing(); failing && err == nil {
				note := fmt.Sprintf("%s reports an error, so the answer may be incomplete: %s", s.describe(), msg)
				if meta.Message != "" {
					note = meta.Message + ". " + note
				}
				meta.Message = note
			}
			return err
		}
		if again {
			if reloaded {
				return s.stillLoading()
			}
			return &notAnswered{state: StateReady, msg: fmt.Sprintf("%s gave the question up twice because the content changed; ask again", s.describe())}
		}
	}
}
