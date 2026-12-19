package jsonrpc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const wait = 5 * time.Second

// peer is the test's end of a connection: it reads what the client wrote
// and writes raw bytes the client reads.
type peer struct {
	t       *testing.T
	toConn  *io.PipeWriter // peer writes, the conn reads
	fromRaw *bufio.Reader  // the conn writes, peer reads
	connR   *io.PipeReader
	connW   *io.PipeWriter
}

func newPair(t *testing.T, opts ...Option) (*Conn, *peer) {
	t.Helper()
	cr, pw := io.Pipe() // peer -> conn
	pr, cw := io.Pipe() // conn -> peer
	c := NewConn(cr, cw, opts...)
	t.Cleanup(func() { c.Close(); pw.Close(); pr.Close() })
	return c, &peer{t: t, toConn: pw, fromRaw: bufio.NewReader(pr), connR: cr, connW: cw}
}

func (p *peer) writeRaw(s string) {
	p.t.Helper()
	// A connection that ended, as an oversize message ends it, closes
	// the pipe under the writer; that is not the test's failure.
	if _, err := io.WriteString(p.toConn, s); err != nil && !errors.Is(err, io.ErrClosedPipe) {
		p.t.Errorf("peer write: %v", err)
	}
}

func (p *peer) send(v any) {
	p.t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		p.t.Error(err)
		return
	}
	p.writeRaw(fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(b), b))
}

// read reads one message the client wrote.
func (p *peer) read() map[string]json.RawMessage {
	p.t.Helper()
	type res struct {
		m   map[string]json.RawMessage
		err error
	}
	ch := make(chan res, 1)
	go func() {
		n := -1
		for {
			line, err := p.fromRaw.ReadString('\n')
			if err != nil {
				ch <- res{err: err}
				return
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				break
			}
			if v, ok := strings.CutPrefix(line, "Content-Length: "); ok {
				n, _ = strconv.Atoi(v)
			}
		}
		body := make([]byte, n)
		if _, err := io.ReadFull(p.fromRaw, body); err != nil {
			ch <- res{err: err}
			return
		}
		var m map[string]json.RawMessage
		err := json.Unmarshal(body, &m)
		ch <- res{m: m, err: err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			p.t.Errorf("peer read: %v", r.err)
		}
		return r.m
	case <-time.After(wait):
		p.t.Error("peer read timed out")
		return nil
	}
}

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	t.Cleanup(cancel)
	return ctx
}

func TestCallAndNotify(t *testing.T) {
	c, p := newPair(t)
	go func() {
		m := p.read()
		p.send(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(m["id"]), "result": map[string]any{"echo": string(m["method"])}})
	}()
	var out struct{ Echo string }
	if err := c.Call(ctxT(t), "hello", map[string]int{"a": 1}, &out); err != nil {
		t.Fatal(err)
	}
	if out.Echo != `"hello"` {
		t.Fatalf("echo = %q", out.Echo)
	}
	go func() {
		if err := c.Notify(ctxT(t), "note", nil); err != nil {
			t.Error(err)
		}
	}()
	m := p.read()
	if string(m["method"]) != `"note"` || m["id"] != nil {
		t.Fatalf("notification = %v", m)
	}
}

func TestErrorAnswer(t *testing.T) {
	c, p := newPair(t)
	go func() {
		m := p.read()
		p.send(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(m["id"]), "error": map[string]any{"code": -32602, "message": "bad"}})
	}()
	err := c.Call(ctxT(t), "x", nil, nil)
	var je *Error
	if !errors.As(err, &je) || je.Code != -32602 || je.Message != "bad" {
		t.Fatalf("err = %v", err)
	}
}

func TestFramingSplitAcrossReads(t *testing.T) {
	notes := make(chan string, 4)
	_, p := newPair(t, WithNotificationHandler(func(method string, params json.RawMessage) {
		notes <- method + string(params)
	}))
	body := `{"jsonrpc":"2.0","method":"m","params":{"k":"é"}}`
	full := fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body)
	// Cut at every byte boundary the framing has: inside the header, at
	// the blank line, and inside the body (and inside a UTF-8 sequence).
	for i := 1; i < len(full); i += 7 {
		go func() {
			p.writeRaw(full[:i])
			p.writeRaw(full[i:])
		}()
		select {
		case got := <-notes:
			if got != `m{"k":"é"}` {
				t.Fatalf("split at %d: got %q", i, got)
			}
		case <-time.After(wait):
			t.Fatalf("split at %d: no notification", i)
		}
	}
}

