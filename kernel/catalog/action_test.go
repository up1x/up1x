package catalog_test

import (
	"os"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/userconfig"
)

// webApp returns the Definition of web.example.com/WebApp, owned by the
// plugin of the Package web, with body added to its spec and a spec schema
// with the properties props.
func webApp(props, body string) string {
	return definition("web.example.com", "WebApp", "webapps",
		"  owner: { plugin: web }\n"+
			"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: "+props+" } } }]\n"+body)
}

func TestActionFieldsFromTheSpecMustExist(t *testing.T) {
	t.Parallel()
	props := "{ logs: { enum: [stored, ephemeral] }, opts: { type: object, properties: { timeout: { type: string } } }, inputs: { type: object } }"
	tests := []struct {
		name, action, msg string
	}{
		{"fields that exist", "{ name: run, logsFrom: { path: spec.logs }, timeoutFrom: { path: spec.opts.timeout, max: 1h }, inputsFrom: { path: spec.inputs }, traits: " + userTraits + " }", ""},
		{"logsFrom to a missing field", "{ name: run, logsFrom: { path: spec.log }, traits: " + userTraits + " }", `logsFrom.path "spec.log" names no field`},
		{"timeoutFrom to a missing field", "{ name: run, timeoutFrom: { path: spec.opts.time, max: 1h }, traits: " + userTraits + " }", `timeoutFrom.path "spec.opts.time" names no field`},
		{"inputsFrom outside the spec", "{ name: run, inputsFrom: { path: inputs }, traits: " + userTraits + " }", `inputsFrom.path "inputs" names no field`},
		{"inputsFrom with inputs", "{ name: run, inputsFrom: { path: spec.inputs }, inputs: { properties: { a: {} } }, traits: " + userTraits + " }", "writes no inputs of its own"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := install(t, webWith(webApp(props, "  actions: ["+tt.action+"]\n")), nil)
			if tt.msg == "" {
				if r.err != nil {
					t.Errorf("Install: %v", r.err)
				}
				return
			}
			wantProblem(t, r.err, defFile, tt.msg)
		})
	}
}

func TestLogsFromNeedsAFieldOfAKindWithoutSpecSchema(t *testing.T) {
	t.Parallel()
	def := definition("web.example.com", "WebApp", "webapps", "  owner: { plugin: web }\n  versions: [{ name: v1 }]\n  actions: [{ name: run, logsFrom: { path: spec.logs }, traits: "+userTraits+" }]\n")
	r := install(t, webWith(def), nil)
	wantProblem(t, r.err, defFile, `logsFrom.path "spec.logs" names no field`)
}

func TestTraitsWhen(t *testing.T) {
	t.Parallel()
	props := "{ privileged: { type: boolean }, scope: { enum: [user, system] } }"
	root := "{ effect: write, reversibility: reversible, idempotent: true }"
	tests := []struct {
		name, action, msg string
	}{
		{"heavier", "{ name: run, traits: " + userTraits + ", traitsWhen: [{ when: self.spec.privileged, set: { privilege: root } }] }", "needs the permission privileged"},
		{"lighter privilege", "{ name: run, traits: " + root + ", traitsWhen: [{ when: self.spec.privileged, set: { privilege: user } }] }", "privilege of action run is lighter than its traits"},
		{"lighter effect", "{ name: run, traits: " + userTraits + ", traitsWhen: [{ when: \"self.spec.scope == 'user'\", set: { effect: read } }] }", "effect of action run is lighter"},
		{"lighter runsPrograms", "{ name: run, traits: { privilege: user, runsPrograms: true }, traitsWhen: [{ when: self.spec.privileged, set: { runsPrograms: false } }] }", "runsPrograms of action run is lighter"},
		{"lighter than runsPrograms unwritten", "{ name: run, traits: { privilege: user }, traitsWhen: [{ when: self.spec.privileged, set: { runsPrograms: false } }] }", "runsPrograms of action run is lighter"},
		{"unknown field", "{ name: run, traits: " + userTraits + ", traitsWhen: [{ when: self.spec.privilegd, set: { dryRun: false } }] }", "undefined field 'privilegd'"},
		{"not a bool", "{ name: run, traits: " + userTraits + ", traitsWhen: [{ when: self.spec.scope, set: { dryRun: false } }] }", "gives string, not a bool"},
		{"status is not there", "{ name: run, traits: " + userTraits + ", traitsWhen: [{ when: self.status.ready, set: { dryRun: false } }] }", "undefined field 'status'"},
		// What traitsWhen gives follows from the spec, never from labels that
		// writes through the API may add.
		{"labels are not there", "{ name: run, traits: " + userTraits + ", traitsWhen: [{ when: \"!('safe' in self.metadata.labels)\", set: { privilege: root } }] }", "undefined field 'labels'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := install(t, webWith(webApp(props, "  actions: ["+tt.action+"]\n")), nil)
			wantProblem(t, r.err, defFile, tt.msg)
		})
	}
}

