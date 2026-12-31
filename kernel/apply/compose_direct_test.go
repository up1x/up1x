package apply_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// directFiles are siteFiles where a Policy denies the action notify of a Channel
// whose chat is apply, with the Compositions Crew of a Channel, app, that takes
// its chat and its test from the Crew, Fleet of a Crew, crew, and Desk, whose
// action announce calls the Channel in its slot notifier. The action ping of a
// Crew calls app.
func directFiles() map[string]string {
	files := siteFiles("---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: careful }\nspec:\n" +
		"  match: { kinds: [svc.example.com/Channel], actions: [notify] }\n" +
		"  when: 'object.spec.chat == \"apply\"'\n  decision: deny\n  message: not in this mode\n")
	channel := strings.Replace(files["pkgs/svc/defs/channel.yaml"], "chat: { type: string }", "chat: { type: string }, test: { type: object, additionalProperties: true }", 1)
	files["pkgs/svc/defs/channel.yaml"] = strings.ReplaceAll(channel, "required: [text], ", "")
	files["pkgs/notify/defs/notifier.yaml"] = strings.ReplaceAll(files["pkgs/notify/defs/notifier.yaml"], "required: [text], ", "")
	props := "chat: { type: string }, test: { type: object, additionalProperties: true }"
	files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", props,
		"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: {} } }\n"+
			"    - { id: app, template: { apiVersion: svc.example.com/v1, kind: Channel, spec: { chat: \"${self.spec.chat}\", test: \"${self.spec.test}\" } } }\n"+
			"  actions:\n    - { name: ping, steps: [{ name: first, target: compose/app, action: notify }] }\n")
	files["pkgs/svc/defs/fleet.yaml"] = composedKind("Fleet", "fleets", props,
		"    - { id: crew, template: { apiVersion: svc.example.com/v1, kind: Crew, spec: { chat: \"${self.spec.chat}\", test: \"${self.spec.test}\" } } }\n")
	files["pkgs/svc/defs/desk.yaml"] = composedKind("Desk", "desks", "notifier: { type: string, x-up1x-ref: { interface: notify.example.com/v1 } }",
		"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: {} } }\n"+
			"  actions:\n    - { name: announce, steps: [{ name: tell, target: \"${self.spec.notifier}\", action: send }] }\n")
	return files
}

// inMode returns the object of kind named shop whose Channel is in the mode
// mode, which its plugin gives as the output mode.
func (e *lcEnv) inMode(kind, mode string) object.Object {
	return e.object(kind, "shop", `{"chat": "`+mode+`", "test": {"do": "succeed", "outputs": {"mode": "`+mode+`"}}}`)
}

func TestARunOnAChildIsJudgedByTheSpecThatItsPluginGets(t *testing.T) {
	t.Parallel()
	type target struct {
		// top is the kind of the object that is applied, kind, name and action
		// say what runs, and channel is the name of the Channel.
		top, kind, name, action, channel string
	}
	targets := map[string]target{
		"on the child":                        {"Crew", "Channel", "shop-app", "notify", "shop-app"},
		"on the child that fills a slot":      {"Crew", "Desk", "front", "announce", "shop-app"},
		"on a Composition that is a child":    {"Fleet", "Crew", "shop-crew", "ping", "shop-crew-app"},
		"on a child of an inner Composition":  {"Fleet", "Channel", "shop-crew-app", "notify", "shop-crew-app"},
		"on such a child that fills the slot": {"Fleet", "Desk", "front", "announce", "shop-crew-app"},
	}
	changes := map[string]struct {
		from, to string
		want     kinds.Phase
	}{
		"to a mode that is allowed": {"apply", "inspect", kinds.PhaseDenied},
		"to a mode that is denied":  {"inspect", "apply", kinds.PhaseSucceeded},
		"to nothing else":           {"inspect", "inspect", kinds.PhaseSucceeded},
	}
	for where, tt := range targets {
		for how, change := range changes {
			t.Run(where+", its parent changed "+how, func(t *testing.T) {
				t.Parallel()
				e := newLifecycleEnvWith(t, directFiles())
				e.converge(e.inMode(tt.top, change.from))
				desk := e.object("Desk", "front", `{"notifier": "channel/`+tt.channel+`"}`)
				if _, err := e.try(apply.Request{Objects: []object.Object{desk, e.inMode(tt.top, change.to)}, SaveOnly: true}); err != nil {
					t.Fatal(err)
				}
				channel, _ := e.lookup(e.object("Channel", tt.channel, `{}`))
				if channel.Effective["chat"] != change.from {
					t.Fatalf("chat of the Channel = %v, want what was converged", channel.Effective["chat"])
				}
				name := e.request(e.object(tt.kind, tt.name, `{}`), tt.action)
				c := e.settled(name)
				if c.Status.Phase != change.want {
					t.Fatalf("%s = %s %+v calls %+v, want %s", tt.action, c.Status.Phase, c.Status.Error, c.Status.Calls, change.want)
				}
				if change.want == kinds.PhaseDenied {
					if n := e.invoked(channel); n != 0 {
						t.Errorf("the Channel was invoked %d times, want never", n)
					}
					return
				}
				if children := e.childRuns(name); len(children) == 1 {
					c = children[0]
				}
				if c.Status.Outputs["mode"] != change.from {
					t.Errorf("the plugin got the mode %v, want %s", c.Status.Outputs["mode"], change.from)
				}
				if rec, _ := e.lookup(e.object("Channel", tt.channel, `{}`)); rec.Effective["chat"] != change.from {
					t.Errorf("chat of the Channel = %v after the Run, want %s until its parent converges", rec.Effective["chat"], change.from)
				}
			})
		}
	}
}

func TestARunOnAChildWaitsForAConvergeOnceItsSchemaChanged(t *testing.T) {
	t.Parallel()
	for name, prop := range map[string]string{
		"a new default":       "chat: { type: string }, mode: { type: string, default: fast }",
		"a value not allowed": "chat: { type: string, maxLength: 5 }",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := kerneltest.Store(t, store.Options{})
			old, stop := newEnvOn(t, s, directFiles(), nil)
			old.converge(old.inMode("Crew", "inspect"))
			stop()
			files := directFiles()
			files["pkgs/svc/defs/channel.yaml"] = strings.Replace(files["pkgs/svc/defs/channel.yaml"], "chat: { type: string }", prop, 1)
			e, _ := newEnvOn(t, s, files, nil)
			channel := e.object("Channel", "shop-app", `{}`)
			crew := e.inMode("Crew", "look")
			if _, err := e.try(apply.Request{Objects: []object.Object{crew}, SaveOnly: true}); err != nil {
				t.Fatal(err)
			}
			_, err := e.tryRequest(channel, "notify")
			if re, ok := errors.AsType[*run.Error](err); !ok || re.Reason != render.ReasonRenderFailed || !strings.Contains(re.Message, "converge its parent first") {
				t.Fatalf("notify = %v, want %s that says what to do", err, render.ReasonRenderFailed)
			}
			e.converge(crew)
			if c := e.settled(e.request(channel, "notify")); c.Status.Phase != kinds.PhaseSucceeded {
				t.Errorf("notify after the converge = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
			}
		})
	}
}
