package apply_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

func TestTheStoreKeepsWhoLastWroteEachPartOfASpec(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	const mcp = "mcp"
	person, byFile, byAPI := store.Writer{Principal: "user:upik", Surface: "cli"}, store.Writer{Principal: "agent:upik", Surface: "cli"}, store.Writer{Principal: "agent:upik", Surface: mcp}
	host := func(spec string) object.Object { return e.object("Host", "build", spec) }
	for _, step := range []struct {
		name    string
		by      principal.Principal
		manager string
		spec    string
		force   bool
		want    map[string]store.Writer
	}{
		{"a person writes the file", upik, root, `{"image": "a"}`, false, map[string]store.Writer{root: person}},
		{"an agent adds a field", agent, mcp, `{"env": {"A": "1"}}`, false, map[string]store.Writer{root: person, mcp: byAPI}},
		{"the person changes theirs", upik, root, `{"image": "b"}`, false, map[string]store.Writer{root: person, mcp: byAPI}},
		{"the agent applies the file as it is", agent, root, `{"image": "b"}`, false, map[string]store.Writer{root: person, mcp: byAPI}},
		{"the agent applies a change of the file", agent, root, `{"image": "c"}`, false, map[string]store.Writer{root: byFile, mcp: byAPI}},
		{"the person applies the file as it is", upik, root, `{"image": "c"}`, false, map[string]store.Writer{root: byFile, mcp: byAPI}},
		{"the person writes what nobody else did", upik, "web", `{"workdir": "/src"}`, false, map[string]store.Writer{root: byFile, mcp: byAPI, "web": person}},
		{"the person takes that back", upik, "web", `{}`, false, map[string]store.Writer{root: byFile, mcp: byAPI}},
		{"the person changes the file", upik, root, `{"image": "d"}`, false, map[string]store.Writer{root: person, mcp: byAPI}},
		{"the person takes the field of the agent", upik, root, `{"image": "d", "env": {"A": "2"}}`, true, map[string]store.Writer{root: person}},
		{"the agent removes a field of the file", agent, root, `{"env": {"A": "2"}}`, false, map[string]store.Writer{root: byFile}},
		{"the person takes all of it", upik, "web", `{"env": {"A": "3"}}`, true, map[string]store.Writer{"web": person}},
		{"the person leaves nothing of it", upik, "web", `{}`, false, map[string]store.Writer{"web": person}},
		{"the agent applies nothing as it is", agent, root, `{}`, false, map[string]store.Writer{"web": person}},
	} {
		surface := principal.CLI
		if step.manager == mcp {
			surface = principal.MCP
		}
		if _, err := e.try(apply.Request{Objects: []object.Object{host(step.spec)}, FieldManager: step.manager, Principal: step.by, Surface: surface, Force: step.force}); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if diff := cmp.Diff(step.want, e.get(host("{}")).Writers); diff != "" {
			t.Errorf("%s: writers (-want +got):\n%s", step.name, diff)
		}
	}
}

// programFiles are siteFiles whose Dbs and Apps run a program of their spec or of an
// input as they converge, and have suspend. An App is adopted by running it too.
func programFiles() map[string]string {
	files := siteFiles("")
	files["pkgs/svc/defs/app.yaml"] = strings.Replace(files["pkgs/svc/defs/app.yaml"], "delete: down }", "delete: down, adopt: up }", 1)
	for _, f := range []string{"pkgs/svc/defs/db.yaml", "pkgs/svc/defs/app.yaml"} {
		files[f] = strings.Replace(files[f], "runsPrograms: false", "runsPrograms: true", 1)
		files[f] = strings.Replace(files[f], "            size:", "            suspend: { type: boolean, default: false }\n            size:", 1)
		files[f] = strings.Replace(files[f], "    - name: up\n", "    - name: up\n      inputs: { type: object, properties: { script: { type: string } } }\n", 1)
	}
	return files
}

// programEnv is an lcEnv of programFiles.
type programEnv struct{ *lcEnv }

// write applies objs for by: an agent through MCP, and a person from the files, or with
// file both from the files, and returns the first Run that it made.
func (e programEnv) write(by principal.Principal, file bool, objs ...object.Object) string {
	e.t.Helper()
	req := apply.Request{Objects: objs, Principal: by}
	if by.IsAgent() && !file {
		req.FieldManager, req.Surface = "mcp", principal.MCP
	}
	res, err := e.try(req)
	if err != nil || len(res.Runs) != 1 {
		e.t.Fatalf("apply by %s = %+v (%v), want one Run", by, res, err)
	}
	return res.Runs[0]
}

