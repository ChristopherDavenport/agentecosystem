package lsp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ChristopherDavenport/agentworkspace"

	"github.com/ChristopherDavenport/agentecosystem/lsp/internal/jsonrpc"
)

// session is one live connection to a server, tagged with the
// generation of the start that made it.
type session struct {
	conn *jsonrpc.Conn
	gen  int
	// load is nil unless the pair has AwaitQuiescent or Pyright.
	load *loading
	// ts is nil unless the server is a tsserver front (Pair.TSServer).
	ts *tsState
	// diag is what the server has said of diagnosing what it was told.
	diag *diagnosing
}

// server is one pair's state machine and what its process holds.
type server struct {
	m    *Manager
	pair Pair
	root string // the directory the server serves, absolute in the place

	added   bool          // by Add, so it may be removed
	removed bool          // by Add, under startMu; it is not started again
	startMu sync.Mutex    // serialises the moves out of off and failed, and stop
	turn    chan struct{} // one query at a time of a tsserver

	mu      sync.Mutex
	state   State
	starts  int
	gen     int
	ready   chan struct{} // closed when the current start has settled, or was stopped
	failure string
	// inflight counts queries running on the current session;
	// lastUsed is when the last one began (or the server was started).
	inflight   int
	lastUsed   time.Time
	stoppedFor string // the pair this one was stopped for, until it starts again
	conn       *jsonrpc.Conn
	load       *loading // what conn's server says about loading
	ts         *tsState // what conn's server says of its TypeScript
	diag       *diagnosing
	proc       agentworkspace.Process
	cancel     context.CancelFunc
	printed    []byte // the tail of what the server logged

	syncMu    sync.Mutex // one sync at a time; guards docs, listing and baselined
	docs      map[string]*document
	uses      int // counts the queries that named a document
	listing   map[string]string
	repos     repoDirs          // whose changes the listing is of
	heads     map[string]string // each one's HEAD, an object id, at the last look
	baselined bool
	env       string // of a pyright's environment, as it was last told
	appeared  bool   // a file has, that a pyright has not listed

	dmu    sync.Mutex // guards the diagnostics state
	pubSeq int
	// filesDropped counts publishes dropped for a new file past the
	// bound on files kept.
	filesDropped int
	diags        map[string]*published
	want         map[string]wanted
	wake         chan struct{}
}

type document struct {
	version int
	hash    string
	used    int // when a query last named it, for a tsserver
}

func newServer(m *Manager, p Pair) *server {
	closed := make(chan struct{})
	close(closed)
	return &server{
		m:     m,
		pair:  p,
		root:  path.Join(m.ws.Root(), p.Dir),
		state: StateOff,
		ready: closed,
		turn:  make(chan struct{}, 1),
		docs:  map[string]*document{},
		diags: map[string]*published{},
		want:  map[string]wanted{},
		wake:  make(chan struct{}),
	}
}

func (s *server) status() PairStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return PairStatus{
		Ecosystem: s.pair.Ecosystem,
		Dir:       s.pair.Dir,
		Command:   append([]string(nil), s.pair.Command...),
		Globs:     append([]string(nil), s.pair.Globs...),
		State:     s.state,
		Starts:    s.starts,
		Failure:   s.failure,

		StoppedFor: s.stoppedFor,
		Added:      s.added,
	}
}

func (s *server) describe() string {
	return fmt.Sprintf("the %s language server (%s) in %s", s.pair.Ecosystem, strings.Join(s.pair.Command, " "), s.where())
}

// where names the pair's directory in a message.
func (s *server) where() string { return cmp.Or(s.pair.Dir, "the workspace root") }

// allowed asks the policy whether the server may be started. A nil
// return means it may, a *notAnswered that it may not, and the
// context's error that the caller's own wait ended.
func (s *server) allowed(ctx context.Context) error {
	allow := s.m.opts.Allow
	if allow == nil {
		return &notAnswered{state: StateOff, msg: fmt.Sprintf("%s is not running and starting it is not allowed: no Allow policy is set. The command that would start it is: %s", s.describe(), strings.Join(s.pair.Command, " "))}
	}
	if err := allow(ctx, s.pair); err != nil {
		if ctx.Err() != nil {
			return ctx.Err() // the caller's own end, not a refusal
		}
		return &notAnswered{state: StateOff, msg: fmt.Sprintf("%s is not running and starting it is not allowed: %v. The command that would start it is: %s", s.describe(), err, strings.Join(s.pair.Command, " "))}
	}
	return nil
}

