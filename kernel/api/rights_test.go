package api_test

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gocmp "github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/rbac"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

const machineKind = machineGroup + "/Machine"

const devMachines = `object.metadata.labels[?'env'].orValue('') != 'prod'`

// newServeEnv is the API of a server whose workspace was applied: siti is an
// owner, and budi has the Role dev, whose rules are rules. It holds the
// Machines dev and prod, whose label env has their name.
func newServeEnv(t *testing.T, rules ...string) *env {
	t.Helper()
	e := newEnv(t)
	doc := files()["up1x.yaml"] + "---\napiVersion: up1x.dev/v1alpha1\nkind: Role\nmetadata: { name: dev }\nspec: { rules: [" + strings.Join(rules, ", ") + "] }\n" +
		"---\napiVersion: up1x.dev/v1alpha1\nkind: RoleBinding\nmetadata: { name: dev }\nspec: { role: dev, subjects: [\"user:budi\", \"agent:budi\"] }\n" +
		"---\napiVersion: up1x.dev/v1alpha1\nkind: RoleBinding\nmetadata: { name: owners }\nspec: { role: owner, subjects: [\"user:siti\"] }\n"
	if err := os.WriteFile(filepath.Join(e.dir, "up1x.yaml"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	e.applyWorkspace()
	var objs []object.Object
	for _, name := range []string{"dev", "prod"} {
		m := machine(name)
		m.Metadata.Labels = map[string]string{"env": name}
		objs = append(objs, m)
	}
	e.connect("cli").must(api.MethodApply, api.ApplyParams{Objects: objs, SaveOnly: true}, nil)
	e.server.Serve = true
	e.serve.Store(true)
	return e
}

func rights(verbs, more string) string {
	return "{ kinds: [\"" + machineKind + "\"], verbs: [" + verbs + "]" + more + " }"
}

func when(src string) string { return ", when: \"" + src + "\"" }

// as calls method with params as p, and reads its result into result.
func (e *env) as(p principal.Principal, method string, params, result any) error {
	e.t.Helper()
	b, err := jsonv2.Marshal(params)
	if err != nil {
		e.t.Fatal(err)
	}
	c := api.Caller{Principal: p, Surface: principal.CLI, Notify: func(context.Context, string, any) error { return nil }}
	res, err := e.server.Handle(e.t.Context(), c, method, b)
	if err != nil || result == nil {
		return err
	}
	if b, err = jsonv2.Marshal(res); err != nil {
		e.t.Fatal(err)
	}
	if err := value.Unmarshal(b, result); err != nil {
		e.t.Fatal(err)
	}
	return nil
}

func (e *env) mustAs(p principal.Principal, method string, params, result any) {
	e.t.Helper()
	if err := e.as(p, method, params, result); err != nil {
		e.t.Fatalf("%s as %s: %v", method, p, err)
	}
}

// refuses checks that method is refused to p for want of a right.
func (e *env) refuses(p principal.Principal, method string, params any) string {
	e.t.Helper()
	err := e.as(p, method, params, nil)
	if code(err) != jsonrpc.CodeDenied || reason(err) != rbac.ReasonForbidden {
		e.t.Errorf("%s as %s with %+v = %v, want Denied %s", method, p, params, err, rbac.ReasonForbidden)
		return ""
	}
	return err.Error()
}

var (
	budi  = principal.User("budi")
	siti  = principal.User("siti")
	eve   = principal.User("eve")
	budiA = principal.Agent("budi")
)

func ref(name string) api.Ref { return api.Ref{APIVersion: machineAPI, Kind: "Machine", Name: name} }

// apiMethods returns the methods that the source of the package declares.
func apiMethods(t *testing.T) []string {
	t.Helper()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, name := range names {
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if v, ok := n.(*ast.ValueSpec); ok && strings.HasPrefix(v.Names[0].Name, "Method") {
				s, err := strconv.Unquote(v.Values[0].(*ast.BasicLit).Value)
				if err != nil {
					t.Fatal(err)
				}
				out = append(out, s)
			}
			return true
		})
	}
	return slices.DeleteFunc(out, func(m string) bool { return m == api.MethodHello || m == api.MethodWatchEvent })
}

// TestEveryMethodIsJudgedOnAServer fails for a method that is added without
// saying who may call it, and for one that someone without a right gets an
// answer from.
func TestEveryMethodIsJudgedOnAServer(t *testing.T) {
	e := newServeEnv(t, rights("get", ""))
	r := render.ObjectRef{APIVersion: machineAPI, Kind: "Machine", Name: "dev"}
	params := map[string]any{
		api.MethodGet:            api.GetParams{Ref: ref("dev")},
		api.MethodList:           api.ListParams{APIVersion: machineAPI, Kind: "Machine"},
		api.MethodWatch:          api.WatchParams{APIVersion: machineAPI, Kind: "Machine"},
		api.MethodApply:          api.ApplyParams{Objects: []object.Object{machine("dev")}, DryRun: true},
		api.MethodRevert:         api.RevertParams{Ref: ref("dev"), Revision: 1},
		api.MethodDelete:         api.DeleteParams{Targets: []render.ObjectRef{r}, DryRun: true},
		api.MethodAdopt:          api.AdoptParams{Targets: []render.ObjectRef{r}},
		api.MethodRun:            api.RunParams{Target: ref("dev"), Action: "run", DryRun: true},
		api.MethodAnswer:         api.AnswerParams{Input: "none-0", Value: "approve"},
		api.MethodCancel:         api.CancelParams{Run: "none"},
		api.MethodApplyWorkspace: api.ApplyWorkspaceParams{DryRun: true},
		api.MethodUpdateLock:     api.UpdateLockParams{DryRun: true},
		api.MethodTrust:          api.TrustParams{},
		api.MethodDiscover:       struct{}{},
		api.MethodSchema:         api.SchemaParams{APIVersion: machineAPI, Kind: "Machine"},
		api.MethodExplain:        api.ExplainParams{APIVersion: machineAPI, Kind: "Machine"},
		api.MethodFilesSchema:    struct{}{},
		api.MethodExpand:         api.ExpandParams{},
		api.MethodCheck:          api.CheckParams{},
		api.MethodSetSecretValue: api.SetSecretValueParams{Name: "token", Value: "x"},
		api.MethodSudoRules:      struct{}{},
		api.MethodBackup:         api.BackupParams{Path: filepath.Join(t.TempDir(), "backup.db")},
		api.MethodAudit:          api.AuditParams{},
	}
	known := api.Rights()
	for _, m := range apiMethods(t) {
		if _, ok := known[m]; !ok {
			t.Errorf("%s says nothing of who may call it on a server: add it to rights", m)
		}
		p, ok := params[m]
		if !ok {
			t.Errorf("%s has no params here: add some that it answers on a local kernel", m)
			continue
		}
		e.refuses(eve, m, p)
		if m == api.MethodWatch {
			continue
		}
		if err := e.as(siti, m, p, nil); reason(err) == rbac.ReasonForbidden {
			t.Errorf("%s is refused to an owner: %v", m, err)
		}
	}
	// One that nobody listed is closed.
	e.refuses(budi, "api/unheardOf", struct{}{})
}

