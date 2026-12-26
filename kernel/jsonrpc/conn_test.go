package jsonrpc_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/value"
)

// pair returns two connected Conns, both serving until the test ends.
func pair(t *testing.T, a, b jsonrpc.Options) (left, right *jsonrpc.Conn) {
	t.Helper()
	l, r := net.Pipe()
	a.Closer, b.Closer = l, r
	left = jsonrpc.New(l, l, a)
	right = jsonrpc.New(r, r, b)
	serve(t, left)
	serve(t, right)
	return left, right
}

func serve(t *testing.T, c *jsonrpc.Conn) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = c.Serve(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

// raw is the other end of a Conn, driven line by line by the test.
type raw struct {
	conn net.Conn
	r    *bufio.Reader
}

func rawPair(t *testing.T, opts jsonrpc.Options) (*jsonrpc.Conn, *raw, chan error) {
	t.Helper()
	l, r := net.Pipe()
	opts.Closer = l
	c := jsonrpc.New(l, l, opts)
	errs := make(chan error, 1)
	go func() { errs <- c.Serve(context.Background()) }()
	t.Cleanup(func() { _ = r.Close() })
	return c, &raw{conn: r, r: bufio.NewReaderSize(r, 1<<20)}, errs
}

func (p *raw) send(t *testing.T, line string) {
	t.Helper()
	if _, err := io.WriteString(p.conn, line+"\n"); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func (p *raw) recv(t *testing.T) map[string]any {
	t.Helper()
	// The largest message takes seconds on a busy machine.
	_ = p.conn.SetReadDeadline(time.Now().Add(time.Minute))
	line, err := p.r.ReadString('\n')
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	v, err := value.Decode([]byte(line))
	if err != nil {
		t.Fatalf("decode %q: %v", line, err)
	}
	return v.(map[string]any)
}

func errorCode(t *testing.T, m map[string]any) string {
	t.Helper()
	e, ok := m["error"].(map[string]any)
	if !ok {
		t.Fatalf("no error in %v", m)
	}
	return string(e["code"].(json.Number))
}

func echo(_ context.Context, method string, params jsontext.Value) (any, error) {
	if method == "fail" {
		return nil, jsonrpc.NewError(jsonrpc.CodeDenied, "NotAllowed", "no")
	}
	return map[string]any{"method": method, "params": params}, nil
}

func TestMessageOverTheSizeLimitClosesTheConnection(t *testing.T) {
	_, p, errs := rawPair(t, jsonrpc.Options{})
	big := `{"jsonrpc":"2.0","method":"x","params":{"s":"` +
		strings.Repeat("a", jsonrpc.MaxMessageSize) + `"}}`
	go func() { _, _ = io.WriteString(p.conn, big+"\n") }()
	resp := p.recv(t)
	if got := errorCode(t, resp); got != "-32700" {
		t.Errorf("code = %s, want -32700", got)
	}
	select {
	case err := <-errs:
		if !errors.Is(err, jsonrpc.ErrMessageTooLarge) {
			t.Errorf("Serve = %v, want ErrMessageTooLarge", err)
		}
	case <-time.After(time.Minute):
		t.Fatal("connection stayed open")
	}
}

// tooLarge checks that err is what the caller gets when the other end could not
// send its answer.
func tooLarge(t *testing.T, err error) {
	t.Helper()
	e, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || e.Code != jsonrpc.CodeInternalError || e.Reason() != "MessageTooLarge" || e.Data.Retryable || !strings.Contains(e.Message, "16777216") {
		t.Errorf("error = %.200v, want MessageTooLarge with the limit", err)
	}
}

func TestAResponseOverTheSizeLimitIsAnsweredWithAnError(t *testing.T) {
	big := strings.Repeat("a", jsonrpc.MaxMessageSize)
	var log bytes.Buffer
	left, _ := pair(t, jsonrpc.Options{}, jsonrpc.Options{
		Logger: slog.New(slog.NewTextHandler(&log, nil)),
		Handler: jsonrpc.HandlerFunc(func(ctx context.Context, method string, params jsontext.Value) (any, error) {
			switch method {
			case "result":
				return big, nil
			case "error":
				return nil, jsonrpc.NewError(jsonrpc.CodeDenied, "NotAllowed", big)
			case "raw":
				return nil, &jsonrpc.Error{Code: jsonrpc.CodeDenied, Message: "no", Raw: big}
			}
			return echo(ctx, method, params)
		}),
	})
	for _, method := range []string{"result", "error", "raw"} {
		tooLarge(t, left.Call(t.Context(), method, nil, nil))
		if want := "level=ERROR msg=\"response is too large\" method=" + method; !strings.Contains(log.String(), want) {
			t.Errorf("log = %q, want %q", log.String(), want)
		}
	}
	// The connection goes on.
	var got struct {
		Method string         `json:"method"`
		Params jsontext.Value `json:"params"`
	}
	if err := left.Call(t.Context(), "next", nil, &got); err != nil || got.Method != "next" {
		t.Errorf("the next call = %+v, %v, want its answer", got, err)
	}
}

func TestAResponseThatCannotBeEncodedIsAnsweredWithAnError(t *testing.T) {
	var log bytes.Buffer
	left, _ := pair(t, jsonrpc.Options{}, jsonrpc.Options{
		Logger: slog.New(slog.NewTextHandler(&log, nil)),
		Handler: jsonrpc.HandlerFunc(func(ctx context.Context, method string, params jsontext.Value) (any, error) {
			switch method {
			case "message":
				return nil, jsonrpc.NewError(jsonrpc.CodeDenied, "NotAllowed", "bad \xff\xfe output")
			case "details":
				return nil, &jsonrpc.Error{Code: jsonrpc.CodeDenied, Message: "no", Data: &jsonrpc.ErrorData{Reason: "NotAllowed", Details: "\xff"}}
			case "raw":
				return nil, &jsonrpc.Error{Code: jsonrpc.CodeDenied, Message: "no", Raw: "\xff"}
			case "result":
				return "\xff", nil
			}
			return echo(ctx, method, params)
		}),
	})
	for _, tc := range []struct {
		method       string
		code         jsonrpc.Code
		reason, text string
	}{
		{"message", jsonrpc.CodeDenied, "NotAllowed", "bad \uFFFD output"},
		{"details", jsonrpc.CodeInternalError, "InvalidMessage", "may have taken effect"},
		{"raw", jsonrpc.CodeInternalError, "InvalidMessage", "may have taken effect"},
		{"result", jsonrpc.CodeInternalError, "InvalidMessage", "may have taken effect"},
	} {
		err := left.Call(t.Context(), tc.method, nil, nil)
		e, ok := errors.AsType[*jsonrpc.Error](err)
		if !ok || e.Code != tc.code || e.Reason() != tc.reason || e.Data.Retryable || !strings.Contains(e.Message, tc.text) {
			t.Errorf("%s = %v, want %d %s with %q, not retryable", tc.method, err, tc.code, tc.reason, tc.text)
		}
		if logged := strings.Contains(log.String(), "level=ERROR msg=\"response has no JSON form\" method="+tc.method); logged != (tc.reason == "InvalidMessage") {
			t.Errorf("%s: log = %q", tc.method, log.String())
		}
		// The connection goes on.
		if err := left.Call(t.Context(), "next", nil, nil); err != nil {
			t.Errorf("the call after %s = %v, want its answer", tc.method, err)
		}
	}
}

func TestARequestWhoseIDCannotBeSentBackIsRefused(t *testing.T) {
	handled := false
	_, p, _ := rawPair(t, jsonrpc.Options{Handler: jsonrpc.HandlerFunc(
		func(context.Context, string, jsontext.Value) (any, error) { handled = true; return true, nil })})
	go func() { _, _ = io.WriteString(p.conn, `{"jsonrpc":"2.0","id":12345678901234567890,"method":"x"}`+"\n") }()
	if resp := p.recv(t); errorCode(t, resp) != "-32600" || resp["id"] != nil || handled {
		t.Errorf("response = %v, handled %v; want -32600 without a call", resp, handled)
	}
}

func TestMessageAtTheSizeLimitIsRead(t *testing.T) {
	_, p, _ := rawPair(t, jsonrpc.Options{Handler: jsonrpc.HandlerFunc(
		func(context.Context, string, jsontext.Value) (any, error) { return true, nil })})
	head := `{"jsonrpc":"2.0","id":1,"method":"x","params":{"s":"`
	tail := `"}}`
	line := head + strings.Repeat("a", jsonrpc.MaxMessageSize-len(head)-len(tail)) + tail
	go func() { _, _ = io.WriteString(p.conn, line+"\n") }()
	if resp := p.recv(t); resp["result"] != true {
		t.Errorf("response = %v", resp)
	}
}

func TestInvalidTextIsAParseError(t *testing.T) {
	_, p, _ := rawPair(t, jsonrpc.Options{Handler: jsonrpc.HandlerFunc(echo)})
	for name, line := range map[string]string{
		"duplicate name":     `{"jsonrpc":"2.0","id":1,"method":"x","method":"y"}`,
		"invalid utf-8":      "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"\xff\"}",
		"unpaired surrogate": `{"jsonrpc":"2.0","id":1,"method":"\ud800"}`,
		"not json":           `{"jsonrpc":`,
	} {
		t.Run(name, func(t *testing.T) {
			p.send(t, line)
			resp := p.recv(t)
			if got := errorCode(t, resp); got != "-32700" {
				t.Errorf("code = %s, want -32700", got)
			}
			if resp["id"] != nil {
				t.Errorf("id = %v, want null", resp["id"])
			}
		})
	}
}

func TestBatchesAndMalformedRequestsAreInvalid(t *testing.T) {
	_, p, _ := rawPair(t, jsonrpc.Options{Handler: jsonrpc.HandlerFunc(echo)})
	for name, line := range map[string]string{
		"batch":          `[{"jsonrpc":"2.0","id":1,"method":"x"}]`,
		"wrong version":  `{"jsonrpc":"1.0","id":1,"method":"x"}`,
		"unknown member": `{"jsonrpc":"2.0","id":1,"method":"x","extra":1}`,
	} {
		t.Run(name, func(t *testing.T) {
			p.send(t, line)
			if got := errorCode(t, p.recv(t)); got != "-32600" {
				t.Errorf("code = %s, want -32600", got)
			}
		})
	}
}

func TestConcurrentCallsInBothDirectionsReachTheirCallers(t *testing.T) {
	slowEcho := func(_ context.Context, method string, params jsontext.Value) (any, error) {
		var p struct {
			N int `json:"n"`
		}
		if err := value.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		// Answer out of order so that responses cross requests.
		time.Sleep(time.Duration(10-p.N%10) * time.Millisecond)
		return map[string]any{"n": p.N, "side": method}, nil
	}
	left, right := pair(t,
		jsonrpc.Options{Handler: jsonrpc.HandlerFunc(slowEcho)},
		jsonrpc.Options{Handler: jsonrpc.HandlerFunc(slowEcho)})
	var wg sync.WaitGroup
	for i := range 40 {
		for _, c := range []*jsonrpc.Conn{left, right} {
			wg.Go(func() {
				var got struct {
					N    int    `json:"n"`
					Side string `json:"side"`
				}
				if err := c.Call(t.Context(), "echo", map[string]any{"n": i}, &got); err != nil {
					t.Errorf("call %d: %v", i, err)
					return
				}
				if got.N != i || got.Side != "echo" {
					t.Errorf("call %d got %+v", i, got)
				}
			})
		}
	}
	wg.Wait()
}

func TestNumbersAreSentInCanonicalForm(t *testing.T) {
	c, p, _ := rawPair(t, jsonrpc.Options{})
	go func() {
		_ = c.Notify(t.Context(), "n", map[string]any{
			"max": json.Number("9007199254740991"), "tenth": json.Number("0.10"),
		})
	}()
	_ = p.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := p.r.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	want := `{"jsonrpc":"2.0","method":"n","params":{"max":9007199254740991,"tenth":0.1}}` + "\n"
	if line != want {
		t.Errorf("line = %s, want %s", line, want)
	}
}

func TestNumbersWithoutCanonicalFormAreNotSent(t *testing.T) {
	c, _, _ := rawPair(t, jsonrpc.Options{})
	err := c.Notify(t.Context(), "n", map[string]any{"n": json.Number("9007199254740993")})
	if err == nil {
		t.Fatal("unsafe integer was sent")
	}
}

func TestCallTimesOutWithoutWaitingForTheResponse(t *testing.T) {
	c, p, _ := rawPair(t, jsonrpc.Options{Timeout: 50 * time.Millisecond})
	go func() { _, _ = p.r.ReadString('\n') }() // read the request, never answer
	start := time.Now()
	err := c.Call(t.Context(), "slow", nil, nil)
	if jsonrpc.CodeOf(err) != jsonrpc.CodeTimeout {
		t.Fatalf("err = %v, want Timeout", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %v", d)
	}
}

func TestAnEndThatDoesNotReadHoldsUpNoCallPastItsDeadline(t *testing.T) {
	t.Parallel()
	c, p, _ := rawPair(t, jsonrpc.Options{})
	// call gives up on method after limit, as a call that nobody answers does.
	call := func(method string, limit time.Duration) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), limit)
		defer cancel()
		got := make(chan error, 1)
		go func() { got <- c.Call(ctx, method, map[string]any{"text": "all of it"}, nil) }()
		select {
		case err := <-got:
			if jsonrpc.CodeOf(err) != jsonrpc.CodeTimeout {
				t.Errorf("%s = %v, want Timeout", method, err)
			}
		case <-time.After(time.Minute):
			t.Fatalf("%s has not returned a minute after its deadline", method)
		}
	}
	call("first", 50*time.Millisecond)
	call("second", 50*time.Millisecond)
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(50*time.Millisecond, cancel)
	if err := c.Notify(ctx, "third", nil); !errors.Is(err, context.Canceled) {
		t.Errorf("Notify = %v, want the end of its context", err)
	}
	// Once the other end reads again it gets the message that was begun, whole,
	// and none of those that were given up before.
	go func() { _ = c.Call(t.Context(), "fourth", nil, nil) }()
	for _, want := range []string{"first", "fourth"} {
		m := p.recv(t)
		if m["method"] != want {
			t.Errorf("the other end gets %v, want %s", m, want)
		}
		if params, _ := m["params"].(map[string]any); want == "first" && params["text"] != "all of it" {
			t.Errorf("the message that was begun is %v, want all of it", m)
		}
	}
}