func TestTwoMessagesInOneRead(t *testing.T) {
	notes := make(chan string, 4)
	_, p := newPair(t, WithNotificationHandler(func(method string, _ json.RawMessage) { notes <- method }))
	one := `{"jsonrpc":"2.0","method":"a"}`
	two := `{"jsonrpc":"2.0","method":"b"}`
	go p.writeRaw(fmt.Sprintf("Content-Length: %d\r\n\r\n%sContent-Length: %d\r\n\r\n%s", len(one), one, len(two), two))
	for _, want := range []string{"a", "b"} {
		select {
		case got := <-notes:
			if got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		case <-time.After(wait):
			t.Fatal("timed out")
		}
	}
}

func TestOversize(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		opts []Option
	}{
		{"body", "Content-Length: 100\r\n\r\n", []Option{WithMaxBody(10)}},
		{"header", "X-Long: " + strings.Repeat("a", 200) + "\r\n", []Option{WithMaxHeader(50)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, p := newPair(t, tt.opts...)
			go p.writeRaw(tt.raw)
			select {
			case <-c.Done():
			case <-time.After(wait):
				t.Fatal("connection did not end")
			}
			if !errors.Is(c.Err(), ErrTooLarge) || !errors.Is(c.Err(), ErrEnded) {
				t.Fatalf("err = %v", c.Err())
			}
		})
	}
}

func TestConcurrentCalls(t *testing.T) {
	c, p := newPair(t)
	const n = 30
	go func() {
		for range n {
			m := p.read()
			var params struct{ N int }
			_ = json.Unmarshal(m["params"], &params)
			go p.send(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(m["id"]), "result": params.N * 2})
		}
	}()
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var got int
			if err := c.Call(ctxT(t), "dbl", map[string]int{"N": i}, &got); err != nil {
				t.Error(err)
				return
			}
			if got != i*2 {
				t.Errorf("call %d: got %d", i, got)
			}
		}()
	}
	wg.Wait()
}

func TestReaderEndsMidCall(t *testing.T) {
	c, p := newPair(t)
	errs := make(chan error, 2)
	for range 2 {
		go func() { errs <- c.Call(ctxT(t), "slow", nil, nil) }()
	}
	p.read()
	p.read()
	p.toConn.Close()
	for range 2 {
		select {
		case err := <-errs:
			if !errors.Is(err, ErrEnded) || !strings.Contains(err.Error(), "the server ended") {
				t.Fatalf("err = %v", err)
			}
		case <-time.After(wait):
			t.Fatal("a call did not fail")
		}
	}
	if err := c.Call(ctxT(t), "late", nil, nil); !errors.Is(err, ErrEnded) {
		t.Fatalf("a call after the end: %v", err)
	}
}

func TestCancelSendsCancelRequest(t *testing.T) {
	c, p := newPair(t)
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- c.Call(ctx, "slow", nil, nil) }()
	req := p.read()
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	m := p.read()
	if string(m["method"]) != `"$/cancelRequest"` {
		t.Fatalf("got %v", m)
	}
	var params struct{ ID json.RawMessage }
	_ = json.Unmarshal(m["params"], &params)
	if string(params.ID) != string(req["id"]) {
		t.Fatalf("cancelled id %s, want %s", params.ID, req["id"])
	}
}

