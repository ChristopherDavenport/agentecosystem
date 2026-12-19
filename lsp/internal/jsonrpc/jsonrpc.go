// Package jsonrpc is a JSON-RPC 2.0 connection over a reader and a
// writer, with the Content-Length framing the Language Server Protocol
// uses. It does what a language server client needs and no more: calls
// that wait for their answer under a context, notifications, and a
// handler for what the server sends to the client.
//
// Every wait takes a context or ends with the connection. A body or a
// header block over its bound ends the connection, since the stream can
// no longer be told apart from garbage.
package jsonrpc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// Bounds the connection holds by default.
const (
	// DefaultMaxBody is the largest message body the connection reads.
	DefaultMaxBody = 16 << 20
	// DefaultMaxHeader is the largest header block the connection reads.
	DefaultMaxHeader = 8 << 10
	// MaxInFlight is the most requests from the other side that may be
	// waiting for their answer at once. One more ends the connection.
	MaxInFlight = 16
	// MaxConfigurationItems is the most items a workspace/configuration
	// request may ask for; more is answered with an error.
	MaxConfigurationItems = 256
)

// Standard JSON-RPC error codes the connection uses.
const (
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603
	// CodeRequestCancelled is the LSP code for a cancelled request.
	CodeRequestCancelled = -32800
)

// ErrEnded is wrapped by every error that says the other side is gone:
// its output ended, the stream was unreadable, or the connection was
// closed. Pending calls fail with it.
var ErrEnded = errors.New("the server ended")

// ErrTooLarge is wrapped by the error that ends a connection whose
// incoming message went over a bound.
var ErrTooLarge = errors.New("a message is over the size bound")

// ErrMethodNotFound is what a request handler returns to answer a
// request with the MethodNotFound error.
var ErrMethodNotFound = errors.New("method not found")

// Error is a JSON-RPC error object. A call whose answer is an error
// returns it.
type Error struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// Error returns the message with its code.
func (e *Error) Error() string {
	return fmt.Sprintf("json-rpc error %d: %s", e.Code, e.Message)
}

// RequestHandler answers a request the other side made. It returns the
// result to marshal, or an error: ErrMethodNotFound answers with the
// MethodNotFound code, an *Error is sent as it is, any other error is an
// internal error. It runs in its own goroutine.
type RequestHandler func(ctx context.Context, method string, params json.RawMessage) (any, error)

// NotificationHandler receives a notification the other side sent. It
// runs on the reading goroutine, in the order the notifications arrived,
// so it must not block on the connection.
type NotificationHandler func(method string, params json.RawMessage)

// Option configures a Conn.
type Option func(*Conn)

// WithMaxBody sets the largest message body read; a larger one ends the
// connection. Zero or less keeps the default.
func WithMaxBody(n int) Option {
	return func(c *Conn) {
		if n > 0 {
			c.maxBody = n
		}
	}
}

// WithMaxHeader sets the largest header block read. Zero or less keeps
// the default.
func WithMaxHeader(n int) Option {
	return func(c *Conn) {
		if n > 0 {
			c.maxHeader = n
		}
	}
}

// WithRequestHandler sets the answer to requests from the other side.
// The default is [LSPClientRequests].
func WithRequestHandler(h RequestHandler) Option {
	return func(c *Conn) { c.onRequest = h }
}

// WithNotificationHandler sets the receiver of notifications from the
// other side. The default drops them.
func WithNotificationHandler(h NotificationHandler) Option {
	return func(c *Conn) { c.onNotify = h }
}

// LSPClientRequests is the default request handler. It answers
// workspace/configuration with one null for each item asked,
// client/registerCapability, client/unregisterCapability and
// window/workDoneProgress/create with null, and every other method with
// ErrMethodNotFound.
func LSPClientRequests(_ context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case "workspace/configuration":
		var p struct {
			Items []json.RawMessage `json:"items"`
		}
		_ = json.Unmarshal(params, &p)
		if len(p.Items) > MaxConfigurationItems {
			return nil, &Error{Code: CodeInvalidParams, Message: fmt.Sprintf("workspace/configuration asked for %d items; at most %d are answered", len(p.Items), MaxConfigurationItems)}
		}
		return make([]any, len(p.Items)), nil
	case "client/registerCapability", "client/unregisterCapability", "window/workDoneProgress/create":
		return nil, nil
	}
	return nil, ErrMethodNotFound
}

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