func TestACallThatTheEndOfTheConnectionEndedIsNotSentLater(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in, end := io.Pipe()
		out, w := io.Pipe()
		c := jsonrpc.New(in, w, jsonrpc.Options{})
		served := make(chan error, 1)
		go func() { served <- c.Serve(t.Context()) }()
		ended := make(chan error, 2)
		// Nobody reads all of the first, so the second waits behind it.
		go func() { ended <- c.Call(t.Context(), "first", nil, nil) }()
		if _, err := out.Read(make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		go func() { ended <- c.Call(ctx, "second", nil, nil) }()
		synctest.Wait()
		_ = end.Close()
		for range 2 {
			if err := <-ended; !errors.Is(err, jsonrpc.ErrClosed) {
				t.Errorf("Call = %v, want ErrClosed", err)
			}
		}
		if err := <-served; err != nil {
			t.Error(err)
		}
		// What had begun is still written whole. Nothing comes after it.
		got := make(chan string, 2)
		go func() {
			for r := bufio.NewReader(out); ; {
				line, err := r.ReadString('\n')
				if err != nil {
					close(got)
					return
				}
				got <- line
			}
		}()
		synctest.Wait()
		_ = w.Close()
		var lines []string
		for line := range got {
			lines = append(lines, line)
		}
		if len(lines) != 1 || !strings.Contains(lines[0], `"first"`) {
			t.Errorf("the other end gets %q, want the first call alone", lines)
		}
	})
}

