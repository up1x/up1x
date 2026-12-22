package apply_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/check"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/store"
)

// officialEntry starts an entry file of a workspace with official Packages
// and one with a data kind and a Composition. It has six lines, so that what follows starts at line 7.
const officialEntry = `up1x: 1
project: { name: shop }
packages:
  - ./plugins/exec
  - ./plugins/runtime
  - ./pkgs/site
`

// composition returns the Definition of a Composition kind named kind, whose
// spec has the field image, with the compose list and more of its spec.
func composition(kind, more string) string {
	plural := strings.ToLower(kind) + "s"
	return "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: " + plural + ".site.example.com }\nspec:\n" +
		"  group: site.example.com\n  names: { kind: " + kind + ", plural: " + plural + " }\n  owner: { compose: true }\n" +
		"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: { backend: { type: string }, net: { type: string } } } } }]\n" + more
}

// officialFiles are the files of the workspace of officialEntry with more
// in the entry file.
func officialFiles(t *testing.T, more string) map[string]string {
	t.Helper()
	out := map[string]string{
		"up1x.yaml":                   officialEntry + more,
		"pkgs/site/up1x-package.yaml": "package: { name: site, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
		"pkgs/site/defs/note.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: notes.site.example.com }\nspec:\n" +
			"  group: site.example.com\n  names: { kind: Note, plural: notes }\n  shorthand: notes\n  owner: { data: true }\n" +
			"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: { text: { type: string } } } } }]\n",
		"pkgs/site/defs/pair.yaml": composition("Pair", "  shorthand: pairs\n  compose:\n"+
			"    - { id: net, template: { apiVersion: runtime.up1x.dev/v1alpha1, kind: Network, metadata: { name: shared }, spec: {} } }\n"+
			"    - { id: db, template: { apiVersion: runtime.up1x.dev/v1alpha1, kind: Service, spec: { backend: docker, image: db, networks: [network/shared] } } }\n"+
			"    - { id: web, template: { apiVersion: runtime.up1x.dev/v1alpha1, kind: Service, spec: { backend: docker, image: web, networks: [\"network/${self.spec.net}\"], env: { DB: \"${db.status.outputs.unit}\" } } } }\n"),
	}
	for _, name := range []string{"exec", "runtime"} {
		dir := filepath.Join("..", "..", "plugins", name)
		out["plugins/"+name+"/bin/up1x-"+name] = "#!/bin/sh\n"
		for _, pattern := range []string{"up1x-package.yaml", "defs/*.yaml", "objects/*.yaml"} {
			paths, err := filepath.Glob(filepath.Join(dir, pattern))
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range paths {
				data, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				rel, err := filepath.Rel(dir, p)
				if err != nil {
					t.Fatal(err)
				}
				out["plugins/"+name+"/"+filepath.ToSlash(rel)] = string(data)
			}
		}
	}
	return out
}

