package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/ChristopherDavenport/agentworkspace"
)

// ErrNoPair is returned when a call names a pair the manager does not
// have.
var ErrNoPair = errors.New("lsp: no such pair")

var errBound = errors.New("the time bound passed")

// Manager runs the language servers of a place, one state machine for
// each pair. It is safe for concurrent use.
type Manager struct {
	ws      agentworkspace.Starter
	opts    Options
	servers []*server

	ctx    context.Context
	cancel context.CancelFunc

	roomMu sync.Mutex // serialises the cap on running servers

	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
}

// NewManager returns a manager over ws for the pairs. No server is
// started. The pairs must have a command and globs, and a Dir inside the
// workspace; two pairs may not share an ecosystem and a Dir.
func NewManager(ws agentworkspace.Starter, pairs []Pair, opts Options) (*Manager, error) {
	if ws == nil {
		return nil, errors.New("lsp: no workspace")
	}
	m := &Manager{ws: ws, opts: opts.withDefaults()}
	m.ctx, m.cancel = context.WithCancel(context.Background())
	seen := map[[2]string]bool{}
	for _, p := range pairs {
		p = p.clone()
		if len(p.InitializationOptions) > 0 && !json.Valid(p.InitializationOptions) {
			return nil, fmt.Errorf("lsp: the %s pair's initialization options are not JSON", p.Ecosystem)
		}
		if len(p.Command) == 0 {
			return nil, fmt.Errorf("lsp: the %s pair has no command", p.Ecosystem)
		}
		if len(p.Globs) == 0 {
			return nil, fmt.Errorf("lsp: the %s pair has no globs", p.Ecosystem)
		}
		dir := path.Clean(p.Dir)
		if dir == "." {
			dir = ""
		}
		if dir != "" && !fs.ValidPath(dir) {
			return nil, fmt.Errorf("lsp: the %s pair's directory %q is outside the workspace", p.Ecosystem, p.Dir)
		}
		p.Dir = dir
		key := [2]string{p.Ecosystem, p.Dir}
		if seen[key] {
			return nil, fmt.Errorf("lsp: two pairs for %s in %q", p.Ecosystem, p.Dir)
		}
		seen[key] = true
		m.servers = append(m.servers, newServer(m, p))
	}
	return m, nil
}

// Pairs returns the pairs the manager was built with, in the order it
// was given them.
func (m *Manager) Pairs() []Pair {
	out := make([]Pair, 0, len(m.servers))
	for _, s := range m.servers {
		out = append(out, s.pair.clone())
	}
	return out
}

// Status lists every pair with its state, command and start count.
func (m *Manager) Status() []PairStatus {
	out := make([]PairStatus, 0, len(m.servers))
	for _, s := range m.servers {
		out = append(out, s.status())
	}
	return out
}

// PairFor returns the pair that would serve a query for file, a path
// relative to the workspace root, with its current state and start
// count. It is the selection the queries use: the pair whose Dir holds
// the file and whose globs match it, the deepest Dir first. It starts
// nothing and tells no server anything. The bool is false when no pair
// covers the file or the name is not a path inside the workspace.
func (m *Manager) PairFor(file string) (PairStatus, bool) {
	name, err := cleanFile(file)
	if err != nil {
		return PairStatus{}, false
	}
	s := m.pick(name)
	if s == nil {
		return PairStatus{}, false
	}
	return s.status(), true
}

func (m *Manager) find(ecosystem, dir string) (*server, error) {
	dir = path.Clean(dir)
	if dir == "." {
		dir = ""
	}
	for _, s := range m.servers {
		if s.pair.Ecosystem == ecosystem && s.pair.Dir == dir {
			return s, nil
		}
	}
	return nil, fmt.Errorf("%w: %s in %q", ErrNoPair, ecosystem, dir)
}

// StartResult is the answer to Start.
type StartResult struct {
	// Started is true when this call began a start.
	Started bool `json:"started"`
	// Stopped names the pairs stopped to make room under
	// Options.MaxRunning.
	Stopped []string `json:"stopped,omitempty"`
	// Message says why a start was refused, or what the state is.
	Message string `json:"message,omitempty"`
	// Status is the pair's state when the call returns: after a start,
	// ready or failed.
	Status PairStatus `json:"status"`
}