func TestErrorsReachTheCaller(t *testing.T) {
	left, _ := pair(t, jsonrpc.Options{}, jsonrpc.Options{Handler: jsonrpc.HandlerFunc(echo)})
	err := left.Call(t.Context(), "fail", nil, nil)
	e, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || e.Code != jsonrpc.CodeDenied || e.Reason() != "NotAllowed" {
		t.Fatalf("err = %v", err)
	}
	if err := left.Call(t.Context(), "x", nil, nil); err != nil {
		t.Fatal(err)
	}
}

func TestHandlerErrorsDoNotLeakTheirText(t *testing.T) {
	left, _ := pair(t, jsonrpc.Options{}, jsonrpc.Options{Handler: jsonrpc.HandlerFunc(
		func(context.Context, string, jsontext.Value) (any, error) {
			return nil, errors.New("open /secret/path: denied")
		})})
	err := left.Call(t.Context(), "x", nil, nil)
	e, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || e.Code != jsonrpc.CodeInternalError || strings.Contains(e.Message, "secret") {
		t.Fatalf("err = %v", err)
	}
}

func TestUnknownMethodsAreNotFound(t *testing.T) {
	left, _ := pair(t, jsonrpc.Options{}, jsonrpc.Options{})
	if code := jsonrpc.CodeOf(left.Call(t.Context(), "nope", nil, nil)); code != jsonrpc.CodeMethodNotFound {
		t.Errorf("code = %v", code)
	}
}

