// Command testplugin is the plugin the kernel's tests run. It misbehaves on
// purpose, as told by a config file and by the inputs of each Run.
//
// The config is read from the file named like the program plus ".json",
// when it exists:
//
//	{
//	  "kinds": ["Widget"],          // the kinds it announces
//	  "actions": ["run", "read"],   // the actions of every kind, all alike
//	  "capabilities": {"x": {}},    // the capabilities it announces
//	  "ignoreShutdown": true,       // never answers shutdown and keeps running
//	  "ignoreHealth": true,         // never answers $/health
//	  "healthSeen": "/f",           // writes that file once one it never answers comes
//	  "ignoreCancel": true,         // keeps running actions after action/cancel
//	  "privilegedArgv": {           // by action, how it answers
//	    "sudo": {"argv": ["/bin/ls"], "dir": "sub", "message": "why not"} // action/privilegedArgv;
//	  }                             // "$spec" in the message is the spec of the object;
//	}                               // with "stall": true it never answers
//	"validate": {                   // how it answers object/validate for
//	  "problems": [{"field": "/spec/x", "message": "$refs"}], // every kind;
//	  "stall": true                 // "$refs" in a message is the refs it
//	}                               // got; with "stall" it never answers
//	"unknown": ["object/validate"]  // methods it answers as not found
//	"sources": ["Widget"],          // the kinds it serves as event sources;
//	"sourceLog": "/path"            // each source/start and source/stop is a
//	                                // line of JSON there, and a started
//	                                // source writes the status
//	                                // {"cursor": "<pid>"}
//	"sourceReady": true             // each source writes the condition
//	                                // Ready=True, with its cursor
//	"webhooks": true                // each source has the webhook of
//	                                // spec.webhook; a request is a JSON line
//	                                // in the source log, but for the bodies
//	                                // fail, an error, and stall, no answer
//	"failSourceStarts": [1]         // the source/start requests, counted from
//	                                // 1, it answers as not found
//	"calls": ["Flow"]               // the kinds whose static calls it names
//	                                // from spec.test, as calls says
//	"controllers": ["Widget"],      // the kinds it serves as a controller,
//	"reconcileLog": "/path"         // as reconcile says
//
// Every action (by default only "run") does what inputs.do says, or, for a
// Run without inputs.do, what spec.test of its object says, whose members
// then stand for the inputs of the same names:
//
//	wait        writes the file inputs.file plus ".started" and waits until
//	            the file inputs.file exists, then succeeds
//	succeed     outputs inputs.outputs, or {"ok": true}
//	fail        fails with inputs.code, inputs.reason and inputs.retryable
//	crash       exits at once with status 2; with inputs.untilAttempt n only
//	            while the attempt is below n, and succeeds after; with
//	            inputs.orphan it first starts a process that leaves its group
//	            and holds its stderr for 5s; with inputs.lingerMs it closes
//	            its output that long before it exits
//	hang        waits until cancelled; with inputs.ended it says then that nothing of it
//	            runs any more
//	stuck       never ends, though its deadline passed or it was cancelled
//	bignumber   outputs {"n": 9007199254740993}
//	bigmessage  outputs a string larger than a message
//	log         writes inputs.lines to stdout and stderr through run/log
//	status      writes inputs.status as the status of inputs.object, or of
//	            the target object; with inputs.bigOutput, with the output
//	            {"n": 9007199254740993}
//	stale       writes a status with the runToken of the previous Run this
//	            program served, which is dead
//	secret      resolves each reference of inputs.refs, or the one that the
//	            input holds which a list there names, such as ["db",
//	            "password"], failing as the kernel refuses; {v} in one is
//	            the first value resolved, and {long} 15 MiB of text; then registers inputs.mask through
//	            secret/mask, writes inputs.lines to stdout and then
//	            inputs.chunks as they are, a byte at a time with
//	            inputs.bytewise, inputs.progress as progress and
//	            inputs.status as the status of the target, and outputs
//	            inputs.outputs,
//	            or fails with inputs.fail as the message and
//	            inputs.details as the details, in which {long} is 15 MiB of
//	            text too. Its dry run
//	            writes inputs.planLines to stdout and returns inputs.plan or
//	            fails with inputs.fail. In all these strings, keys of outputs
//	            included, {v} is the first value resolved, {b64} and
//	            {b64raw} it in standard base64 with and without padding,
//	            {url} and {urlraw} in URL base64, {pct} percent-encoded
//	            {json} escaped as in a JSON string, {auth} user:{v}
//	            in standard base64, and {sum} the hex SHA-256 of all the
//	            values, joined by spaces
//	stalesecret resolves inputs.refs with the runToken of the previous Run
//	            this program served, which is dead
//	source      resolves a value as a secret source does: reads it from
//	            the file inputs.file, writes "giving <inputs.secret>/
//	            <inputs.key>: <value>" to stdout and outputs {"value": value}
//	sudo        raises its privileges as sdk.Sudo would. With inputs.force
//	            it resolves the password whatever the invoke says, failing
//	            as the kernel refuses. When inputs.asks
//	            is false sudo takes no password and the action outputs
//	            {"asked": false}. Otherwise it fails with
//	            SudoPasswordRequired when the invoke carries no password,
//	            resolves it with privilege, writes "password <v>" to
//	            stdout, fails with SudoPasswordWrong when inputs.expect is
//	            given and the password is not it, and else tells the kernel sudo accepted it
//	            and outputs {"asked": true, "privilege": <its params>}.
//	            With inputs.acceptOnly it only reports privilege/accepted,
//	            and outputs {"asked": false, "refused": <the reason>}
//	env         outputs the environment as {"env": {...}}
//	procstatus  outputs the lines of /proc/self/status as {"status": "..."}
//	savedplan   runs a saved plan: its dry run returns the content of the
//	            file inputs.file as the planRef, and the content of the
//	            file inputs.blob, when set, as a sensitive blob of the
//	            plan, and inputs.plain as a blob not marked sensitive. It
//	            first writes the file inputs.wait plus ".started" and waits
//	            for the file inputs.wait, even when cancelled, and masks inputs.mask,
//	            when set, and warns when it got approvedPlan. The action
//	            reads approvedPlan with blob/get and fails
//	            with CodeStale, reason PlanChanged, when the file no longer
//	            holds it; otherwise it outputs {"sha256": hex of what it
//	            read, "digest": approvedPlan}, and {"read": code} for
//	            blob/get of inputs.digest. With inputs.tell it also writes
//	            what it read to stdout, and outputs it as {"plan": ...} or,
//	            when that is "fail", fails with it as the message
//	create      calls run/create with inputs.create: target, action,
//	            inputs, key, onBehalfOf, event and dryRun; with outside it sends
//	            no runToken, as a call from outside any Run. It outputs
//	            {"run": name, "existing": bool}, or {"code": n, "reason":
//	            r} when the kernel refuses; then, with inputs.wait, it
//	            waits until that file exists
//	emit        emits inputs.event through event/emit, within the Run or,
//	            with inputs.outside, outside any Run, once the file
//	            inputs.wait exists when it is given, writing inputs.wait
//	            plus ".started" before and ".done" after. It outputs
//	            {"emitted": true}, or {"code": n, "reason": r} when the
//	            kernel refuses
//	watch       reads the event log through event/watch with
//	            inputs.source, inputs.cursor and inputs.limit, again
//	            until it holds inputs.count events or is told that some
//	            are lost, or once, without a wait, with inputs.noWait. It outputs {"events": [...], "cursor": c, "lost": b},
//	            or {"code": n, "reason": r} when the kernel refuses. With
//	            inputs.background it watches on after the Run, outside it,
//	            and outputs {}
//	orchestrate runs inputs.steps as child Runs, as orchestrate says
//	files       reads the files and folders of the spec, as readFiles says
//	get         reads inputs.object with object/get within the Run and
//	            outputs {"name", "spec"}; with inputs.outside it reads
//	            outside any Run as readOutside says, and outputs
//	            {"code": n, "reason": r} when the kernel refuses
//	flaky       adds a line to the file inputs.file, and fails until the
//	            file has inputs.succeedAt lines; then outputs {"lines": n}
//	checkpoint  resolves inputs.refs and keeps {"value": the first value}
//	            as the checkpoint, or inputs.checkpoint when it is given;
//	            with inputs.stale it keeps it with the runToken of the
//	            previous Run this program served. It outputs {} or
//	            {"code": n, "reason": r} when the kernel refuses
//	mark        manages a resource marked with a fencingScope, as mark says
//
// With inputs.holdAnswer any behavior, once done, writes that file plus ".started" and
// answers only when that file exists, even when cancelled.
//
// The behavior secret also emits inputs.event, filled in as its other
// strings, within the Run.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/up1x/up1x/sdk"
)

