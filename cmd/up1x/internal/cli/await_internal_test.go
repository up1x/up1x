package cli

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	kernelrun "github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/storeloc"
	"github.com/up1x/up1x/kernel/userconfig"
	"github.com/up1x/up1x/kernel/value"
)

func TestOnlyWhatNoKernelAnsweredIsCalledAgain(t *testing.T) {
	t.Parallel()
	server := &userconfig.Context{Name: "team", URL: "https://up1x.example.com"}
	for name, tc := range map[string]struct {
		remote *userconfig.Context
		err    error
		away   bool
	}{
		"a call that worked":                       {server, nil, false},
		"a local kernel that stopped":              {nil, fmt.Errorf("get: %w", jsonrpc.ErrClosed), true},
		"a local kernel that does not start":       {nil, errors.New("start the kernel: exit status 1"), false},
		"a local kernel that says the Run is gone": {nil, jsonrpc.NewError(jsonrpc.CodeNotFound, "NotFound", "gone"), false},
		"a server that stopped":                    {server, fmt.Errorf("write: %w", jsonrpc.ErrClosed), true},
		"a server that stopped as it answered":     {server, jsonrpc.NewError(jsonrpc.CodeTimeout, "", "context canceled"), true},
		"a server that takes nothing any more":     {server, jsonrpc.NewError(jsonrpc.CodeWaiting, api.ReasonStopping, "stopping"), true},
		"a server that is not there yet":           {server, fmt.Errorf("reach it: %w", &daemon.AwayError{Err: errors.New("connection refused")}), true},
		"a server that says no":                    {server, jsonrpc.NewError(jsonrpc.CodeDenied, "Forbidden", "no"), false},
		"a server that takes the token no more":    {server, fmt.Errorf("reach it: %w", daemon.ErrToken), false},
		"a token that cannot be read":              {server, errors.New("read the keyring: locked"), false},
	} {
		if away := (&session{remote: tc.remote}).away(tc.err); away != tc.away {
			t.Errorf("%s is away: %t, want %t", name, away, tc.away)
		}
	}
}

func TestARunIsSaidToWaitForAnotherOnceItDidForASecond(t *testing.T) {
	t.Parallel()
	waiting := runObject{Spec: kinds.RunSpec{Target: kinds.ObjectRef{Kind: "Command", Name: "slow"}, Action: "run"}, Status: kinds.RunStatus{
		Phase:      kinds.PhasePending,
		Conditions: []any{map[string]any{"type": kernelrun.WaitingForLock, "message": "waits for run/01a2b0d9-2424-7b3b-b295-881fe9b241ef, which runs on the same object"}},
	}}
	const line = "command/slow waits for e9b241ef, which runs on the same object\n"
	for _, tc := range []struct {
		what  string
		waits time.Duration
		want  string
	}{
		{"it starts within a second", 900 * time.Millisecond, ""},
		{"it waits for longer", 5 * time.Second, line},
	} {
		t.Run(tc.what, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var out bytes.Buffer
				var q queue
				s := &session{env: &Env{Stderr: &out}}
				// Twice in a row, neither wait counts for the other.
				for range 2 {
					for begin := time.Now(); time.Since(begin) < tc.waits; time.Sleep(pollInterval) {
						q.tell(s, waiting)
					}
					q.tell(s, runObject{Status: kinds.RunStatus{Phase: kinds.PhaseRunning}})
				}
				if out.String() != tc.want {
					t.Errorf("it says %q, want %q", out.String(), tc.want)
				}
			})
		})
	}
}

func TestAnAnswerThatARunWaitsForIsToldEachTimeItIsAnother(t *testing.T) {
	t.Parallel()
	r := runObject{Spec: kinds.RunSpec{Target: kinds.ObjectRef{Kind: "Workflow", Name: "release"}, Action: "run"}, Status: kinds.RunStatus{
		Phase:      kinds.PhasePending,
		Conditions: []any{map[string]any{"type": kernelrun.WaitingForLock, "message": "waits for run/01a2b0d9-2424-7b3b-b295-881fe9b241ef, which runs on the same object"}},
	}}
	const waits = "workflow/release waits for e9b241ef, which awaits an answer; run: up1x approve "
	var out bytes.Buffer
	var q queue
	s := &session{env: &Env{Stderr: &out}}
	for _, tc := range []struct {
		behind []string
		want   string
	}{
		{[]string{"a"}, waits + "a\n"},
		{[]string{"a"}, ""},
		{[]string{"b", "c"}, waits + "b and up1x approve c\n"},
		{nil, ""},
		{[]string{"b", "c"}, waits + "b and up1x approve c\n"}, // asked anew
	} {
		out.Reset()
		r.Behind = tc.behind
		if anew := q.tell(s, r); out.String() != tc.want || anew != (tc.want != "") {
			t.Errorf("behind %q it says %q and reports %t, want %q", tc.behind, out.String(), anew, tc.want)
		}
	}
}