func TestTraceparentTravelsInMetaAndLeavesTheParams(t *testing.T) {
	type seen struct {
		tp     string
		params string
	}
	got := make(chan seen, 1)
	left, _ := pair(t, jsonrpc.Options{}, jsonrpc.Options{Handler: jsonrpc.HandlerFunc(
		func(ctx context.Context, _ string, params jsontext.Value) (any, error) {
			got <- seen{jsonrpc.Traceparent(ctx), string(params)}
			return nil, nil
		})})
	const tp = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	ctx := jsonrpc.WithTraceparent(t.Context(), tp)
	if err := left.Call(ctx, "x", map[string]any{"a": 1}, nil); err != nil {
		t.Fatal(err)
	}
	s := <-got
	if s.tp != tp || s.params != `{"a":1}` {
		t.Errorf("seen %+v", s)
	}
	// A message without _meta is accepted too.
	if err := left.Call(t.Context(), "x", map[string]any{"a": 1}, nil); err != nil {
		t.Fatal(err)
	}
	if s := <-got; s.tp != "" || s.params != `{"a":1}` {
		t.Errorf("seen %+v", s)
	}
}

func TestNotificationsAreHandledInOrder(t *testing.T) {
	var mu sync.Mutex
	var order []int
	done := make(chan struct{})
	left, _ := pair(t, jsonrpc.Options{}, jsonrpc.Options{Handler: jsonrpc.HandlerFunc(
		func(_ context.Context, _ string, params jsontext.Value) (any, error) {
			var p struct {
				N int `json:"n"`
			}
			_ = value.Unmarshal(params, &p)
			mu.Lock()
			order = append(order, p.N)
			if len(order) == 100 {
				close(done)
			}
			mu.Unlock()
			return nil, nil
		})})
	for i := range 100 {
		if err := left.Notify(t.Context(), "log", map[string]any{"n": i}); err != nil {
			t.Fatal(err)
		}
	}
	<-done
	for i, n := range order {
		if n != i {
			t.Fatalf("order = %v", order)
		}
	}
}