type response struct {
	result json.RawMessage
	err    *Error
}

// Conn is one JSON-RPC connection. It is safe for concurrent use.
type Conn struct {
	r *bufio.Reader
	w io.Writer

	maxBody   int
	maxHeader int
	onRequest RequestHandler
	onNotify  NotificationHandler

	out      chan []byte
	done     chan struct{}
	inflight chan struct{} // a slot for each request being answered

	nextID atomic.Int64

	mu      sync.Mutex
	pending map[int64]chan response
	err     error // set once, before done is closed
	once    sync.Once
}

// NewConn starts a connection over r and w. It reads r and writes w
// until either fails or Close is called. Closing the connection closes r
// and w when they are io.Closers.
func NewConn(r io.Reader, w io.Writer, opts ...Option) *Conn {
	c := &Conn{
		w:         w,
		maxBody:   DefaultMaxBody,
		maxHeader: DefaultMaxHeader,
		onRequest: LSPClientRequests,
		out:       make(chan []byte, 64),
		done:      make(chan struct{}),
		inflight:  make(chan struct{}, MaxInFlight),
		pending:   map[int64]chan response{},
	}
	for _, o := range opts {
		o(c)
	}
	// A header line longer than the reader's buffer is refused as too
	// large, so the buffer is the header bound: memory stays bounded
	// however much the other side sends without a newline.
	c.r = bufio.NewReaderSize(r, max(c.maxHeader, 16))
	go c.readLoop()
	go c.writeLoop(r)
	return c
}

// Done is closed when the connection has ended, for any reason.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Err is why the connection ended, or nil while it has not. It wraps
// [ErrEnded].
func (c *Conn) Err() error {
	select {
	case <-c.done:
		return c.err
	default:
		return nil
	}
}

// Close ends the connection. Pending calls fail with an error wrapping
// [ErrEnded].
func (c *Conn) Close() error {
	c.fail(errors.New("the connection was closed"))
	return nil
}

func (c *Conn) fail(cause error) {
	c.once.Do(func() {
		c.mu.Lock()
		c.err = fmt.Errorf("%w: %w", ErrEnded, cause)
		c.mu.Unlock()
		close(c.done)
	})
}

// Call sends a request and waits for its answer, unmarshalling the
// result into result when it is not nil. When ctx ends first, Call sends
// $/cancelRequest for the request and returns the context's error. When
// the connection ends first, Call returns an error wrapping [ErrEnded].
func (c *Conn) Call(ctx context.Context, method string, params, result any) error {
	id := c.nextID.Add(1)
	ch := make(chan response, 1)
	c.mu.Lock()
	select {
	case <-c.done:
		c.mu.Unlock()
		return c.err
	default:
	}
	c.pending[id] = ch
	c.mu.Unlock()
	drop := func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}

	idRaw := json.RawMessage(strconv.FormatInt(id, 10))
	if err := c.send(ctx, message{ID: idRaw, Method: method}, params); err != nil {
		drop()
		return err
	}
	select {
	case resp := <-ch:
		if resp.err != nil {
			return resp.err
		}
		if result != nil && len(resp.result) > 0 {
			if err := json.Unmarshal(resp.result, result); err != nil {
				return fmt.Errorf("jsonrpc: %s: reading the result: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		drop()
		if b, err := encode(message{Method: "$/cancelRequest"}, map[string]any{"id": id}); err == nil {
			select {
			case c.out <- b:
			default:
			}
		}
		return ctx.Err()
	case <-c.done:
		drop()
		return c.err
	}
}

// Notify sends a notification. It returns when the message is queued for
// writing, or when ctx or the connection ends.
func (c *Conn) Notify(ctx context.Context, method string, params any) error {
	return c.send(ctx, message{Method: method}, params)
}

func (c *Conn) send(ctx context.Context, m message, params any) error {
	b, err := encode(m, params)
	if err != nil {
		return err
	}
	select {
	case <-c.done:
		return c.err
	default:
	}
	select {
	case c.out <- b:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		return c.err
	}
}

func encode(m message, params any) ([]byte, error) {
	m.JSONRPC = "2.0"
	if params != nil {
		p, err := json.Marshal(params)
		if err != nil {
			return nil, fmt.Errorf("jsonrpc: %s: marshalling the parameters: %w", m.Method, err)
		}
		m.Params = p
	}
	return frame(m)
}

func frame(m message) ([]byte, error) {
	body, err := json.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("jsonrpc: marshalling a message: %w", err)
	}
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "Content-Length: %d\r\n\r\n", len(body))
	buf.Write(body)
	return buf.Bytes(), nil
}

