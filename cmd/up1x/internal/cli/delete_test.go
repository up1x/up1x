package cli_test

import (
	"encoding/json"
	"io"
	"os/user"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
)

const (
	machine = "---\napiVersion: machines.example.com/v1\nkind: Machine\nmetadata: { name: "
	// readsM1 is a Machine that waits for an output of m1, which has none.
	readsM1  = machine + "m2 }\nspec: { size: \"${refs['machine/m1'].status.outputs.size}\" }\n"
	neverRun = "never run: up1x only forgets it and runs nothing"
)

func TestAnObjectThatNeverRanAndWaitsForAnotherIsForgottenWithAWarning(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	entry := files()["up1x.yaml"]
	w.write("up1x.yaml", entry+readsM1+strings.Replace(readsM1, "name: m2", "name: m3", 1), 0o600)
	w.must("trust")
	w.must("apply", "--save-only")

	want := "  - machine/m2\n      warning: " + neverRun + "\n"
	const again = "\n✓ 1 deleted\nstill in the files, so the next up1x apply makes them again: machine/m2\n"
	if r := w.must("delete", "machine/m2"); r.stdout != want+again {
		t.Errorf("delete printed %q, want %q", r.stdout, want+again)
	}
	w.write("up1x.yaml", strings.Split(entry, "---\n")[0], 0o600)
	if r := w.must("apply", "--dry-run"); !strings.Contains(r.stdout, strings.Replace(want, "m2", "m3", 1)) {
		t.Errorf("apply --dry-run printed %q, want the warning on Machine/m3", r.stdout)
	}
	var res struct {
		Changes []struct {
			Target   string
			Warnings []string
		}
	}
	if err := json.Unmarshal([]byte(w.must("apply", "--dry-run", "-o", "json").stdout), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Changes) == 0 || res.Changes[0].Target != "machine/m3" || len(res.Changes[0].Warnings) != 1 || res.Changes[0].Warnings[0] != neverRun {
		t.Errorf("changes of apply --dry-run -o json = %+v, want the warning on Machine/m3", res.Changes)
	}
	w.must("apply")
	if r := w.must("get", "machines"); strings.Contains(r.stdout, "m1") || strings.Contains(r.stdout, "m3") {
		t.Errorf("get machines printed %q after the apply, want none", r.stdout)
	}
}

func TestAnObjectThatRanAndWaitsForAnotherIsNotDeleted(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	entry := files()["up1x.yaml"]
	w.write("up1x.yaml", entry+machine+"m2 }\nspec: { size: 2 }\n", 0o600)
	w.must("trust")
	w.must("apply")
	w.write("up1x.yaml", entry+readsM1, 0o600)
	w.must("apply")

	for _, args := range [][]string{{"delete", "machine/m2"}, {"apply"}, {"check"}} {
		if args[0] == "apply" {
			w.write("up1x.yaml", entry, 0o600)
		}
		r := w.up1x(opts{}, args...)
		out := r.stdout + r.stderr
		if r.code == 0 || !strings.Contains(out, "RefsNotReady") || !strings.Contains(strings.ToLower(out), "machine/m2") || !strings.Contains(out, "machine/m1") || strings.Contains(out, "InternalError") {
			t.Errorf("%v = %d %q, want RefsNotReady that names machine/m2 and machine/m1", args, r.code, out)
		}
	}
	if r := w.must("get", "machines"); !strings.Contains(r.stdout, "m2") {
		t.Errorf("get machines printed %q, want m2 kept", r.stdout)
	}
}

// newBundle is a workspace that has been applied, with the Machine web, which needs
// net, data and logs. What data and logs hold is gone for good with them. It has a
// Secret and a Site too, as newStoppable has.
func newBundle(t *testing.T) *ws {
	t.Helper()
	w := newWS(t)
	w.bundled()
	return w
}

