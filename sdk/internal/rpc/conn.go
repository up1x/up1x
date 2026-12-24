// Package rpc is the JSON-RPC 2.0 connection of the SDK: one JSON message
// per line, at most MaxMessageSize bytes, with requests in both directions.
package rpc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"
)

// MaxMessageSize is the largest message, in bytes without the line end.
const MaxMessageSize = 16 << 20

// DefaultTimeout bounds a call whose context has no deadline.
const DefaultTimeout = 30 * time.Second

// ErrClosed is returned by calls on a connection that has stopped serving.
var ErrClosed = errors.New("connection closed")

var errTooLarge = fmt.Errorf("larger than %d bytes", MaxMessageSize)

// Standard JSON-RPC error codes.
const (
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603
	CodeTimeout        = -32017
)

// Error is a JSON-RPC error object.
type Error struct {
	Code    int        `json:"code"`
	Message string     `json:"message"`
	Data    *ErrorData `json:"data,omitzero"`
}

// ErrorData is the data member of an up1x error.
type ErrorData struct {
	Reason    string `json:"reason"`
	Retryable bool   `json:"retryable"`
	Details   any    `json:"details,omitzero"`
}

func (e *Error) Error() string {
	if e.Data != nil && e.Data.Reason != "" {
		return fmt.Sprintf("%s (%d %s)", e.Message, e.Code, e.Data.Reason)
	}
	return fmt.Sprintf("%s (%d)", e.Message, e.Code)
}

// Handler answers a request or a notification. Requests are handled
// concurrently; notifications in order, on the reading goroutine.
type Handler func(ctx context.Context, method string, params jsontext.Value) (any, error)

// Options decode every value of type any with json.Number for numbers, so
// no number loses digits, and reject members a struct does not declare.
var Options = jsonv2.JoinOptions(
	jsonv2.WithUnmarshalers(jsonv2.UnmarshalFromFunc(func(dec *jsontext.Decoder, v *any) error {
		x, err := readValue(dec)
		if err != nil {
			return err
		}
		*v = x
		return nil
	})),
	jsonv2.RejectUnknownMembers(true),
)

// readValue reads one JSON value: objects as map[string]any, arrays as
// []any, and numbers as json.Number.
func readValue(dec *jsontext.Decoder) (any, error) {
	tok, err := dec.ReadToken()
	if err != nil {
		return nil, err
	}
	switch tok.Kind() {
	case 'n':
		return nil, nil
	case 't', 'f':
		return tok.Bool(), nil
	case '"':
		return tok.String(), nil
	case '0':
		return json.Number(tok.String()), nil
	case '[':
		a := []any{}
		for dec.PeekKind() != ']' {
			x, err := readValue(dec)
			if err != nil {
				return nil, err
			}
			a = append(a, x)
		}
		_, err := dec.ReadToken()
		return a, err
	default: // '{'
		m := map[string]any{}
		for dec.PeekKind() != '}' {
			name, err := dec.ReadToken()
			if err != nil {
				return nil, err
			}
			key := name.String()
			x, err := readValue(dec)
			if err != nil {
				return nil, err
			}
			m[key] = x
		}
		_, err := dec.ReadToken()
		return m, err
	}
}

// Unmarshal decodes data into v with Options.
func Unmarshal(data []byte, v any) error { return jsonv2.Unmarshal(data, v, Options) }

// Last wraps the result of the last request a Conn answers: once it is
// sent, the Conn stops serving.
type Last struct{ Result any }

// Conn is a JSON-RPC connection over a reader and a writer.
type Conn struct {
	r       io.Reader
	handler Handler

	writeMu sync.Mutex
	w       io.Writer

	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan *message
	closed  bool
	done    chan struct{}
	stop    context.CancelFunc
}

// New returns a connection; nothing is read until Serve is called.
func New(r io.Reader, w io.Writer, h Handler) *Conn {
	return &Conn{r: r, w: w, handler: h, pending: map[int64]chan *message{}, done: make(chan struct{})}
}

