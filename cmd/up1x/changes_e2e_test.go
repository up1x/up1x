package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// siteRoot is a workspace with objects of a few kinds, to which each test adds its Caches.
const siteRoot = `up1x: 1
project: { name: toko }
packages: [./pkgs/deploy]
commands:
  tell: { description: "Tell the team.", argv: [echo, told] }
deploys: { test: {}, prod: {} }
`

// cachePackage has a kind that an apply makes, and that goes with a Run.
const cachePackage = `---
kind: Definition
metadata: { name: caches.ship.example.com }
spec:
  names: { kind: Cache, plural: caches }
  shorthand: caches
  lifecycle: { converge: apply, delete: remove }
  schema: { type: object, properties: { ports: { type: array, items: { type: string } }, env: { type: object, additionalProperties: { type: string } }, token: %s } }
  actions:
    - { name: apply, traits: { reversibility: reversible, idempotent: true }, steps: [{ target: host/local, action: exec, with: { argv: [sh, apply.sh, "${self.metadata.name}"] } }] }
    - { name: remove, traits: { reversibility: reversible, idempotent: true }, steps: [{ target: host/local, action: exec, with: { argv: [echo, removed] } }] }
`

func withCaches(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.write("pkgs/deploy/up1x-package.yaml", shipPackage+fmt.Sprintf(cachePackage, "{}"))
	w.write("apply.sh", "echo applied\n")
	w.write("up1x.yaml", siteRoot+`caches: { web: { ports: ["127.0.0.1:8080:80"] }, old: {} }`+"\n")
	w.must("apply")
	return w
}

// changedSite is siteRoot with an object more, one less, and two that are not the same.
var changedSite = strings.NewReplacer("Tell the team.", "Beri tahu tim.", "prod: {}", "prod: {}, baru: {}").Replace(siteRoot) +
	`caches: { web: { ports: ["127.0.0.1:8090:80"] } }` + "\n"

func TestAnApplyTellsWhatChangesThenItsRunsThenTheCounts(t *testing.T) {
	t.Parallel()
	const want = `  + deploy/baru
  ~ cache/web
      ports: ["127.0.0.1:8080:80"] -> ["127.0.0.1:8090:80"]
  ~ command/tell
      description: "Tell the team." -> "Beri tahu tim."
  - cache/old

  ✓ cache/web apply         T
  ✓ cache/old remove        T

✓ applied: 1 created, 2 updated, 1 deleted
`
	ascii := strings.NewReplacer("  - cache/old\n", "  -      cache/old\n", "  ~ ", "  ~      ", "  + ", "  +      ", "  ✓", "  ok    ", "\n✓", "\nok").Replace(want)
	for locale, want := range map[string]string{"LANG=": want, "LC_ALL=C": ascii} {
		w := withCaches(t)
		w.write("up1x.yaml", changedSite)
		dry := w.up1x([]string{locale}, "apply", "--dry-run")
		r := w.up1x([]string{locale}, "apply")
		again := w.up1x([]string{locale}, "apply")
		t.Logf("%s\n$ up1x apply --dry-run\n%s\n$ up1x apply\n%s\n$ up1x apply\n%s", locale, dry.stdout, r.stdout, again.stdout)
		if got := steady(r.stdout); r.code != 0 || r.stderr != "" || got != want {
			t.Errorf("%s: apply = %d %q\n%s\nwant\n%s", locale, r.code, r.stderr, got, want)
		}
		if !strings.HasSuffix(dry.stdout, " dry run: 1 to create, 3 to update, 1 to delete\n") || !strings.Contains(dry.stdout, " project/toko\n") ||
			!regexp.MustCompile(`cache/old +runs remove \(reversible\)\n`).MatchString(dry.stdout) {
			t.Errorf("%s: apply --dry-run = %s", locale, dry.stdout)
		}
		if !regexp.MustCompile(`^(✓|ok) nothing to change in [0-9]+ objects\n$`).MatchString(again.stdout) {
			t.Errorf("%s: apply again = %q, want that nothing changes", locale, again.stdout)
		}
		if out := dry.stdout + r.stdout + again.stdout; locale == "LC_ALL=C" && strings.ContainsFunc(out, func(r rune) bool { return r > 127 }) {
			t.Errorf("with LC_ALL=C it prints %q", out)
		}
		// Each name that it prints is one that up1x get takes.
		for _, name := range []string{"command/tell", "deploy/baru", "cache/web"} {
			w.must("get", name)
		}
	}
}