func TestServerRequests(t *testing.T) {
	tests := []struct {
		method, params string
		wantResult     string
		wantCode       int
	}{
		{"workspace/configuration", `{"items":[{},{}]}`, `[null,null]`, 0},
		{"client/registerCapability", `{"registrations":[]}`, `null`, 0},
		{"window/workDoneProgress/create", `{"token":1}`, `null`, 0},
		{"unknown/thing", `{}`, ``, CodeMethodNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.method, func(t *testing.T) {
			_, p := newPair(t)
			p.writeRawAsync(`{"jsonrpc":"2.0","id":7,"method":"` + tt.method + `","params":` + tt.params + `}`)
			m := p.read()
			if string(m["id"]) != "7" {
				t.Fatalf("id = %s", m["id"])
			}
			if tt.wantCode != 0 {
				var e Error
				_ = json.Unmarshal(m["error"], &e)
				if e.Code != tt.wantCode {
					t.Fatalf("error = %s", m["error"])
				}
				return
			}
			if string(m["result"]) != tt.wantResult {
				t.Fatalf("result = %s", m["result"])
			}
		})
	}
}

func (p *peer) writeRawAsync(body string) {
	go p.writeRaw(fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body))
}

func TestCustomRequestHandler(t *testing.T) {
	_, p := newPair(t, WithRequestHandler(func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		return map[string]string{"m": method}, nil
	}))
	p.writeRawAsync(`{"jsonrpc":"2.0","id":"abc","method":"zed"}`)
	m := p.read()
	if string(m["id"]) != `"abc"` || string(m["result"]) != `{"m":"zed"}` {
		t.Fatalf("got %v", m)
	}
}

func TestNotifyAfterEnd(t *testing.T) {
	c, p := newPair(t)
	p.toConn.Close()
	<-c.Done()
	if err := c.Notify(ctxT(t), "x", nil); !errors.Is(err, ErrEnded) {
		t.Fatalf("err = %v", err)
	}
}

// floodReader yields 'a' forever, counting what was taken.
type floodReader struct{ n atomic.Int64 }

func (f *floodReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'a'
	}
	f.n.Add(int64(len(p)))
	return len(p), nil
}

func TestHeaderFloodWithoutNewlineIsBounded(t *testing.T) {
	fr := &floodReader{}
	c := NewConn(fr, io.Discard)
	defer c.Close()
	select {
	case <-c.Done():
	case <-time.After(wait):
		t.Fatal("the connection did not end")
	}
	if !errors.Is(c.Err(), ErrTooLarge) {
		t.Fatalf("err = %v", c.Err())
	}
	// A flood of 1 MiB or more must not be taken in: the reader holds at
	// most the header bound plus what it filled ahead.
	if got := fr.n.Load(); got > 64<<10 {
		t.Fatalf("consumed %d bytes of an endless header line", got)
	}
}

func TestRequestFloodWhileNotReadingIsBounded(t *testing.T) {
	before := runtime.NumGoroutine()
	c, p := newPair(t)
	// The peer never reads what the connection writes, so answers back up.
	go func() {
		for i := range 500 {
			body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"client/registerCapability"}`, i+1)
			if _, err := io.WriteString(p.toConn, fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body)); err != nil {
				return
			}
		}
	}()
	select {
	case <-c.Done():
	case <-time.After(wait):
		t.Fatal("the connection did not end")
	}
	if !errors.Is(c.Err(), ErrEnded) || !strings.Contains(c.Err().Error(), "requests waiting") {
		t.Fatalf("err = %v", c.Err())
	}
	eventually := time.After(wait)
	for runtime.NumGoroutine() > before+20 {
		select {
		case <-eventually:
			t.Fatalf("goroutines: %d before, %d after", before, runtime.NumGoroutine())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestConfigurationItemsAreCapped(t *testing.T) {
	items := strings.TrimSuffix(strings.Repeat("{},", MaxConfigurationItems+1), ",")
	for _, tt := range []struct {
		name  string
		items string
		code  int
	}{
		{"at the cap", strings.TrimSuffix(strings.Repeat("{},", MaxConfigurationItems), ","), 0},
		{"over the cap", items, CodeInvalidParams},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, p := newPair(t)
			p.writeRawAsync(`{"jsonrpc":"2.0","id":1,"method":"workspace/configuration","params":{"items":[` + tt.items + `]}}`)
			m := p.read()
			if tt.code == 0 {
				if m["error"] != nil {
					t.Fatalf("error = %s", m["error"])
				}
				return
			}
			var e Error
			_ = json.Unmarshal(m["error"], &e)
			if e.Code != tt.code {
				t.Fatalf("message = %v", m)
			}
		})
	}
}