// Start starts the server of a pair that is off or failed, if Allow
// permits, and waits until it is ready or failed. A pair that is already
// starting or ready is left as it is.
func (m *Manager) Start(ctx context.Context, ecosystem, dir string) (StartResult, error) {
	if m.isClosed() {
		return StartResult{}, ErrClosed
	}
	s, err := m.find(ecosystem, dir)
	if err != nil {
		return StartResult{}, err
	}
	res := StartResult{}
	s.mu.Lock()
	state, seen := s.state, s.gen
	s.mu.Unlock()
	if state == StateOff || state == StateFailed {
		// The policy runs without a lock held; see tryStart.
		if err := s.allowed(ctx); err != nil {
			var ref *notAnswered
			if !errors.As(err, &ref) {
				return res, err
			}
			res.Message = ref.msg
			res.Status = s.status()
			return res, nil
		}
		s.startMu.Lock()
		if m.isClosed() {
			s.startMu.Unlock()
			return res, ErrClosed
		}
		s.mu.Lock()
		unchanged := s.gen == seen
		s.mu.Unlock()
		if unchanged {
			stopped, err := s.startWithRoom()
			if err != nil {
				s.startMu.Unlock()
				var refused *notAnswered
				if errors.As(err, &refused) {
					res.Message = refused.msg
					res.Status = s.status()
					return res, nil
				}
				return res, err
			}
			res.Started = true
			res.Stopped = stopped
		}
		s.startMu.Unlock()
	}

	s.mu.Lock()
	ready, gen := s.ready, s.gen
	s.mu.Unlock()
	select {
	case <-ready:
	case <-ctx.Done():
		return res, ctx.Err()
	}
	res.Status = s.status()
	s.mu.Lock()
	if s.gen != gen {
		res.Message = "the server was stopped or restarted while this call waited"
	}
	s.mu.Unlock()
	if len(res.Stopped) > 0 {
		res.Message = madeRoom(res.Stopped, s.pair, m.opts.MaxRunning) + trail(res.Message)
	}
	return res, nil
}

// Stop ends a pair's server, from starting, ready or failed, and leaves
// it off. Queries waiting on it answer that it was stopped.
func (m *Manager) Stop(ctx context.Context, ecosystem, dir string) (PairStatus, error) {
	if m.isClosed() {
		return PairStatus{}, ErrClosed
	}
	s, err := m.find(ecosystem, dir)
	if err != nil {
		return PairStatus{}, err
	}
	s.startMu.Lock()
	defer s.startMu.Unlock()
	s.stop()
	return s.status(), nil
}

// Close ends every server: shutdown, exit, then the process's own close,
// each within the close bound. After Close every call fails with
// ErrClosed.
func (m *Manager) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	m.mu.Unlock()

	var wg sync.WaitGroup
	for _, s := range m.servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Under startMu, so no start begins after the shutdown: a
			// start sees the manager closed.
			s.startMu.Lock()
			defer s.startMu.Unlock()
			s.shutdown(m.opts.CloseTimeout)
		}()
	}
	wg.Wait()
	m.cancel()
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-m.opts.after(m.opts.CloseTimeout):
		return errors.New("lsp: a server process did not end within the close bound")
	}
	return nil
}

func (m *Manager) isClosed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closed
}

// spawn runs f in a goroutine the manager's Close waits for.
func (m *Manager) spawn(f func()) bool {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return false
	}
	m.wg.Add(1)
	m.mu.Unlock()
	go func() {
		defer m.wg.Done()
		f()
	}()
	return true
}

// spawnAlways runs f in a goroutine, tracked when the manager is open and
// plain when it is closing: ending a process must still happen then.
func (m *Manager) spawnAlways(f func()) {
	if !m.spawn(f) {
		go f()
	}
}

// withBound returns a context that ends with parent or after d on the
// manager's clock. Its cause is errBound when the time passed.
func (m *Manager) withBound(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(parent)
	timer := m.opts.after(d)
	go func() {
		select {
		case <-timer:
			cancel(errBound)
		case <-ctx.Done():
		}
	}()
	return ctx, func() { cancel(context.Canceled) }
}

// timedOut says whether ctx ended because its bound passed.
func timedOut(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), errBound)
}

// pick chooses the pair that covers a file: the one whose Dir holds it
// and whose globs match it, the deepest Dir first.
func (m *Manager) pick(file string) *server {
	var best *server
	for _, s := range m.servers {
		if !s.covers(file) {
			continue
		}
		if best == nil || len(s.pair.Dir) > len(best.pair.Dir) {
			best = s
		}
	}
	return best
}

func (s *server) covers(file string) bool {
	rel := file
	if s.pair.Dir != "" {
		r, ok := strings.CutPrefix(file, s.pair.Dir+"/")
		if !ok {
			return false
		}
		rel = r
	}
	for _, g := range s.pair.Globs {
		if matchGlob(g, rel) {
			return true
		}
	}
	return false
}

// notAnswered is the error a query's steps return when the server did
// not answer; the query turns it into a Meta.
type notAnswered struct {
	state State
	msg   string
}

func (e *notAnswered) Error() string { return e.msg }

// cleanFile checks a file name given to a query: relative to the
// workspace root, inside it.
func cleanFile(file string) (string, error) {
	name := path.Clean(file)
	if !fs.ValidPath(name) || name == "." {
		return "", &notAnswered{msg: fmt.Sprintf("%q is not a file inside the workspace; give a path relative to its root", file)}
	}
	return name, nil
}

// madeRoom is the sentence that reports servers stopped for a start.
func madeRoom(stopped []string, p Pair, limit int) string {
	return fmt.Sprintf("stopped %s to start %s; at most %d run at once", strings.Join(stopped, ", "), p.name(), limit)
}

// trail joins a further message after another.
func trail(msg string) string {
	if msg == "" {
		return ""
	}
	return ". " + msg
}