func TestACommandWaitsForAServerThatStaysAwayUntilItsPatienceEnds(t *testing.T) {
	t.Parallel()
	const patience = 300 * time.Millisecond
	for what, tc := range map[string]struct {
		// turned counts the clients that a proxy turns away after the restart. A stuck
		// server answers none of the others, and any other no call.
		turned int
		stuck  bool
	}{
		"which a proxy tells":            {turned: math.MaxInt},
		"which answers no client":        {stuck: true},
		"which takes a client, no calls": {},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			var x *restarting
			var calls atomic.Int32
			x = serverOn(t, func(ctx context.Context, _ string, _ jsontext.Value) (any, error) {
				if calls.Add(1) > 1 {
					<-ctx.Done()
				}
				x.stuck.Store(tc.stuck)
				x.restart(tc.turned)
				return struct{}{}, nil
			})
			var out bytes.Buffer
			s := x.client(&out, false, strings.NewReader(""))
			defer s.close()
			s.patience = patience
			from := time.Now()
			err := s.awaitAll(t.Context(), []string{"a-run"}, 0)
			// What a call and a connection have for themselves is much longer.
			if took := time.Since(from); !s.away(err) || took < patience || took > daemon.StartTimeout/2 {
				t.Errorf("the command ends after %s with %v, want the error of the server after %s", took, err, patience)
			}
			if strings.Contains(fmt.Sprint(err), "canceled") || strings.Count(out.String(), "lost the server team") != 1 {
				t.Errorf("it says %q and ends with %v, want to hear once that the server is lost, and why", out.String(), err)
			}
		})
	}
}

func TestACallToAServerThatIsThereTakesAsLongAsItNeeds(t *testing.T) {
	t.Parallel()
	const patience = 300 * time.Millisecond
	var x *restarting
	var calls atomic.Int32
	x = serverOn(t, func(context.Context, string, jsontext.Value) (any, error) {
		switch calls.Add(1) {
		case 2:
			x.restart(0) // The third is the second again.
		case 1, 4:
			<-time.After(3 * patience)
		}
		return struct{}{}, nil
	})
	var out bytes.Buffer
	s := x.client(&out, false, strings.NewReader(""))
	defer s.close()
	s.patience = patience
	for i := range 3 {
		if err := s.call(t.Context(), api.MethodGet, nil, nil); err != nil {
			t.Errorf("call %d: %v", i+1, err)
		}
	}
	if n := calls.Load(); n != 4 {
		t.Errorf("the server got %d calls, want 4", n)
	}
}

func TestALocalKernelThatWentAwayIsCalledAgainOnce(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		stops  int32
		answer bool
	}{
		"the next one answers":        {1, true},
		"the next one goes away also": {2, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, err := os.MkdirTemp("/tmp", "u") // The path of a socket is short.
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			sock := filepath.Join(dir, "s")
			ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", sock)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = ln.Close() })
			found := fmt.Sprintf(`{"socket": %q, "pid": %d, "version": "1.0.0"}`, sock, os.Getpid())
			if err := os.WriteFile(filepath.Join(dir, daemon.InfoFile), []byte(found), 0o600); err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			go func() {
				for {
					nc, err := ln.Accept()
					if err != nil {
						return
					}
					kernel := func(_ context.Context, method string, _ jsontext.Value) (any, error) {
						switch {
						case method == daemon.MethodStatus:
							return daemon.Status{Version: "1.0.0"}, nil
						case method != api.MethodHello && calls.Add(1) <= tc.stops:
							_ = nc.Close()
						}
						return struct{}{}, nil
					}
					go func() {
						_ = jsonrpc.New(nc, nc, jsonrpc.Options{Closer: nc, Handler: jsonrpc.HandlerFunc(kernel)}).Serve(t.Context())
					}()
				}
			}()
			var out bytes.Buffer
			s := &session{env: &Env{Version: "1.0.0", Stderr: &out}, loc: &storeloc.Location{Dir: dir, ID: "test"}, cfg: &userconfig.Config{}, patience: daemon.StartTimeout}
			defer s.close()
			if err := s.call(t.Context(), api.MethodGet, nil, nil); (err == nil) != tc.answer || err != nil && !s.away(err) || calls.Load() != 2 || out.Len() > 0 {
				t.Errorf("the call ends with %v after %d tries and says %q, want an answer: %t, after two", err, calls.Load(), out.String(), tc.answer)
			}
		})
	}
}

