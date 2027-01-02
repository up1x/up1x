package rules_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/up1x/up1x/cmd/up1x/internal/bundled"
	"github.com/up1x/up1x/cmd/up1x/internal/rules"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/check"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/userconfig"
)

// entry starts the entry file of a workspace. It has eight lines, so that
// what follows starts at line 9.
const entry = `# A workspace with a Package of its own. The kinds that
# the rules are about come with up1x, so no line under
# packages names what brings them, and the Package site
# uses some of them too.
up1x: 1
project: { name: shop }
packages:
  - ./pkgs/site
`

// site is a Definition of a Composition kind with the fields backend and net.
func site(kind, plural, compose string) string {
	return "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: " + plural + ".site.example.com }\nspec:\n" +
		"  group: site.example.com\n  names: { kind: " + kind + ", plural: " + plural + " }\n  shorthand: " + plural + "\n  owner: { compose: true }\n" +
		"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: { backend: { type: string }, net: { type: string } } } } }]\n  compose:\n" + compose
}

// newWorkspace is a trusted workspace whose entry file is entry, and a
// function that checks it with more after that.
func newWorkspace(t *testing.T) func(more string) []check.Finding {
	t.Helper()
	ws, find := openWorkspace(t)
	// What only stops with the kernel, or waits for an approval, has tests of its own.
	ws.AlwaysOn = func() bool { return true }
	return func(more string) []check.Finding {
		t.Helper()
		return slices.DeleteFunc(find(more), func(f check.Finding) bool { return f.Code == rules.TriggerWaitsForApproval })
	}
}

// openWorkspace is newWorkspace with what checks it, which finds all there is.
func openWorkspace(t *testing.T) (*apply.Workspace, func(more string) []check.Finding) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write := func(p, content string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	const docker = "apiVersion: runtime.up1x.dev/v1alpha1, kind: Service, spec: { backend: docker"
	for name, content := range map[string]string{
		"up1x.yaml":                   entry,
		"pkgs/site/up1x-package.yaml": "package: { name: site, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
		"pkgs/site/defs/dev.yaml": site("Dev", "devs",
			"    - { id: app, template: { apiVersion: runtime.up1x.dev/v1alpha1, kind: Service, spec: { backend: \"${self.spec.backend}\", image: app, command: [run] } } }\n"),
		"pkgs/site/defs/pair.yaml": site("Pair", "pairs",
			"    - { id: net, template: { apiVersion: runtime.up1x.dev/v1alpha1, kind: Network, metadata: { name: shared }, spec: {} } }\n"+
				"    - { id: db, template: { "+docker+", image: db, networks: [network/shared] } } }\n"+
				"    - { id: web, template: { "+docker+", image: web, networks: [\"network/${self.spec.net}\"], env: { DB: \"${db.status.outputs.host}\" } } } }\n"),
		"pkgs/site/defs/alarm.yaml": site("Alarm", "alarms",
			"    - { id: at, template: { apiVersion: events.up1x.dev/v1alpha1, kind: Source, metadata: { name: at }, spec: { type: cron, schedule: \"0 3 * * *\" } } }\n"+
				"    - { id: ring, template: { apiVersion: events.up1x.dev/v1alpha1, kind: Trigger, metadata: { name: ring }, spec: { source: source/at, run: [{ target: host/local, action: probe }] } } }\n"),
		"pkgs/site/defs/disk.yaml": site("Disk", "disks",
			"    - { id: data, template: { apiVersion: runtime.up1x.dev/v1alpha1, kind: Service, spec: { backend: launchd, command: [run] } } }\n"+
				"    - { id: app, template: { "+docker+", image: app, volumes: [\"${ {'bind': 'pkgs', 'path': data.status.outputs.log} }\"] } } }\n"),
	} {
		write(filepath.Join(dir, name), content, 0o600)
	}
	cfg, err := userconfig.Open(filepath.Join(t.TempDir(), "up1x"))
	if err != nil {
		t.Fatal(err)
	}
	own, err := packages.LoadBundled(t.Context(), bundled.Packages(), "0.1.0", "")
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "state.db"), store.Options{Workspace: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	owner := principal.User("ana")
	ws := &apply.Workspace{Store: s, Config: cfg, Dir: dir, Bundled: own, Rules: rules.Official()}
	if _, err := ws.Trust(t.Context(), apply.TrustRequest{Principal: owner}); err != nil {
		t.Fatalf("Trust: %v", err)
	}
	return ws, func(more string) []check.Finding {
		t.Helper()
		write(filepath.Join(dir, "up1x.yaml"), entry+more, 0o600)
		found, err := ws.Check(t.Context(), apply.CheckRequest{Owner: owner})
		if err != nil {
			t.Fatalf("Check: %v", err)
		}
		return found
	}
}

