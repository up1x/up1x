package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// inputsEntry is a workspace whose Commands and Workflows each write the inputs they get
// to the file got.
const inputsEntry = `up1x: 1
project: { name: shop }
policies: [{ name: free, action: run, allow: true }]
commands:
  build:
    inputs: { type: object, required: [tag], properties: { tag: { type: string }, token: { type: string } } }
    script: printf '%s' "$UP1X_INPUT_TAG" > got
  typed:
    inputs:
      type: object
      properties:
        num: { type: integer }
        flag: { type: boolean }
        list: { type: array, items: { type: string } }
        either: { type: [string, number] }
        named: { $ref: "#/$defs/version" }
        maybe: { type: [string, "null"] }
        one: { enum: ["1", "2"] }
      additionalProperties: true
      $defs: { version: { anyOf: [{ type: string, pattern: "^[0-9.]+$" }, { const: latest }] } }
    script: env | grep '^UP1X_INPUT_' | sort > got
  plain: { argv: [echo, plain] }
  ship:
    inputs: { type: object, required: [version], properties: { version: { type: string }, region: { type: string } } }
    script: printf '%s' "$UP1X_INPUT_VERSION" > got
workflows:
  release:
    inputs: { type: object, required: [tag], properties: { tag: { type: string } } }
    steps: [{ name: build, target: command/build, action: run, with: { tag: "${inputs.tag}" } }]
services:
  web: { backend: process, command: [sleep, "3600"] }
`

func (w *world) got() string {
	w.t.Helper()
	b, err := os.ReadFile(filepath.Join(w.ws, "got"))
	if err != nil {
		w.t.Fatal(err)
	}
	return string(b)
}

func TestAnInputThatIsTextIsWhatWasTyped(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", inputsEntry)
	w.must("apply", "--save-only")
	for _, target := range []string{"build", "release"} {
		for typed, want := range map[string]string{
			"2": "2", "1.0": "1.0", "007": "007", "true": "true", "null": "null", "2026-12-30": "2026-12-30",
			"1e400": "1e400", "[a, b]": "[a, b]", "a: b": "a: b", `"2"`: "2", "v2": "v2",
		} {
			if r := w.up1x(nil, "run", target, "--with", "tag="+typed); r.code != 0 {
				t.Errorf("up1x run %s --with tag=%s = %d %q", target, typed, r.code, r.stderr)
			} else if got := w.got(); got != want {
				t.Errorf("up1x run %s --with tag=%s gave the program %q, want %q", target, typed, got, want)
			}
		}
	}
	for typed, want := range map[string]string{
		"named=1.0": "UP1X_INPUT_NAMED=1.0\n",
		"maybe=1.0": "UP1X_INPUT_MAYBE=1.0\n",
		"one=1":     "UP1X_INPUT_ONE=1\n",
	} {
		if w.must("run", "typed", "--with", typed); w.got() != want {
			t.Errorf("--with %s gave %q, want %q", typed, w.got(), want)
		}
	}
}

func TestAnInputThatIsNotOnlyTextIsReadAsYAML(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", inputsEntry)
	w.must("apply", "--save-only")
	for typed, want := range map[string]string{
		"num=3":       `"num": 3`,
		"flag=true":   `"flag": true`,
		"list=[a, b]": `"list": ["a","b"]`,
		"either=1.0":  `"either": 1`,
		"either=v1":   `"either": "v1"`,
		"other=1.0":   `"other": 1`,
		"other=true":  `"other": true`,
	} {
		w.must("run", "typed", "--with", typed)
		got := strings.Join(strings.Fields(w.must("get", "cmd/typed", "--runs", "-o", "json").stdout), "")
		if !strings.Contains(got, `"inputs":{`+strings.ReplaceAll(want, " ", "")+"}") {
			t.Errorf("--with %s: the Runs are %s, want one with the inputs %s", typed, got, want)
		}
	}
	for typed, want := range map[string]string{
		"num=x": "/num: got string, want integer", "either=true": "/either: got boolean, want ",
	} {
		if r := w.up1x(nil, "run", "typed", "--with", typed); r.code != 2 || !strings.Contains(r.stderr, want) {
			t.Errorf("--with %s = %d %q, want 2 with %q", typed, r.code, r.stderr, want)
		}
	}
}

