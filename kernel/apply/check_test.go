package apply_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/check"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/plugins"
)

// officialEntry starts an entry file of a workspace that has, besides the Packages of
// up1x, one with a data kind and a Composition. It has six lines, so that what
// follows starts at line 7.
const officialEntry = `# A shop.
up1x: 1
project: { name: shop }

packages:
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
func officialFiles(more string) map[string]string {
	return map[string]string{
		"up1x.yaml":                   officialEntry + more,
		"pkgs/site/up1x-package.yaml": "package: { name: site, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
		"pkgs/site/defs/note.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: notes.site.example.com }\nspec:\n" +
			"  group: site.example.com\n  names: { kind: Note, plural: notes }\n  shorthand: notes\n  owner: { data: true }\n" +
			"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: { text: { type: string } } } } }]\n",
		"pkgs/site/defs/pair.yaml": composition("Pair", "  shorthand: pairs\n  compose:\n"+
			"    - { id: net, template: { apiVersion: runtime.up1x.dev/v1alpha1, kind: Network, metadata: { name: shared }, spec: {} } }\n"+
			"    - { id: db, template: { apiVersion: runtime.up1x.dev/v1alpha1, kind: Service, spec: { backend: docker, image: db, networks: [network/shared] } } }\n"+
			"    - { id: web, template: { apiVersion: runtime.up1x.dev/v1alpha1, kind: Service, spec: { backend: docker, image: web, networks: [\"network/${self.spec.net}\"], env: { DB: \"${db.status.outputs.host}\" } } } }\n"),
	}
}

// bundled returns the Packages of the plugins of up1x 0.1.0.
func bundled(t *testing.T) []*packages.Package {
	t.Helper()
	return bundledWith(t, "0.1.0", nil)
}

// bundledWith is bundled of an up1x of the version version in which change[<plugin>/<file>] made that file
// what it returns.
func bundledWith(t *testing.T, version string, change map[string]func(string) string) []*packages.Package {
	t.Helper()
	var bundles []packages.Bundle
	for _, p := range plugins.All() {
		files := fstest.MapFS{}
		if err := fs.WalkDir(p.Files, ".", func(name string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, err := fs.ReadFile(p.Files, name)
			if fn := change[p.Name+"/"+name]; fn != nil {
				data = []byte(fn(string(data)))
			}
			files[name] = &fstest.MapFile{Data: data, Mode: 0o444}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		bundles = append(bundles, packages.Bundle{Name: p.Name, Files: files})
	}
	pkgs, err := packages.LoadBundled(t.Context(), bundles, version, version)
	if err != nil {
		t.Fatal(err)
	}
	return pkgs
}

// newOfficial is a trusted workspace of officialFiles.
func newOfficial(t *testing.T, more string) *wsEnv {
	t.Helper()
	e := newWorkspace(t, officialFiles(more))
	e.ws.Bundled = bundled(t)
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
	t.Parallel()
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
		{"an allow of irreversible actions of any kind", policy("reversibility: irreversible, allow: true"), policy("effect: read, allow: true"), "warning AllowsAnyCommand up1x.yaml:8"},
		{
			"an allow of the Host of this machine by its name",
			policy("kind: Host, action: exec-root, when: \"object.metadata.name == 'local'\", allow: true"),
			policy("kind: Host, action: exec-root, when: \"object.metadata.name == 'local' && run.inputs[?'args'].orValue([]) == ['uptime']\", allow: true"),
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
			policy("kind: Command, action: run, when: \"object.metadata.labels[?'safe'].orValue('') == 'yes'\", allow: true"),
			policy("kind: Command, action: run, when: \"object.metadata.name == 'show'\", allow: true"),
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
			policy("kind: Command, when: \"now().getHours() < 6\", deny: at night"), policy("kind: Command, when: \"now().getHours(project.timezone) < 6\", deny: at night"),
			"warning TimeWithoutZone up1x.yaml:8",
		},
		{"an hour without a zone in a template", command("{ argv: [env], env: { H: \"at ${timestamp('2026-12-22T03:00:00Z').getHours()}\" } }"), command("{ argv: [env], env: { H: \"at ${timestamp('2026-12-22T03:00:00Z').getHours('UTC')}\" } }"), "warning TimeWithoutZone up1x.yaml:9"},
		{"an hour without a zone in a Role", role("now().getHours() < 6"), role("now().getHours(project.timezone) < 6"), "warning TimeWithoutZone up1x.yaml:15"},
		{
			"a key of a map in a Policy",
			policy("kind: Command, when: \"object.metadata.labels.env == 'prod'\", deny: not in prod"),
			policy("kind: Command, when: \"'env' in object.metadata.labels && object.metadata.labels.env == 'prod'\", deny: not in prod"),
			"warning UnguardedMapKey up1x.yaml:8",
		},
		{"a key of a map in a Role", role("object.metadata.labels['env'] == 'dev'"), role("has(object.metadata.labels.env) && object.metadata.labels['env'] == 'dev'"), "warning UnguardedMapKey up1x.yaml:15"},
		{
			"a Policy over a value of the Run",
			"pairs:\n  one: { net: shared }\n" + policy("kind: Service, when: \"object.spec.env[?'DB'].orValue('') == 'x'\", deny: not x"),
			"pairs:\n  one: { net: shared }\n" + policy("kind: Service, when: \"object.spec.image == 'x'\", deny: not x"),
			"warning PolicyNeedsRuntimeValue up1x.yaml:8",
		},
		{"a word without quotes", command("{ argv: [echo], env: { DEBUG: yes } }"), command("{ argv: [echo], env: { DEBUG: \"yes\" } }"), "warning UnquotedBoolean up1x.yaml:9"},
		{"a spec that is not valid", service("{ backend: podman }"), service("{ backend: launchd, command: [run] }"), "error InvalidSpec up1x.yaml:9"},
		{"a kind that is not installed", "---\napiVersion: nope.example.com/v1\nkind: Nope\nmetadata: { name: n }\n", "", "error InvalidSpec up1x.yaml:9"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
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

func TestCheckWritesNeitherTheStoreNorAFile(t *testing.T) {
	e := newOfficial(t, "commands:\n  show: { argv: [echo] }\n")
	e.apply(apply.WorkspaceRequest{SaveOnly: true})
	// The next apply changes objects and prunes one.
	e.write("up1x.yaml", officialEntry+"services:\n  web: { backend: process, command: [run] }\npolicies: [{ name: p, kind: Service, approve: ops }]\n")
	dump := func() string {
		t.Helper()
		var b strings.Builder
		entries, err := os.ReadDir(e.dir)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(&b, entries)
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
		t.Errorf("check changed the store or the folder from\n%s\nto\n%s", before, after)
	}
}

func TestCheckNeedsTrustForWhatComesFromOutsideAlone(t *testing.T) {
	e := newFromGit(t, wsFiles(devEntry))
	if _, err := e.ws.Check(t.Context(), apply.CheckRequest{Owner: owner}); reasonOf(err) != apply.ReasonWorkspaceNotTrusted {
		t.Errorf("Check = %v, want WorkspaceNotTrusted", err)
	}
	if _, _, err := e.ws.Expand(t.Context(), ""); reasonOf(err) != apply.ReasonWorkspaceNotTrusted {
		t.Errorf("Expand = %v, want WorkspaceNotTrusted", err)
	}
	e.trust()
	if got := e.check(nil); len(got) != 0 {
		t.Errorf("check = %+v, want nothing", got)
	}
	local := newWorkspace(t, wsFiles(devEntry))
	if got := local.check(nil); len(got) != 0 {
		t.Errorf("check of a workspace that nobody applied = %+v, want nothing", got)
	}
	if local.recorded() {
		t.Error("a check wrote to trust.yaml")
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
	files := officialFiles("")
	files["pkgs/site/defs/note.yaml"] = strings.ReplaceAll(files["pkgs/site/defs/note.yaml"], "site.example.com", "site.up1x.dev")
	delete(files, "pkgs/site/defs/pair.yaml")
	e := newWorkspace(t, files)
	e.config("dev: { officialSources: [" + e.dir + "] }\n")
	e.trust()
	e.config("")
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
	e.write("up1x.yaml", officialEntry+"policies: [{ name: p, reversibility: irreversible, allow: true }]\n")
	got := e.check(nil)
	if len(got) != 1 || got[0].Code != check.AllowsAnyCommand || !strings.Contains(got[0].Message, "lets exec of Host/local") {
		t.Errorf("check = %+v, want exec alone, since exec-root still asks for root", got)
	}
}

func TestCheckTellsOfEveryPolicyThatNeedsARuntimeValue(t *testing.T) {
	e := newOfficial(t, "")
	const when = "kind: Service, when: \"object.spec.env[?'DB'].orValue('') == 'x'\", "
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
	const without = "up1x: 1\nproject: { name: shop }\n"
	t.Run("while an object of the user exists", func(t *testing.T) {
		e := newOfficial(t, "notes:\n  todo: { text: milk }\n")
		e.apply(apply.WorkspaceRequest{SaveOnly: true})
		e.write("up1x.yaml", without)
		got := e.check(nil)
		if !slices.ContainsFunc(got, func(f check.Finding) bool {
			return f.Level == check.LevelError && f.Code == apply.ReasonPackageInUse && strings.Contains(f.Message, "Note/todo")
		}) {
			t.Errorf("check = %+v, want an error that names Note/todo", got)
		}
	})
	t.Run("while only its own objects exist", func(t *testing.T) {
		e := takenOut(t, "apiVersion: svc.example.com/v1\nkind: Db\nmetadata: { name: main }\nspec: {}\n")
		// The kernel started since.
		e.ws.Current = nil
		got := e.check(nil)
		if len(got) != 1 || got[0].Level != check.LevelWarning || got[0].Code != check.WaitsForDeletion || !strings.Contains(got[0].Message, "Db/main") {
			t.Errorf("check = %+v, want a warning that names Db/main", got)
		}
	})
	t.Run("while only its own objects exist, which go without a Run", func(t *testing.T) {
		e := newOfficial(t, "")
		e.write("pkgs/site/up1x-package.yaml", officialFiles("")["pkgs/site/up1x-package.yaml"]+"objects: [{ path: note.yaml }]\n")
		e.write("pkgs/site/note.yaml", "apiVersion: site.example.com/v1\nkind: Note\nmetadata: { name: todo }\n")
		e.trust()
		e.apply(apply.WorkspaceRequest{SaveOnly: true})
		e.write("up1x.yaml", without)
		if got := e.check(nil); len(got) != 0 {
			t.Errorf("check = %+v, want nothing: the apply forgets Note/todo", got)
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

func TestCheckSaysNothingOfAnObjectTakenOutThatNeverRan(t *testing.T) {
	e := newOfficial(t, "services:\n  web: { backend: docker, image: \"${refs['service/db'].status.outputs.host}\" }\n  db: { backend: docker, image: db }\n")
	e.apply(apply.WorkspaceRequest{SaveOnly: true})
	e.write("up1x.yaml", officialEntry)
	if got := e.check(nil); len(got) != 0 {
		t.Errorf("check = %+v, want nothing: Service/web does not render, but was never run", got)
	}
}

func TestCheckAndApplyTellOfAReferenceToWhatDoesNotExist(t *testing.T) {
	t.Parallel()
	const toko = "networks: { toko: {} }\n"
	tests := []struct {
		name, entry string
		// at is where the finding is, and like what is suggested, if anything.
		at, ref, like string
	}{
		{"a field", toko + "services:\n  web:\n    backend: docker\n    image: web\n    networks:\n      - network/toko\n      - network/tidakada\n", "up1x.yaml:14", "Network/tidakada", ""},
		{"a field with a name mistyped", toko + "services:\n  web:\n    backend: docker\n    image: web\n    networks: [network/tokoo]\n", "up1x.yaml:12", "Network/tokoo", "Network/toko"},
		{"a field with a group", toko + "services:\n  web:\n    backend: docker\n    image: web\n    networks: [network.runtime.up1x.dev/tko]\n", "up1x.yaml:12", "Network/tko", "Network/toko"},
		{"refs in a template", "services:\n  db: { backend: docker, image: db }\n  web:\n    backend: docker\n    image: web\n    env:\n      DB: \"${refs['service/bd'].status.outputs.host}\"\n", "up1x.yaml:13", "Service/bd", ""},
		{"a Secret", "hosts:\n  far:\n    ssh:\n      address: far\n      identity: { secret: tokn, key: value }\n---\napiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: token }\nspec: {}\n", "up1x.yaml:11", "Secret/tokn", "Secret/token"},
		{"a child of a Composition", toko + "pairs:\n  one:\n    net: tidakada\n", "up1x.yaml:9", "Network/tidakada", ""},
		{"a field beside a text of the same words", toko + "services:\n  web:\n    backend: docker\n    image: network/tokoo\n    networks: [network/tokoo]\n", "up1x.yaml:12", "Network/tokoo", "Network/toko"},
		{"an Overlay", toko + "services:\n  web:\n    backend: docker\n    image: web\n---\napiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: o }\nspec:\n  target: { kind: Service, name: web }\n  patch:\n    spec:\n      networks: [network/tokoo]\n", "up1x.yaml:20", "Network/tokoo", "Network/toko"},
		{"a template that gives the reference", toko + "services:\n  web:\n    backend: docker\n    image: web\n    networks: [\"network/${project.name}\"]\n", "up1x.yaml:12", "Network/shop", ""},
		{"the child of another Composition", "pairs:\n  one: { net: shared }\nservices:\n  api: { backend: docker, image: api, networks: [network/shared] }\n", "", "", ""},
		{"what exists", toko + "services:\n  web: { backend: docker, image: web, networks: [network/toko] }\n", "", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newOfficial(t, tt.entry)
			// An apply tells the same, before it and as it stores the objects.
			for _, req := range []apply.WorkspaceRequest{{DryRun: true}, {SaveOnly: true}} {
				var got []string
				for _, ch := range e.apply(req).Changes {
					got = append(got, ch.Warnings...)
				}
				var want []string
				if tt.ref != "" {
					want = []string{"refers to " + tt.ref + ", which does not exist"}
					if tt.like != "" {
						want[0] += "; did you mean " + tt.like + "?"
					}
				}
				if !slices.Equal(got, want) {
					t.Errorf("apply %+v warns %q, want %q", req, got, want)
				}
				found := slices.DeleteFunc(e.check(nil), func(f check.Finding) bool { return f.Code != check.MissingReference })
				if tt.ref == "" {
					if len(found) > 0 {
						t.Errorf("check finds %+v, want nothing", found)
					}
					continue
				}
				if !slices.Equal(brief(found), []string{"warning MissingReference " + tt.at}) || !strings.Contains(found[0].Message, tt.ref) || tt.like != "" && !strings.Contains(found[0].Suggestion, tt.like) ||
					tt.like == "" && strings.Contains(found[0].Suggestion, "mean") {
					t.Errorf("check finds %+v, want %s at %s, suggesting %q", found, tt.ref, tt.at, tt.like)
				}
			}
		})
	}
}

func TestAReferenceToWhatIsOnlyInTheStoreIsNoFinding(t *testing.T) {
	t.Parallel()
	e := newOfficial(t, "")
	res := e.apply(apply.WorkspaceRequest{SaveOnly: true}).Installed
	a := &apply.Applier{Store: e.store, Catalog: res.Catalog, Project: res.Project, Policies: res.Policies, Now: e.ws.Now}
	if _, err := a.Apply(t.Context(), apply.Request{
		Objects:      []object.Object{{APIVersion: "runtime.up1x.dev/v1alpha1", Kind: "Network", Metadata: object.Meta{Name: "stored"}, Spec: map[string]any{}}},
		FieldManager: "cli", Principal: owner, Surface: principal.CLI, SaveOnly: true,
	}); err != nil {
		t.Fatal(err)
	}
	e.write("up1x.yaml", officialEntry+"services:\n  web: { backend: docker, image: web, networks: [network/stored] }\n")
	if got := e.check(nil); slices.ContainsFunc(got, func(f check.Finding) bool { return f.Code == check.MissingReference }) {
		t.Errorf("check finds %+v, want nothing missing", got)
	}
}

func TestAnApplyTellsOfASlotThatNamesWhatDoesNotExist(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, siteFiles(""))
	channel := e.object("Channel", "ops", `{}`)
	site := e.site(`{"dbTest": {}, "webTest": {}, "notifier": "channel/opss"}`, nil)
	for _, serve := range []bool{false, true} {
		a := *e.applier
		a.Serve, a.Owner = serve, owner.Name
		res, err := a.Apply(t.Context(), apply.Request{Objects: []object.Object{channel, site}, FieldManager: "cli", Principal: owner, Surface: principal.CLI, DryRun: true})
		if err != nil {
			t.Fatal(err)
		}
		// On a server it says nothing of other objects, which the caller may not read.
		var want []string
		if !serve {
			want = []string{"refers to Channel/opss, which does not exist; did you mean Channel/ops?"}
		}
		if len(res.Changes[0].Warnings) > 0 || !slices.Equal(res.Changes[1].Warnings, want) {
			t.Errorf("apply on a server %t warns %+v, want %q for the Site alone", serve, res.Changes, want)
		}
	}
}

func TestAnErrorAboutAnObjectOfAFileSaysWhereItIsWritten(t *testing.T) {
	t.Parallel()
	const overlay = "---\napiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: o }\nspec:\n  target: { kind: Service, name: web }\n  patch:\n    spec:\n      imag: x\n"
	const manifest = "apiVersion: runtime.up1x.dev/v1alpha1\nkind: Service\nmetadata: { name: web }\nspec:\n  backend: docker\n  image: web\n  build:\n    context: more\n    dockrfile: D\n"
	tests := []struct {
		name, entry string
		files       map[string]string
		want        string
	}{
		{"a field of a shorthand", "services:\n  web:\n    backend: docker\n    imag: web\n", nil, `up1x.yaml:10:5: Service/web: /spec/imag: unknown field "imag"; did you mean "image"?`},
		{"a value of the wrong type", "services:\n  web:\n    backend: docker\n    image: web\n    ports: \"8080:80\"\n", nil, `up1x.yaml:11:5: Service/web: /spec/ports: got string, want array`},
		{"an option", "services:\n  web:\n    backend: dokcer\n    image: web\n", nil, `up1x.yaml:9:5: Service/web: /spec/backend: value must be one of 'launchd', 'systemd', 'docker', 'process'; did you mean "docker"?`},
		{"a field in a manifest", "---\n" + manifest, nil, `up1x.yaml:16:5: Service/web: /spec/build/dockrfile: unknown field "dockrfile"; did you mean "dockerfile"?`},
		{"a field in an included file", "include: [more/*.yaml]\n", map[string]string{"more/web.yaml": manifest}, `more/web.yaml:9:5: Service/web: /spec/build/dockrfile: unknown field "dockrfile"; did you mean "dockerfile"?`},
		{"a field in an array", "services:\n  web:\n    backend: docker\n    image: web\n    volumes:\n      - { bind: ., path: /a }\n      - bind: .\n        path: /b\n        readonly: true\n", nil, `up1x.yaml:15:9: Service/web: /spec/volumes/1/readonly: unknown field "readonly"; did you mean "readOnly"?`},
		{"a value that a template gives", "services:\n  web:\n    backend: docker\n    image: web\n    ports: \"${project.name}\"\n", nil, `up1x.yaml:11:5: Service/web: /spec/ports: got string, want array`},
		{"a field of an Overlay", "services:\n  web:\n    backend: docker\n    image: web\n" + overlay, nil, `up1x.yaml:19:7: Service/web: /spec/imag: unknown field "imag"; did you mean "image"?`},
		{"a field of the active layer", "services:\n  web:\n    backend: docker\n    image: web\n", map[string]string{"up1x.prod.yaml": strings.TrimPrefix(overlay, "---\n")}, `up1x.prod.yaml:8:7: Service/web: /spec/imag: unknown field "imag"; did you mean "image"?`},
		{"a shorthand key", "service:\n  web:\n    backend: docker\n    image: web\n  api:\n    backend: docker\n    image: api\n", nil, `up1x.yaml:7:1: no installed kind claims the shorthand key "service"; did you mean "services"?`},
		{"a key of the root", "polices: { a: {} }\n", nil, `up1x.yaml:7:1: no installed kind claims the shorthand key "polices"; did you mean "policies"?`},
		{"a kind", "---\n" + strings.Replace(manifest, "kind: Service", "kind: Servce", 1), nil, `up1x.yaml:9:1: no installed kind is named "runtime.up1x.dev/Servce"; did you mean "runtime.up1x.dev/Service"?`},
		{"an action", "policies: [{ name: p, kind: Command, action: rnu, allow: true }]\n", nil, `no matched kind or Interface has the action "rnu"; did you mean "run"?`},
		{"an effect where a Policy has its condition", "policies:\n  - name: p\n    kind: Command\n    when: write\n    deny: no\n", nil, `up1x.yaml:10:5: undeclared reference to 'write'`},
		{"an ownership that a shorthand may not say", "volumes:\n  data:\n    metadata:\n      annotations:\n        up1x.dev/ownership: adopted\n", nil, `up1x.yaml:11:9: value must be one of 'managed', 'observed'`},
		{"an ownership that a manifest may not say", "---\napiVersion: runtime.up1x.dev/v1alpha1\nkind: Volume\nmetadata:\n  name: data\n  annotations:\n    up1x.dev/ownership: adopted\n", nil, `up1x.yaml:13:5: Volume/data: /metadata/annotations/up1x.dev~1ownership: up1x.dev/ownership must be "managed" or "observed"`},
		{"an annotation of the kernel in a shorthand", "volumes:\n  data:\n    metadata:\n      annotations:\n        up1x.dev/note: x\n", nil, `up1x.yaml:11:9: Volume/data: /metadata/annotations/up1x.dev~1note: the annotation "up1x.dev/note" starts with up1x.dev/, which only the kernel writes`},
		{"a label of the kernel in a manifest", "---\napiVersion: runtime.up1x.dev/v1alpha1\nkind: Volume\nmetadata:\n  name: data\n  labels:\n    up1x.dev/ownership: observed\n", nil, `up1x.yaml:13:5: Volume/data: /metadata/labels/up1x.dev~1ownership: the label "up1x.dev/ownership" starts with up1x.dev/, which only the kernel writes`},
		{"the ownership in an Overlay", "volumes: { data: {} }\n---\napiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: o }\nspec:\n  target: { kind: Volume, name: data }\n  patch:\n    metadata:\n      annotations:\n        up1x.dev/ownership: observed\n", nil, `up1x.yaml:17:9: annotation "up1x.dev/ownership" starts with up1x.dev/, which no Overlay writes`},
		{"ownership as a field of a shorthand", "volumes:\n  data:\n    metadata:\n      ownership: observed\n", nil, `up1x.yaml:10:7: unknown field "ownership"`},
		{"ownership as a field of a manifest", "---\napiVersion: runtime.up1x.dev/v1alpha1\nkind: Volume\nmetadata:\n  name: data\n  ownership: observed\n", nil, `up1x.yaml:12:3: unknown field "ownership"`},
		{"a key that no Policy has", "policies:\n  - name: p\n    kind: Command\n    if: \"true\"\n    deny: no\n", nil, `up1x.yaml:10:5: unknown key "if"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newOfficial(t, "")
			for name, data := range tt.files {
				e.write(name, data)
			}
			e.write("up1x.yaml", officialEntry+tt.entry)
			req := apply.WorkspaceRequest{DryRun: true}
			if _, ok := tt.files["up1x.prod.yaml"]; ok {
				req.Layer = &apply.Layer{Name: "prod"}
			}
			_, err := e.try(req)
			ae, ok := errors.AsType[*apply.Error](err)
			if !ok || !strings.HasSuffix(ae.Message, tt.want) || strings.Contains(ae.Message, "\n") {
				t.Fatalf("apply = %v, want %s alone", err, tt.want)
			}
			// The details have the place too, and up1x check the same.
			d, _ := ae.Details.(apply.ProblemDetails)
			if len(d.Problems) != 1 || !strings.HasPrefix(ae.Message, fmt.Sprintf("%s:%d:%d: ", d.Problems[0].File, d.Problems[0].Line, d.Problems[0].Column)) {
				t.Errorf("details = %+v, want the place that the message has", ae.Details)
			}
			req.DryRun = false
			if _, err := e.try(req); err == nil {
				t.Error("the apply that is no dry-run is not refused")
			}
			if _, err := e.record(kinds.APIVersion, kinds.Project, "shop"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("the refused apply stored the Project: %v", err)
			}
			found := slices.DeleteFunc(e.check(req.Layer), func(f check.Finding) bool { return f.Level != check.LevelError })
			if len(found) != 1 || found[0].File != d.Problems[0].File || found[0].Line != d.Problems[0].Line || found[0].Column != d.Problems[0].Column {
				t.Errorf("check finds %+v, want one error at the same place", found)
			}
		})
	}
}

