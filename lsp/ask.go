package lsp

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ChristopherDavenport/agentecosystem/lsp/internal/jsonrpc"
)

// asked is what a query's body is given: the server, its live session
// and the bounded context.
type asked struct {
	s    *server
	sess session
	meta *Meta
	// doubtful is set by a query's body when a warning of the server's
	// bears on its answer: it holds nothing, or it is diagnostics.
	doubtful bool
	// again is set for the second try of a body that is run twice.
	again bool
	// hidden are the sources a search of a TypeScript project may miss uses
	// in for want of the aliases of the config hiding.
	hidden []string
	hiding string
}

// ask runs one query against the pair that covers file. It finds the
// pair, starts its server when that is allowed, tells the server of what
// changed in the place, and runs fn. It turns every way the server may
// not answer into a Meta that says why; only the caller's own context
// ending, or a failure of the package, is an error.
func (m *Manager) ask(ctx context.Context, file string, fn func(ctx context.Context, q *asked) error) (Meta, error) {
	if m.isClosed() {
		return Meta{}, ErrClosed
	}
	name, err := cleanFile(file)
	if err != nil {
		var na *notAnswered
		errors.As(err, &na)
		return Meta{Message: na.msg, Pairs: m.Status()}, nil
	}
	s := m.pick(name)
	if s == nil {
		return Meta{
			Message: fmt.Sprintf("no language server covers %s; the pairs are listed", name),
			Pairs:   m.Status(),
		}, nil
	}
	return m.askServer(ctx, s, name, false, fn)
}

// askServer runs a query against one server. file may be empty. With
// noWait a server that is loading is not waited for.
func (m *Manager) askServer(ctx context.Context, s *server, file string, noWait bool, fn func(ctx context.Context, q *asked) error) (Meta, error) {
	meta := Meta{}
	finish := func() Meta {
		st := s.status()
		meta.Server = &st
		meta.State = st.State
		meta.explain()
		return meta
	}
	sess, stopped, err := s.acquire(ctx)
	meta.Stopped = stopped
	roomNote := ""
	if len(stopped) > 0 {
		roomNote = madeRoom(stopped, s.pair, m.opts.MaxRunning)
	}
	if err != nil {
		if r, ok := m.refusal(ctx, s, session{}, nil, err); ok {
			meta.Message = r
			if roomNote != "" {
				meta.Message = roomNote + ". " + r
			}
			return finish(), nil
		}
		return Meta{}, err
	}
	defer s.release()
	qctx, cancel := m.withBound(ctx, m.opts.QueryTimeout)
	defer cancel()

	done, err := s.takeTurn(qctx, sess)
	defer done()
	var behind bool
	var note string
	if err == nil {
		behind, note, err = s.prepare(qctx, sess, file)
	}
	meta.Behind = behind
	meta.Message = note
	if roomNote != "" {
		meta.Message = roomNote + trail(note)
	}
	var about tsProjectInfo
	if err == nil && sess.ts != nil && file != "" {
		about, err = s.tsServes(qctx, sess, file)
	}
	caution := ""
	if err == nil {
		caution, err = s.consult(qctx, sess, &meta, noWait, fn)
	}
	if err == nil {
		caution = beside(caution, s.tsCaution(sess.ts, file))
		caution = beside(caution, s.pyCaution())
		if u := s.tsUnaliased(about, file); !strings.Contains(meta.Message, u) {
			caution = beside(caution, u)
		}
		meta.Answered = true
		meta.Message = beside(meta.Message, caution)
		return finish(), nil
	}
	if r, ok := m.refusal(ctx, s, sess, qctx, err); ok {
		meta.Answered = false
		meta.Message = r
		if roomNote != "" {
			meta.Message = roomNote + ". " + r
		}
		meta.Message = beside(meta.Message, caution)
		return finish(), nil
	}
	return Meta{}, err
}

// beside joins a further sentence to a message, either of which may be
// empty.
func beside(msg, more string) string {
	if msg == "" {
		return more
	}
	return msg + trail(more)
}

// refusal says, in words, why a query was not answered, when the cause
// is the server's or the place's and not the caller's.
func (m *Manager) refusal(ctx context.Context, s *server, sess session, qctx context.Context, err error) (string, bool) {
	var na *notAnswered
	if errors.As(err, &na) {
		return na.msg, true
	}
	if ctx.Err() != nil {
		return "", false
	}
	if qctx != nil && timedOut(qctx) {
		return fmt.Sprintf("%s did not answer within %s", s.describe(), m.opts.QueryTimeout), true
	}
	s.mu.Lock()
	changed := s.gen != sess.gen
	s.mu.Unlock()
	if changed {
		return "the language server was stopped or restarted while this query ran", true
	}
	if errors.Is(err, jsonrpc.ErrEnded) {
		s.ended(sess)
		st := s.status()
		return fmt.Sprintf("%s ended: %s. Start it again with %s; nothing restarts it.", s.describe(), st.Failure, m.opts.StartHint), true
	}
	var je *jsonrpc.Error
	if errors.As(err, &je) {
		msg := je.Message
		if sess.ts != nil {
			msg = tsError(msg)
		}
		return fmt.Sprintf("%s returned an error: %s", s.describe(), msg), true
	}
	return "", false
}
