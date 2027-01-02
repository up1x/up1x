package main

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"
)

// plansRoot is a workspace where a Policy asks about an action of each sort.
const plansRoot = `up1x: 1
project: { name: plans }
packages: [./pkgs/plans]
commands:
  odd:
    argv: [sh, -c, "echo \"$1\"\nexit 0\n", "it's", "a  b", "\e[2Jgone", "\u202egnp.exe", "✓ odd succeeded\n? Run it", "100% \\n"]
    env: { MODE: "x\e[2J", "with.dot": "1" }
    secrets: { TOKEN: { secret: server, key: token } }
    inputs: { properties: { args: { type: array, items: { type: string }, x-up1x-args: true }, count: { type: integer } } }
    timeout: 90s
    runIn: caller
  lines: { script: "set -e\n  ? odd needs your approval\n\e[1Aecho last\n", interpreter: [sh, -e], workdir: sub }
  fine: { argv: [echo, fine] }
services:
  web: { backend: process, command: [sleep, "60 0"], env: { PORT: "8080" }, restart: on-failure }
workflows:
  release:
    inputs: { properties: { version: { type: string } } }
    steps:
      - { name: one, target: command/fine, action: run, continueOnError: true }
      - { name: two, target: host/local, action: exec, when: "inputs.version != ''", with: { argv: [echo, "${inputs.version}"] } }
    outputs: { done: "yes" }
ships:
  prod: { from: app, keep: 3, server: { secret: server, key: token } }
crews:
  night: { size: small }
policies:
  - { name: ask-odd, kind: Command, when: "object.metadata.name != 'fine'", approve: owner }
  - { name: ask-web, kind: Service, action: apply, approve: owner }
  - { name: ask-ship, kind: Ship, action: ship, approve: owner }
  - { name: ask-gone, kind: Ship, action: remove, approve: owner }
---
apiVersion: up1x.dev/v1alpha1
kind: Secret
metadata: { name: server }
spec: {}
`

const plansPackage = `package: { name: plans, version: 1.0.0 }
---
kind: Definition
metadata: { name: ships.plans.example.com }
spec:
  names: { kind: Ship, plural: ships }
  shorthand: ships
  lifecycle: { converge: apply, delete: remove }
  schema:
    type: object
    properties:
      from: { type: string }
      keep: { type: integer }
      server: { type: object, x-up1x-ref: { kind: up1x.dev/Secret } }
  actions:
    - { name: apply, traits: { reversibility: reversible, idempotent: true }, steps: [{ name: make, target: host/local, action: exec, with: { argv: [echo, made] } }] }
    - { name: remove, traits: { reversibility: reversible, idempotent: true }, steps: [{ name: wipe, target: host/local, action: exec, with: { argv: [echo, wiped, "${self.metadata.name}"] } }] }
    - name: ship
      traits: { reversibility: reversible, idempotent: true }
      inputs: { type: object, properties: { version: { type: string } } }
      steps:
        - { name: test, target: command/fine, action: run }
        - { name: pack, target: host/local, action: exec, with: { argv: [echo, "${self.spec.from}", "${inputs.version}"], env: { LEVEL: "9" }, output: string } }
        - { name: check, target: host/local, action: exec-root, with: { argv: [echo, checked] } }
        - name: send
          target: host/local
          action: exec
          when: steps.pack.outputs.value != ''
          retry: { max: 3 }
          with: { argv: [sh, send.sh, "${steps.pack.outputs.value}"], secrets: { TOKEN: "${self.spec.server}" }, stdin: "a\nb\n" }
      finally:
        - { name: tidy, target: host/local, action: exec, with: { argv: [echo, tidied] } }
---
kind: Definition
metadata: { name: crews.plans.example.com }
spec:
  names: { kind: Crew, plural: crews }
  shorthand: crews
  schema: { type: object, properties: { size: { type: string } } }
  compose:
    - id: ship
      template: { apiVersion: plans.example.com/v1, kind: Ship, spec: { from: "${self.spec.size}", keep: 1 } }
`

