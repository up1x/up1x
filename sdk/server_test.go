package sdk

import (
	"bufio"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/sdk/internal/rpc"
)

// kernel is the kernel end of a connection to a Server under test.
type kernel struct {
	t    *testing.T
	in   *io.PipeWriter
	out  *bufio.Reader
	done chan error
}

func start(t *testing.T, s *Server) *kernel {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	k := &kernel{t: t, in: inW, out: bufio.NewReader(outR), done: make(chan error, 1)}
	go func() {
		k.done <- s.Serve(t.Context(), inR, outW)
		_ = outW.Close()
	}()
	t.Cleanup(func() { _ = inW.Close() })
	return k
}

func (k *kernel) send(line string) {
	k.t.Helper()
	if _, err := io.WriteString(k.in, line+"\n"); err != nil {
		k.t.Fatal(err)
	}
}

// recv reads the next message.
func (k *kernel) recv() map[string]any {
	k.t.Helper()
	line, err := k.out.ReadString('\n')
	if err != nil {
		k.t.Fatalf("read: %v", err)
	}
	var m map[string]any
	if err := rpc.Unmarshal([]byte(line), &m); err != nil {
		k.t.Fatalf("decode %q: %v", line, err)
	}
	return m
}

func invoke(id int, token, action, inputs string) string {
	return `{"jsonrpc":"2.0","id":` + itoa(id) + `,"method":"action/invoke","params":{` +
		`"runToken":"` + token + `","run":"r1","action":"` + action + `","attempt":1,` +
		`"idempotencyKey":"run/r1","fencingToken":3,"fencingScope":"s","deadline":"` +
		time.Now().Add(time.Minute).UTC().Format(time.RFC3339) + `",` +
		`"object":{"apiVersion":"test.up1x.dev/v1alpha1","kind":"Widget","metadata":{"name":"w"},"spec":{"n":1}},` +
		`"traits":{"effect":"write","reversibility":"irreversible","idempotent":false,"dryRun":false,"privilege":"user"},` +
		`"inputs":` + inputs + `}}`
}

func itoa(i int) string { b, _ := jsonv2.Marshal(i); return string(b) }

func TestAnActionThatEndedSaysSoOnlyAtItsDeadline(t *testing.T) {
	t.Parallel()
	cancel := func(reason string) string {
		return `{"jsonrpc":"2.0","method":"action/cancel","params":{"runToken":"tok","reason":"` + reason + `"}}`
	}
	past := regexp.MustCompile(`"deadline":"[^"]*"`).ReplaceAllString(invoke(1, "tok", "run", `{}`), `"deadline":"2020-01-01T00:00:00Z"`)
	for name, tt := range map[string]struct {
		lines  []string
		reason string
	}{
		"the deadline passes":             {[]string{past}, ReasonTimeout},
		"the kernel stops it for that":    {[]string{invoke(1, "tok", "run", `{}`), cancel("Timeout")}, ReasonTimeout},
		"the kernel was earlier":          {[]string{cancel("Timeout"), invoke(1, "tok", "run", `{}`)}, ReasonTimeout},
		"the Run is cancelled":            {[]string{invoke(1, "tok", "run", `{}`), cancel("Cancelled")}, ReasonCancelled},
		"the Run was cancelled before it": {[]string{cancel("Cancelled"), invoke(1, "tok", "run", `{}`)}, ReasonCancelled},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := NewServer(Info{Name: "test", Kinds: []string{"Widget"}})
			s.Action("Widget", "run", func(ctx context.Context, _ *Request) (*Result, error) {
				<-ctx.Done()
				return nil, Ended(ctx)
			})
			k := start(t, s)
			for _, l := range tt.lines {
				k.send(l)
			}
			e, _ := k.recv()["error"].(map[string]any)
			data, _ := e["data"].(map[string]any)
			details, _ := data["details"].(map[string]any)
			timedOut := tt.reason == ReasonTimeout
			if data["reason"] != tt.reason || (fmt.Sprint(e["code"]) == "-32017") != timedOut || (details["ended"] == true) != timedOut {
				t.Errorf("error = %v, want %s", e, tt.reason)
			}
		})
	}
}