type config struct {
	Kinds          []string       `json:"kinds"`
	Actions        []string       `json:"actions"`
	Capabilities   map[string]any `json:"capabilities"`
	IgnoreShutdown bool           `json:"ignoreShutdown"`
	IgnoreHealth   bool           `json:"ignoreHealth"`
	HealthSeen     string         `json:"healthSeen"`
	IgnoreCancel   bool           `json:"ignoreCancel"`

	PrivilegedArgv map[string]struct {
		Argv    []string `json:"argv"`
		Dir     string   `json:"dir"`
		Message string   `json:"message"`
		Stall   bool     `json:"stall"`
	} `json:"privilegedArgv"`

	Validate *struct {
		Problems []sdk.Problem `json:"problems"`
		Stall    bool          `json:"stall"`
	} `json:"validate"`

	Unknown []string `json:"unknown"`

	Calls            []string `json:"calls"`
	Sources          []string `json:"sources"`
	SourceLog        string   `json:"sourceLog"`
	Webhooks         bool     `json:"webhooks"`
	SourceReady      bool     `json:"sourceReady"`
	FailSourceStarts []int    `json:"failSourceStarts"`
	Controllers      []string `json:"controllers"`
	ReconcileLog     string   `json:"reconcileLog"`
}

func main() { os.Exit(run()) }