// ask makes a Run of the converge of obj for by, with inputs.
func (e programEnv) ask(by principal.Principal, obj object.Object, inputs map[string]any) string {
	e.t.Helper()
	var name string
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		rec, err := tx.Get(e.t.Context(), obj.Key())
		if err != nil {
			return err
		}
		r, err := apply.NewRenderer(e.t.Context(), tx, e.cat, e.applier.Project)
		if err != nil {
			return err
		}
		res, err := r.Render(e.t.Context(), rec)
		if err != nil {
			return err
		}
		c, err := run.Create(e.t.Context(), tx, run.Request{
			Target: rec, Render: res, Action: "up", Inputs: inputs, Principal: by, CreatedBy: by.String(), Surface: principal.CLI,
			Direct: true, PolicyDigest: e.applier.Policies.Digest(),
		})
		name = c.Record.Object.Metadata.Name
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	e.executor.Submit(name)
	return name
}

func TestAProgramOfAnAgentIsAskedAboutUntilAPersonWritesIt(t *testing.T) {
	t.Parallel()
	const mine, theirs = `{"size": 1}`, `{"test": {"do": "succeed", "note": "theirs"}}`
	for name, tt := range map[string]struct {
		// do returns the Run that asks, or not.
		do   func(e programEnv, db func(spec string) object.Object) string
		asks bool
	}{
		"a new object of an agent": {asks: true, do: func(e programEnv, db func(string) object.Object) string {
			return e.write(agent, false, db(theirs))
		}},
		"the same of a person": {do: func(e programEnv, db func(string) object.Object) string {
			return e.write(upik, true, db(theirs))
		}},
		"a field that an agent adds to the object of a person": {asks: true, do: func(e programEnv, db func(string) object.Object) string {
			e.succeeded(e.write(upik, true, db(mine)))
			return e.write(agent, false, db(theirs))
		}},
		"an Overlay of an agent": {asks: true, do: func(e programEnv, db func(string) object.Object) string {
			e.succeeded(e.write(upik, true, db(mine)))
			return e.write(agent, false, object.Object{APIVersion: kinds.APIVersion, Kind: kinds.Overlay, Metadata: object.Meta{Name: "patch"}, Spec: kerneltest.Map(e.t,
				`{"target": {"kind": "Db", "name": "main"}, "patch": {"spec": `+theirs+`}}`)})
		}},
		"the files, applied by an agent": {asks: true, do: func(e programEnv, db func(string) object.Object) string {
			return e.write(agent, true, db(theirs))
		}},
		"a person who runs that again": {asks: true, do: func(e programEnv, db func(string) object.Object) string {
			e.reject(e.write(agent, true, db(theirs)))
			return e.ask(upik, db("{}"), nil)
		}},
		"a person who applies a change of that": {do: func(e programEnv, db func(string) object.Object) string {
			e.reject(e.write(agent, true, db(theirs)))
			return e.write(upik, true, db(strings.Replace(theirs, "{", `{"size": 2, `, 1)))
		}},
		"a person who changes another field": {asks: true, do: func(e programEnv, db func(string) object.Object) string {
			e.succeeded(e.write(upik, true, db(mine)))
			e.reject(e.write(agent, false, db(theirs)))
			return e.write(upik, true, db(`{"size": 2}`))
		}},
		"a person who stops it, and starts it again": {asks: true, do: func(e programEnv, db func(string) object.Object) string {
			e.reject(e.write(agent, false, db(theirs)))
			for _, spec := range []string{`{"suspend": true}`, "{}"} {
				res, err := e.try(apply.Request{Objects: []object.Object{db(spec)}, FieldManager: "suspend"})
				if err != nil || len(res.Runs) != 1 {
					e.t.Fatalf("suspend %s = %+v (%v), want one Run", spec, res, err)
				}
				if spec == "{}" {
					return res.Runs[0]
				}
				e.reject(res.Runs[0])
			}
			return ""
		}},
		"a person who adopts it": {asks: true, do: func(e programEnv, _ func(string) object.Object) string {
			app := e.object("App", "main", theirs)
			e.reject(e.write(agent, false, app))
			res, err := e.adopt(apply.AdoptRequest{}, app)
			if err != nil || len(res.Runs) != 1 {
				e.t.Fatalf("adopt = %+v (%v), want one Run", res, err)
			}
			return res.Runs[0]
		}},
		"a person who takes back what an agent added": {do: func(e programEnv, db func(string) object.Object) string {
			e.succeeded(e.write(upik, true, db(mine)))
			e.reject(e.write(agent, false, db(theirs)))
			obj := db("{}")
			res, err := e.applier.Revert(e.t.Context(), apply.RevertRequest{Target: obj.Key(), Revision: 1, Principal: upik, Surface: principal.CLI})
			if err != nil || len(res.Runs) != 1 {
				e.t.Fatalf("revert = %+v (%v), want one Run", res, err)
			}
			e.submit(res.Runs)
			return res.Runs[0]
		}},
		"an agent that runs what a person wrote": {do: func(e programEnv, db func(string) object.Object) string {
			e.succeeded(e.write(upik, true, db(mine)))
			return e.ask(agent, db("{}"), nil)
		}},
		"an agent that gives it an input": {asks: true, do: func(e programEnv, db func(string) object.Object) string {
			e.succeeded(e.write(upik, true, db(mine)))
			return e.ask(agent, db("{}"), map[string]any{"script": "theirs"})
		}},
		"a person who retries that": {asks: true, do: func(e programEnv, db func(string) object.Object) string {
			e.succeeded(e.write(upik, true, db(mine)))
			name := e.ask(agent, db("{}"), map[string]any{"script": "theirs"})
			e.reject(name)
			name, err := e.retry(name, false)
			if err != nil {
				e.t.Fatal(err)
			}
			return name
		}},
		"a person who gives it an input": {do: func(e programEnv, db func(string) object.Object) string {
			e.succeeded(e.write(upik, true, db(mine)))
			return e.ask(upik, db("{}"), map[string]any{"script": "mine"})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := programEnv{newLifecycleEnvWith(t, programFiles())}
			name := tt.do(e, func(spec string) object.Object { return e.object("Db", "main", spec) })
			if !tt.asks {
				if c := e.settled(name); c.Status.Phase != kinds.PhaseSucceeded || len(c.Status.Obligations) != 0 {
					t.Errorf("run = %s with %d approvals, want Succeeded without one", c.Status.Phase, len(c.Status.Obligations))
				}
				return
			}
			e.awaiting(name)
			plan := e.plan(name)
			spec, _ := plan["spec"].(map[string]any)
			in, _ := plan["inputs"].(map[string]any)
			if note, _ := spec["test"].(map[string]any); note["note"] != "theirs" && in["script"] != "theirs" {
				t.Errorf("the approval is about %v, want it to show what the agent wrote", plan)
			}
			if c := e.run(name); c.Status.StartedAt != "" {
				t.Error("the program ran before the approval")
			}
			input, _ := e.lookup(object.Object{APIVersion: kinds.APIVersion, Kind: kinds.Input, Metadata: object.Meta{Name: name + "-0"}})
			want := policy.PromptProgram
			if in["script"] == "theirs" {
				want = policy.PromptInputs
			}
			if input.Object.Spec["prompt"] != want {
				t.Errorf("the approval says %v, want %s", input.Object.Spec["prompt"], want)
			}
			e.approve(name)
			e.succeeded(name)
		})
	}
}