func TestCallsFailOnceTheConnectionCloses(t *testing.T) {
	c, p, errs := rawPair(t, jsonrpc.Options{})
	result := make(chan error, 1)
	go func() { result <- c.Call(t.Context(), "x", nil, nil) }()
	if _, err := p.r.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	_ = p.conn.Close()
	if err := <-result; !errors.Is(err, jsonrpc.ErrClosed) {
		t.Errorf("call = %v, want ErrClosed", err)
	}
	if err := <-errs; err != nil {
		t.Logf("Serve: %v", err)
	}
	if err := c.Call(t.Context(), "x", nil, nil); !errors.Is(err, jsonrpc.ErrClosed) {
		t.Errorf("call after close = %v", err)
	}
}

// brokenPipe is the writer of a Conn whose other end is gone.
type brokenPipe struct{}

func (brokenPipe) Write([]byte) (int, error) { return 0, syscall.EPIPE }

func TestACallThatCannotBeWrittenSaysThatTheConnectionClosed(t *testing.T) {
	silent, _ := io.Pipe()
	c := jsonrpc.New(silent, brokenPipe{}, jsonrpc.Options{})
	if err := c.Call(t.Context(), "x", nil, nil); !errors.Is(err, jsonrpc.ErrClosed) || !errors.Is(err, syscall.EPIPE) {
		t.Errorf("call = %v, want ErrClosed, and why", err)
	}
}

// answeredAtOnce is the writer of a Conn whose other end answers each request
// and closes the connection before the write returns.
type answeredAtOnce struct {
	c     *jsonrpc.Conn
	other *io.PipeWriter
}

func (a *answeredAtOnce) Write(p []byte) (int, error) {
	if _, err := io.WriteString(a.other, `{"jsonrpc":"2.0","id":1,"result":"stopping"}`+"\n"); err != nil {
		return 0, err
	}
	_ = a.other.Close()
	<-a.c.Done()
	return len(p), nil
}

func TestAResponseJustBeforeTheConnectionClosesReachesItsCaller(t *testing.T) {
	// Both are there when the call looks, so either could win: many calls
	// tell.
	for range 50 {
		r, other := io.Pipe()
		w := &answeredAtOnce{other: other}
		w.c = jsonrpc.New(r, w, jsonrpc.Options{})
		serve(t, w.c)
		var got string
		if err := w.c.Call(t.Context(), "stop", nil, &got); err != nil || got != "stopping" {
			t.Fatalf("call = %q, %v; want the response", got, err)
		}
	}
}