func run() int {
	cfg, err := readConfig()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	s := sdk.NewServer(sdk.Info{Name: "testplugin", Version: "0.1.0", Kinds: cfg.Kinds, Capabilities: cfg.Capabilities})
	server = s
	for _, k := range cfg.Kinds {
		for _, a := range cfg.Actions {
			s.Action(k, a, act)
			s.DryRun(k, a, func(ctx context.Context, r *sdk.Request) (sdk.Plan, error) {
				switch what(r) {
				case "secret":
					return planSecret(ctx, r)
				case "savedplan":
					return planSaved(ctx, r)
				case "hang":
					return nil, hangPlan(ctx, r)
				}
				return sdk.Plan{"changes": []any{map[string]any{"target": "widgets/w", "op": "update", "summary": "change w"}}}, nil
			})
		}
	}
	for _, k := range cfg.Kinds {
		for a, answer := range cfg.PrivilegedArgv {
			s.PrivilegedArgv(k, a, func(ctx context.Context, o sdk.Object) (sdk.SudoCommand, string) {
				if answer.Stall {
					<-ctx.Done()
				}
				spec, _ := jsonv2.Marshal(o.Spec)
				return sdk.SudoCommand{Argv: answer.Argv, Dir: answer.Dir}, strings.ReplaceAll(answer.Message, "$spec", string(spec))
			})
		}
	}
	validate(s, cfg)
	for _, k := range cfg.Calls {
		s.Calls(k, calls)
	}
	sources(s, cfg)
	for _, k := range cfg.Controllers {
		s.Reconcile(k, func(ctx context.Context, o sdk.Object) error { return reconcile(ctx, cfg.ReconcileLog, o) })
	}
	var drop []string
	if cfg.IgnoreShutdown {
		drop = append(drop, `"method":"shutdown"`)
	}
	if cfg.IgnoreHealth {
		drop = append(drop, `"method":"$/health"`)
	}
	if cfg.IgnoreCancel {
		drop = append(drop, `"method":"action/cancel"`)
	}
	in := io.Reader(os.Stdin)
	if len(drop) > 0 || len(cfg.Unknown) > 0 || len(cfg.FailSourceStarts) > 0 {
		in = dropLines(os.Stdin, drop, cfg.Unknown, cfg.FailSourceStarts, cfg.HealthSeen)
	}
	if err := s.Serve(context.Background(), in, writeSpecAs(os.Stdout)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if cfg.IgnoreShutdown {
		select {} // keep running until killed
	}
	return 0
}

// sources registers the event sources of the plugin, as cfg says.
func sources(s *sdk.Server, cfg config) {
	for _, k := range cfg.Sources {
		s.Source(k, func(ctx context.Context, o sdk.Object) error { return runSource(ctx, cfg, o) })
		if cfg.Webhooks {
			s.Webhook(k, webhookOf, func(ctx context.Context, o sdk.Object, r sdk.WebhookRequest) error {
				switch string(r.Body) {
				case "fail":
					return errors.New("cannot take it")
				case "stall":
					<-ctx.Done()
					return ctx.Err()
				}
				return noteSource(cfg.SourceLog, map[string]any{"op": "request", "name": o.Name(), "id": r.ID, "body": string(r.Body)})
			})
		}
	}
}

// validate registers how the plugin answers object/validate, as cfg says.
func validate(s *sdk.Server, cfg config) {
	v := cfg.Validate
	if v == nil {
		return
	}
	for _, k := range cfg.Kinds {
		s.Validate(k, func(ctx context.Context, _ sdk.Object, refs []sdk.ValidateRef) ([]sdk.Problem, error) {
			if v.Stall {
				<-ctx.Done()
			}
			got, _ := jsonv2.Marshal(refs)
			out := slices.Clone(v.Problems)
			for i := range out {
				out[i].Message = strings.ReplaceAll(out[i].Message, "$refs", string(got))
			}
			return out, nil
		})
	}
}

// sourceLogMu keeps the lines of the source log whole.
var sourceLogMu sync.Mutex

// runSource notes the start of the source of o in the file log, writes the
// pid of the program as its cursor, and notes its stop once ctx ends.
func runSource(ctx context.Context, cfg config, o sdk.Object) error {
	note := func(op string) error {
		return noteSource(cfg.SourceLog, map[string]any{
			"op": op, "name": o.Name(), "generation": o.Metadata["generation"], "status": o.Status, "pid": os.Getpid(),
		})
	}
	if err := note("start"); err != nil {
		return err
	}
	ref := sdk.ObjectRef{APIVersion: o.APIVersion, Kind: o.Kind, Name: o.Name()}
	// An object deleted before its cursor is written is stopped all the
	// same, so the source waits for that.
	status := map[string]any{"cursor": fmt.Sprint(os.Getpid())}
	if cfg.SourceReady {
		status["conditions"] = []any{map[string]any{"type": "Ready", "status": "True", "reason": "Up"}}
	}
	if _, err := server.SetStatus(ctx, ref, status); err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, "write the cursor:", err)
	}
	<-ctx.Done()
	return note("stop")
}

// noteSource adds note to the source log.
func noteSource(log string, note map[string]any) error {
	line, err := jsonv2.Marshal(note)
	if err != nil {
		return err
	}
	sourceLogMu.Lock()
	defer sourceLogMu.Unlock()
	f, err := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // the test names the file
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	return errors.Join(err, f.Close())
}

// webhookOf returns the webhook in spec.webhook of o as it is, valid or not.
func webhookOf(o sdk.Object) *sdk.Webhook {
	spec, ok := o.Spec["webhook"]
	if !ok {
		return nil
	}
	var h sdk.Webhook
	data, err := jsonv2.Marshal(spec)
	if err == nil {
		err = jsonv2.Unmarshal(data, &h)
	}
	if m, _ := spec.(map[string]any); h.Verify != nil {
		// A Secret that the object names in a field that is no reference.
		if v, _ := m["verify"].(map[string]any); v["plain"] != nil {
			h.Verify.Secret, _ = sdk.SecretRefOf(v["plain"])
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "read spec.webhook:", err)
	}
	return &h
}

func readConfig() (config, error) {
	cfg := config{Kinds: []string{"Widget"}, Actions: []string{"run"}}
	exe, err := os.Executable()
	if err != nil {
		return cfg, err
	}
	data, err := os.ReadFile(exe + ".json") //nolint:gosec // the config sits next to the program
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if err := jsonv2.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("read %s.json: %w", exe, err)
	}
	return cfg, nil
}

// dropLines passes on the lines of r that contain none of the markers, with
// the methods of unknown renamed, and those of the source/start requests
// numbered in failStarts. It writes the file healthSeen, when given, once $/health
// comes.
func dropLines(r io.Reader, markers, unknown []string, failStarts []int, healthSeen string) io.Reader {
	pr, pw := io.Pipe()
	go func() {
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64<<10), 17<<20)
		starts := 0
		for sc.Scan() {
			line := sc.Bytes()
			if healthSeen != "" && bytes.Contains(line, []byte(`"method":"$/health"`)) {
				if err := os.WriteFile(healthSeen, nil, 0o600); err != nil {
					fmt.Fprintln(os.Stderr, err)
				}
			}
			if start := []byte(`"method":"source/start"`); bytes.Contains(line, start) {
				starts++
				if slices.Contains(failStarts, starts) {
					line = bytes.ReplaceAll(line, start, []byte(`"method":"source/start/unknown"`))
				}
			}
			for _, m := range unknown {
				// A method of another name is one the server does not know.
				line = bytes.ReplaceAll(line, []byte(`"method":"`+m+`"`), []byte(`"method":"`+m+`/unknown"`))
			}
			if !containsAny(line, markers) {
				if _, err := pw.Write(append(bytes.Clone(line), '\n')); err != nil {
					return
				}
			}
		}
		_ = pw.CloseWithError(sc.Err())
	}()
	return pr
}

func containsAny(line []byte, markers []string) bool {
	for _, m := range markers {
		if bytes.Contains(line, []byte(m)) {
			return true
		}
	}
	return false
}

// procStatus outputs the lines of /proc/self/status.
func procStatus() (*sdk.Result, error) {
	data, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return nil, err
	}
	return &sdk.Result{Outputs: map[string]any{"status": string(data)}}, nil
}