// bundled makes w that of newBundle.
func (w *ws) bundled() {
	w.t.Helper()
	w.stoppable()
	const file = "pkgs/machines/defs/machine.yaml"
	def := strings.Replace(files()[file], "size: { type: integer } } }",
		"size: { type: integer }, suspend: { type: boolean }, data: { type: boolean, default: false }, token: { type: object, x-up1x-ref: { kind: up1x.dev/Secret } }, "+
			"needs: { type: array, items: { type: string, x-up1x-ref: { kind: machines.example.com/Machine } } } } }", 1)
	def = strings.ReplaceAll(def, "properties: { do:", "properties: { refs: { type: array }, do:")
	def = strings.Replace(def, "{ name: remove, ", "{ name: remove, description: Switch it off., traitsWhen: [{ when: \"self.spec.data\", set: { reversibility: irreversible } }], ", 1)
	w.write(file, def, 0o600)
	w.bundle("data: { data: true }")
	w.must("trust")
	w.must("apply")
}

// bundle writes the entry file of a workspace of newBundle, with data as written.
func (w *ws) bundle(data string) {
	w.t.Helper()
	w.machines("web: { needs: [machine/net, machine/data, machine/logs] }", "net: {}", data, "logs: { data: true, token: { secret: plain, key: value } }"+
		"\n---\napiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: plain }")
}

// objects returns the names of the objects of the kinds of the workspace of
// newBundle, but for the Secret.
func (w *ws) objects() []string {
	w.t.Helper()
	var out []string
	for _, kind := range []string{"machines", "sites", "notes"} {
		var list struct{ Items []map[string]any }
		if err := json.Unmarshal([]byte(w.must("get", kind, "-o", "json").stdout), &list); err != nil {
			w.t.Fatal(err)
		}
		for _, o := range list.Items {
			out = append(out, name(o))
		}
	}
	slices.Sort(out)
	return out
}

const bundleTable = `KIND      NAME   REVERSIBLE   EFFECT
Machine   web    yes          Switch it off.
Machine   net    yes          Switch it off.
Machine   logs   NO           Switch it off.
Machine   data   NO           Switch it off.
`