// beginStart moves an off or failed server to starting. The caller holds
// startMu and has checked the policy.
//
// It returns ErrClosed, and leaves the server as it was, when the manager
// has been closed: nothing starts after Close has begun.
func (s *server) beginStart() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	gen := s.gen + 1
	ctx, cancel := context.WithCancel(s.m.ctx)
	// The goroutine's first step waits on s.mu, which is held until the
	// state below is set.
	if !s.m.spawn(func() { s.run(ctx, gen) }) {
		cancel()
		return ErrClosed
	}
	s.state = StateStarting
	s.gen = gen
	s.starts++
	s.failure = ""
	s.stoppedFor = ""
	s.lastUsed = s.m.opts.now()
	s.printed = nil
	s.ready = make(chan struct{})
	s.cancel = cancel
	return nil
}

// acquire returns the live session, starting an off server when the
// policy allows. A *notAnswered error says why there is none.
//
// A ready session comes with a query counted in flight on it; the caller
// ends it with release. stopped names the pairs stopped to start this
// one.
func (s *server) acquire(ctx context.Context) (sess session, stopped []string, err error) {
	for {
		s.mu.Lock()
		switch s.state {
		case StateReady:
			sess := session{conn: s.conn, gen: s.gen, load: s.load, ts: s.ts, diag: s.diag}
			s.inflight++
			s.lastUsed = s.m.opts.now()
			s.mu.Unlock()
			return sess, stopped, nil
		case StateFailed:
			f := s.failure
			s.mu.Unlock()
			return session{}, stopped, &notAnswered{state: StateFailed, msg: fmt.Sprintf("%s failed: %s. Start it again with %s; nothing restarts it.", s.describe(), f, s.m.opts.StartHint)}
		case StateStarting:
			ready, gen := s.ready, s.gen
			s.mu.Unlock()
			select {
			case <-ready:
			case <-ctx.Done():
				return session{}, stopped, ctx.Err()
			}
			s.mu.Lock()
			changed := s.gen != gen
			s.mu.Unlock()
			if changed {
				return session{}, stopped, &notAnswered{state: s.status().State, msg: "the language server was stopped or restarted while this query waited"}
			}
		default: // off
			s.mu.Unlock()
			st, err := s.tryStart(ctx)
			stopped = append(stopped, st...)
			if err != nil {
				return session{}, stopped, err
			}
		}
	}
}

// tryStart starts an off server when the policy allows it. The policy
// runs without any lock held, so a slow one stops nothing: Stop, Status
// and other queries are not kept waiting on it. After it answers, the
// state is looked at again, since another caller may have started or
// stopped the pair meanwhile; then this call leaves it to them.
func (s *server) tryStart(ctx context.Context) ([]string, error) {
	s.mu.Lock()
	state, gen := s.state, s.gen
	s.mu.Unlock()
	if state != StateOff {
		return nil, nil
	}
	if err := s.allowed(ctx); err != nil {
		return nil, err
	}
	s.startMu.Lock()
	defer s.startMu.Unlock()
	if s.m.isClosed() {
		return nil, ErrClosed
	}
	s.mu.Lock()
	moved := s.state != StateOff || s.gen != gen
	s.mu.Unlock()
	if moved {
		return nil, nil
	}
	return s.startWithRoom()
}

// pairName names a pair in the words a result uses.
func (p Pair) name() string {
	if p.Dir == "" {
		return p.Ecosystem
	}
	return p.Ecosystem + " in " + p.Dir
}