func TestWhatOnlyARuleFindsIsNoProblemOfAPreview(t *testing.T) {
	ws, find := openWorkspace(t)
	found := find("services: { k: { scope: system, backend: process, command: [up1x, kernel] } }\n")
	if !slices.ContainsFunc(found, func(f check.Finding) bool {
		return f.Code == rules.KernelInSystemService && f.Level == check.LevelError
	}) {
		t.Fatalf("check = %+v, want the error KernelInSystemService", found)
	}
	p, err := ws.Preview(t.Context(), apply.CheckRequest{Owner: principal.User("ana")})
	if err != nil || p == nil || !p.FromFiles || p.Problem != nil {
		t.Errorf("Preview = %+v, %v, want the kinds of the files and no problem, as an apply takes them", p, err)
	}
}

func TestRulesOfTheOfficialKinds(t *testing.T) {
	service := func(spec string) string { return "services:\n  web:\n    " + spec + "\n" }
	command := func(spec string) string { return "commands:\n  show:\n    " + spec + "\n" }
	trigger := func(run string) string {
		return "sources: { at: { type: cron, schedule: \"0 3 * * *\" } }\ntriggers:\n  t:\n    source: source/at\n    run:\n      - " + run + "\n"
	}
	const aSecret = "---\napiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: db }\nspec: {}\n"
	tests := []struct {
		name string
		// bad gives want alone, and good nothing.
		bad, good string
		want      string
	}{
		{"a Command that reads a key of ssh", command("argv: [cat, ~/.ssh/config]"), command("{ argv: [cat, ~/.ssh/config], logs: ephemeral }"), "warning SecretInLog up1x.yaml:11"},
		{"a script that reads .env", command("{ interpreter: [sh], script: \"set -a; . ./.env; env\" }"), command("{ interpreter: [node], script: console.log(process.env.HOME) }"), "warning SecretInLog up1x.yaml:11"},
		{"a script that reads .env.local", command("{ interpreter: [sh], script: \". ./.env.local\" }"), command("{ interpreter: [sh], script: \". ./env.local\" }"), "warning SecretInLog up1x.yaml:11"},
		{"a password in env", command("{ argv: [run], env: { DB_PASSWORD: x } }"), command("{ argv: [run], env: { DB_HOST: x, MONKEYS: z, PASSWORD: \"${project.name}\" }, secrets: { DB_PASSWORD: { secret: db, key: value } } }") + aSecret, "warning SecretInSpec up1x.yaml:11"},
		{"a key in the env of a Service", service("{ backend: docker, image: db, env: { api_key: x } }"), service("{ backend: docker, image: db, env: { API_KEY: \"\" }, secrets: { DB_PASSWORD: { secret: db, key: value } } }") + aSecret, "warning SecretInSpec up1x.yaml:11"},
		{
			"an event beside the word event",
			trigger("{ target: host/local, action: exec, with: { argv: [echo, \"${'event ' + event.type}\"] } }"),
			trigger("{ target: host/local, action: exec, with: { argv: [echo, \"${'event'}\"] } }"),
			"warning EventInArguments up1x.yaml:14",
		},
		{
			"an event in the arguments of a command",
			trigger("{ target: host/local, action: exec, with: { argv: [echo, \"${event.data.name}\"] } }"),
			trigger("{ target: host/local, action: exec, with: { argv: [echo, \"$${event.data.name}\"] } }"),
			"warning EventInArguments up1x.yaml:14",
		},
		{
			"a webhook that takes any request",
			"sources: { hook: { type: webhook, path: hook, insecure: true } }\n",
			"sources: { hook: { type: webhook, path: hook, verify: { secret: { secret: hook, key: value }, header: X-Sig } } }\n---\napiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: hook }\nspec: {}\n",
			"warning UnverifiedWebhook up1x.yaml:9",
		},
		{"a volume that names nothing", service("{ backend: docker, image: db, volumes: [{ path: /data }] }"), "volumes: { data: {} }\n" + service("{ backend: docker, image: db, volumes: [{ volume: volume/data, path: /data }, { bind: pkgs, path: /src }] }"), "error InvalidVolume up1x.yaml:11"},
		{
			"a volume that is not known yet", service("{ backend: docker, image: db, volumes: [{ path: /data }] }"), "disks:\n  one: {}\n", "error InvalidVolume up1x.yaml:11",
		},
		{"a program of the kernel", service("{ backend: process, command: [run] }"), service("{ backend: launchd, command: [run] }"), "warning ProcessBackend up1x.yaml:11"},
		{"a program of the kernel in a Composition", "devs:\n  one: { backend: process }\n", "devs:\n  one: { backend: launchd }\n", "warning ProcessBackend up1x.yaml:10"},
		{
			"the kernel as a service of the machine",
			service("{ backend: systemd, scope: system, command: [/usr/bin/up1x, -C, /srv, kernel] }"), service("{ backend: systemd, command: [/usr/bin/up1x, -C, /srv, kernel] }"),
			"error KernelInSystemService up1x.yaml:11",
		},
		{"two Services without a Network", "pairs:\n  one: { net: other }\nnetworks: { other: {} }\n", "pairs:\n  one: { net: shared }\n", "warning ServicesWithoutNetwork up1x.yaml:10"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			run := newWorkspace(t)
			got := run(tt.bad)
			if len(got) != 1 || fmt.Sprintf("%s %s %s:%d", got[0].Level, got[0].Code, got[0].File, got[0].Line) != tt.want || got[0].Suggestion == "" {
				t.Errorf("check finds %+v, want %s and what to do", got, tt.want)
			}
			if got := run(tt.good); len(got) != 0 {
				t.Errorf("check of the good file finds %+v, want nothing", got)
			}
		})
	}
}

