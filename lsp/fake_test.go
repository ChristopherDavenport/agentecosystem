package lsp

import (
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ChristopherDavenport/agentworkspace"

	"github.com/ChristopherDavenport/agentecosystem/lsp/internal/jsonrpc"
)

const testWait = 10 * time.Second

func tctx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testWait)
	t.Cleanup(cancel)
	return ctx
}

// eventually polls cond until it holds, failing the test at the bound.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(testWait)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

type rpcMsg struct {
	Method string
	Params json.RawMessage
}

// fakeServer is a scripted language server over pipes.
type fakeServer struct {
	conn *jsonrpc.Conn
	srvR *io.PipeReader // what the client wrote
	srvW *io.PipeWriter // what the client reads

	mu     sync.Mutex
	got    []rpcMsg
	handle map[string]func(ctx context.Context, params jsonRaw) (any, error)
	told   func(method string, params jsonRaw) // called with each message
}

func (f *fakeServer) on(method string, h func(ctx context.Context, params jsonRaw) (any, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handle[method] = h
}

func (f *fakeServer) record(method string, params json.RawMessage) {
	f.mu.Lock()
	f.got = append(f.got, rpcMsg{method, params})
	told := f.told
	f.mu.Unlock()
	if told != nil {
		told(method, params)
	}
	if method == "exit" {
		go f.die() // a server leaves when told to
	}
}

// calls returns what the server received for a method, requests and
// notifications alike, in order.
func (f *fakeServer) calls(method string) []rpcMsg {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []rpcMsg
	for _, m := range f.got {
		if m.Method == method {
			out = append(out, m)
		}
	}
	return out
}

func (f *fakeServer) request(ctx context.Context, method string, params json.RawMessage) (any, error) {
	f.record(method, params)
	f.mu.Lock()
	h := f.handle[method]
	f.mu.Unlock()
	if h != nil {
		return h(ctx, params)
	}
	switch method {
	case "initialize":
		return map[string]any{"capabilities": map[string]any{}}, nil
	case "shutdown":
		return nil, nil
	}
	return nil, jsonrpc.ErrMethodNotFound
}

// publish sends a publishDiagnostics notification to the client.
func (f *fakeServer) publish(uri string, version *int, diags ...map[string]any) {
	if diags == nil {
		diags = []map[string]any{}
	}
	p := map[string]any{"uri": uri, "diagnostics": diags}
	if version != nil {
		p["version"] = *version
	}
	_ = f.conn.Notify(context.Background(), "textDocument/publishDiagnostics", p)
}

func (f *fakeServer) log(msg string) {
	_ = f.conn.Notify(context.Background(), "window/logMessage", map[string]any{"type": 3, "message": msg})
}

// status sends an experimental/serverStatus notification, as
// rust-analyzer does.
func (f *fakeServer) status(quiescent bool, health, message string) {
	_ = f.conn.Notify(context.Background(), "experimental/serverStatus", map[string]any{"health": health, "quiescent": quiescent, "message": message})
}

// progress sends a $/progress notification.
func (f *fakeServer) progress(token int, kind, title string) {
	_ = f.conn.Notify(context.Background(), "$/progress", map[string]any{"token": token, "value": map[string]any{"kind": kind, "title": title}})
}

// die ends the server's output, as a crash does.
func (f *fakeServer) die() {
	f.srvW.Close()
	f.srvR.Close()
}

type fakeProc struct {
	stdin  *io.PipeWriter
	stdout *io.PipeReader
	srv    *fakeServer
	once   sync.Once
	done   chan struct{}
}

func (p *fakeProc) Stdin() io.WriteCloser { return p.stdin }
func (p *fakeProc) Stdout() io.ReadCloser { return p.stdout }
func (p *fakeProc) Wait() (int, error)    { <-p.done; return 0, nil }
func (p *fakeProc) Signal(os.Signal) error {
	return nil
}
func (p *fakeProc) Close() error {
	p.once.Do(func() {
		close(p.done)
		p.stdin.Close()
		p.stdout.Close()
		p.srv.die()
		p.srv.conn.Close()
	})
	return nil
}

func (p *fakeProc) closed() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// fakeWS is a local workspace whose Start runs fake servers.
type fakeWS struct {
	*agentworkspace.Local
	dir string

	mu        sync.Mutex
	starts    []agentworkspace.Command
	startErr  error
	configure func(f *fakeServer)
	servers   []*fakeServer
	procs     []*fakeProc

	hang chan struct{} // when set, Start blocks on it, ignoring its context

	omu   sync.Mutex
	opens map[string]int // files opened through FS, by name
}

// FS counts the files opened through it.
func (w *fakeWS) FS() fs.FS { return countingFS{FS: w.Local.FS(), w: w} }

type countingFS struct {
	fs.FS
	w *fakeWS
}

func (c countingFS) Open(name string) (fs.File, error) {
	c.w.omu.Lock()
	if c.w.opens == nil {
		c.w.opens = map[string]int{}
	}
	c.w.opens[name]++
	c.w.omu.Unlock()
	return c.FS.Open(name)
}

func (w *fakeWS) opened(name string) int {
	w.omu.Lock()
	defer w.omu.Unlock()
	return w.opens[name]
}

// git runs a git command in the place's directory, on the host, as a
// person would between two queries.
func (w *fakeWS) git(t *testing.T, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
	cmd.Dir = w.dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func (w *fakeWS) Start(ctx context.Context, cmd agentworkspace.Command) (agentworkspace.Process, error) {
	if w.hang != nil {
		<-w.hang
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.starts = append(w.starts, cmd)
	if w.startErr != nil {
		return nil, w.startErr
	}
	cr, srvW := io.Pipe() // server -> client
	srvR, cw := io.Pipe() // client -> server
	f := &fakeServer{srvR: srvR, srvW: srvW, handle: map[string]func(context.Context, json.RawMessage) (any, error){}}
	f.conn = jsonrpc.NewConn(srvR, srvW,
		jsonrpc.WithRequestHandler(f.request),
		jsonrpc.WithNotificationHandler(f.record))
	if w.configure != nil {
		w.configure(f)
	}
	p := &fakeProc{stdin: cw, stdout: cr, srv: f, done: make(chan struct{})}
	w.servers = append(w.servers, f)
	w.procs = append(w.procs, p)
	go func() {
		select {
		case <-ctx.Done():
			p.Close()
		case <-p.done:
		}
	}()
	return p, nil
}

func (w *fakeWS) startCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.starts)
}

func (w *fakeWS) server(i int) *fakeServer {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.servers[i]
}

func (w *fakeWS) proc(i int) *fakeProc {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.procs[i]
}

func (w *fakeWS) write(t *testing.T, rel, content string) {
	t.Helper()
	if err := w.WriteFile(context.Background(), rel, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (w *fakeWS) uri(rel string) string { return fileURI(filepath.Join(w.dir, rel)) }

// newEnv makes a git repository holding files, committed, as a place.
// With repo false it is a plain directory.
func newEnv(t *testing.T, files map[string]string, repo bool) *fakeWS {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if repo {
		for _, args := range [][]string{
			{"init", "-q"},
			{"add", "-A"},
			{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "init"},
		} {
			cmd := exec.Command("git", args...)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
	}
	local, err := agentworkspace.NewLocal(dir, []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_GLOBAL=/dev/null"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { local.Close() })
	return &fakeWS{Local: local, dir: dir}
}

var goPair = Pair{
	Ecosystem:  "go",
	Command:    []string{"gopls"},
	Globs:      []string{"**/*.go"},
	LanguageID: "go",
}

func newManager(t *testing.T, ws *fakeWS, opts Options, pairs ...Pair) *Manager {
	t.Helper()
	if pairs == nil {
		pairs = []Pair{goPair}
	}
	m, err := NewManager(ws, pairs, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	return m
}

var basicFiles = map[string]string{
	"a.go":      "package a\n\nfunc A() {}\n",
	"b.go":      "package a\n\nfunc B() {}\n",
	"README.md": "hello\n",
}

type jsonRaw = json.RawMessage