func TestADeployerRunsAnActionOnWhatIsNotProductionOnly(t *testing.T) {
	e := newServeEnv(t, rights("get, list, watch, apply, delete, run, approve, cancel", ", actions: [run, apply]"+when(devMachines)))
	var res api.RunResult
	e.mustAs(budi, api.MethodRun, api.RunParams{Target: ref("dev"), Action: "run"}, &res)
	c := e.await(res.Run.Metadata.Name, kinds.PhaseSucceeded)
	if c.Spec.Principal != "user:budi" {
		t.Errorf("principal = %s, want user:budi", c.Spec.Principal)
	}
	said := e.refuses(budi, api.MethodRun, api.RunParams{Target: ref("prod"), Action: "run"})
	if missing := e.refuses(budi, api.MethodRun, api.RunParams{Target: ref("nobody"), Action: "run"}); strings.ReplaceAll(missing, "nobody", "prod") != said {
		t.Errorf("the refusals tell which object exists: %q and %q", said, missing)
	}
	e.refuses(budi, api.MethodRun, api.RunParams{Target: ref("dev"), Action: "risky"})
	e.refuses(eve, api.MethodRun, api.RunParams{Target: ref("dev"), Action: "run"})
	// A retry is judged as the Run it retries.
	e.refuses(eve, api.MethodRun, api.RunParams{RetryOf: res.Run.Metadata.Name})
	if err := e.as(budi, api.MethodRun, api.RunParams{RetryOf: res.Run.Metadata.Name}, nil); code(err) == jsonrpc.CodeDenied {
		t.Errorf("a retry by who may run the action: %v", err)
	}
}

func TestALocalKernelIgnoresRoles(t *testing.T) {
	e := newServeEnv(t)
	e.server.Serve = false
	e.serve.Store(false)
	c := e.connect("cli")
	c.must(api.MethodGet, api.GetParams{Ref: ref("prod")}, nil)
	var res api.RunResult
	c.must(api.MethodRun, api.RunParams{Target: ref("prod"), Action: "run"}, &res)
	e.await(res.Run.Metadata.Name, kinds.PhaseSucceeded)
}

func TestReadsGiveOnlyWhatTheCallerMaySee(t *testing.T) {
	e := newServeEnv(t, rights("get, list, watch", when(devMachines)))
	names := func(l api.List) []string {
		out := []string{}
		for _, o := range l.Items {
			out = append(out, o.Metadata.Name)
		}
		return out
	}
	var l api.List
	e.mustAs(budi, api.MethodList, api.ListParams{APIVersion: machineAPI, Kind: "Machine"}, &l)
	if diff := gocmp.Diff([]string{"dev"}, names(l)); diff != "" {
		t.Errorf("list (-want +got):\n%s", diff)
	}
	e.refuses(budi, api.MethodList, api.ListParams{APIVersion: kinds.APIVersion, Kind: kinds.Secret})
	for _, sub := range []string{"", api.SubStatus, api.SubRendered, api.SubRuns, api.SubHistory} {
		e.mustAs(budi, api.MethodGet, api.GetParams{Ref: ref("dev"), Subresource: sub}, nil)
		for _, name := range []string{"prod", "nobody"} {
			e.refuses(budi, api.MethodGet, api.GetParams{Ref: ref(name), Subresource: sub})
		}
	}
}

func TestWhoMayReadTheTargetReadsItsRunsAndNobodyElse(t *testing.T) {
	const runKinds = "{ kinds: [\"up1x.dev/Run\", \"up1x.dev/Input\"], verbs: [get, list, watch, delete, cancel] }"
	readers := map[string][]string{
		"by the target":   {rights("get, list, watch", when(devMachines))},
		"by its own kind": {runKinds},
	}
	for name, rules := range readers {
		t.Run(name, func(t *testing.T) {
			e := newServeEnv(t, rules...)
			made := map[string]string{}
			for _, target := range []string{"dev", "prod"} {
				var res api.RunResult
				e.mustAs(siti, api.MethodRun, api.RunParams{Target: ref(target), Action: "risky"}, &res)
				made[target] = res.Run.Metadata.Name
				e.await(made[target], kinds.PhaseAwaitingInput)
			}
			sees := name == "by the target"
			var said []string
			for _, target := range []string{"dev", "prod", "nobody"} {
				run := cmp.Or(made[target], "none")
				for _, p := range []api.GetParams{
					{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: run},
					{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: run, Subresource: api.SubLogs},
					{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: run, Subresource: api.SubInput},
					{APIVersion: kinds.APIVersion, Kind: kinds.Input, Name: run + "-0"},
				} {
					if sees && target == "dev" {
						e.mustAs(budi, api.MethodGet, p, nil)
						continue
					}
					said = append(said, strings.ReplaceAll(e.refuses(budi, api.MethodGet, p), run, "it"))
				}
			}
			if n := len(said); !slices.Equal(said[n-4:], said[n-8:n-4]) {
				t.Errorf("the refusals tell a Run that exists from one that does not: %q", said)
			}
			for _, kind := range []string{kinds.Run, kinds.Input} {
				p := api.ListParams{APIVersion: kinds.APIVersion, Kind: kind}
				if !sees {
					e.refuses(budi, api.MethodList, p)
					e.refuses(budi, api.MethodWatch, api.WatchParams{APIVersion: kinds.APIVersion, Kind: kind})
					continue
				}
				var l api.List
				e.mustAs(budi, api.MethodList, p, &l)
				if len(l.Items) != 1 || !strings.HasPrefix(l.Items[0].Metadata.Name, made["dev"]) {
					t.Errorf("list of %s gives %d objects, want the one of dev", kind, len(l.Items))
				}
			}
			if !sees {
				return
			}
			var runs []object.Object
			e.mustAs(budi, api.MethodGet, api.GetParams{Ref: ref("dev"), Subresource: api.SubRuns}, &runs)
			if len(runs) != 1 {
				t.Errorf("budi sees %d Runs of dev, want 1", len(runs))
			}
		})
	}
}