func TestErrorDataExampleFitsErrorData(t *testing.T) {
	data, err := os.ReadFile("../../spec/protocol/examples/error-data.json")
	if err != nil {
		t.Fatal(err)
	}
	var d jsonrpc.ErrorData
	if err := value.Unmarshal(data, &d); err != nil {
		t.Fatal(err)
	}
	if d.Reason == "" || !d.Retryable || d.Details == nil {
		t.Errorf("data = %+v", d)
	}
}

func TestTheClientTravelsInMeta(t *testing.T) {
	var got string
	left, _ := pair(t, jsonrpc.Options{}, jsonrpc.Options{Handler: jsonrpc.HandlerFunc(func(ctx context.Context, _ string, params jsontext.Value) (any, error) {
		got = jsonrpc.Client(ctx) + string(params)
		return nil, nil
	})})
	if err := left.Call(jsonrpc.WithClient(t.Context(), "editor/1.0"), "m", map[string]any{}, nil); err != nil {
		t.Fatal(err)
	}
	if got != "editor/1.0{}" {
		t.Errorf("handler got %q, want the client from _meta, which leaves the params", got)
	}
}

func TestAHandlerOfAnotherProtocolSeesMetaAndSendsItsOwnErrorData(t *testing.T) {
	_, p, _ := rawPair(t, jsonrpc.Options{KeepMeta: true, Handler: jsonrpc.HandlerFunc(func(_ context.Context, _ string, params jsontext.Value) (any, error) {
		return nil, &jsonrpc.Error{Code: -32022, Message: "no", Raw: map[string]any{"params": params}}
	})})
	p.send(t, `{"jsonrpc":"2.0","id":"a","method":"m","params":{"_meta":{"x/y":1}}}`)
	got, err := json.Marshal(p.recv(t))
	if want := `{"error":{"code":-32022,"data":{"params":{"_meta":{"x/y":1}}},"message":"no"},"id":"a","jsonrpc":"2.0"}`; err != nil || string(got) != want {
		t.Errorf("answer = %s %v, want %s", got, err, want)
	}
}

func TestAnEndThatDoesNotReadCannotHoldUpServe(t *testing.T) {
	for name, line := range map[string]string{
		"a handler that notifies": `{"jsonrpc": "2.0", "id": 1, "method": "watch"}`,
		// The connection answers it itself, where it reads.
		"a malformed request": `[]`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l, r := net.Pipe()
			t.Cleanup(func() { _ = r.Close() })
			var c *jsonrpc.Conn
			c = jsonrpc.New(l, l, jsonrpc.Options{Closer: l, Handler: jsonrpc.HandlerFunc(func(ctx context.Context, _ string, _ jsontext.Value) (any, error) {
				return nil, c.Notify(ctx, "event", nil)
			})})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			served := make(chan error, 1)
			go func() { served <- c.Serve(ctx) }()
			(&raw{conn: r}).send(t, line)
			// The write has begun once a byte of it arrives; no more is read.
			if _, err := r.Read(make([]byte, 1)); err != nil {
				t.Fatal(err)
			}
			cancel()
			select {
			case err := <-served:
				if !errors.Is(err, context.Canceled) {
					t.Errorf("Serve = %v, want the end of its context", err)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("Serve still waits for a write that nobody reads")
			}
		})
	}
}

func TestAResponseStillArrivesOnceServeIsToldToEnd(t *testing.T) {
	t.Parallel()
	l, r := net.Pipe()
	t.Cleanup(func() { _ = r.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := jsonrpc.New(l, l, jsonrpc.Options{Closer: l, Handler: jsonrpc.HandlerFunc(func(context.Context, string, jsontext.Value) (any, error) {
		cancel()
		return "bye", nil
	})})
	served := make(chan error, 1)
	go func() { served <- c.Serve(ctx) }()
	p := &raw{conn: r, r: bufio.NewReader(r)}
	p.send(t, `{"jsonrpc": "2.0", "id": 1, "method": "shutdown"}`)
	time.Sleep(50 * time.Millisecond) // The other end reads a little later.
	if m := p.recv(t); m["result"] != "bye" {
		t.Errorf("the response = %v, want bye", m)
	}
	if err := <-served; !errors.Is(err, context.Canceled) {
		t.Errorf("Serve = %v, want the end of its context", err)
	}
}