func TestWhoStopsWaitingIsToldThatTheRunGoesOn(t *testing.T) {
	t.Parallel()
	kernel := func(context.Context, string, jsontext.Value) (any, error) {
		return runObject{Status: kinds.RunStatus{Phase: kinds.PhaseRunning}}, nil
	}
	const first, second = "01a2b0d9-2424-7b3b-b295-881fe9b241ef", "01a2b0d9-2424-7b3b-b295-881fe9b241f0"
	for want, runs := range map[string][]string{
		"interrupted; e9b241ef goes on, and up1x cancel e9b241ef stops it": {first},
		"interrupted; 2 Runs go on, and up1x status shows them":            {first, second},
	} {
		ctx, stop := context.WithCancel(t.Context())
		s := sessionOn(t, kernel, &bytes.Buffer{}, false, "")
		time.AfterFunc(2*pollInterval, stop)
		if _, err := s.awaitEach(ctx, runs, 0); err == nil || err.Error() != want {
			t.Errorf("the wait for %d Runs ends with %v, want %q", len(runs), err, want)
		}
	}
}

// restarting is a server that a test makes go away for a while.
type restarting struct {
	*userconfig.Context
	mu   sync.Mutex
	open []net.Conn
	// turned counts the clients that a proxy still turns away.
	turned int
	// stuck leaves the clients that come without an answer.
	stuck atomic.Bool
}

// serverOn returns a server whose kernel is the handler kernel.
func serverOn(t *testing.T, kernel jsonrpc.HandlerFunc) *restarting {
	t.Helper()
	x := &restarting{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if x.stuck.Load() {
			<-r.Context().Done()
			return
		}
		x.mu.Lock()
		if x.turned > 0 {
			x.turned--
			x.mu.Unlock()
			http.Error(w, "the server is away", http.StatusBadGateway)
			return
		}
		nc, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			x.mu.Unlock()
			t.Errorf("hijack: %v", err)
			return
		}
		x.open = append(x.open, nc)
		x.mu.Unlock()
		_, _ = io.WriteString(nc, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: "+daemon.RPCProtocol+"\r\n\r\n")
		_ = jsonrpc.New(buf, nc, jsonrpc.Options{Closer: nc, Handler: jsonrpc.HandlerFunc(func(ctx context.Context, method string, params jsontext.Value) (any, error) {
			if method == api.MethodHello {
				return api.Hello{Principal: "user:ani", Server: true}, nil
			}
			return kernel(ctx, method, params)
		})}).Serve(context.WithoutCancel(r.Context()))
	}))
	t.Cleanup(func() {
		x.restart(0)
		srv.Close()
	})
	x.Context = &userconfig.Context{Name: "team", URL: srv.URL}
	return x
}

// restart breaks the connections of x, and turns the next clients away, as many as
// turned.
func (x *restarting) restart(turned int) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, c := range x.open {
		_ = c.Close()
	}
	x.open, x.turned = nil, turned
}

// client returns a session with x, on a terminal or not, whose input is typed.
func (x *restarting) client(out *bytes.Buffer, terminal bool, typed io.Reader) *session {
	on := func() bool { return terminal }
	return &session{
		env:    &Env{Environ: []string{envToken + "=for-a-test"}, Stdin: typed, Stdout: out, Stderr: out, Terminal: on, StdinTerminal: on},
		remote: x.Context, asked: map[string]bool{}, shown: map[string]bool{},
	}
}

// readerFunc is a function that reads.
type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(b []byte) (int, error) { return f(b) }