// parts returns the parts of text that a line can show, however it quotes them.
func parts(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool { return !unicode.IsPrint(r) || strings.ContainsRune(`'"\`, r) })
}

// notShown returns each value and each name of v, a part of a plan at path, that text does not
// have. What tells a person nothing, or stands in words, is checked as that.
func notShown(path string, v any, text string) (missing []string) {
	has := func(what string) {
		for _, part := range parts(what) {
			if !strings.Contains(text, part) {
				missing = append(missing, fmt.Sprintf("%s: %q", path, part))
			}
		}
	}
	switch v := v.(type) {
	case string:
		if v == "" && !strings.Contains(text, "''") && !strings.Contains(text, `""`) {
			missing = append(missing, path+" is empty")
		}
		has(v)
	case []any:
		for i, e := range v {
			missing = append(missing, notShown(fmt.Sprintf("%s[%d]", path, i), e, text)...)
		}
	case map[string]any:
		for k, e := range v {
			if k == "up1x.dev/unknown" {
				has("known only once the Run is under way")
			} else {
				missing = append(missing, notShown(path+"."+k, e, text)...)
			}
			if k != "up1x.dev/unknown" && k != "argv" && k != "secret" {
				has(k)
			}
		}
	default:
		name := path[strings.LastIndex(path, ".")+1:]
		if want := fmt.Sprintf("%s: %v", name, v); !strings.Contains(text, want) {
			missing = append(missing, want)
		}
	}
	return missing
}

// however matches what an approval says of how something runs.
var however = regexp.MustCompile(`\n {13}(on host/\S+( with \S+)?, )?(as|without) [^\n]*; [^\n]*`)

// blockOf returns the lines of text from the one that begins with head up to the next that is
// not further in than that.
func blockOf(text, head string) string {
	_, rest, _ := strings.Cut(text, "\n"+head)
	in := len(head) - len(strings.TrimLeft(head, " "))
	out := head
	for i, line := range strings.Split(rest, "\n") {
		if i > 0 && len(line)-len(strings.TrimLeft(line, " ")) <= in {
			break
		}
		out += line + "\n"
	}
	return out
}

// planNotShown returns what of plan text does not have.
func planNotShown(plan map[string]any, text string) (missing []string) {
	want := func(what string) {
		if !strings.Contains(text, what) {
			missing = append(missing, what)
		}
	}
	// Each word is in the text in, where a person looks for what the traits v are of.
	traits := func(of string, v any, in string) {
		want := func(what string) {
			if !strings.Contains(in, what) {
				missing = append(missing, of+": "+what)
			}
		}
		for k, is := range v.(map[string]any) {
			switch fmt.Sprintf("%s %v", k, is) {
			case "privilege root":
				want("as root")
			case "reversibility irreversible":
				want("cannot be undone")
			case "reversibility reversible":
				want("can be undone")
			case "effect read":
				want("only reads")
			case "idempotent true":
				want("safe to repeat")
			case "privilege user":
				if !regexp.MustCompile("as you|without sudo|as the user of|as its user").MatchString(in) {
					missing = append(missing, of+": as whom it runs")
				}
			case "effect write", "idempotent false", "dryRun false", "runsPrograms true", "runsPrograms false":
			default:
				missing = append(missing, fmt.Sprintf("%s: %s %v", of, k, is))
			}
		}
	}
	whole := blockOf(text, "  runs       ")
	whole, _, _ = strings.Cut(whole, "\n")
	for k, v := range plan {
		switch k {
		case "target":
			target := v.(map[string]any)
			want(strings.ToLower(fmt.Sprint(target["kind"])) + "/" + fmt.Sprint(target["name"]))
		case "action", "note", "callerDir":
			missing = append(missing, notShown(k, v, text)...)
		case "inputs":
			missing = append(missing, notShown(k, v, text)...)
			for name := range v.(map[string]any) {
				want(name + ":")
			}
		case "spec":
			if missing = append(missing, notShown(k, v, text)...); len(v.(map[string]any)) > 0 {
				want("\n  spec ")
			}
		case "traits":
			traits("the Run", v, whole)
		case "refs": // The paths of the spec that refer to something, and digests.
		case "why":
			for _, c := range v.([]any) {
				if p, ok := c.(map[string]any)["policy"]; ok {
					want("the Policy " + fmt.Sprint(p) + " asks first")
				}
			}
		case "nodes":
			block := func(n any) string { return blockOf(text, "    "+fmt.Sprint(n.(map[string]any)["name"])+" ") }
			// The Run tells how its steps run when they are alike, and else each of them does.
			alike := !slices.ContainsFunc(v.([]any), func(n any) bool { return however.MatchString(block(n)) })
			for _, n := range v.([]any) {
				in := whole
				if !alike {
					in = block(n)
				}
				n := n.(map[string]any)
				if n["name"] == "." {
					continue
				}
				want("\n    " + fmt.Sprint(n["name"]) + " ")
				if n["inputs"] == nil {
					want(strings.ToLower(fmt.Sprint(n["target"])) + " " + fmt.Sprint(n["action"]))
				}
				traits(fmt.Sprint(n["name"]), n["traits"], in)
				for k, v := range n {
					switch k {
					case "name", "step", "target", "traits", "policies", "action":
					case "finally":
						want("at the end, also when a step fails")
					case "retries":
						want(fmt.Sprintf("it runs again, %v times at most", v))
					default:
						missing = append(missing, notShown(k, v, text)...)
					}
				}
			}
		default:
			missing = append(missing, "the member "+k)
		}
	}
	slices.Sort(missing)
	return slices.Compact(missing)
}

// withPlans returns the workspace of plansRoot, and the approvals that wait in it, each with
// its plan and what up1x approve shows of it, by the action and the target.
func withPlans(t *testing.T) (w *world, plans map[string]map[string]any, texts map[string]string) {
	t.Helper()
	w = newWorld(t)
	w.write("pkgs/plans/up1x-package.yaml", plansPackage)
	w.write("up1x.yaml", plansRoot)
	w.write("sub/file", "")
	if r := w.up1x(nil, "apply"); r.code != 4 {
		t.Fatalf("apply = %d %q %q, want 4 as the Service asks", r.code, r.stdout, r.stderr)
	}
	for _, args := range [][]string{
		{"run", "odd", "--with", "count=3", "--", "-v", "two words"},
		{"run", "lines"},
		{"run", "release", "--with", "version=1.2"},
		{"run", "ship/prod", "ship", "--with", "version=1.2"},
		{"delete", "ship/prod"},
		{"delete", "crew/night"},
	} {
		if r := w.up1x([]string{"UP1X_AGENT=1"}, args...); r.code != 4 && r.code != 0 {
			t.Fatalf("%v = %d %q %q, want 4", args, r.code, r.stdout, r.stderr)
		}
	}
	plans, texts = map[string]map[string]any{}, map[string]string{}
	for _, in := range w.allOf("inputs") {
		spec := in["spec"].(map[string]any)
		plan := spec["plan"].(map[string]any)
		target := plan["target"].(map[string]any)
		name := fmt.Sprintf("%v of %v/%v", plan["action"], target["kind"], target["name"])
		p := w.onTerminal("approve", spec["runRef"].(string))
		p.sees(question)
		p.types("\n")
		p.ends()
		plans[name] = plan
		texts[name], _, _ = strings.Cut(p.plain(), "\nRun it")
	}
	return w, plans, texts
}

func TestAnApprovalShowsAllThatItsPlanHolds(t *testing.T) {
	t.Parallel()
	_, plans, texts := withPlans(t)
	for _, name := range []string{"run of Command/odd", "run of Command/lines", "apply of Service/web", "run of Command/fine", "ship of Ship/prod", "remove of Ship/prod", "delete of Crew/night"} {
		if plans[name] == nil {
			t.Errorf("nothing asks about %s", name)
		}
	}
	for name, plan := range plans {
		t.Logf("%s\n%s", name, texts[name])
		if missing := planNotShown(plan, texts[name]); missing != nil {
			t.Errorf("the approval of %s does not show %q of\n%v\nbut\n%s", name, missing, plan, texts[name])
		}
		for line := range strings.Lines(texts[name]) {
			if l := strings.TrimRight(line, "\n"); strings.ContainsFunc(l, func(r rune) bool { return !unicode.IsPrint(r) }) || l != "" && !strings.HasPrefix(l, "  ") && !strings.HasPrefix(l, `"`) && !strings.HasPrefix(l, "? "+strings.ToLower(l[2:min(len(l), 5)])) {
				t.Errorf("the approval of %s has the line %q", name, l)
			}
		}
	}
}

