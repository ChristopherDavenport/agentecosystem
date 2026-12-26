package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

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

// maxNoteBytes clips the server's message where it is said beside an
// answer: it is said again on each, so it is kept to its gist.
const maxNoteBytes = 400

// gist puts a server's message on one line and clips it.
func gist(msg string) string {
	msg = strings.Join(strings.Fields(msg), " ")
	if short, cut := clipBytes(msg, maxNoteBytes); cut {
		return short + "..."
	}
	return msg
}

// errStopped ends a wait when the manager ends the server.
var errStopped = errors.New("lsp: the server was stopped")

// loading is what one run of such a server has said about loading its
// project. Each start has its own, so a late message of a stopped server
// cannot be read as the new one's.
type loading struct {
	mu        sync.Mutex
	quiescent bool // false until a status says so
	reloads   int  // counts the statuses that said it is loading
	heard     bool // a status has arrived
	health    string
	message   string
	pulls     bool          // the server answers textDocument/diagnostic
	unasked   atomic.Bool   // of a pyright: no line counts until it asks again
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
	l.quiescent, l.health, l.message, l.heard = p.Quiescent, p.Health, msg, true
	if !p.Quiescent {
		l.reloads++
	}
	l.wake()
}

// wake has every wait look again. The caller holds mu.
func (l *loading) wake() {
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

// caution is what to say beside an answer about the server's health. An
// "error", as when the project's metadata cannot be read, is said with any
// answer. A "warning" is said only where the answer is doubtful: the
// server loads what it can and answers the rest empty, so that an empty
// answer or a short list of diagnostics may be taken for a clean one, as
// with rust-analyzer without the crates the standard library depends on.
// The server's text is passed on and not read.
func (s *server) caution(l *loading, doubtful bool) string {
	l.mu.Lock()
	health, msg := l.health, gist(l.message)
	l.mu.Unlock()
	switch {
	case health == "error":
		note := s.describe() + " reports an error, so the answer may be incomplete"
		if msg != "" {
			note += ": " + msg
		}
		return note
	case health == "warning" && doubtful && msg != "":
		return fmt.Sprintf("%s loaded the project with a warning, so problems may be missed and symbols may not be found: %s", s.describe(), msg)
	}
	return ""
}

// isLoading says whether the server is one that loads after it starts and
// has not said that it is done.
func (s *server) isLoading() bool {
	s.mu.Lock()
	l := s.load
	s.mu.Unlock()
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.quiescent
}

// refused says whether err is the server declining the question, rather
// than not having answered it.
func refused(err error) bool {
	var je *jsonrpc.Error
	var na *notAnswered
	return errors.As(err, &je) || errors.As(err, &na)
}

// await waits until the server says it is not loading, and returns how
// often it had said it was, as of that moment: a later count means it
// began again. It returns a *notAnswered when ctx's bound passes first, or
// at once with noWait, the context's error when the caller ended it, and
// another error when the server ended. It holds no lock while it waits.
func (s *server) await(ctx context.Context, sess session, noWait bool) (reloads int, err error) {
	l := sess.load
	for {
		l.mu.Lock()
		quiescent, changed := l.quiescent, l.changed
		reloads = l.reloads
		l.mu.Unlock()
		if quiescent {
			return reloads, nil
		}
		if noWait {
			return 0, s.stillLoading(l)
		}
		select {
		case <-changed:
		case <-l.stopped:
			return 0, errStopped
		case <-sess.conn.Done():
			return 0, sess.conn.Err()
		case <-ctx.Done():
			if timedOut(ctx) {
				return 0, s.stillLoading(l)
			}
			return 0, ctx.Err()
		}
	}
}

// stillLoading says why a query was not asked: the server is loading, with
// what it says is wrong if its health is not "ok", so that one stuck there
// says why; or it has never said anything about it, as a command that does
// not know the notification never will.
func (s *server) stillLoading(l *loading) error {
	l.mu.Lock()
	heard, health, said := l.heard, l.health, gist(l.message)
	l.mu.Unlock()
	msg := s.describe() + " is still loading the project; ask again"
	switch {
	case !heard:
		msg = s.describe() + " has not said that it loaded the project; ask again, and if it never says so, its pair must not have AwaitQuiescent or Pyright"
	case health != "ok" && said != "":
		msg += ". It says: " + said
	}
	return &notAnswered{state: StateReady, msg: msg}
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
//
// caution is what is to be said beside the answer, or the refusal, about
// the server's health. With noWait a server that is loading is not waited
// for.
func (s *server) consult(ctx context.Context, sess session, meta *Meta, noWait bool, fn func(ctx context.Context, q *asked) error) (caution string, err error) {
	q := &asked{s: s, sess: sess, meta: meta}
	l := sess.load
	if l == nil {
		return "", fn(ctx, q)
	}
	before := *meta
	for again := false; ; again = true {
		reloads, err := s.await(ctx, sess, noWait)
		if err != nil {
			return "", err
		}
		*meta = before
		q.doubtful, q.again = false, again
		err = fn(ctx, q)
		reloaded := l.reloadCount() != reloads
		if !reloaded && !superseded(err) {
			if err == nil || q.doubtful && refused(err) {
				caution = s.caution(l, q.doubtful)
			}
			return caution, err
		}
		if again {
			if reloaded {
				return "", s.stillLoading(l)
			}
			return "", &notAnswered{state: StateReady, msg: fmt.Sprintf("%s gave the question up twice because the content changed; ask again", s.describe())}
		}
	}
}