func TestRunTellsHowToGiveAnInput(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", inputsEntry)
	w.must("apply", "--save-only")
	for _, tc := range []struct{ args, want string }{
		{"build", `missing required field "tag"; run: up1x run build --with tag=<value>`},
		{"release", `missing required field "tag"; run: up1x run release --with tag=<value>`},
		{"build v2", "has no action v2; its actions: run; to give an input, run: up1x run build --with tag=v2"},
		{"release v2", "has no action v2; its actions: run; to give an input, run: up1x run release --with tag=v2"},
		{"build tag=v2", "has no action tag=v2; its actions: run; to give an input, run: up1x run build --with tag=v2"},
		{"release tag=v2", "has no action tag=v2; its actions: run; to give an input, run: up1x run release --with tag=v2"},
		{"build tag=v2 --dry-run", "run: up1x run build --with tag=v2 --dry-run"},
		{"build tag=$HOME", "run: up1x run build --with 'tag=$HOME'"},
		{"typed v2", "to give an input, run: up1x run typed --with <name>=<value>"},
		{"typed num=3", "to give an input, run: up1x run typed --with num=3"},
		{"local ls", "to give an input, run: up1x run local -- ls"},
		{"local", `missing required field "argv"; run: up1x run local -- <argument>...`},
		// An input that is not declared is not given again, but by the name that was meant.
		{"ship --with versi=1", "; run: up1x run ship --with version=<value>"},
		{"ship --with regon=eu", `did you mean "region"?`},
		{"ship --with regon=eu", "; run: up1x run ship --with version=<value> --with region=<value>"},
		{"ship --with verson=1", "; run: up1x run ship --with version=<value> ("},
		{"ship --with region=eu --with regon=eu", "; run: up1x run ship --with version=<value> --with region=<value> ("},
		{"ship --with zone=eu", "; run: up1x run ship --with version=<value> ("},
		{"ship versi=1", "to give an input, run: up1x run ship --with version=<value> ("},
		{"ship v2 --with zone=eu", "to give an input, run: up1x run ship --with version=v2 ("},
		{"ship verson=1", "to give an input, run: up1x run ship --with version=1 ("},
		{"typed more=1", "to give an input, run: up1x run typed --with more=1 ("},
		{"typed v2 --with more=1", "to give an input, run: up1x run typed --with <name>=<value> --with more=<value> ("},
		{"plain v2", "has no action v2; its actions: run (UnknownAction)\n"},
		{"svc/web restart", "runtime.up1x.dev/Service has no action restart; its actions: apply (UnknownAction)\n"},
	} {
		r := w.up1x(nil, append([]string{"run"}, strings.Fields(tc.args)...)...)
		if r.code != 2 || !strings.Contains(r.stderr, tc.want) {
			t.Errorf("up1x run %s = %d %q, want 2 with %q", tc.args, r.code, r.stderr, tc.want)
		}
	}
	// What another input was given may be a secret, so it is not repeated.
	if r := w.up1x(nil, "run", "build", "v2", "--with", "token=hunter2"); r.code != 2 || strings.Contains(r.stderr, "hunter2") {
		t.Errorf("up1x run build v2 --with token=... = %d %q, want 2 without its value", r.code, r.stderr)
	} else if want := "run: up1x run build --with tag=v2 --with token=<value>"; !strings.Contains(r.stderr, want) {
		t.Errorf("up1x run build v2 --with token=... = %q, want %q", r.stderr, want)
	}
	if r := w.up1x(nil, "-C", w.ws, "run", "build", "tag=v2"); !strings.Contains(r.stderr, "run: up1x -C "+w.ws+" run build --with tag=v2 (UnknownAction)\n") {
		t.Errorf("up1x -C ... run build tag=v2 = %q, want the same workspace in the command", r.stderr)
	}
}

// TestOnAServerWhoMayOnlyRunACommandRunsItAsBefore runs Commands for joko, who may not
// read them, so the types of their inputs are not known.
func TestOnAServerWhoMayOnlyRunACommandRunsItAsBefore(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", inputsEntry+
		"---\napiVersion: exec.up1x.dev/v1alpha1\nkind: Host\nmetadata: { name: local }\nspec: {}\n"+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: Role\nmetadata: { name: runs }\nspec: { rules: [{ kinds: [exec.up1x.dev/Command], verbs: [run] }] }\n"+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: RoleBinding\nmetadata: { name: runs }\nspec: { role: runs, subjects: [\"user:joko\"] }\n"+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: RoleBinding\nmetadata: { name: owners }\nspec: { role: owner, subjects: [\"user:siti\"] }\n")
	w.must("apply", "--save-only")
	cert, key := certificate(t)
	address := w.serve("--tls-cert", cert, "--tls-key", key)
	w.must("apply", "--save-only")
	config := "contexts: { team: { url: \"https://" + address + "\", caFile: " + cert + " } }\n"
	person := func(who string) *person {
		return newPerson(t, config, strings.TrimSpace(w.must("serve", "token", "create", "user:"+who).stdout))
	}
	joko, siti := person("joko"), person("siti")
	for _, tc := range []struct{ target, typed, want string }{
		{"command/build", "tag=v2", "v2"}, {"command/build", `tag="1.0"`, "1.0"}, {"command/typed", "num=3", "UP1X_INPUT_NUM=3\n"},
	} {
		// The Run is made, and joko may not read it either.
		if r := joko.up1x("run", tc.target, "--with", tc.typed); r.code != 3 || !strings.Contains(r.stderr, "may not get Run") {
			t.Errorf("run by joko --with %s = %d %q, want a Run that joko may not read", tc.typed, r.code, r.stderr)
		}
		if !eventually(func() bool { b, _ := os.ReadFile(filepath.Join(w.ws, "got")); return string(b) == tc.want }) {
			t.Errorf("run by joko --with %s gave the program %q, want %q", tc.typed, w.got(), tc.want)
		}
	}
	if r := joko.up1x("run", "command/build", "--with", "tag=1.0"); r.code != 2 || !strings.Contains(r.stderr, "/tag: got number, want string") {
		t.Errorf("run by joko --with tag=1.0 = %d %q, want what the kernel says", r.code, r.stderr)
	}
	if r := siti.up1x("run", "command/build", "--with", "tag=1.0"); r.code != 0 || w.got() != "1.0" {
		t.Errorf("run by siti --with tag=1.0 = %d %q, want it to run with 1.0", r.code, r.stderr)
	}
}