func TestADeleteOfSeveralObjectsAsksOnceForAllOfThem(t *testing.T) {
	t.Parallel()
	w := newBundle(t)
	if r := w.up1x(opts{stdin: "value-of-plain"}, "secret", "set", "plain"); r.code != 0 {
		t.Fatal(r.stderr)
	}
	all := w.objects()
	refused := func(what string, code int, r result) {
		t.Helper()
		if r.code != code || !slices.Equal(w.objects(), all) || len(w.runsOf("web", "remove"))+len(w.runsOf("data", "remove")) != 0 {
			t.Errorf("%s = %d %q %q, %v left; want %d, no Run and all of it", what, r.code, r.stdout, r.stderr, w.objects(), code)
		}
	}
	four := []string{"delete", "m/net", "m/web", "m/logs", "m/data", "m/net"}

	r := w.up1x(opts{}, four...)
	refused("a delete without a terminal", cli.ExitUsage, r)
	if !strings.HasPrefix(r.stdout, bundleTable) || !strings.Contains(r.stderr, "run the command in a terminal") {
		t.Errorf("without a terminal: %q %q, want the table\n%s", r.stdout, r.stderr, bundleTable)
	}
	r = w.up1x(opts{terminal: true, stdin: "n\n"}, four...)
	refused("a no", cli.ExitFailed, r)
	if want := bundleTable + "\n4 objects will be deleted, 2 of them for good. Delete them all? [y/N] "; r.stdout != want {
		t.Errorf("at a terminal: %q, want %q", r.stdout, want)
	}
	refused("an empty answer", cli.ExitFailed, w.up1x(opts{terminal: true, stdin: "\n"}, four...))
	refused("a dry run", 0, w.up1x(opts{terminal: true}, append(four, "--dry-run")...))
	refused("-o", cli.ExitUsage, w.up1x(opts{terminal: true, stdin: "y\n"}, append(four, "-o", "json")...))
	refused("--all and a name", cli.ExitUsage, w.up1x(opts{terminal: true, stdin: "y\n"}, "delete", "--all", "m/web"))
	refused("nothing named", cli.ExitUsage, w.up1x(opts{terminal: true, stdin: "y\n"}, "delete"))
	refused("one that others need", cli.ExitUsage, w.up1x(opts{terminal: true, stdin: "y\n"}, "delete", "m/data", "m/logs"))
	refused("--all by an agent", cli.ExitDenied, w.up1x(opts{terminal: true, stdin: "y\n", env: []string{"CLAUDECODE=1"}}, "delete", "--all"))
	refused("several by an agent", cli.ExitUsage, w.up1x(opts{terminal: true, stdin: "y\n", env: []string{"CLAUDECODE=1"}}, four...))

	r = w.up1x(opts{terminal: true, stdin: "y\n"}, "delete", "--all")
	if r.code != 0 || strings.Count(r.stdout, "[y/N]") != 1 || strings.Contains(r.stdout, "Approve") || len(w.objects()) != 0 {
		t.Fatalf("delete --all = %d %q %q, %v left; want one question and nothing left", r.code, r.stdout, r.stderr, w.objects())
	}
	for _, want := range []string{
		"Site      shop   yes          Delete the objects it is made of: Machine/shop-web, Machine/shop-db.\n", "Note      n1     yes          up1x only forgets it and runs nothing\n",
		"\n6 objects will be deleted, 2 of them for good. ", "still in the files, so the next up1x apply makes them again: ", "machine/web, machine/data",
	} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("delete --all printed %q, want %q in it", r.stdout, want)
		}
	}
	// What others need goes after them, and each approval was answered.
	order := func(name string) int { return strings.Index(r.stdout, "✓ machine/"+name+" remove") }
	if web := order("web"); web < 0 || order("net") < web || order("data") < web || order("logs") < web {
		t.Errorf("delete --all printed %q, want web to go first", r.stdout)
	}
	answered := map[string]int{}
	for _, e := range w.audit() {
		if e.Answer != nil {
			answered[e.Target.Name]++
			if e.Action != "remove" || !strings.HasPrefix(e.Answer.By, "user:") {
				t.Errorf("answer %+v of %+v, want one of the person to a remove", e.Answer, e)
			}
		}
	}
	if len(answered) != 2 || answered["data"] != 1 || answered["logs"] != 1 {
		t.Errorf("the audit log has the answers %v, want one for data and one for logs", answered)
	}
	if r := w.up1x(opts{terminal: true}, "delete", "--all"); r.code != 0 || r.stdout != "✓ nothing to change\n" {
		t.Errorf("delete --all of nothing = %d %q, want no changes", r.code, r.stdout)
	}

	// The Secret and its value are there for the next apply.
	w.must("apply")
	if r := w.up1x(opts{}, "run", "m/logs", "--with", "do=secret", "--with", "refs=[{secret: plain, key: value}]"); r.code != 0 {
		t.Errorf("a Run that reads the Secret after delete --all = %d %q %q", r.code, r.stdout, r.stderr)
	}
}

func TestADeleteOfAnOverlayTellsWhatItPatchedAndWaitsForThat(t *testing.T) {
	t.Parallel()
	w := newBundle(t)
	w.machines("web: { size: 1 }", "net: {}"+
		"\n---\napiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: big }\nspec: { target: { kind: Machine, name: web }, patch: { spec: { size: 5 } } }")
	w.must("apply", "--prune=false")
	r := w.up1x(opts{terminal: true, stdin: "y\n"}, "delete", "overlay/big", "m/net")
	const table = "KIND      NAME   REVERSIBLE   EFFECT\nOverlay   big    yes          What it patches loses the patch.\nMachine   net    yes          Switch it off.\n" +
		"\n  ~ machine/web              runs apply\n      size: 5 -> 1\n\n2 objects will be deleted. Delete them all? [y/N] "
	if r.code != 0 || !strings.HasPrefix(r.stdout, table) {
		t.Fatalf("delete = %d %q %q, want it to start with %q", r.code, r.stdout, r.stderr, table)
	}
	for _, want := range []string{"✓ machine/net remove", "✓ machine/web apply"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("delete printed %q, want %q in it", r.stdout, want)
		}
	}
}