func (c *Conn) writeLoop(r io.Reader) {
	for {
		select {
		case b := <-c.out:
			if _, err := c.w.Write(b); err != nil {
				c.fail(fmt.Errorf("writing: %w", err))
				c.closeStreams(r)
				return
			}
		case <-c.done:
			c.closeStreams(r)
			return
		}
	}
}

func (c *Conn) closeStreams(r io.Reader) {
	if cl, ok := c.w.(io.Closer); ok {
		_ = cl.Close()
	}
	if cl, ok := r.(io.Closer); ok {
		_ = cl.Close()
	}
}

func (c *Conn) readLoop() {
	for {
		body, err := c.readMessage()
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = errors.New("its output ended")
			}
			c.fail(err)
			return
		}
		var m message
		if err := json.Unmarshal(body, &m); err != nil {
			c.fail(fmt.Errorf("an unreadable message: %w", err))
			return
		}
		c.dispatch(m)
	}
}

// readMessage reads one framed body.
func (c *Conn) readMessage() ([]byte, error) {
	length := -1
	read := 0
	for {
		raw, err := c.r.ReadSlice('\n')
		read += len(raw)
		if errors.Is(err, bufio.ErrBufferFull) || read > c.maxHeader {
			return nil, fmt.Errorf("the header block is over %d bytes: %w", c.maxHeader, ErrTooLarge)
		}
		if err != nil {
			if errors.Is(err, io.EOF) && read > 0 {
				err = io.ErrUnexpectedEOF
			}
			return nil, err
		}
		line := string(raw)
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if length < 0 {
				return nil, errors.New("a message with no Content-Length")
			}
			break
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			return nil, fmt.Errorf("a malformed header line %q", clip(line, 40))
		}
		if strings.EqualFold(strings.TrimSpace(name), "Content-Length") {
			n, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil || n < 0 {
				return nil, fmt.Errorf("a bad Content-Length %q", clip(value, 40))
			}
			length = n
		}
	}
	if length > c.maxBody {
		return nil, fmt.Errorf("a body of %d bytes is over the %d-byte bound: %w", length, c.maxBody, ErrTooLarge)
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(c.r, body); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return body, nil
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

func (c *Conn) dispatch(m message) {
	hasID := len(m.ID) > 0 && string(m.ID) != "null"
	switch {
	case m.Method != "" && hasID:
		select {
		case c.inflight <- struct{}{}:
			go c.answer(m)
		default:
			c.fail(fmt.Errorf("more than %d requests waiting for an answer: %w", MaxInFlight, ErrTooLarge))
		}
	case m.Method != "":
		if c.onNotify != nil {
			c.onNotify(m.Method, m.Params)
		}
	case hasID:
		id, err := strconv.ParseInt(string(m.ID), 10, 64)
		if err != nil {
			return
		}
		c.mu.Lock()
		ch, ok := c.pending[id]
		delete(c.pending, id)
		c.mu.Unlock()
		if ok {
			ch <- response{result: m.Result, err: m.Error}
		}
	}
}

func (c *Conn) answer(req message) {
	defer func() { <-c.inflight }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-c.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	res, err := c.onRequest(ctx, req.Method, req.Params)
	reply := message{JSONRPC: "2.0", ID: req.ID}
	switch {
	case err == nil:
		b, merr := json.Marshal(res)
		if merr != nil {
			reply.Error = &Error{Code: CodeInternalError, Message: merr.Error()}
		} else {
			reply.Result = b
		}
	case errors.Is(err, ErrMethodNotFound):
		reply.Error = &Error{Code: CodeMethodNotFound, Message: "method not found: " + req.Method}
	default:
		var je *Error
		if errors.As(err, &je) {
			reply.Error = je
		} else {
			reply.Error = &Error{Code: CodeInternalError, Message: err.Error()}
		}
	}
	b, ferr := frame(reply)
	if ferr != nil {
		return
	}
	select {
	case c.out <- b:
	case <-c.done:
	}
}