// startWithRoom begins the start of s under the manager's cap on running
// servers. When the cap is met it stops the ready server whose last
// query is oldest and has none in flight, and names it in stopped; with
// none to stop it refuses and starts nothing. The caller holds s.startMu
// and has checked the policy.
func (s *server) startWithRoom() (stopped []string, err error) {
	if s.removed {
		return nil, &notAnswered{state: StateOff, msg: s.describe() + " was removed from the manager; ask again"}
	}
	m := s.m
	m.roomMu.Lock()
	defer m.roomMu.Unlock()
	if limit := m.opts.MaxRunning; limit > 0 {
		for m.running(s) >= limit {
			victim := m.makeRoom(s)
			if victim == nil {
				return stopped, &notAnswered{state: StateOff, msg: fmt.Sprintf("%d language servers are running, the cap; stop one with %s", limit, m.opts.StopHint)}
			}
			stopped = append(stopped, victim.pair.name())
		}
	}
	if err := s.beginStart(); err != nil {
		return stopped, err
	}
	return stopped, nil
}

// running counts the servers starting or ready, other than except.
func (m *Manager) running(except *server) int {
	n := 0
	for _, o := range m.list() {
		if o == except {
			continue
		}
		o.mu.Lock()
		if o.state == StateStarting || o.state == StateReady {
			n++
		}
		o.mu.Unlock()
	}
	return n
}

// makeRoom stops the idle ready server whose last query is oldest, for
// the sake of for, and returns it; nil when none can be stopped. The
// caller holds roomMu.
func (m *Manager) makeRoom(forServer *server) *server {
	type cand struct {
		s    *server
		used time.Time
	}
	var cands []cand
	for _, o := range m.list() {
		if o == forServer {
			continue
		}
		o.mu.Lock()
		if o.state == StateReady && o.inflight == 0 {
			cands = append(cands, cand{o, o.lastUsed})
		}
		o.mu.Unlock()
	}
	slices.SortStableFunc(cands, func(a, b cand) int { return a.used.Compare(b.used) })
	for _, c := range cands {
		if c.s.stopIdle(forServer.pair.name()) {
			return c.s
		}
	}
	return nil
}

// settle moves a starting server of generation gen to its end state.
func (s *server) settle(gen int, state State, failure string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gen != gen || s.state != StateStarting {
		return false
	}
	s.state = state
	s.failure = failure
	close(s.ready)
	return true
}

func (s *server) failureText(reason string) string {
	s.mu.Lock()
	printed := strings.TrimSpace(string(s.printed))
	s.mu.Unlock()
	if printed != "" {
		reason += "; it printed: " + printed
	}
	clipped, cut := clipBytes(reason, s.m.opts.MaxFailureBytes)
	if cut {
		clipped += "..."
	}
	return clipped
}

func (s *server) log(msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.printed = append(s.printed, msg...)
	s.printed = append(s.printed, '\n')
	if over := len(s.printed) - 4096; over > 0 {
		s.printed = s.printed[over:]
	}
}