func TestWhatAnEphemeralRunWritesIsReadByWhoMayReadTheRun(t *testing.T) {
	e := newServeEnv(t, rights("get", when(devMachines)))
	for _, target := range []string{"dev", "prod"} {
		var res api.RunResult
		e.mustAs(siti, api.MethodRun, api.RunParams{Target: ref(target), Action: "quiet", Inputs: map[string]any{"do": "log", "lines": []any{"one"}}}, &res)
		run := res.Run.Metadata.Name
		e.await(run, kinds.PhaseSucceeded)
		p := api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: run, Subresource: api.SubLogs}
		if target == "prod" {
			e.refuses(budi, api.MethodGet, p)
			continue
		}
		var logs api.Logs
		e.mustAs(budi, api.MethodGet, p, &logs)
		if !logs.Ended || !slices.ContainsFunc(logs.Entries, func(l api.LogEntry) bool { return l.Stream == "stdout" && l.Data == "one\n" }) {
			t.Errorf("logs of the ephemeral Run = %+v, want the line, ended", logs)
		}
		// The page after the last holds nothing twice.
		p.After = logs.Next
		if e.mustAs(budi, api.MethodGet, p, &logs); len(logs.Entries) != 0 || !logs.Ended {
			t.Errorf("logs after the last entry = %+v, want none, ended", logs)
		}
	}
}

func TestARunWhoseTargetIsGoneIsReadByARuleWithoutAWhen(t *testing.T) {
	for name, more := range map[string]string{"with a when": when(devMachines), "without": ""} {
		t.Run(name, func(t *testing.T) {
			e := newServeEnv(t, rights("get, list", more))
			var made api.RunResult
			e.mustAs(siti, api.MethodRun, api.RunParams{Target: ref("dev"), Action: "run"}, &made)
			e.await(made.Run.Metadata.Name, kinds.PhaseSucceeded)
			rec, err := e.store.Get(t.Context(), object.Key{APIVersion: machineAPI, Kind: "Machine", Namespace: "default", Name: "dev"})
			if err != nil {
				t.Fatal(err)
			}
			if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
				return tx.Delete(t.Context(), rec.Object.Key(), rec.Object.Metadata.ResourceVersion)
			}); err != nil {
				t.Fatal(err)
			}
			// Another object of that name is not the target.
			e.mustAs(siti, api.MethodApply, api.ApplyParams{Objects: []object.Object{machine("dev")}, SaveOnly: true}, nil)
			p := api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: made.Run.Metadata.Name}
			if more != "" {
				e.refuses(budi, api.MethodGet, p)
				return
			}
			e.mustAs(budi, api.MethodGet, p, nil)
		})
	}
}

func TestKindsAreToldToEveryoneWithARoleBinding(t *testing.T) {
	e := newServeEnv(t)
	for m, p := range map[string]any{
		api.MethodDiscover: struct{}{},
		api.MethodSchema:   api.SchemaParams{APIVersion: machineAPI, Kind: "Machine"},
		api.MethodExplain:  api.ExplainParams{APIVersion: machineAPI, Kind: "Machine"},
	} {
		e.mustAs(budi, m, p, nil)
		e.mustAs(budiA, m, p, nil)
		e.refuses(eve, m, p)
	}
	e.refuses(budi, api.MethodExpand, api.ExpandParams{})
}

func TestALabelIsNotChangedToGetPastAWhen(t *testing.T) {
	e := newServeEnv(t, rights("get, apply, run", when(devMachines)))
	m := machine("prod")
	m.Metadata.Labels = map[string]string{"env": "dev"}
	key := object.Key{APIVersion: machineAPI, Kind: "Machine", Namespace: "default", Name: "prod"}
	before, err := e.store.Get(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []api.ApplyParams{{}, {Force: true}, {FieldManager: "web", Force: true}} {
		p.Objects = []object.Object{m}
		e.refuses(budi, api.MethodApply, p)
	}
	after, err := e.store.Get(t.Context(), key)
	if err != nil || after.Object.Metadata.ResourceVersion != before.Object.Metadata.ResourceVersion {
		t.Errorf("a refused apply changed the object (%v)", err)
	}
	e.refuses(budi, api.MethodRun, api.RunParams{Target: ref("prod"), Action: "run"})
}

func TestAWatchGivesOnlyTheChangesTheCallerMaySee(t *testing.T) {
	e := newServeEnv(t, rights("watch", when(devMachines)))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	got := make(chan api.WatchEvent, 100)
	params, err := jsonv2.Marshal(api.WatchParams{ResourceVersion: "1"})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := e.server.Handle(ctx, api.Caller{Principal: budi, Surface: principal.CLI, Notify: func(_ context.Context, _ string, p any) error {
			got <- p.(api.WatchEvent)
			return nil
		}}, api.MethodWatch, jsontext.Value(params))
		done <- err
	}()
	next := func() string {
		select {
		case ev := <-got:
			if ev.Object == nil {
				t.Errorf("event of %v without its object", ev.Key)
			}
			return ev.Key.Kind + "/" + ev.Key.Name
		case <-time.After(10 * time.Second):
			t.Fatal("no event")
			return ""
		}
	}
	if k := next(); k != "Machine/dev" {
		t.Errorf("the first change budi sees is of %s, want Machine/dev", k)
	}
	for _, name := range []string{"prod", "dev"} {
		m := machine(name)
		m.Spec["size"] = int64(2)
		m.Metadata.Labels = map[string]string{"env": name}
		e.mustAs(siti, api.MethodApply, api.ApplyParams{Objects: []object.Object{m}, SaveOnly: true}, nil)
	}
	// What happens to a Run is a change of its target's reader alone.
	for _, name := range []string{"prod", "dev"} {
		e.mustAs(siti, api.MethodRun, api.RunParams{Target: ref(name), Action: "risky"}, nil)
	}
	if k := next(); k != "Machine/dev" {
		t.Errorf("the next change budi sees is of %s, want Machine/dev", k)
	}
	k := next()
	name := strings.TrimPrefix(k, "Run/")
	if name == k || e.runOf(name).Spec.Target.Name != "dev" {
		t.Errorf("the next change budi sees is of %s, want the Run on dev", k)
	}
	cancel()
	if err := <-done; code(err) != jsonrpc.CodeTimeout {
		t.Errorf("the watch ended with %v, want the end of its context", err)
	}
}

