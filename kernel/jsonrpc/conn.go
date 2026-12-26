package jsonrpc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/value"
)

// MaxMessageSize is the largest message, in bytes without the line end, that
// a Conn reads or writes.
const MaxMessageSize = 16 << 20

// DefaultTimeout bounds a call whose context has no deadline.
const DefaultTimeout = 30 * time.Second

// closeGrace is how long the handlers have, once the context of Serve is
// done, to send their last responses before the connection is closed.
const closeGrace = 2 * time.Second

// Handler answers the requests and notifications that the other end sends.
//
// For a request, the result is sent back as the result member; an *Error
// is sent as it is, and any other error as CodeInternalError without its
// text. A response larger than MaxMessageSize is sent as CodeInternalError with
// the reason MessageTooLarge in its place, and one that has no JSON form with
// the reason InvalidMessage; invalid UTF-8 in the message of an *Error is only
// replaced. For a notification the result is dropped.
//
// Requests are handled concurrently, each in its own goroutine. Notifications
// are handled one at a time, in the order they arrive, on the goroutine that
// reads the connection: a notification handler must not wait for a call on
// the same connection.
type Handler interface {
	Handle(ctx context.Context, method string, params jsontext.Value) (any, error)
}

// HandlerFunc adapts a function to Handler.
type HandlerFunc func(ctx context.Context, method string, params jsontext.Value) (any, error)

// Handle calls f.
func (f HandlerFunc) Handle(ctx context.Context, method string, params jsontext.Value) (any, error) {
	return f(ctx, method, params)
}

// Options configure a Conn.
type Options struct {
	// Handler answers what the other end sends. Nil answers every request
	// with CodeMethodNotFound.
	Handler Handler
	// Closer, when set, is closed once Serve returns, which ends the
	// connection for the other end too.
	Closer io.Closer
	// Timeout bounds a call whose context has no deadline. Zero means
	// DefaultTimeout.
	Timeout time.Duration
	// KeepMeta leaves _meta in the params that the Handler gets, for a
	// protocol that keeps more there than up1x does, such as MCP.
	KeepMeta bool
	// Logger receives messages that cannot be answered, such as a response
	// to no call. Nil discards them.
	Logger *slog.Logger
}

// Conn is a JSON-RPC 2.0 connection over a reader and a writer.
type Conn struct {
	r    io.Reader
	opts Options

	// writing is full while a message is written to w.
	writing chan struct{}
	w       io.Writer

	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan *message
	closed  bool
	done    chan struct{}
	err     error
}

// New returns a connection that reads messages from r and writes them to w.
// Nothing is read until Serve is called.
func New(r io.Reader, w io.Writer, opts Options) *Conn {
	if opts.Timeout == 0 {
		opts.Timeout = DefaultTimeout
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	return &Conn{
		r:       r,
		w:       w,
		writing: make(chan struct{}, 1),
		opts:    opts,
		pending: map[int64]chan *message{},
		done:    make(chan struct{}),
	}
}

// message is a request, a notification or a response.
type message struct {
	JSONRPC string         `json:"jsonrpc"`
	ID      jsontext.Value `json:"id,omitzero"`
	Method  string         `json:"method,omitzero"`
	Params  jsontext.Value `json:"params,omitzero"`
	Result  jsontext.Value `json:"result,omitzero"`
	Error   *Error         `json:"error,omitzero"`
}

func (m *message) isResponse() bool { return m.Method == "" }

// Serve reads and handles messages until the reader ends, ctx is done, or
// the other end sends something the connection cannot recover from. It
// returns nil when the reader ends cleanly. Calls still waiting fail with
// ErrClosed. Once ctx is done, what is not written within a short time is cut
// off, so that another end that does not read cannot hold Serve up; that
// needs a Closer.
func (c *Conn) Serve(ctx context.Context) error {
	closeOnce := sync.OnceValue(func() error {
		if c.opts.Closer == nil {
			return nil
		}
		return c.opts.Closer.Close()
	})
	served := make(chan struct{})
	defer close(served)
	stop := context.AfterFunc(ctx, func() {
		select {
		case <-served:
		case <-time.After(closeGrace):
			_ = closeOnce()
		}
	})
	defer stop()
	ctx, cancel := context.WithCancel(ctx)
	var handlers sync.WaitGroup
	err := c.read(ctx, &handlers)
	c.shutdown(err)
	cancel()
	handlers.Wait()
	if cerr := closeOnce(); cerr != nil && err == nil {
		err = fmt.Errorf("close connection: %w", cerr)
	}
	return err
}

func (c *Conn) read(ctx context.Context, handlers *sync.WaitGroup) error {
	lines := make(chan []byte)
	scanErr := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(c.r)
		sc.Buffer(make([]byte, 64<<10), MaxMessageSize+1)
		for sc.Scan() {
			select {
			case lines <- bytes.Clone(sc.Bytes()):
			case <-ctx.Done():
				return
			}
		}
		scanErr <- sc.Err()
	}()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-scanErr:
			if errors.Is(err, bufio.ErrTooLong) {
				c.reply(ctx, nil, "", nil, NewError(CodeParseError, "MessageTooLarge",
					"message is larger than "+strconv.Itoa(MaxMessageSize)+" bytes"))
				return ErrMessageTooLarge
			}
			if ctx.Err() != nil {
				// The end of the context closed what is read.
				return ctx.Err()
			}
			if err != nil {
				return fmt.Errorf("read message: %w", err)
			}
			return nil
		case line := <-lines:
			c.dispatch(ctx, line, handlers)
		}
	}
}