// newOfficial is a trusted workspace of officialFiles.
func newOfficial(t *testing.T, more string) *wsEnv {
	t.Helper()
	e := newWorkspace(t, officialFiles(t, more))
	if err := os.MkdirAll(e.cfg.Path(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.cfg.Path(), "config.yaml"), []byte("dev: { officialSources: ["+e.dir+"] }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.trust()
	return e
}

func (e *wsEnv) check(layer *apply.Layer) []check.Finding {
	e.t.Helper()
	found, err := e.ws.Check(e.t.Context(), apply.CheckRequest{Layer: layer, Owner: owner})
	if err != nil {
		e.t.Fatalf("Check: %v", err)
	}
	return found
}

// brief returns the findings as <level> <code> <file>:<line>, without the
// place for one that has none.
func brief(fs []check.Finding) []string {
	var out []string
	for _, f := range fs {
		s := string(f.Level) + " " + f.Code
		if f.File != "" {
			s += fmt.Sprintf(" %s:%d", f.File, f.Line)
		}
		out = append(out, s)
	}
	return out
}

func TestCheckFindsWhatAFileLikelyDoesNotWant(t *testing.T) {
	service := func(spec string) string { return "services:\n  web:\n    " + spec + "\n" }
	policy := func(item string) string { return "policies:\n  - { name: p, " + item + " }\n" }
	command := func(spec string) string { return "commands:\n  show:\n    " + spec + "\n" }
	role := func(when string) string {
		return "---\napiVersion: up1x.dev/v1alpha1\nkind: Role\nmetadata: { name: r }\nspec:\n  rules:\n    - kinds: [exec.up1x.dev/Command]\n      verbs: [run]\n      when: " + when + "\n"
	}
	tests := []struct {
		name string
		// bad gives want, and good nothing of the same code.
		bad, good string
		want      string
	}{
		{"an allow of any command on this machine", policy("kind: Host, action: exec, allow: true"), policy("kind: Host, action: probe, allow: true"), "warning AllowsAnyCommand up1x.yaml:8"},
		{"an allow of irreversible actions of any kind", policy("when: irreversible, allow: true"), policy("when: read, allow: true"), "warning AllowsAnyCommand up1x.yaml:8"},
		{
			"an allow of the Host of this machine by its name",
			policy("kind: Host, action: exec-root, if: \"object.metadata.name == 'local'\", allow: true"),
			policy("kind: Host, action: exec-root, if: \"object.metadata.name == 'local' && run.inputs[?'args'].orValue([]) == ['uptime']\", allow: true"),
			"warning AllowsAnyCommand up1x.yaml:8",
		},
		{
			"an allow on a surface other than a terminal",
			"---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: p }\nspec:\n  match: { kinds: [exec.up1x.dev/Host], actions: [exec], surfaces: [event] }\n  decision: allow\n",
			"---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: p }\nspec:\n  match: { kinds: [exec.up1x.dev/Host], traits: { privilege: [root] } }\n  decision: allow\n",
			"warning AllowsAnyCommand up1x.yaml:8",
		},
		{
			"an allow by a label of a kind without traits",
			policy("kind: Command, action: run, if: \"object.metadata.labels[?'safe'].orValue('') == 'yes'\", allow: true"),
			policy("kind: Command, action: run, if: \"object.metadata.name == 'show'\", allow: true"),
			"warning AllowsByLabel up1x.yaml:8",
		},
		{
			"an allow by match.labels",
			"---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: p }\nspec:\n  match:\n    kinds: [exec.up1x.dev/Command]\n    actions: [run]\n    labels: { safe: \"yes\" }\n  decision: allow\n",
			"---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: p }\nspec:\n  match:\n    kinds: [exec.up1x.dev/Command]\n    labels: { safe: \"yes\" }\n  decision: allow\n",
			"warning AllowsByLabel up1x.yaml:15",
		},
		{"an approval of a group", policy("kind: Command, approve: ops"), policy("kind: Command, approve: owner"), "warning ApprovalMerged up1x.yaml:8"},
		{"an approval of two people", policy("kind: Command, approve: { from: owner, quorum: 2 }"), policy("kind: Command, approve: { from: owner, quorum: 1 }"), "warning ApprovalMerged up1x.yaml:8"},
		{"a Role", role("\"true\""), "", "warning RoleNotInForce up1x.yaml:8"},
		{
			"a RoleBinding",
			"---\napiVersion: up1x.dev/v1alpha1\nkind: RoleBinding\nmetadata: { name: b }\nspec: { role: r, subjects: [\"group:dev\"] }\n", "",
			"warning RoleNotInForce up1x.yaml:8",
		},
		{"a large object of a data kind", "notes:\n  big:\n    text: " + strings.Repeat("x", 60<<10) + "\n", "notes:\n  big:\n    text: " + strings.Repeat("x", 40<<10) + "\n", "warning DataNearLimit up1x.yaml:8"},
		{
			"an hour without a zone in a Policy",
			policy("kind: Command, if: \"now().getHours() < 6\", deny: at night"), policy("kind: Command, if: \"now().getHours(project.timezone) < 6\", deny: at night"),
			"warning TimeWithoutZone up1x.yaml:8",
		},
		{"an hour without a zone in a template", command("{ argv: [env], env: { H: \"at ${timestamp('2026-12-22T03:00:00Z').getHours()}\" } }"), command("{ argv: [env], env: { H: \"at ${timestamp('2026-12-22T03:00:00Z').getHours('UTC')}\" } }"), "warning TimeWithoutZone up1x.yaml:9"},
		{"an hour without a zone in a Role", role("now().getHours() < 6"), role("now().getHours(project.timezone) < 6"), "warning TimeWithoutZone up1x.yaml:15"},
		{
			"a key of a map in a Policy",
			policy("kind: Command, if: \"object.metadata.labels.env == 'prod'\", deny: not in prod"),
			policy("kind: Command, if: \"'env' in object.metadata.labels && object.metadata.labels.env == 'prod'\", deny: not in prod"),
			"warning UnguardedMapKey up1x.yaml:8",
		},
		{"a key of a map in a Role", role("object.metadata.labels['env'] == 'dev'"), role("has(object.metadata.labels.env) && object.metadata.labels['env'] == 'dev'"), "warning UnguardedMapKey up1x.yaml:15"},
		{
			"a Policy over a value of the Run",
			"pairs:\n  one: { net: shared }\n" + policy("kind: Service, if: \"object.spec.env[?'DB'].orValue('') == 'x'\", deny: not x"),
			"pairs:\n  one: { net: shared }\n" + policy("kind: Service, if: \"object.spec.image == 'x'\", deny: not x"),
			"warning PolicyNeedsRuntimeValue up1x.yaml:8",
		},
		{"a word without quotes", command("{ argv: [echo], env: { DEBUG: yes } }"), command("{ argv: [echo], env: { DEBUG: \"yes\" } }"), "warning UnquotedBoolean up1x.yaml:9"},
		{"a spec that is not valid", service("{ backend: podman }"), service("{ backend: launchd, command: [run] }"), "error InvalidSpec up1x.yaml:9"},
		{"a kind that is not installed", "---\napiVersion: nope.example.com/v1\nkind: Nope\nmetadata: { name: n }\n", "", "error InvalidSpec up1x.yaml:9"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newOfficial(t, "")
			e.write("up1x.yaml", officialEntry+tt.bad)
			got := e.check(nil)
			if !slices.Contains(brief(got), tt.want) {
				t.Errorf("check finds %+v, want %s", got, tt.want)
			}
			for _, f := range got {
				if f.Message == "" || (f.Suggestion == "" && f.Level == check.LevelWarning) {
					t.Errorf("finding %+v has no message or suggestion", f)
				}
			}
			code := strings.Fields(tt.want)[1]
			e.write("up1x.yaml", officialEntry+tt.good)
			if got := e.check(nil); slices.ContainsFunc(got, func(f check.Finding) bool { return f.Code == code || f.Level == check.LevelError }) {
				t.Errorf("check of the good file finds %+v, want no %s", got, code)
			}
		})
	}
}

func TestCheckTakesTheSelfApproveOfTheProfile(t *testing.T) {
	e := newOfficial(t, "")
	for approve, want := range map[string]bool{"owner": true, "{ from: owner, selfApprove: true }": false} {
		e.write("up1x.yaml", strings.Replace(officialEntry, "name: shop", "name: shop, profile: serve", 1)+"policies: [{ name: p, kind: Command, approve: "+approve+" }]\n")
		if got := brief(e.check(nil)); slices.Contains(got, "warning ApprovalMerged up1x.yaml:7") != want {
			t.Errorf("check of approve: %s = %q, want ApprovalMerged: %t", approve, got, want)
		}
	}
}

func TestCheckCountsTheObjectsOfADataKind(t *testing.T) {
	notes := func(n int) string {
		var b strings.Builder
		b.WriteString("notes:\n")
		for i := range n {
			fmt.Fprintf(&b, "  n%d: { text: x }\n", i)
		}
		return b.String()
	}
	e := newOfficial(t, notes(check.MaxDataObjects*8/10))
	if got := brief(e.check(nil)); !slices.Equal(got, []string{"warning DataNearLimit"}) {
		t.Errorf("check = %v, want one DataNearLimit", got)
	}
	e.write("up1x.yaml", officialEntry+notes(3))
	if got := e.check(nil); len(got) != 0 {
		t.Errorf("check = %+v, want nothing", got)
	}
}

func TestCheckFindsNestedWorkspaces(t *testing.T) {
	e := newOfficial(t, "")
	e.write("apps/one/up1x.yml", "up1x: 1\n")
	e.write("apps/one/deep/up1x.yaml", "up1x: 1\n")
	e.write("node_modules/x/up1x.yaml", "up1x: 1\n")
	if got := brief(e.check(nil)); !slices.Equal(got, []string{"warning NestedWorkspace apps/one/up1x.yml:0"}) {
		t.Errorf("check = %v, want the workspace in apps/one alone", got)
	}
}

func TestCheckReadsTheWordsOfEveryFile(t *testing.T) {
	e := newOfficial(t, "")
	e.write("up1x.yaml", officialEntry+"include: [more/*.yaml]\npolicies: [{ file: ops/p.yaml }]\n")
	e.write("more/c.yaml", "apiVersion: exec.up1x.dev/v1alpha1\nkind: Command\nmetadata: { name: c }\nspec:\n  argv: [echo, off]\n")
	e.write("ops/p.yaml", "apiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: p }\nspec: { match: { labels: { a: no } }, decision: deny }\n")
	e.write("up1x.prod.yaml", "apiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: o }\nspec:\n  target: { kind: Command, name: c }\n  patch: { metadata: { labels: { a: on } } }\n")
	want := []string{"warning UnquotedBoolean more/c.yaml:5", "warning UnquotedBoolean ops/p.yaml:4", "warning UnquotedBoolean up1x.prod.yaml:6"}
	if got := brief(e.check(&apply.Layer{None: true})); !slices.Equal(got, want) {
		t.Errorf("check = %v, want %v", got, want)
	}
}

func TestCheckTellsWhatAChangeOfTheLayerDrops(t *testing.T) {
	e := newOfficial(t, "commands:\n  show: { argv: [echo] }\n---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: prod }\n"+
		"spec: { match: { labels: { env: prod } }, decision: deny, message: never }\n")
	e.write("up1x.prod.yaml", "apiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: o }\nspec:\n  target: { kind: Command, name: show }\n  patch: { metadata: { labels: { env: prod } } }\n")
	if _, err := e.ws.Check(t.Context(), apply.CheckRequest{Owner: owner}); reasonOf(err) != apply.ReasonLayerRequired {
		t.Errorf("Check without a layer = %v, want LayerRequired", err)
	}
	e.apply(apply.WorkspaceRequest{Layer: &apply.Layer{Name: "prod"}, SaveOnly: true})
	if got := e.check(nil); len(got) != 0 {
		t.Errorf("check with the same layer = %+v, want nothing", got)
	}
	got := e.check(&apply.Layer{None: true})
	if !slices.Equal(brief(got), []string{"warning LayerDropsLabels up1x.yaml:8"}) {
		t.Fatalf("check without the layer = %+v, want the Command that loses its label", got)
	}
	for _, want := range []string{"prod", "without a layer", "env", "Command/show", "Policies prod"} {
		if !strings.Contains(got[0].Message, want) {
			t.Errorf("message = %q, want it to name %s", got[0].Message, want)
		}
	}
}

func TestCheckListsWhatIsOnlyInTheStore(t *testing.T) {
	e := newOfficial(t, "commands:\n  show: { argv: [echo] }\n")
	res := e.apply(apply.WorkspaceRequest{SaveOnly: true}).Installed
	a := &apply.Applier{Store: e.store, Catalog: res.Catalog, Project: res.Project, Policies: res.Policies, Now: e.ws.Now}
	if _, err := a.Apply(t.Context(), apply.Request{
		Objects:      []object.Object{{APIVersion: "exec.up1x.dev/v1alpha1", Kind: "Command", Metadata: object.Meta{Name: "agents"}, Spec: map[string]any{"argv": []any{"echo"}}}},
		FieldManager: "api/agent", Principal: owner.AsAgent(), Surface: principal.MCP, SaveOnly: true,
	}); err != nil {
		t.Fatal(err)
	}
	got := e.check(nil)
	if len(got) != 1 || got[0].Code != check.OnlyInStore || got[0].Object != "Command/agents" || !strings.Contains(got[0].Suggestion, "up1x get command/agents -o yaml") {
		t.Errorf("check = %+v, want Command/agents only in the store", got)
	}
}

func TestCheckWritesNeitherTheStoreNorTheLock(t *testing.T) {
	e := newOfficial(t, "commands:\n  show: { argv: [echo] }\n")
	e.apply(apply.WorkspaceRequest{SaveOnly: true})
	// The next apply changes objects, prunes one and changes the lock.
	e.write("up1x.yaml", officialEntry+"services:\n  web: { backend: process, command: [run] }\npolicies: [{ name: p, kind: Service, approve: ops }]\n")
	dump := func() string {
		t.Helper()
		var b strings.Builder
		b.WriteString(e.lockFile())
		page, err := e.store.List(t.Context(), store.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "%s\n", page.ResourceVersion)
		for _, rec := range page.Items {
			fmt.Fprintf(&b, "%+v\n", rec)
		}
		return b.String()
	}
	before := dump()
	if got := brief(e.check(nil)); !slices.Contains(got, "warning ApprovalMerged up1x.yaml:9") {
		t.Errorf("check = %v, want what the new file has", got)
	}
	if after := dump(); after != before {
		t.Errorf("check changed the store or the lock from\n%s\nto\n%s", before, after)
	}
}

func TestCheckNeedsATrustedWorkspace(t *testing.T) {
	e := newWorkspace(t, wsFiles(devEntry))
	if _, err := e.ws.Check(t.Context(), apply.CheckRequest{Owner: owner}); reasonOf(err) != apply.ReasonWorkspaceNotTrusted {
		t.Errorf("Check = %v, want WorkspaceNotTrusted", err)
	}
	e.trust()
	if got := e.check(nil); len(got) != 0 {
		t.Errorf("check = %+v, want nothing", got)
	}
}

func TestCheckPlacesAProblemOfAFile(t *testing.T) {
	e := newWorkspace(t, wsFiles(devEntry))
	e.trust()
	e.write("up1x.yaml", devEntry+"policies:\n  - { name: p, kind: Nope, deny: no }\n")
	got := e.check(nil)
	if !slices.Equal(brief(got), []string{"error InvalidSpec up1x.yaml:5"}) {
		t.Errorf("check = %+v, want the item of the Policy", got)
	}
}

func TestCheckTellsThatAnApplyRefusesAnOfficialSource(t *testing.T) {
	e := newOfficial(t, "")
	if err := os.WriteFile(filepath.Join(e.cfg.Path(), "config.yaml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// The lock file still has the Packages that the entry file no longer
	// lists.
	e.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\n")
	if _, err := e.try(apply.WorkspaceRequest{SaveOnly: true}); reasonOf(err) != apply.ReasonInvalidSpec {
		t.Fatalf("Apply = %v, want InvalidSpec", err)
	}
	got := e.check(nil)
	if len(got) != 1 || got[0].Level != check.LevelError || !strings.Contains(got[0].Message, "dev.officialSources") {
		t.Errorf("check = %+v, want an error about dev.officialSources", got)
	}
}

func TestCheckNamesOnlyTheActionsThatAnAllowFrees(t *testing.T) {
	e := newOfficial(t, "")
	e.write("up1x.yaml", officialEntry+"policies: [{ name: p, when: irreversible, allow: true }]\n")
	got := e.check(nil)
	if len(got) != 1 || got[0].Code != check.AllowsAnyCommand || !strings.Contains(got[0].Message, "lets exec of Host/local") {
		t.Errorf("check = %+v, want exec alone, since exec-root still asks for root", got)
	}
}

func TestCheckTellsOfEveryPolicyThatNeedsARuntimeValue(t *testing.T) {
	e := newOfficial(t, "")
	const when = "kind: Service, if: \"object.spec.env[?'DB'].orValue('') == 'x'\", "
	e.write("up1x.yaml", officialEntry+"pairs:\n  one: { net: shared }\npolicies:\n  - { name: a, "+when+"deny: not x }\n  - { name: b, "+when+"approve: owner }\n")
	got := map[string]bool{}
	for _, f := range e.check(nil) {
		for _, p := range []string{"a", "b"} {
			if f.Code == "PolicyNeedsRuntimeValue" && strings.Contains(f.Message, "the Policy "+p+" ") {
				got[p] = true
			}
		}
	}
	if len(got) != 2 {
		t.Errorf("Policies found = %v, want a and b", got)
	}
}

func TestCheckListsEveryProblemAtOnePlace(t *testing.T) {
	e := newOfficial(t, "")
	e.write("up1x.yaml", officialEntry+"services:\n  web: { backend: launchd, command: [run] }\n---\napiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: o }\n"+
		"spec:\n  target: { kind: Service, name: web }\n  patch: { spec: { scope: nope, workdir: 1 } }\n")
	got := e.check(nil)
	for _, field := range []string{"/spec/scope", "/spec/workdir"} {
		if !slices.ContainsFunc(got, func(f check.Finding) bool {
			return f.Code == apply.ReasonInvalidSpec && strings.Contains(f.Message, field)
		}) {
			t.Errorf("check = %+v, want a problem of %s", got, field)
		}
	}
}

func TestCheckTellsOfAFieldConflictAndChecksTheRest(t *testing.T) {
	e := newOfficial(t, "commands:\n  show: { argv: [echo] }\n")
	res := e.apply(apply.WorkspaceRequest{SaveOnly: true}).Installed
	a := &apply.Applier{Store: e.store, Catalog: res.Catalog, Project: res.Project, Policies: res.Policies, Now: e.ws.Now}
	if _, err := a.Apply(t.Context(), apply.Request{
		Objects:      []object.Object{{APIVersion: "exec.up1x.dev/v1alpha1", Kind: "Command", Metadata: object.Meta{Name: "show"}, Spec: map[string]any{"workdir": "/srv"}}},
		FieldManager: "api/agent", Principal: owner.AsAgent(), Surface: principal.MCP, SaveOnly: true,
	}); err != nil {
		t.Fatal(err)
	}
	e.write("up1x.yaml", officialEntry+"commands:\n  show:\n    argv: [echo]\n    workdir: /tmp\npolicies: [{ name: p, kind: Command, approve: ops }]\n")
	want := []string{"error FieldConflict up1x.yaml:10", "warning ApprovalMerged up1x.yaml:11"}
	if got := brief(e.check(nil)); !slices.Equal(got, want) {
		t.Errorf("check = %v, want %v", got, want)
	}
}

func TestCheckOfAPackageThatIsTakenOut(t *testing.T) {
	const without = "up1x: 1\nproject: { name: shop }\npackages: [./plugins/runtime, ./pkgs/site]\n"
	t.Run("while a Command of the user exists", func(t *testing.T) {
		e := newOfficial(t, "commands:\n  show: { argv: [echo] }\n")
		e.apply(apply.WorkspaceRequest{SaveOnly: true})
		e.write("up1x.yaml", without)
		got := e.check(nil)
		if !slices.ContainsFunc(got, func(f check.Finding) bool {
			return f.Level == check.LevelError && f.Code == apply.ReasonPackageInUse && strings.Contains(f.Message, "Command/show")
		}) {
			t.Errorf("check = %+v, want an error that names Command/show", got)
		}
	})
	t.Run("while only its own objects exist", func(t *testing.T) {
		e := newOfficial(t, "")
		e.apply(apply.WorkspaceRequest{SaveOnly: true})
		e.write("up1x.yaml", without)
		got := e.check(nil)
		if len(got) != 1 || got[0].Level != check.LevelWarning || got[0].Code != check.WaitsForDeletion || !strings.Contains(got[0].Message, "Host/local") {
			t.Errorf("check = %+v, want a warning that names Host/local", got)
		}
	})
}

func TestCheckWaitsForAnObjectThatIsBeingDeleted(t *testing.T) {
	e := newOfficial(t, "commands:\n  show: { argv: [echo] }\n")
	e.apply(apply.WorkspaceRequest{SaveOnly: true})
	rec, err := e.record("exec.up1x.dev/v1alpha1", "Command", "show")
	if err != nil {
		t.Fatal(err)
	}
	rec.Object.Metadata.DeletionTimestamp = &now
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Update(t.Context(), rec, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	got := e.check(nil)
	if !slices.Equal(brief(got), []string{"warning WaitsForDeletion up1x.yaml:8"}) || got[0].Object != "Command/show" {
		t.Errorf("check = %+v, want a warning about Command/show", got)
	}
}

func TestCheckTellsOfAnObjectTakenOutThatOthersReferTo(t *testing.T) {
	const web = "services:\n  web:\n    backend: docker\n    image: web\n"
	const mount = "    volumes: [{ volume: volume/data, path: /data }]\n"
	e := newOfficial(t, web+mount+"volumes: { data: {} }\n")
	e.apply(apply.WorkspaceRequest{SaveOnly: true})

	e.write("up1x.yaml", officialEntry+web+mount)
	if _, err := e.try(apply.WorkspaceRequest{DryRun: true}); reasonOf(err) != apply.ReasonObjectInUse {
		t.Fatalf("Apply = %v, want ObjectInUse", err)
	}
	got := e.check(nil)
	if !slices.Equal(brief(got), []string{"error ObjectInUse up1x.yaml:8"}) || got[0].Object != "Service/web" || !strings.Contains(got[0].Message, "Volume/data") {
		t.Errorf("check = %+v, want an error at Service/web that names Volume/data", got)
	}

	e.write("up1x.yaml", officialEntry+web)
	if got := e.check(nil); len(got) != 0 {
		t.Errorf("check without the reference = %+v, want nothing", got)
	}
}

func TestCheckTellsOfAnObjectTakenOutThatCannotBeDeletedYet(t *testing.T) {
	e := newOfficial(t, "services:\n  web: { backend: docker, image: \"${refs['service/db'].status.outputs.unit}\" }\n  db: { backend: docker, image: db }\n")
	e.apply(apply.WorkspaceRequest{SaveOnly: true})
	e.write("up1x.yaml", officialEntry)
	if _, err := e.try(apply.WorkspaceRequest{DryRun: true}); err == nil {
		t.Fatal("the apply deletes Service/web, which reads the outputs of a Service that has none")
	}
	got := e.check(nil)
	if !slices.Equal(brief(got), []string{"error RefsNotReady"}) || !strings.Contains(got[0].Message, "delete Service/web") {
		t.Errorf("check = %+v, want an error that names Service/web", got)
	}
}