func TestAnswersAndCancelsAreJudgedByTheTargetOfTheRun(t *testing.T) {
	e := newServeEnv(t, rights("approve, cancel", when(devMachines)))
	wait := func(target string) (runName, input string) {
		var res api.RunResult
		e.mustAs(siti, api.MethodRun, api.RunParams{Target: ref(target), Action: "risky"}, &res)
		c := e.await(res.Run.Metadata.Name, kinds.PhaseAwaitingInput)
		return res.Run.Metadata.Name, c.Status.Obligations[0].Input
	}
	devRun, devInput := wait("dev")
	prodRun, prodInput := wait("prod")
	e.refuses(eve, api.MethodAnswer, api.AnswerParams{Input: devInput, Value: "approve"})
	e.refuses(budi, api.MethodAnswer, api.AnswerParams{Input: prodInput, Value: "reject"})
	e.refuses(budi, api.MethodAnswer, api.AnswerParams{Input: "none-0", Value: "approve"})
	e.refuses(budi, api.MethodCancel, api.CancelParams{Run: prodRun})
	e.refuses(budi, api.MethodCancel, api.CancelParams{Run: "none"})
	// The right alone does not approve what asks for an owner.
	if err := e.as(budi, api.MethodAnswer, api.AnswerParams{Input: devInput, Value: "approve"}, nil); reason(err) != run.ReasonNotAsked {
		t.Errorf("budi approves what asks for an owner: %v, want %s", err, run.ReasonNotAsked)
	}
	e.mustAs(budi, api.MethodCancel, api.CancelParams{Run: devRun}, nil)
	e.mustAs(siti, api.MethodAnswer, api.AnswerParams{Input: prodInput, Value: "approve"}, nil)
	e.await(prodRun, kinds.PhaseSucceeded)
}

func TestTheRunOfAnIdempotencyKeyNeedsGetOnIt(t *testing.T) {
	for name, tt := range map[string]struct {
		rules []string
		seen  bool
	}{
		"without get": {[]string{rights("run", "")}, false},
		"with get":    {[]string{rights("run", ""), rights("get", "")}, true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newServeEnv(t, tt.rules...)
			p := api.RunParams{Target: ref("dev"), Action: "run", IdempotencyKey: "k"}
			var first, again api.RunResult
			e.mustAs(budi, api.MethodRun, p, &first)
			e.await(first.Run.Metadata.Name, kinds.PhaseSucceeded)
			if !tt.seen {
				e.refuses(budi, api.MethodRun, p)
				return
			}
			e.mustAs(budi, api.MethodRun, p, &again)
			if !again.Existing || again.Run.Metadata.Name != first.Run.Metadata.Name {
				t.Errorf("the second call gave %+v, want the Run of the first", again)
			}
		})
	}
}

func TestARefusedApplyStoresNothingAndAnAgentHasItsOwnRights(t *testing.T) {
	e := newServeEnv(t, rights("apply", when(devMachines+" && principal.type == 'user'")))
	e.refuses(budiA, api.MethodApply, api.ApplyParams{Objects: []object.Object{machine("web")}})
	if _, err := e.store.Get(t.Context(), object.Key{APIVersion: machineAPI, Kind: "Machine", Namespace: "default", Name: "web"}); err == nil {
		t.Error("a refused apply stored its object")
	}
	var res apply.Result
	e.mustAs(budi, api.MethodApply, api.ApplyParams{Objects: []object.Object{machine("web")}}, &res)
	// The right to apply an object is the right to converge it.
	e.await(res.Runs[0], kinds.PhaseSucceeded)
}

func TestTheMethodsOfTheProcessAreForOwnersOnAServer(t *testing.T) {
	e := newServeEnv(t)
	defer api.SetPeer(os.Getuid())()
	extra := jsonrpc.HandlerFunc(func(context.Context, string, jsontext.Value) (any, error) { return struct{}{}, nil })
	for user, want := range map[string]string{"budi": rbac.ReasonForbidden, "siti": ""} {
		server, near := net.Pipe()
		conn, err := e.server.Accept(server, user, extra, jsonrpc.Options{})
		if err != nil {
			t.Fatal(err)
		}
		client := jsonrpc.New(near, near, jsonrpc.Options{Closer: near})
		go func() { _ = conn.Serve(context.WithoutCancel(t.Context())) }()
		go func() { _ = client.Serve(context.WithoutCancel(t.Context())) }()
		if err := client.Call(t.Context(), "kernel/status", struct{}{}, nil); reason(err) != "HelloFirst" {
			t.Errorf("%s before hello: %v, want HelloFirst", user, err)
		}
		if err := client.Call(t.Context(), api.MethodHello, api.HelloParams{Surface: "cli"}, nil); err != nil {
			t.Fatal(err)
		}
		if err := client.Call(t.Context(), "kernel/shutdown", struct{}{}, nil); reason(err) != want {
			t.Errorf("%s asks the kernel to stop: %v, want the reason %q", user, err, want)
		}
		_ = near.Close()
	}
}