// server is the server of this program, which calls the kernel outside
// any Run.
var server *sdk.Server

// createRun does what the behavior create says.
func createRun(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	c, _ := r.Inputs["create"].(map[string]any)
	n := sdk.NewRun{}
	n.TargetRef, _ = c["target"].(string)
	t, _ := c["target"].(map[string]any)
	n.Target.APIVersion, _ = t["apiVersion"].(string)
	n.Target.Kind, _ = t["kind"].(string)
	n.Target.Name, _ = t["name"].(string)
	n.Action, _ = c["action"].(string)
	n.Inputs, _ = c["inputs"].(map[string]any)
	n.IdempotencyKey, _ = c["key"].(string)
	n.OnBehalfOf, _ = c["onBehalfOf"].(string)
	n.Event, _ = c["event"].(string)
	n.DryRun, _ = c["dryRun"].(bool)
	create := r.CreateRun
	if c["outside"] == true {
		create = server.CreateRun
	}
	var out map[string]any
	got, err := create(ctx, n)
	if e, ok := errors.AsType[*sdk.Error](err); ok {
		out = map[string]any{"code": json.Number(fmt.Sprint(e.Code)), "reason": e.Reason}
	} else if err != nil {
		return nil, err
	} else {
		out = map[string]any{"run": got.Run.Name(), "existing": got.Existing}
	}
	if file, ok := r.Inputs["wait"].(string); ok && file != "" {
		if _, err := waitFor(ctx, file); err != nil {
			return nil, err
		}
	}
	return &sdk.Result{Outputs: out}, nil
}

// refused returns the outputs that say how the kernel refused with err,
// or err when it is no refusal.
func refused(err error) (*sdk.Result, error) {
	if e, ok := errors.AsType[*sdk.Error](err); ok {
		return &sdk.Result{Outputs: map[string]any{"code": json.Number(fmt.Sprint(e.Code)), "reason": e.Reason}}, nil
	}
	return nil, err
}

// callKernel does what the behaviors create, emit and watch say.
func callKernel(ctx context.Context, do string, r *sdk.Request) (*sdk.Result, error) {
	switch do {
	case "emit":
		return emitEvent(ctx, r)
	case "watch":
		return watchEvents(ctx, r)
	}
	return createRun(ctx, r)
}

// emitEvent does what the behavior emit says.
func emitEvent(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	ev, _ := r.Inputs["event"].(map[string]any)
	if file, ok := r.Inputs["wait"].(string); ok && file != "" {
		if err := os.WriteFile(file+".started", nil, 0o600); err != nil {
			return nil, err
		}
		if _, err := waitFor(ctx, file); err != nil {
			return nil, err
		}
	}
	emit := r.EmitEvent
	if r.Inputs["outside"] == true {
		emit = server.EmitEvent
	}
	res, err := &sdk.Result{Outputs: map[string]any{"emitted": true}}, emit(ctx, ev)
	if err != nil {
		res, err = refused(err)
	}
	if file, ok := r.Inputs["wait"].(string); ok && file != "" && err == nil {
		err = os.WriteFile(file+".done", nil, 0o600)
	}
	return res, err
}

// watchEvents does what the behavior watch says.
func watchEvents(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	w := sdk.EventWatch{}
	w.Source, _ = r.Inputs["source"].(string)
	w.Cursor, _ = r.Inputs["cursor"].(string)
	w.NoWait, _ = r.Inputs["noWait"].(bool)
	if n, ok := r.Inputs["limit"].(json.Number); ok {
		l, _ := n.Int64()
		w.Limit = int(l)
	}
	if r.Inputs["background"] == true {
		// It watches on after the Run ends, so not with the context of the Run.
		bg := context.WithoutCancel(ctx)
		go func() {
			for {
				if _, err := server.WatchEvents(bg, w); err != nil {
					return
				}
			}
		}()
		return &sdk.Result{}, nil
	}
	count := int64(1)
	if n, ok := r.Inputs["count"].(json.Number); ok {
		count, _ = n.Int64()
	}
	var all []any
	lost := false
	for int64(len(all)) < count && !lost {
		got, err := server.WatchEvents(ctx, w)
		if err != nil {
			return refused(err)
		}
		for _, e := range got.Events {
			all = append(all, e)
		}
		lost = lost || got.Lost
		w.Cursor = got.Cursor
		if w.NoWait {
			break
		}
	}
	return &sdk.Result{Outputs: map[string]any{"events": all, "cursor": w.Cursor, "lost": lost}}, nil
}

// previous is the last Request this program served.
var previous struct {
	sync.Mutex
	r *sdk.Request
}