func TestATraceparentReachesTheHandlerAndLeavesTheParams(t *testing.T) {
	const tp = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"
	s := newTestServer()
	s.Action("Widget", "go", func(ctx context.Context, _ *Request) (*Result, error) {
		return &Result{Outputs: map[string]any{"traceparent": Traceparent(ctx)}}, nil
	})
	k := start(t, s)
	line := invoke(1, "tok", "go", `{}`)
	line = line[:len(line)-2] + `,"_meta":{"traceparent":"` + tp + `"}}}`
	k.send(line)
	m := k.recv()
	res, ok := m["result"].(map[string]any)
	if !ok {
		t.Fatalf("answer = %v, want a result", m)
	}
	if got := res["outputs"].(map[string]any)["traceparent"]; got != tp {
		t.Errorf("traceparent = %v, want %s", got, tp)
	}
}

func newTestServer() *Server {
	return NewServer(Info{Name: "t", Version: "1.0.0", Kinds: []string{"Widget"}})
}

func TestInitializeAnswersWithRolesAndIgnoresUnknownCapabilities(t *testing.T) {
	s := newTestServer()
	s.Action("Widget", "go", func(context.Context, *Request) (*Result, error) { return nil, nil })
	k := start(t, s)
	k.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersions":["1"],` +
		`"kernel":"0.1.0","capabilities":{"future":{"x":1}},"grantedPermissions":["exec"],"project":"p"}}`)
	m := k.recv()
	res, _ := m["result"].(map[string]any)
	if res == nil {
		t.Fatalf("initialize = %v", m)
	}
	data, _ := jsonv2.Marshal(res)
	var got initializeResult
	if err := rpc.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.ProtocolVersion != "1" || !got.Roles.Actions || got.Roles.Kinds[0] != "Widget" || got.Plugin.Name != "t" {
		t.Errorf("result = %+v", got)
	}
	if kv := s.Kernel(); kv.Project != "p" || kv.Version != "0.1.0" {
		t.Errorf("kernel = %+v", kv)
	}
}

func TestInitializeWithoutACommonVersionFails(t *testing.T) {
	k := start(t, newTestServer())
	k.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersions":["2"],` +
		`"kernel":"0.1.0","grantedPermissions":[],"project":"p"}}`)
	if m := k.recv(); m["error"] == nil {
		t.Errorf("initialize = %v", m)
	}
}

func TestHandlerErrorsAreStructured(t *testing.T) {
	s := newTestServer()
	s.Action("Widget", "go", func(context.Context, *Request) (*Result, error) {
		return nil, &Error{Code: CodeConflict, Reason: "Taken", Message: "taken", Retryable: true}
	})
	s.Action("Widget", "plain", func(context.Context, *Request) (*Result, error) {
		return nil, errors.New("boom")
	})
	k := start(t, s)
	k.send(invoke(1, "tok1", "go", "{}"))
	e := k.recv()["error"].(map[string]any)
	data := e["data"].(map[string]any)
	if e["code"] != json.Number("-32018") || data["reason"] != "Taken" || data["retryable"] != true || e["message"] != "taken" {
		t.Errorf("error = %v", e)
	}
	k.send(invoke(2, "tok2", "plain", "{}"))
	e = k.recv()["error"].(map[string]any)
	if e["code"] != json.Number("-32603") || e["data"].(map[string]any)["reason"] != "PluginError" {
		t.Errorf("error = %v", e)
	}
	k.send(invoke(3, "tok3", "missing", "{}"))
	if e = k.recv()["error"].(map[string]any); e["code"] != json.Number("-32019") {
		t.Errorf("missing handler = %v", e)
	}
	// An action that is there is not told to be missing.
	k.send(strings.Replace(invoke(4, "tok4", "go", "{}"), "action/invoke", "action/dryRun", 1))
	if e = k.recv()["error"].(map[string]any); e["code"] != json.Number("-32019") || e["message"] != "the action go of Widget has no dry run" {
		t.Errorf("missing dry run = %v", e)
	}
}

func TestInvokeGivesTheHandlerTheRequestAndKeepsNumbers(t *testing.T) {
	s := newTestServer()
	s.Action("Widget", "go", func(_ context.Context, r *Request) (*Result, error) {
		if r.Attempt != 1 || r.FencingToken != 3 || r.Object.Name() != "w" || r.Traits.Reversibility != "irreversible" {
			return nil, errors.New("bad request")
		}
		return &Result{Outputs: map[string]any{"n": r.Inputs["n"]}}, nil
	})
	k := start(t, s)
	k.send(invoke(1, "tok", "go", `{"n":9007199254740993}`))
	m := k.recv()
	out := m["result"].(map[string]any)["outputs"].(map[string]any)
	if out["n"] != json.Number("9007199254740993") {
		t.Errorf("outputs = %v (%v)", out, m)
	}
}