func (s *server) run(ctx context.Context, gen int) {
	m := s.m
	bctx, cancelBound := m.withBound(ctx, m.opts.StartTimeout)
	defer cancelBound()

	// Start may hang, so it runs apart and the bound is waited on.
	type started struct {
		proc agentworkspace.Process
		err  error
	}
	ch := make(chan started, 1)
	go func() {
		p, err := m.ws.Start(ctx, agentworkspace.Command{Args: s.pair.Command, Dir: s.pair.Dir})
		ch <- started{p, err}
	}()
	var proc agentworkspace.Process
	select {
	case r := <-ch:
		if r.err != nil {
			s.settle(gen, StateFailed, s.failureText(fmt.Sprintf("it could not be started: %v", r.err)))
			return
		}
		proc = r.proc
	case <-bctx.Done():
		go func() { // a start that finishes late is ended
			if r := <-ch; r.proc != nil {
				r.proc.Close()
			}
		}()
		if timedOut(bctx) {
			s.settle(gen, StateFailed, s.failureText(fmt.Sprintf("it was not started within %s", m.opts.StartTimeout)))
		}
		return
	}
	var load *loading
	var opts []jsonrpc.Option
	handle := s.notification
	if s.pair.AwaitQuiescent || s.pair.Pyright {
		load = newLoading()
		handle = func(method string, params json.RawMessage) {
			switch {
			case s.pair.Pyright:
				load.scanned(method, params)
			case method == "experimental/serverStatus":
				load.status(params, m.opts.MaxFailureBytes)
				return
			}
			s.notification(method, params)
		}
		if s.pair.Pyright {
			load.setPulls() // it answers pulls, which initialize's answer does not offer
			opts = append(opts, jsonrpc.WithRequestHandler(s.pyRequests(load)))
		}
	}
	var ts *tsState
	if s.pair.TSServer {
		ts = &tsState{}
		next := handle
		handle = func(method string, params json.RawMessage) {
			if !ts.hears(method, params) {
				next(method, params)
			}
		}
	}
	diag := newDiagnosing()
	if s.pair.reportsDiagnosing() {
		// Its progress is created by a request.
		opts = append(opts, jsonrpc.WithRequestHandler(jsonrpc.LSPClientRequests))
		next := handle
		handle = func(method string, params json.RawMessage) {
			if method == "$/progress" {
				diag.progress(params)
				return
			}
			next(method, params)
		}
	}
	conn := jsonrpc.NewConn(proc.Stdout(), proc.Stdin(), append(opts, jsonrpc.WithNotificationHandler(handle))...)

	s.mu.Lock()
	current := s.gen == gen && s.state == StateStarting
	if current {
		s.conn, s.proc, s.load, s.diag = conn, proc, load, diag
	}
	s.mu.Unlock()
	if !current {
		conn.Close()
		proc.Close()
		return
	}

	s.syncMu.Lock()
	s.docs = map[string]*document{}
	s.listing = nil
	s.repos, s.heads = repoDirs{}, nil
	s.baselined = false
	if s.pair.Pyright {
		s.env, s.appeared = s.pyEnv(), false // before the server looks
	}
	s.syncMu.Unlock()
	s.dmu.Lock()
	s.diags = map[string]*published{}
	s.want = map[string]wanted{}
	s.filesDropped = 0
	s.dmu.Unlock()

	fail := func(reason string) {
		if s.settle(gen, StateFailed, s.failureText(reason)) {
			conn.Close()
			proc.Close()
		}
	}

	var result json.RawMessage
	err := conn.Call(bctx, "initialize", s.initializeParams(), &result)
	timeout := timedOut(bctx)
	switch {
	case err == nil:
	case timeout:
		fail(fmt.Sprintf("it did not answer initialize within %s", m.opts.StartTimeout))
		return
	case errors.Is(err, context.Canceled) && ctx.Err() != nil:
		return // stopped; stop closes the process
	default:
		fail(fmt.Sprintf("initialize failed: %v", err))
		return
	}
	if load != nil && answersPulls(result) {
		load.setPulls()
	}
	if ts != nil && offersCommand(result, tsRequestCommand) {
		ts.on.Store(true)
		s.mu.Lock()
		if s.gen == gen {
			s.ts = ts
		}
		s.mu.Unlock()
	}
	if err := conn.Notify(ctx, "initialized", struct{}{}); err != nil {
		fail(fmt.Sprintf("initialized could not be sent: %v", err))
		return
	}
	s.baseline(ctx, session{conn: conn, gen: gen, diag: diag})

	if !s.settle(gen, StateReady, "") {
		return
	}
	go s.watch(session{conn: conn, gen: gen})
}

// answersPulls says whether the answer to initialize offers pull
// diagnostics.
func answersPulls(result json.RawMessage) bool {
	var r struct {
		Capabilities struct {
			DiagnosticProvider json.RawMessage `json:"diagnosticProvider"`
		} `json:"capabilities"`
	}
	p := json.Unmarshal(result, &r)
	v := string(r.Capabilities.DiagnosticProvider)
	return p == nil && v != "" && v != "null"
}

// watch moves a ready server to failed when its connection ends.
func (s *server) watch(sess session) {
	<-sess.conn.Done()
	s.ended(sess)
}

// ended records that the process of a ready server's session is gone.
// Nothing restarts it: it stays failed until Start.
func (s *server) ended(sess session) {
	text := s.failureText(fmt.Sprintf("the process ended: %v", sess.conn.Err()))
	s.mu.Lock()
	if s.gen != sess.gen || s.state != StateReady {
		s.mu.Unlock()
		return
	}
	s.state = StateFailed
	s.failure = text
	cancel, proc := s.cancel, s.proc
	s.proc = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if proc != nil {
		s.m.spawnAlways(func() { proc.Close() })
	}
}

// stop moves a starting, ready or failed server to off. The caller holds
// startMu.
func (s *server) stop() { s.stopWith(false, "") }