func TestAMistakeInTheStepsOfASpecIsFoundAtItsLine(t *testing.T) {
	t.Parallel()
	const entry = "plans:\n  w:\n    inputs: { properties: { version: { type: string } } }\n    steps:\n" +
		"      - name: a\n        target: host/local\n        action: exec\n        with:\n          args: [echo, \"${inputs.version}\"]\n          output: string\n" +
		"      - target: host/local\n        action: exec\n        with:\n          args:\n            - echo\n            - \"${steps.a.outputs.value}\"\n"
	plan := strings.NewReplacer("svc.example.com", "site.example.com").Replace(planKind)
	for _, tt := range []struct{ was, is, want string }{
		{"outputs.value", "outputs.valu", `up1x.yaml:22:15: Plan/w: /spec/steps/1/with/args/1: ${steps.a.outputs.valu}: undefined field 'valu'; did you mean "value"?`},
		{"steps.a.", "steps.b.", `up1x.yaml:22:15: Plan/w: /spec/steps/1/with/args/1: ${steps.b.outputs.value}: undefined field 'b'; there is a`},
		{"inputs.version", "inputs.versio", `up1x.yaml:15:24: Plan/w: /spec/steps/0/with/args/1: ${inputs.versio}: undefined field 'versio'; did you mean "version"?`},
		{"output: string", "outpt: string", `up1x.yaml:16:11: Plan/w: /spec/steps/0/with/outpt: `},
		{"        with:\n          args:\n            - echo\n            - \"${steps.a.outputs.value}\"\n", "", `up1x.yaml:17:9: Plan/w: /spec/steps/1: `},
	} {
		e := newOfficial(t, "")
		e.write("pkgs/site/defs/plan.yaml", plan)
		e.write("up1x.yaml", officialEntry+entry)
		if _, err := e.try(apply.WorkspaceRequest{DryRun: true}); err != nil {
			t.Fatal(err)
		}
		e.write("up1x.yaml", officialEntry+strings.Replace(entry, tt.was, tt.is, 1))
		if _, err := e.try(apply.WorkspaceRequest{DryRun: true}); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("apply = %v, want %s", err, tt.want)
		}
		line, _, _ := strings.Cut(strings.TrimPrefix(tt.want, "up1x.yaml:"), ": ")
		if !slices.ContainsFunc(e.check(nil), func(f check.Finding) bool {
			return f.Level == check.LevelError && f.File == "up1x.yaml" && fmt.Sprintf("%d:%d", f.Line, f.Column) == line
		}) {
			t.Errorf("check finds %+v, want an error at %s", e.check(nil), line)
		}
	}
}