// commandFiles returns a workspace with the Package tools, whose kind
// tools.example.com/Command has the action run: it runs as a user, unless
// its spec says privileged. more is added to the workspace file.
func commandFiles(more string) map[string]string {
	return map[string]string{
		"up1x.yaml":                    workspaceFile(more, "tools"),
		"pkgs/tools/up1x-package.yaml": strings.Replace(pluginPackage("tools", "0.1.0", "{ kinds: [Command], actions: true }", ""), "permissions: [exec]", "permissions: [exec, privileged]", 1),
		"pkgs/tools/bin/plugin":        "#!/bin/sh\n",
		"pkgs/tools/defs/command.yaml": definition("tools.example.com", "Command", "commands",
			"  owner: { plugin: tools }\n"+
				"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: { argv: { type: array, items: { type: string } }, privileged: { type: boolean, default: false } } } } }]\n"+
				"  actions:\n    - name: run\n      traits: { effect: write, reversibility: irreversible, privilege: user }\n      traitsWhen: [{ when: self.spec.privileged, set: { privilege: root } }]\n"),
	}
}

func command(privileged bool) map[string]any {
	return map[string]any{
		"apiVersion": "tools.example.com/v1",
		"kind":       "Command",
		"metadata":   map[string]any{"name": "clean", "uid": "u", "labels": map[string]any{}, "annotations": map[string]any{}},
		"spec":       map[string]any{"argv": []any{"rm", "-rf", "/tmp/x"}, "privileged": privileged},
	}
}

func TestEffectiveTraitsFollowTheSpecAndTheRootFiles(t *testing.T) {
	t.Parallel()
	effective := func(t *testing.T, cat *catalog.Catalog, privileged bool) kinds.Traits {
		t.Helper()
		k, err := cat.Kind("tools.example.com/Command")
		if err != nil {
			t.Fatal(err)
		}
		got, err := k.Traits("run", k.Action("run").Traits.Complete(), command(privileged))
		if err != nil {
			t.Fatalf("Traits: %v", err)
		}
		return got
	}
	plain := mustInstall(t, commandFiles(""))
	if got := effective(t, plain.cat, false); got.Privilege != kinds.PrivilegeUser || !*got.RunsPrograms {
		t.Errorf("not privileged: privilege %s, runs programs %t; want user, and true as the Definition does not say", got.Privilege, *got.RunsPrograms)
	}
	if got := effective(t, plain.cat, true); got.Privilege != kinds.PrivilegeRoot {
		t.Errorf("privileged: privilege %s, want root", got.Privilege)
	}
	heavier := mustInstall(t, commandFiles("traits: [{ kind: Command, action: run, set: { privilege: root, agentic: true } }]\n"))
	if got := effective(t, heavier.cat, false); got.Privilege != kinds.PrivilegeRoot {
		t.Errorf("root file traits: privilege %s, want root", got.Privilege)
	}
	k, _ := heavier.cat.Kind("tools.example.com/Command")
	if !k.Agentic("run") {
		t.Error("the root files made run agentic, but Agentic is false")
	}
	if k, _ := plain.cat.Kind("tools.example.com/Command"); k.Agentic("run") {
		t.Error("run is agentic without anyone saying so")
	}
}