func TestTheArgvOfAnApprovalCanBeCopied(t *testing.T) {
	t.Parallel()
	_, plans, texts := withPlans(t)
	shown := texts["run of Command/odd"]
	_, argv, ok := strings.Cut(shown, " argv: ")
	argv, _, more := strings.Cut(argv, "\n             env:")
	if !ok || !more {
		t.Fatalf("the approval shows no argv before env:\n%s", shown)
	}
	dump := t.TempDir() + "/dump"
	if err := os.WriteFile(dump, []byte(`for a do printf '%s\000' "$a"; done`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := exec.CommandContext(t.Context(), "sh", "-c", "sh "+dump+" "+argv).Output()
	want := ""
	for _, a := range plans["run of Command/odd"]["spec"].(map[string]any)["argv"].([]any) {
		want += a.(string) + "\x00"
	}
	if err != nil || string(got) != want {
		t.Errorf("sh reads\n%s\nas %q (%v), want %q", argv, got, err, want)
	}
}

func TestAnApprovalSaysWhatIsLeftOutAndHowToReadIt(t *testing.T) {
	t.Parallel()
	w, _, _ := withPlans(t)
	w.write("big.yaml", "version: \""+strings.Repeat("v", 300<<10)+"\"\n")
	w.write("up1x.yaml", strings.Replace(w.entry(), "  fine:", "  big: { script: \"true "+strings.Repeat("x", 300<<10)+"\" }\n  fine:", 1))
	w.up1x(nil, "apply")
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"a spec":   {[]string{"run", "big"}, "\n             part of it is left out here; up1x get command/big --rendered shows all of it\n"},
		"an input": {[]string{"run", "ship/prod", "ship", "--inputs", "big.yaml"}, "\n             part of them is left out here; they come from the inputs of the Run, which up1x get run/ID -o yaml shows, and from the spec, which up1x get ship/prod --rendered does\n"},
	} {
		run := w.awaited(w.up1x(nil, tc.args...))
		p := w.onTerminal("approve", run)
		p.sees(question)
		p.types("n\n")
		p.ends()
		if text := strings.ReplaceAll(p.plain(), run[len(run)-8:], "ID"); !strings.Contains(text, "more bytes are left out here") || !strings.Contains(text, tc.want) {
			t.Errorf("the approval of %s that is cut ends with\n%s\nwant that it says so, and %q", name, text[max(0, len(text)-2000):], tc.want)
		}
		if all := w.must("get", "run/"+run[len(run)-8:], "-o", "yaml").stdout; name == "an input" && !strings.Contains(all, strings.Repeat("v", 300<<10)) {
			t.Errorf("get run/<id> -o yaml prints %d bytes, want all of the input", len(all))
		}
	}
	if all := w.must("get", "command/big", "--rendered").stdout; !strings.Contains(all, strings.Repeat("x", 300<<10)) {
		t.Errorf("get --rendered prints %d bytes, want all of the script", len(all))
	}
}

const releasePackage = `package: { name: deploy, version: 1.0.0 }
---
kind: Definition
metadata: { name: deploys.rilis.example.com }
spec:
  names: { kind: Deploy, plural: deploys }
  shorthand: deploys
  schema: { type: object, properties: { server: { type: object, x-up1x-ref: { kind: up1x.dev/Secret } } } }
  actions:
    - name: ship
      traits: { reversibility: reversible }
      inputs: { type: object, properties: { version: { type: string } } }
      steps:
        - { name: test, target: host/local, action: exec, with: { argv: [sh, -c, "cd app && python3 -m unittest -q"] } }
        - { name: pack, target: host/local, action: exec, with: { argv: [tar, -czf, "${self.dir}/app-${inputs.version}.tgz", app] } }
        - { name: size, target: host/local, action: exec, with: { argv: [sh, -c, 'wc -c < "$0"', "${self.dir}/app-${inputs.version}.tgz"], output: integer } }
        - { name: send, target: host/local, action: exec, with: { argv: [sh, send.sh, "${self.dir}/app-${inputs.version}.tgz", "${self.metadata.name}"], secrets: { TOKEN: "${self.spec.server}" } } }
`

func TestAnApprovalOfStepsIsWhatAPersonWouldType(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("pkgs/deploy/up1x-package.yaml", releasePackage)
	w.write("up1x.yaml", `up1x: 1
project: { name: rilis }
packages: [./pkgs/deploy]
deploys: { prod: { server: { secret: server, key: token } } }
policies: [{ name: ask-prod, kind: Deploy, action: ship, approve: owner }]
---
apiVersion: up1x.dev/v1alpha1
kind: Secret
metadata: { name: server }
spec: {}
`)
	w.must("apply")
	run := w.awaited(w.up1x(nil, "run", "deploy/prod", "ship", "--with", "version=1.2"))
	const want = `? deploy/prod ship needs your approval          ID
  because    the Policy ask-prod asks first
  asked by   user:ME
  inputs     version: "1.2"
  runs       on host/local, as you; can be undone
    test     sh -c 'cd app && python3 -m unittest -q'
    pack     tar -czf DIR/app-1.2.tgz app
    size     sh -c 'wc -c < "$0"' DIR/app-1.2.tgz
             output: "integer"
    send     sh send.sh DIR/app-1.2.tgz prod
             secrets:
               TOKEN: from secret/server, key token
`
	folder := regexp.MustCompile(`/\S*/deploys\.rilis\.example\.com/prod`)
	for locale, sign := range map[string]string{"LC_ALL=en_US.UTF-8": "?", "LC_ALL=C": "waits"} {
		// An agent is shown it too, and refused the answer.
		r := w.up1x([]string{locale, "UP1X_AGENT=1"}, "approve", run)
		t.Logf("%s\n%s", locale, r.stderr)
		got, _, _ := strings.Cut(r.stderr, map[string]string{"?": "✗ ", "waits": "failed "}[sign]+"an agent never")
		got = strings.NewReplacer(run[len(run)-8:], "ID", "user:"+strings.TrimPrefix(w.envValue("USER"), "user:"), "user:ME").Replace(folder.ReplaceAllString(got, "DIR"))
		if r.code != 3 || got != sign+want[1:] {
			t.Errorf("%s: approve = %d\n%s\nwant\n%s", locale, r.code, got, sign+want[1:])
		}
	}
	p := w.onTerminal("approve", run)
	p.sees("\n\r\nRun it" + question)
	p.types("\n")
	if code := p.ends(); code != 4 || !strings.Contains(p.plain(), "deploy/prod ship awaits approval; run: up1x approve "+run[len(run)-8:]+"\n") {
		t.Errorf("approve that leaves it for later = %d\n%s", code, p.plain())
	}
	t.Logf("\n%s", p.plain())
}