func TestAnOwnerAppliesTheWorkspaceOfAServerForItself(t *testing.T) {
	e := newServeEnv(t)
	doc, err := os.ReadFile(filepath.Join(e.dir, "up1x.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	// The apply that takes the Role of its owner away is judged by those
	// before it.
	kept := strings.ReplaceAll(string(doc), "user:siti", "user:ani")
	if err := os.WriteFile(filepath.Join(e.dir, "up1x.yaml"), []byte(kept+"---\napiVersion: machines.example.com/v1\nkind: Machine\nmetadata: { name: root }\nspec: { size: 1 }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.server.Workspace.Serve = true
	e.mustAs(siti, api.MethodApplyWorkspace, api.ApplyWorkspaceParams{SaveOnly: true}, nil)
	e.refuses(siti, api.MethodApplyWorkspace, api.ApplyWorkspaceParams{SaveOnly: true})
	revs, err := e.store.Revisions(t.Context(), object.Key{APIVersion: machineAPI, Kind: "Machine", Namespace: "default", Name: "root"})
	if err != nil || len(revs) != 1 || revs[0].Author.Principal != "user:siti" {
		t.Errorf("revisions = %+v (%v), want one by user:siti", revs, err)
	}
}

func TestARunIsNotReadByRunningOrCancellingIt(t *testing.T) {
	e := newServeEnv(t, rights("run, cancel", ""))
	nameOnly := func(what string, o object.Object) {
		t.Helper()
		if o.Metadata.Name == "" || o.Spec != nil || o.Status != nil || o.Metadata.Labels != nil {
			t.Errorf("%s gives %+v, want the name of the Run alone", what, o)
		}
	}
	var theirs, res api.RunResult
	e.mustAs(siti, api.MethodRun, api.RunParams{Target: ref("dev"), Action: "run", Inputs: map[string]any{"do": "fail"}}, &theirs)
	e.await(theirs.Run.Metadata.Name, kinds.PhaseFailed)
	e.mustAs(budi, api.MethodRun, api.RunParams{RetryOf: theirs.Run.Metadata.Name}, &res)
	nameOnly("a retry", res.Run)
	var waits api.RunResult
	e.mustAs(siti, api.MethodRun, api.RunParams{Target: ref("dev"), Action: "risky"}, &waits)
	e.await(waits.Run.Metadata.Name, kinds.PhaseAwaitingInput)
	e.mustAs(budi, api.MethodCancel, api.CancelParams{Run: waits.Run.Metadata.Name}, &res)
	nameOnly("a cancel", res.Run)
	e.mustAs(siti, api.MethodRun, api.RunParams{Target: ref("dev"), Action: "risky"}, &waits)
	e.await(waits.Run.Metadata.Name, kinds.PhaseAwaitingInput)
	e.mustAs(siti, api.MethodCancel, api.CancelParams{Run: waits.Run.Metadata.Name}, &res)
	if res.Run.Spec == nil {
		t.Error("a cancel by who may read the Run gives none of it")
	}
}

func TestOnlyWhoAskedForARunApprovesItForThemselves(t *testing.T) {
	e := newServeEnv(t, rights("run", ""))
	for _, p := range []principal.Principal{budi, siti} {
		var res api.RunResult
		e.mustAs(p, api.MethodRun, api.RunParams{Target: ref("dev"), Action: "risky"}, &res)
		name := res.Run.Metadata.Name
		input := e.await(name, kinds.PhaseAwaitingInput).Status.Obligations[0].Input
		e.mustAs(siti, api.MethodAnswer, api.AnswerParams{Input: input, Value: "approve"}, nil)
		var in kinds.InputStatus
		rec, err := e.store.Get(t.Context(), object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Input, Namespace: "default", Name: input})
		if err != nil {
			t.Fatal(err)
		}
		if err := value.UnmarshalValue(rec.Object.Status, &in); err != nil {
			t.Fatal(err)
		}
		if got, want := in.Answers[0].SelfApproved, p == siti; got != want {
			t.Errorf("siti approves the Run of %s: selfApproved %t, want %t", p, got, want)
		}
		var audit api.Audit
		e.mustAs(siti, api.MethodAudit, api.AuditParams{Run: name}, &audit)
		if got, want := strings.Contains(fmt.Sprint(audit.Entries), `"selfApproved":true`), p == siti; got != want {
			t.Errorf("the audit log of the Run of %s has selfApproved %t, want %t", p, got, want)
		}
	}
}

// newApprovalEnv is newServeEnv whose workspace siti applied again on the
// server, with docs after the files, so that the profile is serve though the
// files name none. finance holds siti and ani, eve and ani have the Role dev
// too, and joko is another owner.
func newApprovalEnv(t *testing.T, rule, docs string) *env {
	t.Helper()
	e := newServeEnv(t, rule)
	name := filepath.Join(e.dir, "up1x.yaml")
	doc, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(doc), "\n---", "\ngroups: { finance: [\"user:siti\", \"user:ani\"] }\n---", 1) +
		"---\napiVersion: up1x.dev/v1alpha1\nkind: RoleBinding\nmetadata: { name: more }\nspec: { role: dev, subjects: [\"user:eve\", \"user:ani\"] }\n" +
		"---\napiVersion: up1x.dev/v1alpha1\nkind: RoleBinding\nmetadata: { name: joko }\nspec: { role: owner, subjects: [\"user:joko\"] }\n" + docs
	if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	e.server.Workspace.Serve = true
	e.mustAs(siti, api.MethodApplyWorkspace, api.ApplyWorkspaceParams{SaveOnly: true}, nil)
	return e
}

// declared is a Machine that the files declare, which alone an allow frees.
const declared = "---\napiVersion: machines.example.com/v1\nkind: Machine\nmetadata: { name: root }\nspec: { size: 1 }\n"

// approvalPolicy is a Policy named name for the Machines.
func approvalPolicy(name, match, decision string) string {
	return "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: " + name + " }\nspec: { match: { kinds: [\"" + machineKind + "\"], " + match + " }, " + decision + " }\n"
}

// asks runs action on the Machine named target as p, and returns the Run and
// the Inputs that it waits for.
func (e *env) asks(p principal.Principal, target, action string, inputs int) (string, []string) {
	e.t.Helper()
	var res api.RunResult
	e.mustAs(p, api.MethodRun, api.RunParams{Target: ref(target), Action: action}, &res)
	name := res.Run.Metadata.Name
	var out []string
	for _, o := range e.await(name, kinds.PhaseAwaitingInput).Status.Obligations {
		out = append(out, o.Input)
	}
	if len(out) != inputs {
		e.t.Fatalf("%s of %s waits for %v, want %d Inputs", action, p, out, inputs)
	}
	return name, out
}

// notApproved checks that the approval of input by p is refused with reason
// why, and that the Run named name goes on waiting.
func (e *env) notApproved(p principal.Principal, name, input, why string) {
	e.t.Helper()
	if err := e.as(p, api.MethodAnswer, api.AnswerParams{Input: input, Value: "approve"}, nil); reason(err) != why {
		e.t.Errorf("%s approves %s: %v, want %s", p, input, err, why)
	}
	if got := e.runOf(name).Status.Phase; got != kinds.PhaseAwaitingInput {
		e.t.Errorf("the Run is %s after a refused approval, want AwaitingInput", got)
	}
}

func (e *env) approves(p principal.Principal, input string) {
	e.t.Helper()
	e.mustAs(p, api.MethodAnswer, api.AnswerParams{Input: input, Value: "approve"}, nil)
}

var (
	ani  = principal.User("ani")
	joko = principal.User("joko")
)

func TestAnIrreversibleRunOnAServerNeedsAnotherOwner(t *testing.T) {
	e := newApprovalEnv(t, rights("run, approve, get", ""), "")
	name, in := e.asks(siti, "dev", "risky", 1)
	rec, err := e.store.Get(t.Context(), object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Input, Namespace: "default", Name: in[0]})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Object.Spec["plan"] == nil || rec.Object.Spec["selfApprove"] != false {
		t.Errorf("the Input is %+v, want a plan and selfApprove false", rec.Object.Spec)
	}
	e.notApproved(siti, name, in[0], run.ReasonSelfApproval)
	e.notApproved(ani, name, in[0], run.ReasonNotAsked)
	e.approves(joko, in[0])
	e.await(name, kinds.PhaseSucceeded)
}

func TestAQuorumOnAServerCountsPeople(t *testing.T) {
	e := newApprovalEnv(t, rights("run, approve", ""), approvalPolicy("two", "actions: [apply]", "decision: require, require: { input: { type: approval, from: [\"group:finance\"], quorum: 2 } }"))
	name, in := e.asks(budi, "dev", "apply", 1)
	e.approves(siti, in[0])
	e.notApproved(siti, name, in[0], run.ReasonAlreadyApproved)
	e.notApproved(eve, name, in[0], run.ReasonNotAsked)
	e.approves(ani, in[0])
	e.await(name, kinds.PhaseSucceeded)
}

func TestNobodyApprovesTheRunOfTheirAgentWhenAPolicyWantsSomeoneElse(t *testing.T) {
	// The require says nothing of selfApprove, which is false on a server.
	for _, self := range []string{"", ", selfApprove: false"} {
		e := newApprovalEnv(t, rights("run, approve", ""),
			declared+approvalPolicy("free", "actions: [apply], principals: [\"agent:budi\"]", "decision: allow")+
				approvalPolicy("eyes", "actions: [apply]", "decision: require, require: { input: { type: approval, from: [\"user:budi\", \"group:finance\"]"+self+" } }"))
		name, in := e.asks(budiA, "root", "apply", 1)
		e.notApproved(budi, name, in[0], run.ReasonSelfApproval)
		e.approves(siti, in[0])
		e.await(name, kinds.PhaseSucceeded)
	}
}

func TestTheWriteOfAnAgentOnAServerNeedsAnyoneWhoMayApprove(t *testing.T) {
	e := newApprovalEnv(t, rights("run, approve", ""), "---\napiVersion: up1x.dev/v1alpha1\nkind: Role\nmetadata: { name: runner }\nspec: { rules: ["+rights("run", "")+"] }\n"+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: RoleBinding\nmetadata: { name: runners }\nspec: { role: runner, subjects: [\"user:rudi\"] }\n")
	name, in := e.asks(budiA, "dev", "apply", 1)
	e.notApproved(principal.User("rudi"), name, in[0], rbac.ReasonForbidden)
	e.notApproved(budiA, name, in[0], run.ReasonAgentAnswer)
	e.approves(budi, in[0])
	e.await(name, kinds.PhaseSucceeded)
	var audit api.Audit
	e.mustAs(siti, api.MethodAudit, api.AuditParams{Run: name}, &audit)
	if !strings.Contains(fmt.Sprint(audit.Entries), `"selfApproved":true`) {
		t.Errorf("the audit log %+v does not say that budi approved for themselves", audit.Entries)
	}
	// A person writes without an approval.
	var res api.RunResult
	e.mustAs(budi, api.MethodRun, api.RunParams{Target: ref("dev"), Action: "apply"}, &res)
	e.await(res.Run.Metadata.Name, kinds.PhaseSucceeded)
}

func TestTheWriteOfAnAgentMeetsAPolicyBesidesTheProfile(t *testing.T) {
	e := newApprovalEnv(t, rights("run, approve", ""), approvalPolicy("pay", "actions: [apply]", "decision: require, require: { input: { type: approval, from: [\"group:finance\"] } }"))
	name, in := e.asks(budiA, "dev", "apply", 2)
	e.notApproved(budi, name, in[0], run.ReasonNotAsked)
	e.approves(budi, in[1])
	if got := e.runOf(name).Status.Phase; got != kinds.PhaseAwaitingInput {
		t.Errorf("the Run is %s before finance approved, want AwaitingInput", got)
	}
	e.approves(ani, in[0])
	e.await(name, kinds.PhaseSucceeded)
}

func TestAnAgentOnAServerRunsAnIrreversibleActionOnlyWhenAPolicyNamesIt(t *testing.T) {
	for docs, want := range map[string]kinds.Phase{
		"": kinds.PhaseDenied,
		approvalPolicy("all", "actions: [risky]", "decision: allow"):                                 kinds.PhaseDenied,
		approvalPolicy("agent", "actions: [risky], principals: [\"agent:budi\"]", "decision: allow"): kinds.PhaseSucceeded,
	} {
		e := newApprovalEnv(t, rights("run, approve", ""), declared+docs)
		var res api.RunResult
		e.mustAs(budiA, api.MethodRun, api.RunParams{Target: ref("root"), Action: "risky"}, &res)
		e.await(res.Run.Metadata.Name, want)
	}
}

func TestAnAnswerGivesOnlyTheNameOfTheInputWithoutGet(t *testing.T) {
	for verbs, seen := range map[string]bool{"run, approve": false, "run, approve, get": true} {
		e := newApprovalEnv(t, rights(verbs, ""), "")
		name, in := e.asks(budiA, "dev", "apply", 1)
		var got object.Object
		e.mustAs(budi, api.MethodAnswer, api.AnswerParams{Input: in[0], Value: "approve"}, &got)
		if got.Metadata.Name != in[0] || (got.Spec != nil) != seen || (got.Status != nil) != seen || (got.Metadata.Labels != nil) != seen {
			t.Errorf("with %s the answer gives %+v, want more than the name: %t", verbs, got, seen)
		}
		e.await(name, kinds.PhaseSucceeded)
	}
}

func TestTheProfileServeOfALocalKernelLeavesEveryApprovalToTheOwner(t *testing.T) {
	e := newEnv(t)
	doc := "up1x: 1\nproject: { name: shop, profile: serve }\npackages: [./pkgs/machines]\n" +
		approvalPolicy("two", "actions: [apply]", "decision: require, require: { input: { type: approval, from: [\"group:finance\"], quorum: 2, selfApprove: false } }")
	if err := os.WriteFile(filepath.Join(e.dir, "up1x.yaml"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	e.applyWorkspace()
	cli, agent := e.connect("cli"), e.connect("cli", "CLAUDECODE")
	cli.saveMachines("dev")
	for _, tt := range []struct {
		by     *client
		action string
		inputs int
		want   kinds.Phase
	}{
		{cli, "risky", 1, kinds.PhaseSucceeded},
		{cli, "apply", 1, kinds.PhaseSucceeded},
		{agent, "run", 1, kinds.PhaseSucceeded},
		{agent, "apply", 1, kinds.PhaseSucceeded},
		{agent, "risky", 0, kinds.PhaseDenied},
	} {
		var res api.RunResult
		tt.by.must(api.MethodRun, api.RunParams{Target: ref("dev"), Action: tt.action}, &res)
		name := res.Run.Metadata.Name
		if tt.inputs > 0 {
			obligations := e.await(name, kinds.PhaseAwaitingInput).Status.Obligations
			if len(obligations) != tt.inputs {
				t.Errorf("%s waits for %+v, want %d Inputs", tt.action, obligations, tt.inputs)
			}
			for _, o := range obligations {
				p := api.AnswerParams{Input: o.Input, Value: "approve"}
				if err := agent.call(api.MethodAnswer, p, nil); reason(err) != run.ReasonAgentAnswer {
					t.Errorf("an agent approves %s: %v, want %s", tt.action, err, run.ReasonAgentAnswer)
				}
				var got object.Object
				cli.must(api.MethodAnswer, p, &got)
				var st kinds.InputStatus
				if err := value.UnmarshalValue(got.Status, &st); err != nil {
					t.Fatal(err)
				}
				if got.Spec["plan"] == nil || st.Phase != kinds.InputSatisfied || len(st.Answers) != 1 || !st.Answers[0].SelfApproved {
					t.Errorf("the approval of %s is %+v, want the diff and one selfApproved answer", tt.action, got)
				}
			}
			var audit api.Audit
			cli.must(api.MethodAudit, api.AuditParams{Run: name}, &audit)
			if n := strings.Count(fmt.Sprint(audit.Entries), `"selfApproved":true`); n != tt.inputs {
				t.Errorf("the audit log of %s has %d selfApproved answers, want %d", tt.action, n, tt.inputs)
			}
		}
		e.await(name, tt.want)
	}
}

// update changes the spec of the stored object of the kernel kind.
func (e *env) update(t *testing.T, kind, name string, change func(spec map[string]any)) {
	t.Helper()
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		rec, err := tx.Get(t.Context(), object.Key{APIVersion: kinds.APIVersion, Kind: kind, Namespace: "default", Name: name})
		if err != nil {
			return err
		}
		change(rec.Object.Spec)
		_, err = tx.Update(t.Context(), rec, &store.Author{Principal: "user:siti", FieldManager: render.FieldManagerRootFiles})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestARoleBindingTakenAwayEndsWhatAWatchSends(t *testing.T) {
	e := newServeEnv(t, rights("watch", ""))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	got := make(chan string, 100)
	done := make(chan struct{})
	go func() {
		defer close(done)
		c := api.Caller{Principal: budi, Surface: principal.CLI, Notify: func(_ context.Context, _ string, p any) error {
			ev := p.(api.WatchEvent)
			got <- ev.Key.Name
			return nil
		}}
		_, _ = e.server.Handle(ctx, c, api.MethodWatch, nil)
	}()
	next := func() string {
		select {
		case n := <-got:
			return n
		case <-time.After(10 * time.Second):
			t.Fatal("no event")
			return ""
		}
	}
	touch := func(name string) {
		e.mustAs(siti, api.MethodApply, api.ApplyParams{Objects: []object.Object{machine(name)}, SaveOnly: true}, nil)
	}
	// The watch starts at some time after the call.
	for started, i := false, 0; !started; i++ {
		touch("first" + strconv.Itoa(i))
		select {
		case <-got:
			started = true
		case <-time.After(50 * time.Millisecond):
		}
	}
	bind := func(subjects ...any) {
		e.update(t, kinds.RoleBinding, "dev", func(spec map[string]any) { spec["subjects"] = subjects })
	}
	touch("before")
	bind("user:ani")
	touch("hidden")
	// The rights are judged when the change is sent, which may be only now, so
	// budi gets back a Role for the last object alone.
	e.update(t, kinds.Role, "dev", func(spec map[string]any) {
		spec["rules"].([]any)[0].(map[string]any)["when"] = "object.metadata.name == 'after'"
	})
	bind("user:budi")
	touch("after")
	for n := next(); n != "after"; n = next() {
		if n == "hidden" {
			t.Fatal("budi sees a change made while no RoleBinding named them")
		}
	}
	cancel()
	<-done
}

func TestAQueuedChangeIsJudgedByTheRightsOfWhenItIsSent(t *testing.T) {
	e := newServeEnv(t, rights("watch", ""))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var page api.List
	e.mustAs(siti, api.MethodList, api.ListParams{APIVersion: machineAPI, Kind: "Machine"}, &page)
	params, err := jsonv2.Marshal(api.WatchParams{ResourceVersion: page.ResourceVersion})
	if err != nil {
		t.Fatal(err)
	}
	set := func(name string, size int64) {
		m := machine(name)
		m.Spec["size"] = size
		e.mustAs(siti, api.MethodApply, api.ApplyParams{Objects: []object.Object{m}, SaveOnly: true}, nil)
	}
	got, read := make(chan api.WatchEvent), make(chan struct{})
	go func() {
		defer close(got)
		c := api.Caller{Principal: budi, Surface: principal.CLI, Notify: func(_ context.Context, _ string, p any) error {
			got <- p.(api.WatchEvent)
			<-read
			return nil
		}}
		_, _ = e.server.Handle(ctx, c, api.MethodWatch, params)
	}()
	set("first", 1)
	if ev := <-got; ev.Key.Name != "first" {
		t.Fatalf("the first change is of %s", ev.Key.Name)
	}
	// While budi is slow to read it, a change of a waits, then budi may see
	// nothing, and then a gets what budi never may see.
	set("a", 1)
	e.update(t, kinds.Role, "dev", func(spec map[string]any) {
		spec["rules"].([]any)[0].(map[string]any)["when"] = "object.metadata.name == 'last'"
	})
	set("a", 2)
	set("last", 1)
	close(read)
	if ev := <-got; ev.Key.Name != "last" {
		t.Errorf("after the right is taken away budi sees %s as %v, want only last", ev.Key.Name, ev.Object)
	}
	cancel()
	for range got {
	}
}

func TestARunOfAnObjectThatDoesNotRenderTellsNothingOfIt(t *testing.T) {
	for verbs, tells := range map[string]bool{"run": false, "run, get": true} {
		e := newServeEnv(t, rights(verbs, ""))
		for template, want := range map[string]string{
			"${s3cr3t}": render.ReasonRenderFailed,
			`${refs["machine/s3cr3t"].status.outputs.x}`: render.ReasonRefsNotReady,
		} {
			if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
				rec, err := tx.Get(t.Context(), object.Key{APIVersion: machineAPI, Kind: "Machine", Namespace: "default", Name: "dev"})
				if err != nil {
					return err
				}
				rec.Object.Spec["test"] = map[string]any{"value": template}
				_, err = tx.Update(t.Context(), rec, &store.Author{Principal: "user:siti", FieldManager: "cli"})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			err := e.as(budi, api.MethodRun, api.RunParams{Target: ref("dev"), Action: "run"}, nil)
			if code(err) != jsonrpc.CodeInvalidInput || reason(err) != want {
				t.Errorf("run with %s = %v, want %s", verbs, err, want)
			} else if strings.Contains(err.Error(), "s3cr3t") != tells {
				t.Errorf("run with %s = %v, want what is wrong told: %t", verbs, err, tells)
			}
		}
	}
}

func TestADeleteOfAnObjectThatDoesNotRenderTellsNothingOfIt(t *testing.T) {
	for verbs, tells := range map[string]bool{"delete": false, "delete, get": true} {
		e := newServeEnv(t, rights(verbs, ""))
		for template, want := range map[string]string{
			"${s3cr3t}": render.ReasonRenderFailed,
			`${refs["machine/s3cr3t"].status.outputs.x}`: render.ReasonRefsNotReady,
		} {
			if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
				rec, err := tx.Get(t.Context(), object.Key{APIVersion: machineAPI, Kind: "Machine", Namespace: "default", Name: "dev"})
				if err != nil {
					return err
				}
				if err := tx.MarkInvoked(t.Context(), rec.Object.Metadata.UID); err != nil {
					return err
				}
				rec.Object.Spec["test"] = map[string]any{"value": template}
				_, err = tx.Update(t.Context(), rec, &store.Author{Principal: "user:siti", FieldManager: "cli"})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			err := e.as(budi, api.MethodDelete, api.DeleteParams{Targets: []render.ObjectRef{{APIVersion: machineAPI, Kind: "Machine", Name: "dev"}}}, nil)
			if code(err) != jsonrpc.CodeInvalidInput || reason(err) != want || !strings.Contains(err.Error(), "Machine/dev") {
				t.Errorf("delete with %s = %v, want %s that names Machine/dev", verbs, err, want)
			} else if strings.Contains(err.Error(), "s3cr3t") != tells {
				t.Errorf("delete with %s = %v, want what is wrong told: %t", verbs, err, tells)
			}
		}
	}
}

func TestAStrangerDoesNotLearnWhichKindsThereAre(t *testing.T) {
	e := newServeEnv(t, rights("get", ""))
	var said []string
	for _, kind := range []string{"Machine", "Unheard"} {
		o := machine("web")
		o.Kind = kind
		target := api.Ref{APIVersion: machineAPI, Kind: kind, Name: "web"}
		said = append(said, e.refuses(eve, api.MethodRun, api.RunParams{Target: target})+e.refuses(eve, api.MethodApply, api.ApplyParams{Objects: []object.Object{o}}))
	}
	if said[0] != said[1] {
		t.Errorf("the refusals tell which kind is installed: %q", said)
	}
}

func TestTheBuiltInObjectsOfAPackageAreTheOwnersThoughAnAgentApplies(t *testing.T) {
	e := newServeEnv(t)
	for name, content := range map[string]string{
		"up1x.yaml":                       files()["up1x.yaml"] + "---\napiVersion: up1x.dev/v1alpha1\nkind: RoleBinding\nmetadata: { name: owners }\nspec: { role: owner, subjects: [\"user:siti\", \"agent:siti\"] }\n",
		"pkgs/machines/up1x-package.yaml": files()["pkgs/machines/up1x-package.yaml"] + "objects: [{ path: objects/*.yaml, profiles: [serve] }]\n",
		"pkgs/machines/objects/m.yaml":    "apiVersion: machines.example.com/v1\nkind: Machine\nmetadata: { name: builtin }\nspec: { size: 1 }\n",
	} {
		p := filepath.Join(e.dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The user confirms the changed Package, and binds the agent.
	e.server.Workspace.Serve = true
	e.mustAs(siti, api.MethodTrust, api.TrustParams{}, nil)
	bind := func() error {
		return e.store.Tx(t.Context(), func(tx *store.Tx) error {
			rec, err := tx.Get(t.Context(), object.Key{APIVersion: kinds.APIVersion, Kind: kinds.RoleBinding, Namespace: "default", Name: "owners"})
			if err != nil {
				return err
			}
			rec.Object.Spec = map[string]any{"role": "owner", "subjects": []any{"user:siti", "agent:siti"}}
			_, err = tx.Update(t.Context(), rec, &store.Author{Principal: "user:siti", FieldManager: render.FieldManagerRootFiles})
			return err
		})
	}
	if err := bind(); err != nil {
		t.Fatal(err)
	}
	e.mustAs(principal.Agent("siti"), api.MethodApplyWorkspace, api.ApplyWorkspaceParams{SaveOnly: true}, nil)
	revs, err := e.store.Revisions(t.Context(), object.Key{APIVersion: machineAPI, Kind: "Machine", Namespace: "default", Name: "builtin"})
	if err != nil || len(revs) != 1 || revs[0].Author.Principal != "user:siti" {
		t.Errorf("revisions = %+v (%v), want one by user:siti", revs, err)
	}
}

func TestWhomAnInputAsksIsToldOnlyToWhoMayGetIt(t *testing.T) {
	for verbs, told := range map[string]bool{"run, approve": false, "run, approve, get": true} {
		e := newApprovalEnv(t, rights(verbs, ""), approvalPolicy("pay", "actions: [apply]", "decision: require, require: { input: { type: approval, from: [\"group:finance\"] } }"))
		_, in := e.asks(budi, "dev", "apply", 1)
		err := e.as(budi, api.MethodAnswer, api.AnswerParams{Input: in[0], Value: "approve"}, nil)
		if reason(err) != run.ReasonNotAsked || strings.Contains(err.Error(), "finance") != told {
			t.Errorf("with %s: %v, want %s that names whom it asks: %t", verbs, err, run.ReasonNotAsked, told)
		}
	}
}

func TestAPageOfAListNamesNoHiddenObject(t *testing.T) {
	e := newServeEnv(t, rights("list", when(devMachines)))
	var all []object.Object
	for _, name := range []string{"a-dev", "b-prod", "c-prod", "d-dev", "e-prod", "f-dev", "g-prod"} {
		m := machine(name)
		m.Metadata.Labels = map[string]string{"env": name[2:]}
		all = append(all, m)
	}
	e.mustAs(siti, api.MethodApply, api.ApplyParams{Objects: all, SaveOnly: true}, nil)
	type caller struct {
		principal.Principal
		reverse bool
	}
	for p, want := range map[caller]string{
		{budi, false}: "a-dev d-dev dev f-dev", {siti, false}: "a-dev b-prod c-prod d-dev dev e-prod f-dev g-prod prod",
		{budi, true}: "f-dev dev d-dev a-dev", {siti, true}: "prod g-prod f-dev e-prod dev d-dev c-prod b-prod a-dev",
	} {
		var got []string
		next := ""
		for {
			var l api.List
			e.mustAs(p.Principal, api.MethodList, api.ListParams{APIVersion: machineAPI, Kind: "Machine", Reverse: p.reverse, Limit: 1, Continue: next}, &l)
			for _, o := range l.Items {
				got = append(got, o.Metadata.Name)
			}
			if len(l.Items) != 1 {
				t.Fatalf("a page of %s holds %d objects, want 1", p.Principal, len(l.Items))
			}
			if next = l.Continue; next == "" {
				break
			}
			token, err := base64.RawURLEncoding.DecodeString(next)
			if err != nil || strings.Contains(string(token), "prod") && p.Principal == budi {
				t.Errorf("the token of %s after %s is %s (%v)", p.Principal, got[len(got)-1], token, err)
			}
		}
		if s := strings.Join(got, " "); s != want {
			t.Errorf("%v lists %s, want %s", p, s, want)
		}
	}
}