func TestADeleteOfOneObjectAsksOnlyWhenItCannotBeBroughtBack(t *testing.T) {
	t.Parallel()
	w := newBundle(t)
	w.machines("net: {}", "data: { data: true }")
	w.must("apply", "--prune=false")
	if r := w.up1x(opts{env: []string{"CLAUDECODE=1"}}, "delete", "site/shop"); r.code != 0 || !strings.HasPrefix(r.stdout, "  - site/shop\n\n  ✓ site/shop delete ") || strings.Contains(r.stdout, "[y/N]") {
		t.Errorf("delete of a Site by an agent = %d %q %q, want it gone without a question", r.code, r.stdout, r.stderr)
	}
	w.up1x(opts{terminal: true, stdin: "y\n"}, "delete", "m/web", "m/logs")
	if r := w.up1x(opts{}, "delete", "m/data"); r.code != cli.ExitUsage || len(w.runsOf("data", "remove")) != 0 {
		t.Errorf("delete of data without a terminal = %d %q, want 2 and no Run", r.code, r.stdout)
	}
	r := w.up1x(opts{terminal: true, stdin: "y\n"}, "delete", "m/data")
	if r.code != 0 || strings.Count(r.stdout, "[y/N]") != 1 || !strings.Contains(r.stdout, "\n1 object will be deleted for good. Delete it? [y/N] ") || slices.Contains(w.objects(), "data") {
		t.Errorf("delete of data = %d %q %q, want it gone after one question", r.code, r.stdout, r.stderr)
	}
}

func TestADeleteOfASecretAsksAsItsValuesGoWithIt(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	w.write("up1x.yaml", files()["up1x.yaml"]+"---\napiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: plain }\nspec: {}\n", 0o600)
	w.must("trust")
	w.must("apply")
	if r := w.up1x(opts{}, "delete", "secret/plain"); r.code != cli.ExitUsage || !strings.Contains(r.stdout, "Forget the Secret and its values.") {
		t.Errorf("delete of a Secret without a terminal = %d %q %q, want 2 and the table", r.code, r.stdout, r.stderr)
	}
	w.must("get", "secret/plain")
	r := w.up1x(opts{terminal: true, stdin: "y\n"}, "delete", "secret/plain")
	if r.code != 0 || !strings.Contains(r.stdout, "1 object will be deleted for good. Delete it? [y/N] ") {
		t.Errorf("delete of a Secret = %d %q %q, want it gone after one question", r.code, r.stdout, r.stderr)
	}
	if r := w.up1x(opts{}, "get", "secret/plain"); r.code == 0 {
		t.Error("the Secret is still there")
	}
}

func TestADescriptionOfSeveralLinesIsAskedAboutOnce(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	const file = "pkgs/machines/defs/machine.yaml"
	w.write(file, strings.Replace(files()[file], "{ name: remove, ", "{ name: remove, description: \"Switch it off.\\n\\tFor good.\", ", 1), 0o600)
	w.write("up1x.yaml", files()["up1x.yaml"]+machine+"m2 }\nspec: { size: 2 }\n", 0o600)
	w.must("trust")
	w.must("apply")
	r := w.up1x(opts{terminal: true, stdin: "y\ny\ny\n"}, "delete", "m/m1", "m/m2")
	if r.code != 0 || strings.Count(r.stdout, "[y/N]") != 1 {
		t.Errorf("delete = %d %q %q, want it done after one question", r.code, r.stdout, r.stderr)
	}
}