func TestACompositionOfAnAgentIsAskedAboutForTheProgramsOfItsChildren(t *testing.T) {
	t.Parallel()
	files := programFiles()
	maps.Copy(files, map[string]string{"pkgs/svc/defs/crew.yaml": composedKind("Crew", "crews",
		"note: { type: string }, notifier: { type: string, x-up1x-ref: { interface: notify.example.com/v1 } }",
		"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { test: { do: succeed, note: \"${self.spec.note}\" } } } }\n"+
			"  actions:\n    - { name: tell, steps: [{ name: say, target: \"${self.spec.notifier}\", action: send, with: { text: hi } }] }\n")})
	for _, f := range []string{"pkgs/svc/defs/channel.yaml", "pkgs/notify/defs/notifier.yaml"} {
		files[f] = strings.Replace(files[f], "runsPrograms: false", "runsPrograms: true", 1)
	}
	e := programEnv{newLifecycleEnvWith(t, files)}
	// asked returns the nodes of the tree of the Run named name that its approval is about.
	asked := func(name string) map[string]any {
		t.Helper()
		e.awaiting(name)
		out := map[string]any{}
		nodes, _ := e.plan(name)["nodes"].([]any)
		for _, n := range nodes {
			if n, _ := n.(map[string]any); n["policies"] != nil {
				out[n["name"].(string)] = n
			}
		}
		return out
	}
	converge := e.write(agent, false, e.object("Crew", "shop", `{"note": "theirs"}`))
	db, _ := asked(converge)["db"].(map[string]any)
	if s, _ := db["spec"].(map[string]any); s == nil || s["test"].(map[string]any)["note"] != "theirs" {
		t.Errorf("the approval of the converge shows %v of the Db, want its spec", db)
	}
	e.approve(converge)
	e.succeeded(converge)

	// The Composition chose the object in its slot, whoever wrote that and whoever runs the
	// action that calls it.
	tell := func(by principal.Principal) string {
		crew := e.object("Crew", "of-"+string(by.Type), `{"note": "", "notifier": "channel/ops"}`)
		for _, req := range []apply.Request{{Objects: []object.Object{e.object("Channel", "ops", `{"chat": "x"}`)}}, {Objects: []object.Object{crew}, Principal: by}} {
			req.SaveOnly = true
			if _, err := e.try(req); err != nil {
				t.Fatal(err)
			}
		}
		return e.request(crew, "tell")
	}
	say, _ := asked(tell(agent))["say"].(map[string]any)
	if in, _ := say["inputs"].(map[string]any); in == nil || in["text"] != "hi" {
		t.Errorf("the approval of tell shows %v of the Channel, want its inputs", say)
	}
	if c := e.settled(tell(upik)); c.Status.Phase != kinds.PhaseSucceeded || len(c.Status.Obligations) != 0 {
		t.Errorf("tell of a person = %s with %d approvals, want Succeeded without one", c.Status.Phase, len(c.Status.Obligations))
	}
}