func TestTraitsWhenThatFailsIsAnError(t *testing.T) {
	t.Parallel()
	r := mustInstall(t, commandFiles(""))
	k, _ := r.cat.Kind("tools.example.com/Command")
	self := command(false)
	delete(self["spec"].(map[string]any), "privileged")
	if _, err := k.Traits("run", k.Action("run").Traits.Complete(), self); err == nil || !strings.Contains(err.Error(), "traitsWhen 0 of action run") {
		t.Errorf("Traits without the field the condition reads: %v, want an error", err)
	}
}

func TestSchemaAnnotations(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, props, inputs, msg string
	}{
		{"valid", "{ host: { type: string, x-up1x-ref: { kind: web.example.com/WebApp }, x-up1x-privilege-scope: true }, password: { type: object, x-up1x-ref: { kind: up1x.dev/Secret }, x-up1x-privilege-secret: true, x-up1x-sensitive: true } }", "{ properties: { args: { type: array, items: { type: string }, x-up1x-args: true } } }", ""},
		{"args on two inputs", "{}", "{ properties: { a: { type: array, items: { type: string }, x-up1x-args: true }, b: { type: array, items: { type: string }, x-up1x-args: true } } }", "x-up1x-args marks at most one input of an action; here it marks a, b"},
		{"args of another type", "{}", "{ properties: { a: { type: string, x-up1x-args: true } } }", "an array of strings"},
		{"args inside an input", "{}", "{ properties: { a: { type: object, properties: { b: { type: array, items: { type: string }, x-up1x-args: true } } } } }", "not a field inside one"},
		{"args in the spec", "{ a: { type: array, items: { type: string }, x-up1x-args: true } }", "{}", "marks an input of an action"},
		{"flag that is not a bool", "{ a: { type: string, x-up1x-sensitive: yes } }", "{}", "x-up1x-sensitive is true or false"},
		{"scope without a reference", "{ host: { type: string, x-up1x-privilege-scope: true } }", "{}", "marks a field that refers to an object"},
		{"secret flag on another reference", "{ host: { type: string, x-up1x-ref: { kind: web.example.com/WebApp }, x-up1x-privilege-secret: true } }", "{}", "marks a reference to a Secret"},
		{"secret flag on the object around the reference", "{ become: { type: object, x-up1x-privilege-secret: true, properties: { password: { type: object, x-up1x-ref: { kind: up1x.dev/Secret } } } } }", "{}", "marks a reference to a Secret"},
		{"nopasswd flag on a boolean", "{ become: { type: object, properties: { nopasswd: { type: boolean, x-up1x-privilege-nopasswd: true } } } }", "{}", ""},
		{"caller-dir on a field of its values", "{ runIn: { enum: [workspace, caller], x-up1x-caller-dir: caller } }", "{}", ""},
		{"caller-dir with a value that the field never has", "{ runIn: { enum: [workspace], x-up1x-caller-dir: caller } }", "{}", "x-up1x-caller-dir is caller, which the field never holds"},
		{"caller-dir on a number", "{ runIn: { type: integer, x-up1x-caller-dir: caller } }", "{}", "which the field never holds"},
		{"caller-dir that is no text", "{ runIn: { type: string, x-up1x-caller-dir: true } }", "{}", "x-up1x-caller-dir is the text that asks for the folder"},
		{"caller-dir under a branch", "{ runIn: { anyOf: [{ type: string, x-up1x-caller-dir: caller }] } }", "{}", "x-up1x-caller-dir applies to every value of a field"},
		{"caller-dir on an input", "{}", "{ properties: { runIn: { type: string, x-up1x-caller-dir: caller } } }", "marks a field of the spec"},
		{"type-from on an input", "{}", "{ properties: { a: { type: string, x-up1x-type-from: a } } }", "x-up1x-type-from marks an output of an action"},
		{"type-from in the spec", "{ a: { type: string, x-up1x-type-from: a } }", "{}", "x-up1x-type-from marks an output of an action"},
		{"nopasswd flag on a string", "{ nopasswd: { type: string, x-up1x-privilege-nopasswd: true } }", "{}", "marks a field of the spec of type boolean"},
		{"nopasswd flag without a type", "{ nopasswd: { x-up1x-privilege-nopasswd: true } }", "{}", "marks a field of the spec of type boolean"},
		{"nopasswd flag that is not a bool", "{ nopasswd: { type: boolean, x-up1x-privilege-nopasswd: yes } }", "{}", "x-up1x-privilege-nopasswd is true or false"},
		{"nopasswd flag on an input", "{}", "{ properties: { quick: { type: boolean, x-up1x-privilege-nopasswd: true } } }", "marks a field of the spec of type boolean"},
		{"secret flag through allOf", "{ password: { allOf: [{ $ref: '#/properties/key' }], x-up1x-privilege-secret: true }, key: { type: object, x-up1x-ref: { kind: up1x.dev/Secret } } }", "{}", ""},
		{"reference to a missing kind", "{ org: { type: string, x-up1x-ref: { kind: web.example.com/Org } } }", "{}", `no installed kind is named "web.example.com/Org"`},
		{"reference without a group", "{ org: { type: string, x-up1x-ref: { kind: WebApp } } }", "{}", "x-up1x-ref is {kind: <group>/<Kind>}"},
		{"reference with both", "{ org: { x-up1x-ref: { kind: web.example.com/WebApp, interface: notify.example.com/v1 } } }", "{}", "exactly one of kind and interface"},
		{"many with a kind", "{ org: { x-up1x-ref: { kind: web.example.com/WebApp, many: true } } }", "{}", "many goes with interface only"},
		{"reference with another member", "{ org: { x-up1x-ref: { kind: web.example.com/WebApp, name: x } } }", "{}", `"name" is not one of its members`},
		{"reference to a missing Interface", "{ notifier: { x-up1x-ref: { interface: notify.example.com/v1 } } }", "{}", "no installed Interface is notify.example.com/v1"},
		{"interface written as a kind", "{ notifier: { x-up1x-ref: { interface: notify.example.com/Notifier } } }", "{}", "an Interface is written <group>/v<N>"},
		{"sensitive without a reference", "{ token: { type: string, x-up1x-sensitive: true } }", "{}", "has x-up1x-ref: {kind: up1x.dev/Secret} as well"},
		{"sensitive through allOf", "{ token: { allOf: [{ $ref: '#/properties/key' }], x-up1x-sensitive: true }, key: { type: object, x-up1x-ref: { kind: up1x.dev/Secret } } }", "{}", ""},
		{"sensitive input", "{}", "{ properties: { pin: { type: string, x-up1x-sensitive: true } } }", ""},
		{"sensitive in a branch", "{ token: { anyOf: [{ type: object, x-up1x-ref: { kind: up1x.dev/Secret }, x-up1x-sensitive: true }, { type: 'null' }] } }", "{}", "x-up1x-sensitive applies to every value of a field"},
		{"reference in a branch", "{ host: { oneOf: [{ type: string, x-up1x-ref: { kind: web.example.com/WebApp } }, { type: integer }] } }", "{}", "x-up1x-ref applies to every value of a field"},
		{"reference reached from a branch", "{ host: { $ref: '#/properties/target' }, other: { anyOf: [{ $ref: '#/properties/target' }] }, target: { type: string, x-up1x-ref: { kind: web.example.com/WebApp } } }", "{}", "x-up1x-ref applies to every value of a field"},
		{"scope under if", "{ host: { if: { type: string }, then: { x-up1x-ref: { kind: web.example.com/WebApp }, x-up1x-privilege-scope: true } } }", "{}", "applies to every value of a field"},
		{"template off in the spec", "{ with: { type: object, x-up1x-template: false } }", "{}", ""},
		{"template flag that is not a bool", "{ with: { type: object, x-up1x-template: no } }", "{}", "x-up1x-template is true or false"},
		{"template off on an input", "{}", "{ properties: { with: { type: object, x-up1x-template: false } } }", "x-up1x-template marks a field of the spec"},
		{"template off in a branch", "{ with: { anyOf: [{ type: object, x-up1x-template: false }] } }", "{}", "x-up1x-template applies to every value of a field"},
		{"default with the reserved member", "{ opts: { type: object, default: { up1x.dev/unknown: [x] } } }", "{}", "a default never has a member named up1x.dev/unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			def := webApp(tt.props, "  actions: [{ name: deploy, inputs: "+tt.inputs+", traits: "+userTraits+" }]\n")
			r := install(t, webWith(def), nil)
			if tt.msg == "" {
				if r.err != nil {
					t.Errorf("Install: %v", r.err)
				}
				return
			}
			wantProblem(t, r.err, defFile, tt.msg)
		})
	}
}