// answers gives a line at each read, after what to do before it.
type answers []func() string

func (a *answers) Read(p []byte) (int, error) {
	if len(*a) == 0 {
		return 0, io.EOF
	}
	line := (*a)[0]()
	*a = (*a)[1:]
	return copy(p, line+"\n"), nil
}

func TestADeleteThatChangedByTheTimeOfTheYesIsAskedForAgain(t *testing.T) {
	w := newWSInProcess(t)
	w.bundled()
	all := w.objects()
	const again = "This changed since; look again:\nKIND      NAME   REVERSIBLE   EFFECT\nMachine   web    yes          Switch it off.\n" +
		"Machine   data   yes          Switch it off.\nMachine   logs   NO           Switch it off.\n\n3 objects will be deleted, 1 of them for good. "
	r := w.up1x(opts{terminal: true, in: &answers{
		func() string {
			// Someone makes data another thing before the yes.
			w.bundle("data: { data: false }")
			w.must("apply")
			return "y"
		},
		func() string { return "n" },
	}}, "delete", "m/web", "m/data", "m/logs")
	if r.code != cli.ExitFailed || strings.Count(r.stdout, "[y/N]") != 2 || !strings.Contains(r.stdout, again) || !slices.Equal(w.objects(), all) {
		t.Errorf("delete = %d %q %q, %v left; want it asked for again, with the new table, and nothing deleted", r.code, r.stdout, r.stderr, w.objects())
	}
	if n := len(w.runsOf("data", "remove")) + len(w.runsOf("logs", "remove")); n != 0 {
		t.Errorf("%d Runs of remove, want none", n)
	}

	// An object deleted and made again under its name is another one.
	r = w.up1x(opts{terminal: true, in: &answers{
		func() string {
			w.must("delete", "site/shop")
			w.must("apply")
			return "y"
		},
		func() string { return "n" },
	}}, "delete", "site/shop", "note/n1")
	if r.code != cli.ExitFailed || strings.Count(r.stdout, "[y/N]") != 2 || !slices.Equal(w.objects(), all) {
		t.Errorf("delete of a Site that was made again = %d %q %q, %v left; want it asked for again", r.code, r.stdout, r.stderr, w.objects())
	}
}

func TestADeleteOnAServerLeavesTheApprovalOfOthersToThem(t *testing.T) {
	w := newWSInProcess(t)
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	me := "user:" + u.Username
	w.write("up1x.yaml", strings.Replace(files()["up1x.yaml"], "name: shop }", "name: shop }\ngroups: { finance: [\"user:siti\"] }\npolicies:\n"+
		"  - { name: keep, kind: Machine, action: remove, when: \"object.metadata.name == 'm1'\", approve: finance }", 1)+
		"---\napiVersion: machines.example.com/v1\nkind: Machine\nmetadata: { name: m2 }\nspec: { size: 1 }\n"+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: RoleBinding\nmetadata: { name: owners }\nspec: { role: owner, subjects: [\""+me+"\"] }\n", 0o600)
	w.serve()
	r := w.up1x(opts{terminal: true, in: asWritten("y\ny\n")}, "delete", "--all")
	if r.code != cli.ExitAwaiting || strings.Count(r.stdout, "[y/N]") != 1 || !strings.Contains(r.stdout, "  ? machine/m1 remove              up1x approve ") || !strings.Contains(r.stdout, "✓ machine/m2 remove") {
		t.Errorf("delete --all = %d %q %q, want one question, m2 gone, and m1 waiting for finance", r.code, r.stdout, r.stderr)
	}
	if out := w.must("get", "machines").stdout; !strings.Contains(out, "m1") || strings.Contains(out, "m2") {
		t.Errorf("machines = %q, want m1 alone", out)
	}
	for _, e := range w.audit() {
		if e.Answer != nil {
			t.Errorf("the audit log has the answer %+v, want none", e.Answer)
		}
	}
}
