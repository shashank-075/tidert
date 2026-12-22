package channel

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"sync"
	"time"

	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

// ErrClosed is returned by calls on a connection whose other side is gone.
var ErrClosed = errors.New("channel connection closed")

// Handler answers one request of the other side. An error that is not an *Error is reported as internal.
type Handler func(ctx context.Context, method string, params json.RawMessage) (any, error)

type wireMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *int64          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *wireError      `json:"error,omitempty"`
}

type wireError struct {
	Code    int        `json:"code"`
	Message string     `json:"message"`
	Data    *errorData `json:"data,omitempty"`
}

type errorData struct {
	Retryable    bool  `json:"retryable,omitempty"`
	RetryAfterMs int64 `json:"retry_after_ms,omitempty"`
}

// Conn is one JSON-RPC 2.0 connection, one message per line, where both sides may call the other.
type Conn struct {
	w       io.Writer
	writeMu sync.Mutex
	handler Handler

	mu      sync.Mutex
	next    int64
	pending map[int64]chan wireMessage
	closed  bool
	done    chan struct{}
}

// NewConn serves r until it ends; handler may be nil for a side that takes no request.
func NewConn(ctx context.Context, r io.Reader, w io.Writer, handler Handler) *Conn {
	c := &Conn{w: w, handler: handler, pending: map[int64]chan wireMessage{}, done: make(chan struct{})}
	safego.Go("channel.read", func() { c.read(ctx, bufio.NewReader(r)) })
	return c
}

// Done is closed when the other side is gone.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Call sends a request and decodes its result into out, which may be nil.
func (c *Conn) Call(ctx context.Context, method string, params, out any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	answer := make(chan wireMessage, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrClosed
	}
	c.next++
	id := c.next
	c.pending[id] = answer
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	if err := c.write(wireMessage{ID: &id, Method: method, Params: raw}); err != nil {
		return errors.Join(ErrClosed, err)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		// The answer may have arrived just before the other side left.
		select {
		case m := <-answer:
			return decodeAnswer(method, m, out)
		default:
			return ErrClosed
		}
	case m := <-answer:
		return decodeAnswer(method, m, out)
	}
}

func decodeAnswer(method string, m wireMessage, out any) error {
	if m.Error != nil {
		e := &Error{Code: m.Error.Code, Message: m.Error.Message}
		if d := m.Error.Data; d != nil {
			e.Retryable, e.RetryAfter = d.Retryable, time.Duration(d.RetryAfterMs)*time.Millisecond
		}
		return e
	}
	if out == nil || len(m.Result) == 0 {
		return nil
	}
	if err := json.Unmarshal(m.Result, out); err != nil {
		return Errorf(CodeInternal, "%s: the result cannot be read: %v", method, err)
	}
	return nil
}

func (c *Conn) write(m wireMessage) error {
	m.JSONRPC = "2.0"
	line, err := json.Marshal(m)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.w.Write(append(line, '\n'))
	return err
}

func (c *Conn) read(ctx context.Context, r *bufio.Reader) {
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		c.mu.Lock()
		c.closed = true
		c.mu.Unlock()
		close(c.done)
	}()
	for {
		line, err := r.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 {
			c.receive(ctx, line)
		}
		if err != nil {
			return
		}
	}
}

func (c *Conn) receive(ctx context.Context, line []byte) {
	var m wireMessage
	if err := json.Unmarshal(line, &m); err != nil {
		// A stray print on the protocol stream must not end the connection.
		return
	}
	if m.Method == "" {
		if m.ID == nil {
			return
		}
		c.mu.Lock()
		answer := c.pending[*m.ID]
		c.mu.Unlock()
		if answer != nil {
			select {
			case answer <- m:
			default:
			}
		}
		return
	}
	safego.Go("channel.serve", func() { c.serve(ctx, m) })
}

func (c *Conn) serve(ctx context.Context, m wireMessage) {
	var result any
	err := error(Errorf(CodeMethodNotFound, "unknown method %s", strconv.Quote(m.Method)))
	if c.handler != nil {
		result, err = c.handle(ctx, m)
	}
	if m.ID == nil {
		return
	}
	answer := wireMessage{ID: m.ID}
	if err == nil {
		answer.Result, err = json.Marshal(result)
	}
	if err != nil {
		var e *Error
		if !errors.As(err, &e) {
			e = &Error{Code: CodeInternal, Message: err.Error()}
		}
		answer.Result = nil
		answer.Error = &wireError{Code: e.Code, Message: e.Message}
		if e.Retryable || e.RetryAfter > 0 {
			answer.Error.Data = &errorData{Retryable: e.Retryable, RetryAfterMs: e.RetryAfter.Milliseconds()}
		}
	}
	_ = c.write(answer)
}

func (c *Conn) handle(ctx context.Context, m wireMessage) (result any, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = Errorf(CodeInternal, "%s: the handler failed: %v", m.Method, p)
		}
	}()
	return c.handler(ctx, m.Method, m.Params)
}