// notifyFiles returns a workspace with the Package telegram, whose
// Definition is implementor of the Interface notify.up1x.dev/v1 that the
// kernel brings.
func notifyFiles(t *testing.T, implementor string) map[string]string {
	t.Helper()
	return map[string]string{
		"up1x.yaml":                       workspaceFile("", "telegram"),
		"pkgs/telegram/up1x-package.yaml": pluginPackage("telegram", "1.0.0", "{ kinds: [TelegramChannel], actions: true }", ""),
		"pkgs/telegram/bin/plugin":        "#!/bin/sh\n",
		"pkgs/telegram/defs/channel.yaml": implementor,
	}
}

// officialHere makes the workspace an official source, for the group
// notify.up1x.dev.
func officialHere(top string) *userconfig.Config {
	return &userconfig.Config{OfficialSources: []string{top}}
}

func TestImplementorOfTheExampleInterfaceIsInstalled(t *testing.T) {
	t.Parallel()
	implementor, err := os.ReadFile("../../spec/examples/definition-implementor.json")
	if err != nil {
		t.Fatal(err)
	}
	r := install(t, notifyFiles(t, string(implementor)), officialHere)
	if r.err != nil {
		t.Fatalf("Install: %v", r.err)
	}
	k, err := r.cat.Kind("telegram.example.dev/TelegramChannel")
	if err != nil {
		t.Fatal(err)
	}
	iface, err := r.cat.Interface("notify.up1x.dev/v1")
	if err != nil {
		t.Fatal(err)
	}
	im := k.Implementation(iface)
	if im == nil {
		t.Fatal("TelegramChannel does not implement notify.up1x.dev/v1")
	}
	if diff := cmp.Diff(map[string]string{"send": "send-message"}, im.Actions); diff != "" {
		t.Errorf("Actions (-want +got):\n%s", diff)
	}
}