// The kernel writes each Workflow that calls the Command again, without a change of what it is.
func TestAnApplyTellsOnlyOfWhatSomeoneChanged(t *testing.T) {
	t.Parallel()
	w := withShips(t)
	w.must("apply")
	w.write("up1x.yaml", strings.Replace(shipRoot, "tell: { argv: [echo, told] }", "tell: { argv: [echo, told, again] }", 1))
	const change = `"target":"command/tell"`
	dry, r := w.must("apply", "--dry-run", "-o", "json"), w.must("apply")
	if n := strings.Count(dry.stdout, `"op":"update"`); n != 2 || !strings.Contains(strings.ReplaceAll(dry.stdout, ": ", ":"), change) {
		t.Errorf("apply --dry-run -o json changes %d objects, want the Command and the Project:\n%s", n, dry.stdout)
	}
	if want := "  ~ command/tell\n      argv: [\"echo\",\"told\"] -> [\"echo\",\"told\",\"again\"]\n\n✓ applied: 1 updated\n"; r.stdout != want {
		t.Errorf("apply printed\n%s\nwant\n%s", r.stdout, want)
	}

	// What an agent changes is told to it in the same way.
	a := w.agent()
	object := func(text string) string {
		return fmt.Sprintf(`{"apiVersion":"exec.up1x.dev/v1alpha1","kind":"Command","metadata":{"name":"mine"},"spec":{"argv":["echo",%q]}}`, text)
	}
	a.apply(object("one"))
	w.write("up1x.yaml", strings.Replace(w.entry(), "target: command/tell", "target: command/mine", 1))
	w.must("apply")
	if out := string(a.line("tools/call", fmt.Sprintf(`,"name":"up1x_apply","arguments":{"objects":[%s]}`, object("two")))); !strings.Contains(out, "command/mine") || strings.Contains(out, "workflow/") {
		t.Errorf("up1x_apply = %s, want the change of the Command alone", out)
	}
	a.apply(object("two"))
}

func TestADryRunTellsTheRunOfAnObjectThatIsOnlyWrittenAgain(t *testing.T) {
	t.Parallel()
	w := withCaches(t)
	w.write("pkgs/deploy/up1x-package.yaml", shipPackage+strings.Replace(fmt.Sprintf(cachePackage, "{}"), "properties: { ports:", "properties: { after: { type: string, x-up1x-ref: { kind: exec.up1x.dev/Command } }, ports:", 1))
	a := w.agent()
	object := func(text string) string {
		return fmt.Sprintf(`{"apiVersion":"exec.up1x.dev/v1alpha1","kind":"Command","metadata":{"name":"mine"},"spec":{"argv":["echo",%q]}}`, text)
	}
	a.apply(object("one"))
	w.write("apply.sh", "exit 3\n")
	w.write("up1x.yaml", siteRoot+"caches: { web: { after: command/mine }, old: {} }\n")
	if r := w.up1x(nil, "apply"); r.code != 1 {
		t.Fatalf("apply = %d %q %q, want the converge to fail", r.code, r.stdout, r.stderr)
	}
	w.write("apply.sh", "echo applied\n")
	// The converge that failed is due again as what the Cache refers to changes.
	line := string(a.line("tools/call", fmt.Sprintf(`,"name":"up1x_apply","arguments":{"objects":[%s]}`, object("two"))))
	id := regexp.MustCompile(`"diffId":"([^"]+)"`).FindStringSubmatch(line)
	if id == nil || !regexp.MustCompile(`\{"converge":\{"action":"apply"[^{}]*(\{[^{}]*\})?[^{}]*\},"op":"none","target":"cache/web"\}`).MatchString(line) {
		t.Fatalf("up1x_apply = %s, want the Run of the Cache, which does not change", line)
	}
	w.write("mine.yaml", object("two"))
	dry, doc := w.up1x(nil, "apply", "-f", "mine.yaml", "--dry-run", "--force"), w.up1x(nil, "apply", "-f", "mine.yaml", "--dry-run", "--force", "-o", "json")
	if !regexp.MustCompile(`\n  ● cache/web +runs apply\n`).MatchString(dry.stdout) || !strings.Contains(doc.stdout, `"op":"none","target":"cache/web"`) {
		t.Errorf("apply --dry-run = %q %q and %q, want the Run of the Cache", dry.stdout, dry.stderr, doc.stdout)
	}
	a.call("up1x_apply", fmt.Sprintf(`{"objects":[%s],"diffId":%q}`, object("two"), id[1]))
	if r := w.lastRunOf("web"); phaseOf(r) != "Succeeded" {
		t.Errorf("the last Run of the Cache is %s, want it Succeeded", phaseOf(r))
	}
}

func TestAnApplyTellsWhatChangesInTheProjectItself(t *testing.T) {
	t.Parallel()
	w := withShips(t)
	w.write("up1x.yaml", strings.Replace(shipRoot, "echo, told", "echo, again", 1)+"policies: [{ name: ask, kind: Deploy, approve: owner }]\n")
	const want = `  ~ project/ship
      policies: (not set) -> [{"approve":"owner","kind":"Deploy","name":"ask"}]
  ~ command/tell
      argv: ["echo","told"] -> ["echo","again"]

✓ applied: 2 updated
`
	if r := w.must("apply"); r.stdout != want {
		t.Errorf("apply printed\n%s\nwant\n%s", r.stdout, want)
	}
}