type message struct {
	JSONRPC string         `json:"jsonrpc"`
	ID      jsontext.Value `json:"id,omitzero"`
	Method  string         `json:"method,omitzero"`
	Params  jsontext.Value `json:"params,omitzero"`
	Result  jsontext.Value `json:"result,omitzero"`
	Error   *Error         `json:"error,omitzero"`
}

// Serve reads and handles messages until the reader ends or ctx is done.
// Handlers still running get a cancelled context and are waited for.
func (c *Conn) Serve(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	c.mu.Lock()
	c.stop = cancel
	c.mu.Unlock()
	var handlers sync.WaitGroup
	err := c.read(ctx, &handlers)
	c.mu.Lock()
	c.closed = true
	for id, ch := range c.pending {
		close(ch)
		delete(c.pending, id)
	}
	c.mu.Unlock()
	close(c.done)
	cancel()
	handlers.Wait()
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
			return nil
		case err := <-scanErr:
			if err != nil {
				return fmt.Errorf("read message: %w", err)
			}
			return nil
		case line := <-lines:
			c.dispatch(ctx, line, handlers)
		}
	}
}

// traceparentKey is the context key of the W3C traceparent of a request.
type traceparentKey struct{}

// Traceparent returns the W3C traceparent of the request whose handler got
// ctx, or "" when it carried none.
func Traceparent(ctx context.Context) string {
	tp, _ := ctx.Value(traceparentKey{}).(string)
	return tp
}

// takeMeta removes _meta from params, whose traceparent then travels in
// the returned context, so handlers that refuse unknown members never see
// it.
func takeMeta(ctx context.Context, params jsontext.Value) (jsontext.Value, context.Context, error) {
	if len(params) == 0 || params.Kind() != '{' {
		return params, ctx, nil
	}
	var m map[string]jsontext.Value
	if err := jsonv2.Unmarshal(params, &m); err != nil {
		return nil, ctx, err
	}
	meta, ok := m["_meta"]
	if !ok {
		return params, ctx, nil
	}
	delete(m, "_meta")
	var mm struct {
		Traceparent string `json:"traceparent"`
	}
	if err := jsonv2.Unmarshal(meta, &mm); err == nil && mm.Traceparent != "" {
		ctx = context.WithValue(ctx, traceparentKey{}, mm.Traceparent)
	}
	b, err := jsonv2.Marshal(m, jsonv2.Deterministic(true))
	if err != nil {
		return nil, ctx, err
	}
	return b, ctx, nil
}

func (c *Conn) dispatch(ctx context.Context, line []byte, handlers *sync.WaitGroup) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return
	}
	var m message
	if err := Unmarshal(line, &m); err != nil || m.JSONRPC != "2.0" {
		c.reply(nil, nil, &Error{Code: CodeInvalidRequest, Message: "invalid message"})
		return
	}
	if m.Method == "" {
		c.deliver(&m)
		return
	}
	params, ctx, err := takeMeta(ctx, m.Params)
	if err != nil {
		if len(m.ID) > 0 {
			c.reply(m.ID, nil, &Error{Code: CodeInvalidParams, Message: err.Error()})
		}
		return
	}
	if len(m.ID) == 0 {
		_, _ = c.handler(ctx, m.Method, params)
		return
	}
	handlers.Go(func() {
		result, err := c.handler(ctx, m.Method, params)
		last, isLast := result.(Last)
		if isLast {
			result = last.Result
		}
		c.reply(m.ID, result, err)
		if isLast {
			c.mu.Lock()
			c.stop()
			c.mu.Unlock()
		}
	})
}

func (c *Conn) deliver(m *message) {
	id, err := strconv.ParseInt(string(m.ID), 10, 64)
	c.mu.Lock()
	ch, ok := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if err == nil && ok {
		ch <- m
	}
}