// channel returns a Definition of telegram.example.dev/TelegramChannel that
// implements notify.up1x.dev/v1 as implements says, with a status schema
// status and the action send-message written as action.
func channel(implements, status, action string) string {
	s := "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: telegramchannels.telegram.example.dev }\nspec:\n" +
		"  group: telegram.example.dev\n  names: { kind: TelegramChannel, plural: telegramchannels }\n  owner: { plugin: telegram }\n" +
		"  implements: [" + implements + "]\n" +
		"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object }"
	if status != "" {
		s += ", status: " + status
	}
	return s + " } }]\n  actions: [" + action + "]\n"
}

func TestImplementorsMustFitTheInterface(t *testing.T) {
	t.Parallel()
	const (
		mapped = "{ interface: notify.up1x.dev/v1, map: { status.outputs.ready: 'self.status.conditions.exists(c, c.type == \"Ready\")' }, actions: { send: send-message } }"
		inputs = "{ required: [text], properties: { text: { type: string }, level: { enum: [info, warn, error] } } }"
		traits = "{ effect: write, reversibility: irreversible, privilege: user }"
	)
	send := func(inputs, traits string) string {
		return "{ name: send-message, inputs: " + inputs + ", traits: " + traits + " }"
	}
	tests := []struct {
		name, implements, status, action, msg string
	}{
		{"fits", mapped, "", send(inputs, traits), ""},
		{"output from the status", "{ interface: notify.up1x.dev/v1, actions: { send: send-message } }", "{ required: [ready], properties: { ready: { type: boolean } } }", send(inputs, traits), ""},
		{"wider inputs", mapped, "", send("{ required: [text], properties: { text: { type: string }, level: { type: string }, extra: { type: integer } } }", traits), ""},
		{"heavier traits", mapped, "", send(inputs, "{ effect: write, reversibility: irreversible, privilege: root }"), "needs the permission privileged"},
		{"missing output", "{ interface: notify.up1x.dev/v1, actions: { send: send-message } }", "", send(inputs, traits), "requires output ready"},
		{"optional output", "{ interface: notify.up1x.dev/v1, actions: { send: send-message } }", "{ properties: { ready: { type: boolean } } }", send(inputs, traits), "requires output ready"},
		{"output of another type", "{ interface: notify.up1x.dev/v1, actions: { send: send-message } }", "{ required: [ready], properties: { ready: { type: string } } }", send(inputs, traits), "requires output ready"},
		{"map of another type", "{ interface: notify.up1x.dev/v1, map: { status.outputs.ready: self.metadata.name }, actions: { send: send-message } }", "", send(inputs, traits), "the expression gives string"},
		{"map of a missing output", "{ interface: notify.up1x.dev/v1, map: { status.outputs.url: self.metadata.name, status.outputs.ready: 'true' }, actions: { send: send-message } }", "", send(inputs, traits), "has no output url"},
		{"map key", "{ interface: notify.up1x.dev/v1, map: { status.ready: 'true' }, actions: { send: send-message } }", "", send(inputs, traits), "a key of map is status.outputs.<output>"},
		{"map that does not compile", "{ interface: notify.up1x.dev/v1, map: { status.outputs.ready: self.spec.x.y + }, actions: { send: send-message } }", "", send(inputs, traits), "map of output ready"},
		{"extra required input", mapped, "", send("{ required: [text, chat], properties: { text: { type: string }, chat: { type: string }, level: { enum: [info, warn, error] } } }", traits), "requires input chat, which the Interface does not require"},
		{"missing input", mapped, "", send("{ required: [text], properties: { text: { type: string } } }", traits), "does not take input level"},
		{"narrower enum", mapped, "", send("{ required: [text], properties: { text: { type: string }, level: { enum: [info, warn] } } }", traits), "does not take every value of input level"},
		{"narrower type", mapped, "", send("{ required: [text], properties: { text: { type: string, enum: [hi] }, level: { enum: [info, warn, error] } } }", traits), "does not take every value of input text"},
		{"lighter traits", mapped, "", send(inputs, "{ effect: write, reversibility: reversible, privilege: user }"), "has a lighter reversibility than the Interface"},
		{"inputs from the spec", mapped, "", "{ name: send-message, inputsFrom: { path: spec.x }, traits: " + traits + " }", "cannot be shown to take the inputs"},
		{"missing action", "{ interface: notify.up1x.dev/v1, map: { status.outputs.ready: 'true' } }", "", send(inputs, traits), "has action send, which the kind does not have"},
		{"mapped action that is missing", "{ interface: notify.up1x.dev/v1, map: { status.outputs.ready: 'true' }, actions: { send: post } }", "", send(inputs, traits), "the kind has no action post"},
		{"mapped action of no Interface action", "{ interface: notify.up1x.dev/v1, map: { status.outputs.ready: 'true' }, actions: { send: send-message, ping: send-message } }", "", send(inputs, traits), "has no action ping"},
		{"missing Interface", "{ interface: notify.up1x.dev/v2 }", "", send(inputs, traits), "no installed Interface is notify.up1x.dev/v2"},
		{"implemented twice", mapped + ", " + mapped, "", send(inputs, traits), "implements notify.up1x.dev/v1 twice"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := install(t, notifyFiles(t, channel(tt.implements, tt.status, tt.action)), officialHere)
			if tt.msg == "" {
				if r.err != nil {
					t.Errorf("Install: %v", r.err)
				}
				return
			}
			wantProblem(t, r.err, "pkgs/telegram/defs/channel.yaml", tt.msg)
		})
	}
}