// stopIdle stops a ready server with no query in flight, to make room
// for another pair, and records which. It says whether it did.
func (s *server) stopIdle(forPair string) bool {
	return s.stopWith(true, forPair)
}

func (s *server) stopWith(onlyIdle bool, forPair string) bool {
	s.mu.Lock()
	if s.state == StateOff || onlyIdle && (s.state != StateReady || s.inflight > 0) {
		s.mu.Unlock()
		return false
	}
	s.stoppedFor = forPair
	if s.state == StateStarting {
		close(s.ready)
	}
	conn, proc, cancel := s.conn, s.proc, s.cancel
	s.state = StateOff
	s.gen++
	s.failure = ""
	s.conn, s.proc, s.cancel, s.load, s.ts = nil, nil, nil, nil, nil
	s.mu.Unlock()
	if conn != nil { // which also ends the waits for it to load
		conn.Close()
	}
	if cancel != nil {
		cancel()
	}
	if proc != nil {
		s.m.spawnAlways(func() { proc.Close() })
	}
	return true
}

// release ends a query counted in flight by acquire.
func (s *server) release() {
	s.mu.Lock()
	s.inflight--
	s.lastUsed = s.m.opts.now()
	s.mu.Unlock()
}

// shutdown ends the server for Close: shutdown and exit within the
// bound when it is ready, then the connection and the process.
func (s *server) shutdown(bound time.Duration) {
	s.mu.Lock()
	state := s.state
	if state == StateStarting {
		close(s.ready)
	}
	conn, proc, cancel, load := s.conn, s.proc, s.cancel, s.load
	s.state = StateOff
	s.gen++
	s.conn, s.proc, s.cancel, s.load, s.ts = nil, nil, nil, nil, nil
	s.mu.Unlock()
	if load != nil {
		load.end() // the waiting queries do not wait for the shutdown
	}
	if conn != nil && state == StateReady {
		ctx, done := s.m.withBound(context.Background(), bound)
		if err := conn.Call(ctx, "shutdown", nil, nil); err == nil {
			if err := conn.Notify(ctx, "exit", nil); err == nil {
				select {
				case <-conn.Done():
				case <-ctx.Done():
				}
			}
		}
		done()
	}
	if conn != nil {
		conn.Close()
	}
	if cancel != nil {
		cancel()
	}
	if proc != nil {
		proc.Close()
	}
}

func (s *server) initializeParams() map[string]any {
	uri := fileURI(s.root)
	name := path.Base(s.root)
	params := map[string]any{
		"processId": nil,
		"clientInfo": map[string]any{
			"name": "agentecosystem",
		},
		"rootUri": uri,
		"workspaceFolders": []map[string]any{
			{"uri": uri, "name": name},
		},
		"capabilities": map[string]any{
			"general": map[string]any{
				"positionEncodings": []string{"utf-16"},
			},
			"textDocument": map[string]any{
				"synchronization": map[string]any{"didSave": false},
				"publishDiagnostics": map[string]any{
					"versionSupport": true,
				},
				"hover": map[string]any{
					"contentFormat": []string{"markdown", "plaintext"},
				},
				"definition": map[string]any{"linkSupport": false},
				"references": map[string]any{},
				"documentSymbol": map[string]any{
					"hierarchicalDocumentSymbolSupport": true,
				},
				"rename": map[string]any{"prepareSupport": false},
			},
			"workspace": map[string]any{
				"workspaceFolders":      true,
				"symbol":                map[string]any{},
				"didChangeWatchedFiles": map[string]any{"dynamicRegistration": false},
			},
		},
	}
	if s.pair.AwaitQuiescent {
		params["capabilities"].(map[string]any)["experimental"] = map[string]any{"serverStatusNotification": true}
	}
	options := s.pair.InitializationOptions
	if s.pair.reportsDiagnosing() {
		params["capabilities"].(map[string]any)["window"] = map[string]any{"workDoneProgress": true}
		options = goplsOptions(options)
	}
	if s.pair.Pyright {
		caps := params["capabilities"].(map[string]any)
		caps["textDocument"].(map[string]any)["diagnostic"] = map[string]any{"dynamicRegistration": false}
		caps["workspace"].(map[string]any)["configuration"] = true
	}
	if len(options) > 0 {
		params["initializationOptions"] = options
	}
	return params
}