// dispatch handles one line read from the connection.
func (c *Conn) dispatch(ctx context.Context, line []byte, handlers *sync.WaitGroup) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return
	}
	if line[0] == '[' {
		c.reply(ctx, nil, "", nil, NewError(CodeInvalidRequest, "", "batches are not supported"))
		return
	}
	var m message
	if err := value.Unmarshal(line, &m); err != nil {
		if _, perr := value.Decode(line); perr != nil {
			c.reply(ctx, nil, "", nil, NewError(CodeParseError, "", perr.Error()))
		} else {
			c.reply(ctx, nil, "", nil, NewError(CodeInvalidRequest, "", err.Error()))
		}
		return
	}
	if m.JSONRPC != "2.0" {
		c.reply(ctx, m.ID, m.Method, nil, NewError(CodeInvalidRequest, "", `jsonrpc must be "2.0"`))
		return
	}
	if m.isResponse() {
		c.deliver(&m)
		return
	}
	params, hctx, err := takeMeta(ctx, m.Params)
	if err != nil {
		if len(m.ID) > 0 {
			c.reply(ctx, m.ID, m.Method, nil, NewError(CodeInvalidParams, "", err.Error()))
		}
		return
	}
	if c.opts.KeepMeta {
		params = m.Params
	}
	if len(m.ID) == 0 {
		if _, err := c.handle(hctx, m.Method, params); err != nil {
			c.opts.Logger.DebugContext(ctx, "notification failed", "method", m.Method, "error", err)
		}
		return
	}
	if _, err := encode(m.ID); err != nil {
		// No answer could carry the id, so nothing is done.
		c.reply(ctx, nil, m.Method, nil, NewError(CodeInvalidRequest, "", "the id cannot be sent back: "+err.Error()))
		return
	}
	handlers.Go(func() {
		result, err := c.handle(hctx, m.Method, params)
		c.reply(ctx, m.ID, m.Method, result, err)
	})
}

func (c *Conn) handle(ctx context.Context, method string, params jsontext.Value) (any, error) {
	if c.opts.Handler == nil {
		return nil, NewError(CodeMethodNotFound, "", "method not found: "+method)
	}
	return c.opts.Handler.Handle(ctx, method, params)
}

// deliver hands a response to the call waiting for it.
func (c *Conn) deliver(m *message) {
	id, err := strconv.ParseInt(string(m.ID), 10, 64)
	c.mu.Lock()
	ch, ok := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if err != nil || !ok {
		c.opts.Logger.Debug("response to no call", "id", string(m.ID))
		return
	}
	ch <- m
}

// reply sends the response to the request with the given id, for method; a nil
// id is sent as null. A response that is too large or cannot be encoded is
// replaced by an error, so that the other end does not wait for one that never
// comes.
func (c *Conn) reply(ctx context.Context, id jsontext.Value, method string, result any, err error) {
	if id == nil {
		id = jsontext.Value("null")
	}
	m := message{JSONRPC: "2.0", ID: id}
	var werr error
	if err == nil {
		m.Result, werr = encode(result)
	} else {
		e, ok := errors.AsType[*Error](err)
		if !ok {
			e = NewError(CodeInternalError, "", "internal error")
		}
		sent := *e
		// The text may quote what a program wrote.
		sent.Message = strings.ToValidUTF8(e.Message, "\uFFFD")
		m.Error = &sent
	}
	var out any = &m
	if m.Error != nil && m.Error.Raw != nil {
		out = map[string]any{"jsonrpc": m.JSONRPC, "id": m.ID, "error": map[string]any{
			"code": m.Error.Code, "message": m.Error.Message, "data": m.Error.Raw,
		}}
	}
	ctx = context.WithoutCancel(ctx)
	if werr == nil {
		werr = <-c.send(ctx, out)
	}
	var instead *Error
	switch {
	case errors.Is(werr, ErrMessageTooLarge):
		c.opts.Logger.ErrorContext(ctx, "response is too large", "method", method)
		instead = NewError(CodeInternalError, "MessageTooLarge",
			"the response is larger than "+strconv.Itoa(MaxMessageSize)+" bytes, so it was not sent; the call may have taken effect")
	case errors.Is(werr, errEncode):
		c.opts.Logger.ErrorContext(ctx, "response has no JSON form", "method", method, "error", werr)
		instead = NewError(CodeInternalError, "InvalidMessage",
			"the response cannot be written as JSON, so it was not sent; the call may have taken effect")
	}
	if instead != nil {
		werr = <-c.send(ctx, &message{JSONRPC: "2.0", ID: id, Error: instead})
	}
	if werr != nil {
		c.opts.Logger.DebugContext(ctx, "write response", "error", werr)
	}
}