func TestSecretSourceResolvesWithoutWriting(t *testing.T) {
	t.Parallel()
	vault := func(traits string) map[string]string {
		return map[string]string{
			"up1x.yaml":                    workspaceFile("", "vault"),
			"pkgs/vault/up1x-package.yaml": pluginPackage("vault", "1.0.0", "{ kinds: [Vault], actions: true }", ""),
			"pkgs/vault/bin/plugin":        "#!/bin/sh\n",
			"pkgs/vault/defs/vault.yaml": definition("vault.example.com", "Vault", "vaults",
				"  owner: { plugin: vault }\n  implements: [{ interface: secretsource.up1x.dev/v1 }]\n"+
					"  actions:\n    - name: resolve\n"+
					"      inputs: { type: object, required: [secret, key], properties: { secret: { type: string }, key: { type: string } } }\n"+
					"      outputs: { type: object, required: [value], properties: { value: { type: string } } }\n"+
					"      traits: "+traits+"\n"),
		}
	}
	// The implementor needs no Package that declares the Interface: the
	// kernel brings it.
	if r := install(t, vault("{ effect: read, reversibility: reversible, idempotent: true, dryRun: true, privilege: user }"), nil); r.err != nil {
		t.Fatalf("Install of a secret source that reads: %v", r.err)
	}
	r := install(t, vault("{ effect: write, reversibility: reversible, idempotent: true, dryRun: true, privilege: user }"), nil)
	wantProblem(t, r.err, "pkgs/vault/defs/vault.yaml", "has effect write; a Run that resolves a Secret is not judged by Policy")
	// The traits of the Interface are the least an implementation has.
	r = install(t, vault("{ effect: none, reversibility: reversible, idempotent: true, dryRun: true, privilege: user }"), nil)
	wantProblem(t, r.err, "pkgs/vault/defs/vault.yaml", "has a lighter effect than the Interface")

	// A Composition of it would keep the value in the Run of its child.
	files := vault(readTraits)
	files["pkgs/vault/defs/safe.yaml"] = definition("vault.example.com", "Safe", "safes", "  owner: { compose: true }\n"+
		"  implements: [{ interface: secretsource.up1x.dev/v1 }]\n"+
		"  compose: [{ id: it, template: { apiVersion: vault.example.com/v1, kind: Vault } }]\n"+
		"  actions:\n    - name: resolve\n"+
		"      inputs: { type: object, required: [secret, key], properties: { secret: { type: string }, key: { type: string } } }\n"+
		"      steps: [{ name: a, target: compose/it, action: resolve, with: { secret: \"${inputs.secret}\", key: \"${inputs.key}\" } }]\n"+
		"      outputs: { value: \"${steps.a.outputs.value}\" }\n")
	files["pkgs/vault/defs/vault.yaml"] = strings.Replace(files["pkgs/vault/defs/vault.yaml"], "dryRun: false", "dryRun: true", 1)
	r = install(t, files, nil)
	wantProblem(t, r.err, "pkgs/vault/defs/safe.yaml", "vault.example.com/Safe is a Composition, which cannot implement secretsource.up1x.dev/v1 yet")
	delete(files, "pkgs/vault/defs/safe.yaml")
	if r = install(t, files, nil); r.err != nil {
		t.Errorf("Install without the Composition: %v", r.err)
	}
}