func TestAnApplyOfWhichARunFailsAndOneWaitsSaysSoInTheEnd(t *testing.T) {
	t.Parallel()
	w := withCaches(t)
	w.write("apply.sh", "echo \"$1: no space\" >&2; exit 3\n")
	w.write("up1x.yaml", siteRoot+"policies: [{ name: ask, kind: Cache, action: apply, when: \"object.metadata.name == 'ask'\", approve: owner }]\ncaches: { web: {}, old: {}, ask: {} }\n")
	r := w.up1x(nil, "apply")
	t.Logf("\n%s", r.stdout+r.stderr)
	if !strings.HasPrefix(r.stdout, "  + cache/ask\n  ~ project/toko\n      policies:\n        + [{\"action\":\"apply\",\"approve\":\"owner\",\"kind\":\"Cache\",\"name\":\"ask\",\"when\":\"object.metadata.name == 'ask'\"}]\n  ~ cache/web\n      ports: [\"127.0.0.1:8080:80\"] -> (not set)\n\n") || r.code != 1 ||
		!strings.HasSuffix(r.stdout, "\n\n✗ applied: 1 created, 2 updated, 1 failed, 1 awaiting an answer\n") || !strings.Contains(r.stdout, "\n  ✗ cache/web apply ") {
		t.Errorf("apply = %d\n%s\nwant what changed, and that one failed and one waits", r.code, r.stdout)
	}
	m := regexp.MustCompile(`\n  \? cache/ask apply +(up1x approve [0-9a-f]{8})\n`).FindStringSubmatch(r.stdout)
	if m == nil {
		t.Fatalf("apply printed\n%s\nwant how to approve the Run of cache/ask", r.stdout)
	}
	if a := w.up1x(nil, strings.Fields(m[1])[1:]...); a.code != 1 || !strings.Contains(a.stdout+a.stderr, "ask: no space") {
		t.Errorf("%s = %d %q %q, want the Run to go on", m[1], a.code, a.stdout, a.stderr)
	}
}

func TestWhatAFieldWasThatIsSensitiveNowIsToldNowhere(t *testing.T) {
	t.Parallel()
	w := withCaches(t)
	const at = "caches: { old: {}, web: { token: %s, env: { a.b: %q } } }\n"
	w.write("up1x.yaml", siteRoot+fmt.Sprintf(at, "hunter2", "one"))
	if r := w.must("apply"); !strings.Contains(r.stdout, `token: (not set) -> "hunter2"`) {
		t.Fatalf("apply printed %q, want the token, which is a text like any other so far", r.stdout)
	}
	w.write("pkgs/deploy/up1x-package.yaml", shipPackage+fmt.Sprintf(cachePackage, "{ type: object, x-up1x-ref: { kind: up1x.dev/Secret }, x-up1x-sensitive: true }"))
	w.write("up1x.yaml", siteRoot+"---\napiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: key }\nspec: {}\n---\n"+
		"apiVersion: ship.example.com/v1\nkind: Cache\nmetadata: { name: old }\nspec: {}\n---\n"+
		"apiVersion: ship.example.com/v1\nkind: Cache\nmetadata: { name: web }\nspec: { token: { secret: key, key: value }, env: { a.b: two } }\n")
	for _, args := range []string{"apply --dry-run", "apply --dry-run -o json", "apply --dry-run -o yaml", "apply", "audit export"} {
		r := w.up1x(nil, strings.Fields(args)...)
		if r.code != 0 || strings.Contains(r.stdout+r.stderr, "hunter2") {
			t.Errorf("%s = %d\n%s%s\nwant it without what the token was", args, r.code, r.stdout, r.stderr)
		}
		if !strings.Contains(args, "-o") && args != "audit export" &&
			!strings.Contains(r.stdout, "      /env/a.b: \"one\" -> \"two\"\n      token: (not shown) -> {\"key\":\"value\",\"secret\":\"key\"}\n") {
			t.Errorf("%s printed\n%s\nwant what the other field was", args, r.stdout)
		}
	}
}

func TestADiffOverMCPTellsWhatAFieldWas(t *testing.T) {
	t.Parallel()
	w := withCaches(t)
	a := w.agent()
	object := func(port string) string {
		return fmt.Sprintf(`{"apiVersion":"ship.example.com/v1","kind":"Cache","metadata":{"name":"mine"},"spec":{"ports":[%q]}}`, port)
	}
	a.apply(object("1"))
	line := a.line("tools/call", fmt.Sprintf(`,"name":"up1x_apply","arguments":{"objects":[%s]}`, object("2")))
	var out struct {
		Result struct {
			StructuredContent struct {
				DiffID  string           `json:"diffId"`
				Changes []map[string]any `json:"changes"`
			}
		}
	}
	if err := json.Unmarshal(line, &out); err != nil {
		t.Fatal(err)
	}
	dry := out.Result.StructuredContent
	if len(dry.Changes) != 1 || fmt.Sprint(dry.Changes[0]["diff"]) != "[map[op:replace path:/ports value:[2] was:[1]]]" {
		t.Errorf("up1x_apply = %s, want what the ports were", line)
	}
	a.call("up1x_apply", fmt.Sprintf(`{"objects":[%s],"diffId":%q}`, object("2"), dry.DiffID))
}