// errEncode is wrapped by the error of a message that has no JSON form.
var errEncode = errors.New("encode message")

// encode returns the canonical form of m.
func encode(m any) ([]byte, error) {
	b, err := jcs.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errEncode, err)
	}
	return b, nil
}

// send writes m after the messages before it, in a goroutine of its own, and
// gives how that went. A caller that looks at ctx as well is so not held up by an
// other end that does not read. Once ctx ends, m is not written any more, and
// nothing is given. A message whose writing has begun goes on until the other end
// reads it or the connection is closed, as half of one would break the rest.
func (c *Conn) send(ctx context.Context, m any) <-chan error {
	sent := make(chan error, 1)
	b, err := encode(m)
	if err == nil && len(b) > MaxMessageSize {
		err = fmt.Errorf("encode message: %w", ErrMessageTooLarge)
	}
	if err != nil {
		sent <- err
		return sent
	}
	go func() {
		select {
		case c.writing <- struct{}{}:
		case <-ctx.Done():
			return
		}
		defer func() { <-c.writing }()
		if ctx.Err() != nil {
			return
		}
		if _, err := c.w.Write(append(b, '\n')); err != nil {
			sent <- fmt.Errorf("write message: %w: %w", ErrClosed, err)
			return
		}
		sent <- nil
	}()
	return sent
}

// Call sends a request and waits for its response, which it decodes into
// result unless result is nil. A context without a deadline gets the
// connection's timeout. When the deadline passes first, also as the other end
// does not read, Call returns an *Error with CodeTimeout and a late response is
// dropped.
func (c *Conn) Call(ctx context.Context, method string, params, result any) error {
	// However Call returns, a message that still waits to be written is not sent.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if _, ok := ctx.Deadline(); !ok {
		ctx, cancel = context.WithTimeout(ctx, c.opts.Timeout)
		defer cancel()
	}
	p, err := encodeParams(ctx, params)
	if err != nil {
		return err
	}
	ch := make(chan *message, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrClosed
	}
	c.nextID++
	id := c.nextID
	c.pending[id] = ch
	c.mu.Unlock()
	forget := func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}
	received := func(resp *message) error {
		if resp.Error != nil {
			return resp.Error
		}
		if result == nil {
			return nil
		}
		if err := value.Unmarshal(resp.Result, result); err != nil {
			return fmt.Errorf("%s result: %w", method, err)
		}
		return nil
	}
	sent := c.send(ctx, &message{JSONRPC: "2.0", ID: jsontext.Value(strconv.FormatInt(id, 10)), Method: method, Params: p})
	for {
		select {
		case err := <-sent:
			if err != nil {
				forget()
				return err
			}
			sent = nil
		case resp := <-ch:
			return received(resp)
		case <-c.done:
			// The other end may close right after it answered, as a kernel that
			// is asked to stop does.
			select {
			case resp := <-ch:
				return received(resp)
			default:
			}
			forget()
			return ErrClosed
		case <-ctx.Done():
			forget()
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return NewError(CodeTimeout, "Timeout", method+" timed out")
			}
			return ctx.Err()
		}
	}
}

// Notify sends a notification, unless ctx ends before the other end reads.
func (c *Conn) Notify(ctx context.Context, method string, params any) error {
	p, err := encodeParams(ctx, params)
	if err != nil {
		return err
	}
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return ErrClosed
	}
	select {
	case err := <-c.send(ctx, &message{JSONRPC: "2.0", Method: method, Params: p}):
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Done is closed once the connection has stopped serving.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Err returns why the connection stopped serving: nil while it serves or
// after the reader ended cleanly.
func (c *Conn) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *Conn) shutdown(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.closed = true
	c.err = err
	clear(c.pending)
	close(c.done)
}