// reply sends the response to the request with the given id. One that is too
// large or cannot be encoded is replaced by an error: without an answer the
// other end would wait until its call times out.
func (c *Conn) reply(id jsontext.Value, result any, err error) {
	if id == nil {
		id = jsontext.Value("null")
	}
	m := message{JSONRPC: "2.0", ID: id}
	var werr error
	if err == nil {
		if result == nil {
			result = struct{}{}
		}
		m.Result, werr = encode(result)
	} else {
		e, ok := errors.AsType[*Error](err)
		if !ok {
			e = &Error{
				Code: CodeInternalError, Message: err.Error(),
				Data: &ErrorData{Reason: "InternalError"},
			}
		}
		sent := *e
		// The text may quote what a program wrote.
		sent.Message = strings.ToValidUTF8(e.Message, "\uFFFD")
		m.Error = &sent
	}
	if werr == nil {
		werr = c.write(&m)
	}
	switch {
	case errors.Is(werr, errTooLarge):
		_ = c.write(&message{JSONRPC: "2.0", ID: id, Error: &Error{
			Code: CodeInternalError, Data: &ErrorData{Reason: "MessageTooLarge"},
			Message: fmt.Sprintf("the response is larger than %d bytes, so it was not sent; the call may have taken effect", MaxMessageSize),
		}})
	case errors.Is(werr, errEncode):
		_ = c.write(&message{JSONRPC: "2.0", ID: id, Error: &Error{
			Code: CodeInternalError, Data: &ErrorData{Reason: "InvalidMessage"},
			Message: strings.ToValidUTF8("the response was not sent, though the call may have taken effect: "+werr.Error(), "\uFFFD"),
		}})
	}
}

// errEncode is wrapped by the error of a message that has no JSON form.
var errEncode = errors.New("encode message")

// encode returns the JSON of m.
func encode(m any) ([]byte, error) {
	b, err := jsonv2.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errEncode, err)
	}
	return b, nil
}

func (c *Conn) write(m *message) error {
	b, err := encode(m)
	if err != nil {
		return err
	}
	if len(b) > MaxMessageSize {
		return fmt.Errorf("encode message: %w", errTooLarge)
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if _, err := c.w.Write(append(b, '\n')); err != nil {
		return fmt.Errorf("write message: %w", err)
	}
	return nil
}

func encodeParams(params any) (jsontext.Value, error) {
	if params == nil {
		return nil, nil
	}
	b, err := jsonv2.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("encode params: %w", err)
	}
	return b, nil
}

// Call sends a request and waits for its response, decoded into result
// unless result is nil.
func (c *Conn) Call(ctx context.Context, method string, params, result any) error {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultTimeout)
		defer cancel()
	}
	p, err := encodeParams(params)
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
	if err := c.write(&message{JSONRPC: "2.0", ID: jsontext.Value(strconv.FormatInt(id, 10)), Method: method, Params: p}); err != nil {
		forget()
		return err
	}
	select {
	case resp, ok := <-ch:
		if !ok {
			return ErrClosed
		}
		if resp.Error != nil {
			return resp.Error
		}
		if result == nil {
			return nil
		}
		if err := Unmarshal(resp.Result, result); err != nil {
			return fmt.Errorf("%s result: %w", method, err)
		}
		return nil
	case <-ctx.Done():
		forget()
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return &Error{Code: CodeTimeout, Message: method + " timed out", Data: &ErrorData{Reason: "Timeout", Retryable: true}}
		}
		return ctx.Err()
	}
}

// Notify sends a notification.
func (c *Conn) Notify(method string, params any) error {
	p, err := encodeParams(params)
	if err != nil {
		return err
	}
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return ErrClosed
	}
	return c.write(&message{JSONRPC: "2.0", Method: method, Params: p})
}

// Done is closed once the connection has stopped serving.
func (c *Conn) Done() <-chan struct{} { return c.done }