func TestAStepWithAKeyThatNoStepHasIsRefusedWhereItIsWritten(t *testing.T) {
	t.Parallel()
	e := newOfficial(t, "")
	e.write("up1x.yaml", officialEntry+"workflows:\n  w:\n    steps:\n      - name: a\n        target: command/a\n        action: run\n        if: false\n")
	if _, err := e.try(apply.WorkspaceRequest{}); err == nil || !strings.Contains(err.Error(), `up1x.yaml:13:9: Workflow/w: /spec/steps/0/if: unknown field "if"`) {
		t.Errorf("apply = %v, want the key if refused", err)
	}
}

func TestAnErrorAboutWhatNoFileWritesHasNoPlace(t *testing.T) {
	t.Parallel()
	e := newOfficial(t, "services:\n  web: { backend: docker, image: web }\n")
	res := e.apply(apply.WorkspaceRequest{SaveOnly: true}).Installed
	a := &apply.Applier{Store: e.store, Catalog: res.Catalog, Project: res.Project, Policies: res.Policies, Now: e.ws.Now}
	_, err := a.Apply(t.Context(), apply.Request{
		Objects:      []object.Object{{APIVersion: "runtime.up1x.dev/v1alpha1", Kind: "Service", Metadata: object.Meta{Name: "web"}, Spec: map[string]any{"imag": "x"}}},
		FieldManager: "cli", Principal: owner, Surface: principal.CLI, SaveOnly: true,
	})
	if ae, ok := errors.AsType[*apply.Error](err); !ok || ae.Message != `Service/web: /spec/imag: unknown field "imag"; did you mean "image"?` || ae.Details != nil {
		t.Errorf("Apply = %v, want the pointer alone", err)
	}
}