func TestKindWithoutSpecSchemaHasAnEmptySpec(t *testing.T) {
	t.Parallel()
	def := definition("web.example.com", "WebApp", "webapps", "  owner: { plugin: web }\n  versions: [{ name: v1 }]\n  actions: [{ name: deploy, traits: "+userTraits+" }]\n")
	r := mustInstall(t, webWith(def))
	k, err := r.cat.Kind("web.example.com/WebApp")
	if err != nil {
		t.Fatal(err)
	}
	if k.Schema == nil {
		t.Fatal("the kind has no spec schema")
	}
	if err := k.Schema.Validate(map[string]any{}); err != nil {
		t.Errorf("an empty spec: %v", err)
	}
	if err := k.Schema.Validate(map[string]any{"image": "x"}); err == nil || !strings.Contains(err.Error(), "image") {
		t.Errorf("a spec with a field: %v, want an error naming the field", err)
	}
}

func TestWhatAnInterfaceSaysCannotBeUndoneIsNotAssumedOfItsImplementation(t *testing.T) {
	t.Parallel()
	const inputs = "{ required: [text], properties: { text: { type: string }, level: { enum: [info, warn, error] } } }"
	r := install(t, notifyFiles(t, channel("{ interface: notify.up1x.dev/v1, map: { status.outputs.ready: 'true' }, actions: { send: send-message } }", "",
		"{ name: send-message, inputs: "+inputs+", traits: { effect: write, privilege: user } }, { name: own, traits: { effect: write, privilege: user } }")), officialHere)
	if r.err != nil {
		t.Fatalf("Install: %v", r.err)
	}
	k, err := r.cat.Kind("telegram.example.dev/TelegramChannel")
	if err != nil {
		t.Fatal(err)
	}
	for action, assumed := range map[string]bool{"send-message": false, "own": true} {
		got, err := k.Traits(action, k.Action(action).Traits.Complete(), map[string]any{})
		if err != nil || got.Reversibility != kinds.Irreversible || got.Assumed != assumed || got.Privilege != kinds.PrivilegeUser {
			t.Errorf("traits of %s = %+v (%v), want irreversible, assumed %t, and else as written", action, got, err, assumed)
		}
	}
}