func TestCancelCancelsTheHandlerContext(t *testing.T) {
	s := newTestServer()
	started := make(chan struct{})
	s.Action("Widget", "wait", func(ctx context.Context, _ *Request) (*Result, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	k := start(t, s)
	k.send(invoke(1, "tok", "wait", "{}"))
	<-started
	k.send(`{"jsonrpc":"2.0","id":2,"method":"action/cancel","params":{"runToken":"tok","reason":"Cancelled"}}`)
	var invokeErr map[string]any
	for range 2 {
		m := k.recv()
		if m["id"] == json.Number("1") {
			invokeErr, _ = m["error"].(map[string]any)
		}
	}
	if invokeErr == nil || invokeErr["data"].(map[string]any)["reason"] != ReasonCancelled {
		t.Errorf("invoke answer = %v", invokeErr)
	}
}

func TestRequestCallsTheKernel(t *testing.T) {
	s := newTestServer()
	s.Action("Widget", "go", func(ctx context.Context, r *Request) (*Result, error) {
		if err := r.Log("stdout", "hi\n"); err != nil {
			return nil, err
		}
		if err := r.Progress("half", 50); err != nil {
			return nil, err
		}
		rv, err := r.SetStatus(ctx, r.Object.Ref(), map[string]any{"outputs": map[string]any{"a": "b"}})
		if err != nil {
			return nil, err
		}
		return &Result{Outputs: map[string]any{"rv": rv}}, nil
	})
	k := start(t, s)
	k.send(invoke(1, "tok", "go", "{}"))
	if m := k.recv(); m["method"] != "run/log" || m["params"].(map[string]any)["runToken"] != "tok" {
		t.Errorf("log = %v", m)
	}
	if m := k.recv(); m["method"] != "run/progress" || m["params"].(map[string]any)["percent"] != json.Number("50") {
		t.Errorf("progress = %v", m)
	}
	m := k.recv()
	p := m["params"].(map[string]any)
	if m["method"] != "object/status" || p["object"].(map[string]any)["name"] != "w" {
		t.Fatalf("status = %v", m)
	}
	id, _ := jsonv2.Marshal(m["id"])
	k.send(`{"jsonrpc":"2.0","id":` + string(id) + `,"result":{"resourceVersion":"7"}}`)
	if m := k.recv(); m["result"].(map[string]any)["outputs"].(map[string]any)["rv"] != "7" {
		t.Errorf("invoke = %v", m)
	}
}

func TestTheLogKeepsCharactersThatAreCutAndMarksWhatIsNotUTF8(t *testing.T) {
	const mark = "\uFFFD"
	for name, tc := range map[string]struct {
		pieces []string
		want   []string
	}{
		"whole text":                          {[]string{"é", "ü\n"}, []string{"é", "ü\n"}},
		"a character in two pieces":           {[]string{"a\xc3", "\xa9b"}, []string{"a", "éb"}},
		"a character in four":                 {[]string{"\xf0", "\x9d", "\x84", "\x9e"}, []string{"𝄞"}},
		"bytes that are no UTF-8":             {[]string{"a\xff\xfeb\n"}, []string{"a" + mark + "b\n"}},
		"a character that is never finished":  {[]string{"a\xe2\x82", "b"}, []string{"a", mark + "b"}},
		"the start of a character at the end": {[]string{"a\xe2\x82"}, []string{"a", mark}},
		"bytes that go on nothing":            {[]string{"\x82\x82\x82\x82\x82"}, []string{mark}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestServer()
			s.Action("Widget", "go", func(_ context.Context, r *Request) (*Result, error) {
				for _, p := range tc.pieces {
					// What the other stream holds is its own.
					if err := errors.Join(r.Log("stdout", p), r.Log("stderr", "\xc3")); err != nil {
						return nil, err
					}
				}
				return nil, nil
			})
			k := start(t, s)
			k.send(invoke(1, "tok", "go", "{}"))
			var got []string
			for m := k.recv(); m["method"] == "run/log"; m = k.recv() {
				if p := m["params"].(map[string]any); p["stream"] == "stdout" {
					got = append(got, p["data"].(string))
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("log = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestShutdownAnswersThenStops(t *testing.T) {
	k := start(t, newTestServer())
	k.send(`{"jsonrpc":"2.0","id":1,"method":"$/health"}`)
	if m := k.recv(); m["result"] == nil {
		t.Errorf("health = %v", m)
	}
	k.send(`{"jsonrpc":"2.0","id":2,"method":"shutdown"}`)
	if m := k.recv(); m["result"] == nil {
		t.Errorf("shutdown = %v", m)
	}
	select {
	case err := <-k.done:
		if err != nil {
			t.Errorf("Serve = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after shutdown")
	}
}

func TestDuplicateNamesAreRefused(t *testing.T) {
	k := start(t, newTestServer())
	k.send(`{"jsonrpc":"2.0","id":1,"id":2,"method":"$/health"}`)
	if m := k.recv(); m["error"] == nil {
		t.Errorf("answer = %v", m)
	}
}

func TestCheckScope(t *testing.T) {
	if err := CheckScope("", "a"); err != nil {
		t.Error(err)
	}
	if err := CheckScope("a", "a"); err != nil {
		t.Error(err)
	}
	var e *Error
	if err := CheckScope("b", "a"); !errors.As(err, &e) || e.Code != CodeConflict {
		t.Errorf("CheckScope = %v", err)
	}
	if got := ScopeShort("5d2c1e9a-7b44-4c1f-9e1a-0c6f3b2d8a11"); got != "3b2d8a11" {
		t.Errorf("ScopeShort = %s", got)
	}
}

func TestAnAdoptFromAScopeTakesOverOnlyTheMarksOfThatScope(t *testing.T) {
	for _, c := range []struct {
		found, from string
		ok          bool
	}{
		{"", "old", true},
		{"new", "old", true},
		{"old", "old", true},
		{"other", "old", false},
		{"other", "", true},
	} {
		err := CheckAdopt(c.found, &Request{FencingScope: "new", FromScope: c.from})
		var e *Error
		if c.ok && err != nil || !c.ok && (!errors.As(err, &e) || e.Code != CodeConflict) {
			t.Errorf("CheckAdopt(%q) from %q = %v, want ok %v", c.found, c.from, err, c.ok)
		}
	}
}

func TestCancelBeforeInvokeCancelsTheAction(t *testing.T) {
	s := newTestServer()
	s.Action("Widget", "wait", func(ctx context.Context, _ *Request) (*Result, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	k := start(t, s)
	k.send(`{"jsonrpc":"2.0","id":1,"method":"action/cancel","params":{"runToken":"tok","reason":"Cancelled"}}`)
	if m := k.recv(); m["result"] == nil {
		t.Fatalf("cancel = %v", m)
	}
	k.send(invoke(2, "tok", "wait", "{}"))
	e, _ := k.recv()["error"].(map[string]any)
	if e == nil || e["data"].(map[string]any)["reason"] != ReasonCancelled {
		t.Errorf("invoke = %v", e)
	}
}

func TestPrivilegedArgvIsAnsweredOutsideARun(t *testing.T) {
	s := newTestServer()
	s.PrivilegedArgv("Widget", "fixed", func(_ context.Context, o Object) (SudoCommand, string) {
		return SudoCommand{Argv: []string{"/bin/ls", o.Name()}, Dir: "sub"}, ""
	})
	s.PrivilegedArgv("Widget", "varies", func(context.Context, Object) (SudoCommand, string) {
		return SudoCommand{Argv: []string{"/bin/ls"}}, "it varies"
	})
	s.PrivilegedArgv("Widget", "nothing", func(context.Context, Object) (SudoCommand, string) { return SudoCommand{}, "" })
	k := start(t, s)
	for action, want := range map[string]string{
		"fixed":   `{"argv":["/bin/ls","w"],"dir":"sub"}`,
		"varies":  `{"message":"it varies"}`,
		"nothing": `{"message":"the action names no program"}`,
	} {
		k.send(`{"jsonrpc":"2.0","id":1,"method":"action/privilegedArgv","params":{"action":"` + action + `",` +
			`"object":{"apiVersion":"test.up1x.dev/v1alpha1","kind":"Widget","metadata":{"name":"w"},"spec":{}}}}`)
		if got, _ := jsonv2.Marshal(k.recv()["result"], jsonv2.Deterministic(true)); string(got) != want {
			t.Errorf("%s = %s, want %s", action, got, want)
		}
	}
	// An action without a handler answers as a plugin without the method.
	k.send(`{"jsonrpc":"2.0","id":2,"method":"action/privilegedArgv","params":{"action":"other",` +
		`"object":{"apiVersion":"test.up1x.dev/v1alpha1","kind":"Widget","metadata":{"name":"w"}}}}`)
	if e, _ := k.recv()["error"].(map[string]any); e["code"] != json.Number("-32601") {
		t.Errorf("an action without a handler = %v, want -32601", e)
	}
}

func TestValidateAnswersWithTheProblemsOfTheHandler(t *testing.T) {
	s := NewServer(Info{Name: "t", Version: "1.0.0", Kinds: []string{"Widget", "Gadget"}})
	s.Validate("Widget", func(_ context.Context, o Object, refs []ValidateRef) ([]Problem, error) {
		if len(refs) != 1 || refs[0].Events[0].Type != "dev.up1x.test.ping" {
			return nil, fmt.Errorf("refs = %+v", refs)
		}
		return []Problem{{Field: "/spec/size", Message: o.Name() + " is too big"}}, nil
	})
	k := start(t, s)
	params := func(kind string) string {
		return `{"object":{"apiVersion":"test.up1x.dev/v1alpha1","kind":"` + kind + `","metadata":{"name":"w"},"spec":{"size":9}},` +
			`"refs":[{"path":"/source","object":{"apiVersion":"test.up1x.dev/v1alpha1","kind":"Pinger","name":"p"},` +
			`"events":[{"type":"dev.up1x.test.ping"}]}]}`
	}
	for kind, want := range map[string]string{
		"Widget": `{"problems":[{"field":"/spec/size","message":"w is too big"}]}`,
		// A kind without a handler is accepted.
		"Gadget": `{}`,
	} {
		k.send(`{"jsonrpc":"2.0","id":1,"method":"object/validate","params":` + params(kind) + `}`)
		if got, _ := jsonv2.Marshal(k.recv()["result"], jsonv2.Deterministic(true)); string(got) != want {
			t.Errorf("%s = %s, want %s", kind, got, want)
		}
	}
}

func TestValidateNamesTheCallsOfAnOrchestratorUnlessItHasProblems(t *testing.T) {
	s := NewServer(Info{Name: "t", Version: "1.0.0", Kinds: []string{"Flow"}})
	s.Validate("Flow", func(_ context.Context, o Object, _ []ValidateRef) ([]Problem, error) {
		if o.Spec["bad"] == true {
			return []Problem{{Field: "/spec/bad", Message: "bad"}}, nil
		}
		return nil, nil
	})
	s.Calls("Flow", func(_ context.Context, o Object) ([]StaticCall, error) {
		return []StaticCall{{APIVersion: "test.up1x.dev/v1alpha1", Kind: "Widget", Name: o.Name(), Action: "run", Retry: true}}, nil
	})
	k := start(t, s)
	for spec, want := range map[string]string{
		`{}`:            `{"calls":[{"action":"run","apiVersion":"test.up1x.dev/v1alpha1","kind":"Widget","name":"w","retry":true}]}`,
		`{"bad": true}`: `{"problems":[{"field":"/spec/bad","message":"bad"}]}`,
	} {
		k.send(`{"jsonrpc":"2.0","id":1,"method":"object/validate","params":{"object":{"apiVersion":"test.up1x.dev/v1alpha1","kind":"Flow","metadata":{"name":"w"},"spec":` + spec + `}}}`)
		if got, _ := jsonv2.Marshal(k.recv()["result"], jsonv2.Deterministic(true)); string(got) != want {
			t.Errorf("%s = %s, want %s", spec, got, want)
		}
	}
}

func TestWaitingCarriesTheRunsAndTheTimeToWake(t *testing.T) {
	at := time.Date(2026, 12, 16, 9, 30, 0, 0, time.UTC)
	e := Waiting(Wait{Runs: []string{"r1"}, WakeAt: at})
	w := wireError(context.Background(), e)
	got, _ := jsonv2.Marshal(w, jsonv2.Deterministic(true))
	want := `{"code":-32020,"message":"waiting for [r1]","data":{"reason":"Waiting","retryable":false,"details":{"runs":["r1"],"wakeAt":"2026-12-16T09:30:00Z"}}}`
	if string(got) != want {
		t.Errorf("Waiting = %s, want %s", got, want)
	}
}