func TestAnAnswerOutlastsARestartOfTheServer(t *testing.T) {
	t.Parallel()
	const name = "01a2b0d9-2424-7b3b-b295-881fe9b241ef"
	for what, tc := range map[string]struct {
		// typing makes the server restart before the answer is given, and answering as it
		// gets the answer, which it counts or not.
		typing, answering, counts bool
		// changes makes the Input another one by the time that the first answer comes.
		changes bool
		typed   string
		// sent are the answers that it got, each with the version of the Input that it is to.
		sent string
		code int
	}{
		"which is away as they type":           {typing: true, typed: "y\n", sent: "approve@1", code: ExitSucceeded},
		"which did not count it":               {answering: true, typed: "y\n", sent: "approve@1 approve@1", code: ExitSucceeded},
		"which counted it":                     {answering: true, counts: true, typed: "y\n", sent: "approve@1", code: ExitSucceeded},
		"which counted a no":                   {answering: true, counts: true, typed: "n\n", sent: "reject@1", code: ExitDenied},
		"that changed the Input":               {answering: true, changes: true, typed: "y\nn\n", sent: "approve@1 reject@2", code: ExitDenied},
		"that changed the Input as they typed": {changes: true, typed: "y\nn\n", sent: "approve@1 reject@2", code: ExitDenied},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var sent []string
			version, phase := 1, kinds.PhaseAwaitingInput
			var x *restarting
			answer := func(p api.AnswerParams) error {
				sent = append(sent, p.Value+"@"+p.ResourceVersion)
				first := len(sent) == 1
				if first && tc.changes {
					version++
				}
				if first && tc.answering {
					x.restart(2)
				}
				switch {
				case first && tc.answering && !tc.counts:
				case phase != kinds.PhaseAwaitingInput || p.ResourceVersion != strconv.Itoa(version):
					return jsonrpc.NewError(jsonrpc.CodeConflict, kernelrun.ReasonAnswered, "the input changed since it was read")
				case p.Value == kinds.AnswerApprove:
					phase = kinds.PhaseSucceeded
				default:
					phase = kinds.PhaseDenied
				}
				return nil
			}
			x = serverOn(t, func(_ context.Context, method string, params jsontext.Value) (any, error) {
				mu.Lock()
				defer mu.Unlock()
				if method == api.MethodAnswer {
					var p api.AnswerParams
					if err := value.Unmarshal(params, &p); err != nil || p.DryRun {
						return struct{}{}, err
					}
					return struct{}{}, answer(p)
				}
				var p api.GetParams
				if err := value.Unmarshal(params, &p); err != nil {
					return nil, err
				}
				if p.Subresource == api.SubInput {
					in := inputObject{Metadata: object.Meta{Name: name + "-0", ResourceVersion: strconv.Itoa(version)}, Spec: kinds.InputSpec{Type: kinds.InputApproval}}
					if in.Status.Phase = kinds.InputPending; phase != kinds.PhaseAwaitingInput {
						in.Status.Phase = kinds.InputSatisfied
					}
					return []inputObject{in}, nil
				}
				return runObject{Metadata: object.Meta{Name: name}, Status: kinds.RunStatus{Phase: phase}}, nil
			})
			var out bytes.Buffer
			typed := &lines{text: tc.typed}
			s := x.client(&out, true, readerFunc(func(b []byte) (int, error) {
				if tc.typing {
					x.restart(2)
				}
				return typed.Read(b)
			}))
			defer s.close()
			code := report(t.Context(), s.env, nil, "", s.awaitAll(t.Context(), []string{name}, 0))
			mu.Lock()
			defer mu.Unlock()
			if got := strings.Join(sent, " "); code != tc.code || got != tc.sent {
				t.Errorf("the command ends with %d after the answers %q, want %d after %q\n%s", code, got, tc.code, tc.sent, out.String())
			}
			// Each question comes with what it is about, as that is by then.
			if asked, showed, want := strings.Count(out.String(), "Enter = later]"), strings.Count(out.String(), "asked by"), strings.Count(tc.typed, "\n"); asked != want || showed != want {
				t.Errorf("it asked %d times and showed %d approvals, want %d\n%s", asked, showed, want, out.String())
			}
			if told := strings.Count(out.String(), "lost the server team"); (told == 1) != (tc.typing || tc.answering) || told > 1 {
				t.Errorf("it told of the lost server %d times\n%s", told, out.String())
			}
			if told := strings.Contains(out.String(), "the input changed since it was read"); told != (tc.changes && !tc.answering) {
				t.Errorf("it told that the answer came too late: %t\n%s", told, out.String())
			}
		})
	}
}

func TestWhatACommandTellsOfItsRunOutlastsARestartOfTheServer(t *testing.T) {
	t.Parallel()
	const name = "01a2b0d9-2424-7b3b-b295-881fe9b241ef"
	for what, tc := range map[string]struct {
		phase kinds.Phase
		// at is what the server restarts at when it is first asked for it.
		at, want string
		code     int
	}{
		"the end of the log of one that failed": {kinds.PhaseFailed, api.SubLogs, "boom", ExitFailed},
		"what one awaits":                       {kinds.PhaseAwaitingInput, api.SubInput, "up1x approve e9b241ef", ExitAwaiting},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			var x *restarting
			var once sync.Once
			x = serverOn(t, func(_ context.Context, _ string, params jsontext.Value) (any, error) {
				var p api.GetParams
				if err := value.Unmarshal(params, &p); err != nil {
					return nil, err
				}
				if p.Subresource == tc.at {
					once.Do(func() { x.restart(2) })
				}
				switch p.Subresource {
				case api.SubLogs:
					return api.Logs{Entries: []api.LogEntry{{Seq: 1, Stream: "stderr", Data: "boom\n"}}, Next: 1, Ended: true}, nil
				case api.SubInput:
					return []inputObject{{Status: kinds.InputStatus{Phase: kinds.InputPending}, Spec: kinds.InputSpec{Type: kinds.InputApproval}}}, nil
				}
				return runObject{Metadata: object.Meta{Name: name}, Status: kinds.RunStatus{Phase: tc.phase}}, nil
			})
			var out bytes.Buffer
			s := x.client(&out, false, strings.NewReader(""))
			defer s.close()
			code := report(t.Context(), s.env, nil, "", s.awaitAll(t.Context(), []string{name}, 0))
			if code != tc.code || !strings.Contains(out.String(), tc.want) || strings.Count(out.String(), "lost the server team") != 1 {
				t.Errorf("the command ends with %d and says %q, want %d, %q, and that it lost the server", code, out.String(), tc.code, tc.want)
			}
		})
	}
}