// hang waits until ctx ends.
func hang(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

func act(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	previous.Lock()
	old := previous.r
	previous.r = r
	previous.Unlock()
	do := what(r)
	res, err := behave(ctx, do, r, old)
	if file, ok := r.Inputs["holdAnswer"].(string); ok {
		if werr := os.WriteFile(file+".started", nil, 0o600); werr != nil {
			return nil, werr
		}
		if _, werr := waitFor(context.WithoutCancel(ctx), file); werr != nil {
			return nil, werr
		}
	}
	return res, err
}

// behave does what do says for r; old is the Request before it.
func behave(ctx context.Context, do string, r, old *sdk.Request) (*sdk.Result, error) {
	switch do {
	case "wait":
		return wait(ctx, r)
	case "", "succeed":
		return succeed(r), nil
	case "fail":
		code := sdk.CodeInternalError
		if n, ok := r.Inputs["code"].(json.Number); ok {
			c, _ := n.Int64()
			code = int(c)
		}
		reason, _ := r.Inputs["reason"].(string)
		retryable, _ := r.Inputs["retryable"].(bool)
		return nil, &sdk.Error{Code: code, Reason: reason, Message: "failed on purpose", Retryable: retryable}
	case "crash":
		return crash(r), nil
	case "hang":
		err := hang(ctx)
		if r.Inputs["ended"] == true {
			err = sdk.Ended(ctx)
		}
		return nil, err
	case "stuck":
		return nil, hang(context.WithoutCancel(ctx))
	case "bignumber", "bigmessage":
		return tooBig(do), nil
	case "log":
		lines, _ := r.Inputs["lines"].([]any)
		for _, l := range lines {
			s, _ := l.(string)
			if err := r.Log("stdout", s+"\n"); err != nil {
				return nil, err
			}
			if err := r.Log("stderr", "err "+s+"\n"); err != nil {
				return nil, err
			}
		}
		return &sdk.Result{Outputs: map[string]any{"text": strings.Join(toStrings(lines), "\n")}}, nil
	case "status":
		return writeStatus(ctx, r)
	case "stale":
		return writeStale(ctx, old)
	case "secret", "stalesecret":
		return useSecret(ctx, old, r)
	case "source":
		return giveValue(r)
	case "ask":
		return ask(ctx, r)
	case "sudo":
		return sudo(ctx, r)
	case "env":
		return environment(r), nil
	case "get":
		return getObject(ctx, r)
	case "savedplan", "files":
		return readBlobs(ctx, do, r)
	case "create", "emit", "watch":
		return callKernel(ctx, do, r)
	case "procstatus", "mark":
		return onHost(do, r)
	case "orchestrate", "flaky", "checkpoint", "createAfterCancel":
		return orchestration(ctx, do, r, old)
	}
	return nil, &sdk.Error{Code: sdk.CodeInvalidInput, Reason: "UnknownBehavior", Message: "unknown do: " + do}
}

// tooBig returns the outputs of the behaviors bignumber and bigmessage.
func tooBig(do string) *sdk.Result {
	if do == "bignumber" {
		return &sdk.Result{Outputs: map[string]any{"n": json.Number("9007199254740993")}}
	}
	return &sdk.Result{Outputs: map[string]any{"s": strings.Repeat("x", 16<<20)}}
}

// onHost does the behaviors procstatus and mark, which read and write
// files of the machine.
func onHost(do string, r *sdk.Request) (*sdk.Result, error) {
	if do == "procstatus" {
		return procStatus()
	}
	return mark(r)
}

// mark manages a resource that is the file inputs.file, which holds the
// fencingScope that marks it. The action adopt takes the resource over as
// sdk.CheckAdopt allows; any other action refuses a resource another
// Store marked, as sdk.CheckScope does. Both then mark it with their own
// fencingScope, and output {"mark": it}.
func mark(r *sdk.Request) (*sdk.Result, error) {
	file, _ := r.Inputs["file"].(string)
	found, err := os.ReadFile(file) //nolint:gosec // the test names the file
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	check := sdk.CheckScope(string(found), r.FencingScope)
	if r.Action == "adopt" {
		check = sdk.CheckAdopt(string(found), r)
	}
	if check != nil {
		return nil, check
	}
	if err := os.WriteFile(file, []byte(r.FencingScope), 0o600); err != nil {
		return nil, err
	}
	return &sdk.Result{Outputs: map[string]any{"mark": r.FencingScope}}, nil
}

// crash exits before the attempt inputs.untilAttempt, and succeeds from it
// on; without it, it always exits.
func crash(r *sdk.Request) *sdk.Result {
	until := int64(0)
	if n, ok := r.Inputs["untilAttempt"].(json.Number); ok {
		until, _ = n.Int64()
	}
	if until == 0 || int64(r.Attempt) < until {
		if r.Inputs["orphan"] == true {
			c := exec.CommandContext(context.Background(), "sleep", "5")
			c.Stderr = os.Stderr
			c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			if err := c.Start(); err != nil {
				fmt.Fprintln(os.Stderr, err)
			}
		}
		if n, ok := r.Inputs["lingerMs"].(json.Number); ok {
			ms, _ := n.Int64()
			_ = os.Stdout.Close()
			time.Sleep(time.Duration(ms) * time.Millisecond)
		}
		os.Exit(2)
	}
	return &sdk.Result{Outputs: map[string]any{"attempt": json.Number(fmt.Sprint(r.Attempt))}}
}

// sudo does what the behavior sudo says.
func sudo(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	if r.Privilege == nil && r.Inputs["force"] != true {
		return nil, &sdk.Error{Code: sdk.CodeInvalidInput, Reason: "NoPrivilege", Message: "the invoke carries no privilege"}
	}
	if r.Inputs["force"] == true {
		// Asks the kernel for a password whatever the invoke says.
		if _, err := r.ResolvePrivilege(ctx); err != nil {
			return nil, err
		}
		return &sdk.Result{Outputs: map[string]any{"asked": true}}, nil
	}
	given := map[string]any{"password": r.Privilege.Password}
	if r.Inputs["acceptOnly"] == true {
		// Reports a password accepted that it never resolved.
		refused := ""
		if e, ok := errors.AsType[*sdk.Error](r.PrivilegeAccepted(ctx)); ok {
			refused = e.Reason
		}
		return &sdk.Result{Outputs: map[string]any{"asked": false, "refused": refused}}, nil
	}
	if r.Inputs["asks"] == false {
		return &sdk.Result{Outputs: map[string]any{"asked": false, "privilege": given}}, nil
	}
	if !r.Privilege.Password {
		return nil, &sdk.Error{Code: sdk.CodeDenied, Reason: sdk.ReasonSudoPasswordRequired, Message: "sudo asked for a password the Run was not given"}
	}
	v, err := r.ResolvePrivilege(ctx)
	if err != nil {
		return nil, err
	}
	if err := r.Log("stdout", "password "+v+"\n"); err != nil {
		return nil, err
	}
	if want, ok := r.Inputs["expect"].(string); ok && v != want {
		return nil, &sdk.Error{Code: sdk.CodeDenied, Reason: "SudoPasswordWrong", Message: "sudo refused the password"}
	}
	if err := r.PrivilegeAccepted(ctx); err != nil {
		return nil, err
	}
	return &sdk.Result{Outputs: map[string]any{"asked": true, "privilege": given}}, nil
}

// getObject reads the object inputs.object names and outputs its spec.
func getObject(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	o, _ := r.Inputs["object"].(map[string]any)
	ref := sdk.ObjectRef{}
	ref.APIVersion, _ = o["apiVersion"].(string)
	ref.Kind, _ = o["kind"].(string)
	ref.Name, _ = o["name"].(string)
	if r.Inputs["outside"] == true {
		return readOutside(ctx, ref, r.Inputs)
	}
	got, err := r.GetObject(ctx, ref)
	if err != nil {
		return nil, err
	}
	return &sdk.Result{Outputs: map[string]any{"name": got.Name(), "spec": got.Spec}}, nil
}

// readOutside reads objects outside any Run, as the behavior get says
// with outside: the object ref, or with inputs.list the objects of its
// kind, or with inputs.watch the next change of one after inputs.from.
func readOutside(ctx context.Context, ref sdk.ObjectRef, in map[string]any) (*sdk.Result, error) {
	switch {
	case in["list"] == true:
		got, rv, err := server.ListObjects(ctx, ref.APIVersion, ref.Kind)
		if err != nil {
			return refused(err)
		}
		names := []any{}
		for _, o := range got {
			names = append(names, o.Name())
		}
		return &sdk.Result{Outputs: map[string]any{"names": names, "resourceVersion": rv}}, nil
	case in["watch"] == true:
		from, _ := in["from"].(string)
		got, err := server.WatchObjects(ctx, ref.APIVersion, ref.Kind, from)
		if err != nil {
			return refused(err)
		}
		events := []any{}
		for _, e := range got.Events {
			events = append(events, map[string]any{"type": e.Type, "name": e.Object.Name(), "spec": e.Object.Spec})
		}
		return &sdk.Result{Outputs: map[string]any{"events": events, "resourceVersion": got.ResourceVersion}}, nil
	}
	got, err := server.GetObject(ctx, ref)
	if err != nil {
		return refused(err)
	}
	return &sdk.Result{Outputs: map[string]any{"name": got.Name(), "spec": got.Spec, "status": got.Status}}, nil
}

// giveValue does what the behavior source says.
func giveValue(r *sdk.Request) (*sdk.Result, error) {
	secret, _ := r.Inputs["secret"].(string)
	key, _ := r.Inputs["key"].(string)
	file, _ := r.Inputs["file"].(string)
	v, err := os.ReadFile(file) //nolint:gosec // the file the test names
	if err != nil {
		return nil, &sdk.Error{Code: sdk.CodeNotFound, Reason: "NoValue", Message: err.Error()}
	}
	if err := r.Log("stdout", "giving "+secret+"/"+key+": "+string(v)+"\n"); err != nil {
		return nil, err
	}
	return &sdk.Result{Outputs: map[string]any{"value": string(v)}}, nil
}

func toStrings(xs []any) []string {
	out := make([]string, 0, len(xs))
	for _, x := range xs {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

func writeStatus(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	st, _ := r.Inputs["status"].(map[string]any)
	if r.Inputs["bigOutput"] == true {
		st["outputs"] = map[string]any{"n": json.Number("9007199254740993")}
	}
	ref := r.Object.Ref()
	if o, ok := r.Inputs["object"].(map[string]any); ok {
		ref.APIVersion, _ = o["apiVersion"].(string)
		ref.Kind, _ = o["kind"].(string)
		ref.Name, _ = o["name"].(string)
	}
	rv, err := r.SetStatus(ctx, ref, st)
	if err != nil {
		return nil, err
	}
	return &sdk.Result{Outputs: map[string]any{"resourceVersion": rv}}, nil
}

func writeStale(ctx context.Context, old *sdk.Request) (*sdk.Result, error) {
	if old == nil {
		return nil, &sdk.Error{Code: sdk.CodeInvalidInput, Reason: "NoPreviousRun", Message: "no previous run"}
	}
	if _, err := old.SetStatus(ctx, old.Object.Ref(), map[string]any{}); err != nil {
		return nil, err
	}
	return &sdk.Result{}, nil
}

// waitFor succeeds once file exists.
// wait does what the behavior wait says.
func wait(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	file, _ := r.Inputs["file"].(string)
	if err := os.WriteFile(file+".started", nil, 0o600); err != nil {
		return nil, err
	}
	res, err := waitFor(ctx, file)
	if err != nil || r.Inputs["status"] == nil {
		return res, err
	}
	return writeStatus(ctx, r)
}

func waitFor(ctx context.Context, file string) (*sdk.Result, error) {
	for {
		if _, err := os.Stat(file); err == nil {
			return &sdk.Result{Outputs: map[string]any{"ok": true}}, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// what returns what r asks to do: inputs.do, or, for a Run without it,
// such as a converge, what spec.test of its object says, whose members
// then stand for the inputs of the same names.
func what(r *sdk.Request) string {
	if _, ok := r.Inputs["do"]; !ok {
		if t, ok := r.Object.Spec["test"].(map[string]any); ok {
			in := maps.Clone(t)
			for k, v := range r.Inputs {
				if _, set := in[k]; !set {
					in[k] = v
				}
			}
			r.Inputs = in
		}
	}
	do, _ := r.Inputs["do"].(string)
	return do
}

// resolveAll resolves the references of r.Inputs["refs"] and returns their
// values.
func resolveAll(ctx context.Context, r *sdk.Request) ([]string, error) {
	refs, _ := r.Inputs["refs"].([]any)
	var out []string
	for _, item := range refs {
		if path, ok := item.([]any); ok {
			item = r.Inputs
			for _, name := range path {
				m, _ := item.(map[string]any)
				item = m[fmt.Sprint(name)]
			}
		}
		ref, ok := sdk.SecretRefOf(item)
		if !ok {
			return nil, &sdk.Error{Code: sdk.CodeInvalidInput, Reason: "BadRef", Message: fmt.Sprintf("not a reference: %v", item)}
		}
		first := ""
		if len(out) > 0 {
			first = out[0]
		}
		fill := func(s string) string { return withLong(strings.ReplaceAll(s, "{v}", first)) }
		ref.Secret, ref.Key = fill(ref.Secret), fill(ref.Key)
		v, err := r.ResolveSecret(ctx, ref)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// withLong returns s with 15 MiB of text for {long}, which is made only for an s that has it.
func withLong(s string) string {
	if !strings.Contains(s, "{long}") {
		return s
	}
	return strings.ReplaceAll(s, "{long}", strings.Repeat("a", 15<<20))
}

// environment outputs the environment of the plugin and the workspace it
// was sent.
func environment(r *sdk.Request) *sdk.Result {
	env := map[string]any{}
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	return &sdk.Result{Outputs: map[string]any{"env": env, "workspace": r.Workspace}}
}

// useSecret does what the behaviors secret and stalesecret say; old is the
// previous Run this program served.
func useSecret(ctx context.Context, old, r *sdk.Request) (*sdk.Result, error) {
	if r.Inputs["do"] == "stalesecret" {
		return resolveStale(ctx, old, r)
	}
	if file, ok := r.Inputs["wait"].(string); ok && file != "" {
		if err := os.WriteFile(file+".started", nil, 0o600); err != nil {
			return nil, err
		}
		if _, err := waitFor(ctx, file); err != nil {
			return nil, err
		}
	}
	fill, err := resolveFill(ctx, r)
	if err != nil {
		return nil, err
	}
	if masks, ok := r.Inputs["mask"].([]any); ok {
		var list []string
		for _, m := range masks {
			s, _ := m.(string)
			list = append(list, fill(s))
		}
		if err := r.Mask(ctx, list...); err != nil {
			return nil, err
		}
	}
	if err := writeLog(r, fill); err != nil {
		return nil, err
	}
	if p, ok := r.Inputs["progress"].(string); ok {
		if err := r.Progress(fill(p), 50); err != nil {
			return nil, err
		}
	}
	if st, ok := r.Inputs["status"].(map[string]any); ok {
		if _, err := r.SetStatus(ctx, r.Object.Ref(), fillValue(st, fill).(map[string]any)); err != nil {
			return nil, err
		}
	}
	if ev, ok := r.Inputs["event"].(map[string]any); ok {
		if err := r.EmitEvent(ctx, fillValue(ev, fill).(map[string]any)); err != nil {
			return nil, err
		}
	}
	if msg, ok := r.Inputs["fail"].(string); ok {
		long := func(s string) string { return withLong(fill(s)) }
		return nil, &sdk.Error{Code: sdk.CodeInvalidInput, Reason: "FailedOnPurpose", Message: long(msg), Details: details(r, long, msg)}
	}
	out, _ := r.Inputs["outputs"].(map[string]any)
	if out == nil {
		return &sdk.Result{}, nil
	}
	return &sdk.Result{Outputs: fillValue(out, fill).(map[string]any)}, nil
}

// details returns the details of the error with which the behavior secret
// fails: inputs.details, or {"said": msg} without it.
func details(r *sdk.Request, fill func(string) string, msg string) any {
	if d, ok := r.Inputs["details"]; ok {
		return fillValue(d, fill)
	}
	return map[string]any{"said": fill(msg)}
}

// writeLog writes inputs.lines to stdout, each with a line end, and then
// inputs.chunks as they are, a byte at a time with inputs.bytewise.
func writeLog(r *sdk.Request, fill func(string) string) error {
	lines, _ := r.Inputs["lines"].([]any)
	for _, l := range lines {
		s, _ := l.(string)
		if err := r.Log("stdout", fill(s)+"\n"); err != nil {
			return err
		}
	}
	chunks, _ := r.Inputs["chunks"].([]any)
	for _, c := range chunks {
		s, _ := c.(string)
		s = fill(s)
		size := max(len(s), 1)
		if r.Inputs["bytewise"] == true {
			size = 1
		}
		for piece := range slices.Chunk([]byte(s), size) {
			if err := r.Log("stdout", string(piece)); err != nil {
				return err
			}
		}
	}
	return nil
}

// planSecret is the dry run of the behavior secret: it resolves
// inputs.refs and returns inputs.plan, or fails with inputs.fail as the
// message, filled as useSecret fills them.
func planSecret(ctx context.Context, r *sdk.Request) (sdk.Plan, error) {
	fill, err := resolveFill(ctx, r)
	if err != nil {
		return nil, err
	}
	if ev, ok := r.Inputs["event"].(map[string]any); ok {
		if err := r.EmitEvent(ctx, fillValue(ev, fill).(map[string]any)); err != nil {
			return nil, err
		}
	}
	lines, _ := r.Inputs["planLines"].([]any)
	for _, line := range lines {
		if err := r.Log("stdout", fill(fmt.Sprint(line))+"\n"); err != nil {
			return nil, err
		}
	}
	if msg, ok := r.Inputs["fail"].(string); ok {
		return nil, &sdk.Error{Code: sdk.CodeInvalidInput, Reason: "FailedOnPurpose", Message: fill(msg), Details: map[string]any{"said": fill(msg)}}
	}
	plan, _ := r.Inputs["plan"].(map[string]any)
	return sdk.Plan(fillValue(plan, fill).(map[string]any)), nil
}

// resolveFill resolves inputs.refs and returns what fills the strings of
// the behavior secret with the first value.
func resolveFill(ctx context.Context, r *sdk.Request) (func(string) string, error) {
	values, err := resolveAll(ctx, r)
	if err != nil {
		return nil, err
	}
	v := ""
	if len(values) > 0 {
		v = values[0]
	}
	quoted, _ := jsonv2.Marshal(v)
	return strings.NewReplacer(
		"{v}", v,
		"{b64}", base64.StdEncoding.EncodeToString([]byte(v)),
		"{b64raw}", base64.RawStdEncoding.EncodeToString([]byte(v)),
		"{url}", base64.URLEncoding.EncodeToString([]byte(v)),
		"{urlraw}", base64.RawURLEncoding.EncodeToString([]byte(v)),
		"{pct}", url.QueryEscape(v),
		"{json}", string(quoted[1:len(quoted)-1]),
		"{auth}", base64.StdEncoding.EncodeToString([]byte("user:"+v)),
		"{sum}", sum([]byte(strings.Join(values, " "))),
	).Replace, nil
}

// fillValue returns v with fill applied to every string, keys of objects
// included.
func fillValue(v any, fill func(string) string) any {
	switch x := v.(type) {
	case string:
		return fill(x)
	case map[string]any:
		out := map[string]any{}
		for k, e := range x {
			out[fill(k)] = fillValue(e, fill)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = fillValue(e, fill)
		}
		return out
	}
	return v
}

// resolveStale resolves the references of r with the runToken of old, the
// previous Run this program served.
func resolveStale(ctx context.Context, old, r *sdk.Request) (*sdk.Result, error) {
	if old == nil {
		return nil, &sdk.Error{Code: sdk.CodeInvalidInput, Reason: "NoPreviousRun", Message: "no previous run"}
	}
	old.Inputs = r.Inputs
	if _, err := resolveAll(ctx, old); err != nil {
		return nil, err
	}
	return &sdk.Result{}, nil
}

// succeed gives back inputs.outputs, or {ok: true}.
func succeed(r *sdk.Request) *sdk.Result {
	out, ok := r.Inputs["outputs"].(map[string]any)
	if !ok {
		out = map[string]any{"ok": true}
	}
	return &sdk.Result{Outputs: out}
}

// ask asks for the Input that inputs.input describes ({type, prompt,
// schema}) on the first attempt, and waits for it, or, with inputs.outputs,
// succeeds with those without its answer. On a later attempt it
// gives back what it got: the attempt, the idempotency key, the answers,
// and the value of a secret answer it resolves.
func ask(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	if len(r.Answers) == 0 {
		spec, _ := r.Inputs["input"].(map[string]any)
		typ, _ := spec["type"].(string)
		prompt, _ := spec["prompt"].(string)
		sch, _ := spec["schema"].(map[string]any)
		if m, ok := spec["mask"].(string); ok {
			if err := r.Mask(ctx, m); err != nil {
				return nil, err
			}
		}
		name, err := r.RequestInput(ctx, sdk.InputRequest{Type: typ, Prompt: prompt, Schema: sch})
		if err != nil {
			return nil, err
		}
		if _, ok := r.Inputs["outputs"]; ok {
			return succeed(r), nil
		}
		return nil, sdk.AwaitingInput(name)
	}
	out := map[string]any{
		"attempt": json.Number(fmt.Sprint(r.Attempt)), "key": r.IdempotencyKey, "answers": r.Answers,
	}
	for _, v := range r.Answers {
		if ref, ok := sdk.SecretRefOf(v); ok {
			val, err := r.ResolveSecret(ctx, ref)
			if err != nil {
				return nil, err
			}
			out["resolvedLength"] = json.Number(fmt.Sprint(len(val)))
		}
	}
	return &sdk.Result{Outputs: out}, nil
}

// hangPlan writes the file inputs.file plus ".started", and then plans until it is
// cancelled.
func hangPlan(ctx context.Context, r *sdk.Request) error {
	if file, ok := r.Inputs["file"].(string); ok {
		if err := os.WriteFile(file+".started", nil, 0o600); err != nil {
			return err
		}
	}
	<-ctx.Done()
	return ctx.Err()
}

// planSaved returns the plan of savedplan: the content of inputs.file as
// its planRef, and the content of inputs.blob as a sensitive blob.
func planSaved(ctx context.Context, r *sdk.Request) (sdk.Plan, error) {
	if wait, ok := r.Inputs["wait"].(string); ok {
		if err := os.WriteFile(wait+".started", nil, 0o600); err != nil {
			return nil, err
		}
		// It plans on even when cancelled.
		if _, err := waitFor(context.WithoutCancel(ctx), wait); err != nil {
			return nil, err
		}
	}
	if mask, ok := r.Inputs["mask"].(string); ok {
		if err := r.Mask(ctx, mask); err != nil {
			return nil, err
		}
	}
	file, _ := r.Inputs["file"].(string)
	content, err := os.ReadFile(file) //nolint:gosec // the file the test names
	if err != nil {
		return nil, err
	}
	plan := sdk.Plan{
		"changes": []any{map[string]any{"target": "widgets/w", "op": "update", "summary": "run the saved plan"}},
		"planRef": sdk.PlanRef(content),
	}
	if blob, ok := r.Inputs["blob"].(string); ok {
		b, err := os.ReadFile(blob) //nolint:gosec // the file the test names
		if err != nil {
			return nil, err
		}
		plan["blobs"] = []any{sdk.PlanBlob(b, true)}
	}
	if plain, ok := r.Inputs["plain"].(string); ok {
		blobs, _ := plan["blobs"].([]any)
		plan["blobs"] = append(blobs, sdk.PlanBlob([]byte(plain), false))
	}
	if r.ApprovedPlan != "" {
		plan["warnings"] = []any{"got approvedPlan " + r.ApprovedPlan}
	}
	return plan, nil
}

// runSaved runs the plan approved for r, as savedplan says.
func runSaved(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	if r.ApprovedPlan == "" {
		return nil, &sdk.Error{Code: sdk.CodeInvalidInput, Reason: "NoApprovedPlan", Message: "no approved plan"}
	}
	approved, err := r.ReadBlob(ctx, r.ApprovedPlan)
	if err != nil {
		return nil, err
	}
	file, _ := r.Inputs["file"].(string)
	now, err := os.ReadFile(file) //nolint:gosec // the file the test names
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(now, approved) {
		return nil, &sdk.Error{Code: sdk.CodeStale, Reason: "PlanChanged", Message: "the plan changed since it was approved"}
	}
	sum := sha256.Sum256(approved)
	out := map[string]any{"sha256": hex.EncodeToString(sum[:]), "digest": r.ApprovedPlan}
	if tell, ok := r.Inputs["tell"].(string); ok {
		if err := r.Log("stdout", string(approved)+"\n"); err != nil {
			return nil, err
		}
		if tell == "fail" {
			return nil, &sdk.Error{Code: sdk.CodeInvalidInput, Reason: "FailedOnPurpose", Message: string(approved)}
		}
		out["plan"] = string(approved)
	}
	if d, ok := r.Inputs["digest"].(string); ok {
		code := 0
		if _, err := r.ReadBlob(ctx, d); err != nil {
			e, ok := errors.AsType[*sdk.Error](err)
			if !ok {
				return nil, err
			}
			code = e.Code
		}
		out["read"] = json.Number(fmt.Sprint(code))
	}
	return &sdk.Result{Outputs: out}, nil
}