func TestARoleThatLetsItsHoldersReadFromTheServerThroughASourceIsFound(t *testing.T) {
	run := newWorkspace(t)
	check := func(rule string) []string {
		var out []string
		for _, f := range run("---\napiVersion: up1x.dev/v1alpha1\nkind: Role\nmetadata: { name: dev }\nspec:\n  rules:\n    - { kinds: [exec.up1x.dev/Command], verbs: [apply] }\n    - " + rule + "\n") {
			if f.Code != "RoleNotInForce" {
				out = append(out, fmt.Sprintf("%s %s %s:%d", f.Level, f.Code, f.Object, f.Line))
			}
		}
		return out
	}
	if got := check("{ kinds: [events.up1x.dev/Trigger, events.up1x.dev/Source], verbs: [get, apply] }"); len(got) != 1 || got[0] != "warning SourceReadsServer Role/dev:16" {
		t.Errorf("check finds %q, want the rule that grants apply on Sources", got)
	}
	for _, rule := range []string{
		"{ kinds: [events.up1x.dev/Source], verbs: [apply], when: \"object.spec.type == 'webhook'\" }",
		"{ kinds: [events.up1x.dev/Source], verbs: [get, list, watch] }",
		"{ kinds: [events.up1x.dev/Trigger], verbs: [apply] }",
	} {
		if got := check(rule); len(got) != 0 {
			t.Errorf("check of %s finds %q, want nothing", rule, got)
		}
	}
}

func TestWhatStopsWithTheKernelIsWarnedOfOnlyWhereTheKernelStops(t *testing.T) {
	t.Parallel()
	ws, find := openWorkspace(t)
	const more = "alarms: { wake: {} }\nsources: { night: { type: cron, schedule: \"0 3 * * *\" }, idle: { type: cron, schedule: \"0 3 * * *\", suspend: true } }\n" +
		"triggers: { save: { source: source/night, run: [{ target: host/local, action: probe }] }, paused: { suspend: true, source: source/night, run: [{ target: host/local, action: probe }] }, runs: { system: true, run: [{ target: host/local, action: probe }] } }\n"
	stops := func() (out []string) {
		for _, f := range find(more) {
			if f.Code == check.StopsWithKernel {
				out = append(out, fmt.Sprintf("%s with %v", f.Object, f.Related))
			}
		}
		slices.Sort(out)
		return out
	}
	if got := stops(); !slices.Equal(got, []string{"Source/at with [Alarm/wake]", "Source/night with [Trigger/save]", "Trigger/runs with []"}) {
		t.Errorf("a local kernel: %v, want each Source, with its Trigger or its Composition, and the Trigger without one", got)
	}
	ws.AlwaysOn = func() bool { return true }
	if got := stops(); got != nil {
		t.Errorf("a kernel service: %v, want none", got)
	}
	ws.AlwaysOn, ws.Serve, ws.Owner = nil, true, "ana"
	if got := stops(); got != nil {
		t.Errorf("a server: %v, want none", got)
	}
}