func TestTheTimeToAnswerBeginsWithTheQuestion(t *testing.T) {
	t.Parallel()
	const (
		name = "01a2b0d9-2424-7b3b-b295-881fe9b241ef"
		wait = time.Second
	)
	for what, tc := range map[string]struct {
		// asks is how long after the start the Run asks, next how long after that it asks
		// something else, and answered how long after its last question someone answers;
		// zero is never.
		asks, next, answered time.Duration
		code                 int
	}{
		"a Run that asks late":                         {asks: wait + wait/5, answered: wait / 5, code: ExitSucceeded},
		"a Run that asks late and gets no answer":      {asks: wait / 2, code: ExitAwaiting},
		"a second question":                            {next: wait * 7 / 10, answered: wait / 2, code: ExitSucceeded},
		"a second question to which nobody has a word": {next: wait / 2, code: ExitAwaiting},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			last := tc.asks + tc.next // when the last question comes
			x := serverOn(t, func(_ context.Context, _ string, params jsontext.Value) (any, error) {
				var p api.GetParams
				if err := value.Unmarshal(params, &p); err != nil {
					return nil, err
				}
				now := time.Since(start)
				if p.Subresource == api.SubInput {
					in := inputObject{Metadata: object.Meta{Name: name + "-0"}, Spec: kinds.InputSpec{Type: kinds.InputApproval}, Status: kinds.InputStatus{Phase: kinds.InputPending}}
					if tc.next > 0 && now >= last {
						in.Metadata.Name = name + "-1"
					}
					return []inputObject{in}, nil
				}
				phase := kinds.PhaseAwaitingInput
				switch {
				case now < tc.asks:
					phase = kinds.PhaseRunning
				case tc.answered > 0 && now >= last+tc.answered:
					phase = kinds.PhaseSucceeded
				}
				return runObject{Metadata: object.Meta{Name: name}, Status: kinds.RunStatus{Phase: phase}}, nil
			})
			var out bytes.Buffer
			s := x.client(&out, false, strings.NewReader(""))
			defer s.close()
			code := report(t.Context(), s.env, nil, "", s.awaitAll(t.Context(), []string{name}, wait))
			if took := time.Since(start) - last; code != tc.code || code == ExitAwaiting && took < wait {
				t.Errorf("the command ends with %d, %s after the last question, want %d, and not before %s without an answer\n%s", code, took, tc.code, wait, out.String())
			}
		})
	}
}

func TestOutputThatCannotBeWrittenIsNoLostServer(t *testing.T) {
	t.Parallel()
	x := serverOn(t, func(_ context.Context, _ string, params jsontext.Value) (any, error) {
		var p api.GetParams
		if err := value.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		if p.Subresource == api.SubLogs {
			return api.Logs{Entries: []api.LogEntry{{Seq: 1, Stream: "stdout", Data: "more"}}, Next: 1}, nil
		}
		return runObject{Status: kinds.RunStatus{Phase: kinds.PhaseRunning}}, nil
	})
	var out bytes.Buffer
	s := x.client(&out, false, strings.NewReader(""))
	defer s.close()
	s.program = full{}
	ctx, cancel := context.WithTimeout(t.Context(), daemon.StartTimeout/2)
	defer cancel()
	if err := s.awaitAll(ctx, []string{"a-run"}, 0); !errors.Is(err, syscall.ENOSPC) || out.Len() > 0 {
		t.Errorf("the command ends with %v and says %q, want the error of the disk at once", err, out.String())
	}
}

// full is a disk without space.
type full struct{}

func (full) Write([]byte) (int, error) { return 0, syscall.ENOSPC }