func TestAnOutputTakesItsTypeFromAnInputOfItsAction(t *testing.T) {
	t.Parallel()
	const inputs = ", inputs: { properties: { output: { type: string } } }"
	for name, tt := range map[string]struct{ inputs, outputs, msg string }{
		"an input":                 {inputs, "{ value: { x-up1x-type-from: output } }", ""},
		"an input of another":      {"", "{ value: { x-up1x-type-from: output } }", "it has no input output"},
		"no name":                  {inputs, "{ value: { x-up1x-type-from: true } }", "it has no input true"},
		"a field of an output":     {inputs, "{ value: { type: object, properties: { a: { x-up1x-type-from: output } } } }", "not a field inside one"},
		"some values of an output": {inputs, "{ value: { anyOf: [{ x-up1x-type-from: output }] } }", "at the top of the outputs of the action"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			def := webApp("{}", "  actions:\n    - { name: other"+inputs+", traits: "+userTraits+" }\n    - { name: deploy"+tt.inputs+", outputs: { properties: "+tt.outputs+" }, traits: "+userTraits+" }\n")
			r := install(t, webWith(def), nil)
			if tt.msg != "" {
				wantProblem(t, r.err, defFile, tt.msg)
				return
			}
			if r.err != nil {
				t.Fatal(r.err)
			}
			k, _ := r.cat.Kind("web.example.com/WebApp")
			if got := k.TypedOutputs("deploy"); len(got) != 1 || got["value"] != "output" || k.TypedOutputs("other") != nil {
				t.Errorf("TypedOutputs = %v, want value from output", got)
			}
		})
	}
}

func TestTheLongestTimeoutOfAnAction(t *testing.T) {
	t.Parallel()
	const from = ", timeoutFrom: { path: spec.wait, max: 2h }"
	for fields, want := range map[string]string{
		"":                              "5m",
		", timeout: 1h":                 "1h",
		from:                            "2h",
		", maxTimeout: 24h":             "24h",
		from + ", maxTimeout: 30m":      "30m",
		", timeout: 1m, maxTimeout: 2m": "2m",
	} {
		k, err := mustInstall(t, webWith(webApp("{ wait: { type: string } }", "  actions: [{ name: deploy"+fields+", traits: "+userTraits+" }]\n"))).cat.Kind("web.example.com/WebApp")
		if err != nil {
			t.Fatal(err)
		}
		d, err := kinds.ParseDuration(want)
		if err != nil {
			t.Fatal(err)
		}
		if err := k.CheckTimeout("deploy", d.Milliseconds()); err != nil {
			t.Errorf("%s: %v, want %s taken", fields, err, want)
		}
		if err := k.CheckTimeout("deploy", d.Milliseconds()+1000); err == nil || !strings.Contains(err.Error(), "is longer than "+want+", the longest that action deploy of web.example.com/WebApp takes") {
			t.Errorf("%s: %v, want what is longer than %s refused", fields, err, want)
		}
	}
}
