package cli_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/spec"
)

// wantDocument returns what r, a command with -o format, printed: it fails the test unless
// that is one document on standard output and nothing else anywhere.
func wantDocument(t *testing.T, what, format string, r result) map[string]any {
	t.Helper()
	dec := func(v any) error { return json.NewDecoder(strings.NewReader(r.stdout)).Decode(v) }
	if format == "json" {
		if strings.Count(r.stdout, "\n") != 1 {
			t.Errorf("%s printed %q, want one line", what, r.stdout)
		}
	} else {
		all := yaml.NewDecoder(strings.NewReader(r.stdout))
		dec = func(v any) error {
			if err := all.Decode(v); err != nil {
				return err
			}
			if err := all.Decode(new(any)); !errors.Is(err, io.EOF) {
				return errors.New("there is more than one document")
			}
			return nil
		}
	}
	var doc map[string]any
	if err := dec(&doc); err != nil || doc == nil || r.stderr != "" {
		t.Errorf("%s -o %s = %d %q, and %q on standard error, %v; want one document alone", what, format, r.code, r.stdout, r.stderr, err)
	}
	return doc
}

// wantOutput fails the test unless text, JSON that a command printed, is as the spec has the
// document called name.
func wantOutput(t *testing.T, name, text string) {
	t.Helper()
	doc, err := value.Decode(spec.OutputSchema())
	if err != nil {
		t.Fatal(err)
	}
	root, _ := doc.(map[string]any)
	s, err := schema.Compile(map[string]any{"$schema": root["$schema"], "$defs": root["$defs"], "$ref": "#/$defs/" + name})
	if err != nil {
		t.Fatal(err)
	}
	v, err := value.Decode([]byte(text))
	if err == nil {
		err = s.Validate(v)
	}
	if err != nil {
		t.Errorf("%s is no %s: %v", text, name, err)
	}
}

// wantError fails the test unless doc tells of an error with reason.
func wantError(t *testing.T, what string, doc map[string]any, reason string) {
	t.Helper()
	e, _ := doc["error"].(map[string]any)
	if text, _ := e["message"].(string); text == "" || reason != "" && e["reason"] != reason {
		t.Errorf("%s says %v, want an error with the reason %q", what, doc, reason)
	}
}

// called is a command line, and how it ends.
type called struct {
	args string
	code int
}

func TestEveryCommandWithOutputPrintsOneDocument(t *testing.T) {
	t.Parallel()
	w := newFleet(t)
	w.fleet("m1: { size: 1 }")
	w.must("apply")
	w.must("trust")
	failed := w.awaitedRun("run", "--with", "do=fail")
	other := newWS(t) // Nobody trusts what it lists.
	other.gitPackage("blog", "1.0.0")
	other.list(blog)
	// A command that is not here fails the test.
	calls := map[string][]called{
		"up1x":               {{"--version", 0}, {"--version more", 2}},
		"up1x api-resources": {{"", 0}, {"more", 2}}, "up1x check": {{"", 0}, {"--layer none", 2}},
		"up1x apply":              {{"", 0}, {"--dry-run", 0}, {"-f none.yaml", 2}, {"--layer none", 2}},
		"up1x delete":             {{"m/m1 --dry-run", 0}, {"m/none", 2}, {"m/m1 m/m1 project/shop", 3}},
		"up1x adopt":              {{"--from-scope none", 0}, {"", 2}, {"m/m1", 2}},
		"up1x approve":            {{failed, 2}, {"", 2}, {"00000000", 2}},
		"up1x cancel":             {{failed, 2}, {"00000000", 2}, {"m/m1", 2}, {"m/none", 2}},
		"up1x doctor":             {{"--sudoers", 0}, {"more", 2}},
		"up1x expand":             {{"", 0}, {"more", 2}},
		"up1x explain":            {{"machine", 0}, {"nothing", 2}},
		"up1x get":                {{"m/m1", 0}, {"machines", 0}, {"m/m1 --rendered", 0}, {"m/m1 --runs", 0}, {"m/none", 2}, {"m/none -w", 2}, {"m/\xff", 1}},
		"up1x history":            {{"m/m1", 0}, {"m/m1 --revision 1", 0}, {"m/m1 --revision 99", 2}},
		"up1x lock update":        {{"", 0}, {"--dry-run", 0}, {"machines", 2}},
		"up1x logs":               {{failed, 0}, {"m/m1", 0}, {"m/none", 2}, {failed + " --follow", 2}},
		"up1x schema sync":        {{"", 0}, {"more", 2}},
		"up1x start":              {{"--all", 0}, {"m/m1", 2}, {"", 2}},
		"up1x status":             {{"", 0}, {"more", 2}},
		"up1x stop":               {{"--all", 0}, {"m/m1", 2}, {"", 2}},
		"up1x workspace list":     {{"", 0}, {"more", 2}},
		"up1x revert":             {{"m/m1 --to 1", 0}, {"m/m1", 2}},
		"up1x run":                {{"m/m1", 0}, {"m/m1 --with do=fail", 1}, {"m/m1 risky", 4}, {"m/m1 none", 2}},
		"up1x run retry":          {{failed, 1}, {"00000000", 2}},
		"up1x serve token create": {{"user:budi", 1}},
		"up1x serve token list":   {{"", 1}},
		"up1x trust":              {{"", 0}, {"more", 2}},
		"up1x version":            {{"", 0}, {"more", 2}},
	}
	// The name of the document of each command, "" for what the spec has elsewhere.
	documents := map[string]string{
		"up1x": "version", "up1x version": "version", "up1x check": "check", "up1x status": "status", "up1x workspace list": "workspaces", "up1x schema sync": "schemas",
		"up1x run": "run", "up1x run retry": "run", "up1x logs": "run", "up1x approve": "run", "up1x cancel": "run",
		"up1x apply": "changes", "up1x delete": "changes", "up1x adopt": "changes", "up1x revert": "changes", "up1x lock update": "changes", "up1x start": "changes", "up1x stop": "changes",
		"up1x api-resources": "", "up1x doctor": "", "up1x expand": "", "up1x explain": "", "up1x get": "", "up1x history": "", "up1x serve token create": "", "up1x serve token list": "", "up1x trust": "",
	}
	for _, path := range cli.CommandsWithOutput() {
		document, listed := documents[path]
		if !listed {
			t.Errorf("this test does not say which document %s prints", path)
		}
		if len(calls[path]) == 0 {
			t.Errorf("%s takes -o, and this test does not call it", path)
		}
		words := strings.Fields(path)[1:]
		for _, format := range []string{"json", "yaml"} {
			run := func(code int, args ...string) map[string]any {
				t.Helper()
				line := slices.Concat(words, args, []string{"-o", format})
				what := strings.Join(line, " ")
				r := w.up1x(opts{}, line...)
				if r.code != code {
					t.Errorf("up1x %s = %d %q, want %d", what, r.code, r.stdout+r.stderr, code)
				}
				doc := wantDocument(t, "up1x "+what, format, r)
				if ended := strings.HasPrefix(path, "up1x run") && code == 1; code != 0 && code != 4 && !ended {
					wantError(t, "up1x "+what, doc, "")
					if format == "json" {
						wantOutput(t, "failure", r.stdout)
					}
				} else if format == "json" && document != "" {
					wantOutput(t, document, r.stdout)
				}
				return doc
			}
			for _, c := range calls[path] {
				run(c.code, strings.Fields(c.args)...)
			}
			// Nothing tells it is wrong before its flags are read, whatever their order.
			for _, flag := range []string{"--no-such-flag", "-bogus", "---bad"} {
				wantError(t, path, run(2, flag), "Usage")
			}
		}
	}
	for _, format := range []string{"json", "yaml"} {
		r := w.up1x(opts{}, "no-such-command", "-o", format)
		wantError(t, "a command that is not there", wantDocument(t, "no-such-command", format, r), "Usage")
		r = other.up1x(opts{}, "apply", "-o", format)
		wantError(t, "an apply without trust", wantDocument(t, "apply", format, r), "WorkspaceNotTrusted")
		for _, args := range [][]string{{"get", "machines"}, {"run", "m/m1"}, {"apply"}, {"explain", "machine"}} {
			r := w.at("empty").up1x(opts{}, append(args, "-o", format)...)
			if r.code != 2 {
				t.Errorf("%v in a folder without a workspace = %d, want 2", args, r.code)
			}
			wantError(t, "a folder without a workspace", wantDocument(t, strings.Join(args, " "), format, r), "Usage")
		}
	}
}

// awaitedRun runs action on m1 and returns the name of the Run, however it ended.
func (w *ws) awaitedRun(action string, args ...string) string {
	w.t.Helper()
	w.up1x(opts{}, append([]string{"run", "machine/m1", action}, args...)...)
	return name(w.lastRun())
}

func TestNothingIsAskedWithOutput(t *testing.T) {
	t.Parallel()
	w := newFleet(t)
	w.fleet("m1: { size: 1 }", "m3: { size: 1 }")
	// At a terminal, where the person would say yes to whatever is asked.
	yes := opts{terminal: true, stdin: strings.Repeat("y\n", 9), env: []string{"TERM=xterm", "NO_COLOR="}}
	for _, c := range []called{{"apply", 4}, {"run m/m1 risky", 4}, {"delete m/m1 m/m3", 2}} {
		r := w.up1x(yes, append(strings.Fields(c.args), "-o", "json")...)
		if r.code != c.code || r.stderr != "" || !json.Valid([]byte(r.stdout)) || strings.Contains(r.stdout, "\x1b") {
			t.Errorf("%s = %d %q %q, want %d and a document", c.args, r.code, r.stdout, r.stderr, c.code)
		}
		if !strings.HasPrefix(r.stdout, "{\n  \"") || !strings.HasSuffix(r.stdout, "\n}\n") {
			t.Errorf("%s at a terminal printed %q, want it indented", c.args, r.stdout)
		}
	}
}

func TestTheTokensOfAServerAreADocument(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	w.listen = "127.0.0.1:0"
	w.serve()
	for _, format := range []string{"json", "yaml"} {
		made := wantDocument(t, "serve token create", format, w.must("serve", "token", "create", "user:budi", "-o", format))
		list := wantDocument(t, "serve token list", format, w.must("serve", "token", "list", "-o", format))
		if all, _ := list["tokens"].([]any); made["token"] == nil || len(all) == 0 {
			t.Errorf("the token = %v, and the list %v; want both", made, list)
		}
	}
}

func TestTheWarningsAreInTheDocument(t *testing.T) {
	t.Parallel()
	w := applied(t)
	w.config("dev: { officialSources: [" + w.dir + "] }\n")
	for args, want := range map[string]bool{"check": true, "version": false, "run m/m1": true, "get m/m1": false, "get machines": false, "history m/m1": false, "expand": false, "explain m": false, "api-resources": false} {
		r := w.up1x(opts{}, append(strings.Fields(args), "-o", "json")...)
		doc := wantDocument(t, args, "json", r)
		if list, _ := doc["warnings"].([]any); (len(list) == 1) != want || strings.Contains(r.stdout, "officialSources") != want {
			t.Errorf("%s printed %s, want the warning in it: %t", args, r.stdout, want)
		}
	}
}

func TestAnApplyTellsOfEachRunWhyItDidNotSucceed(t *testing.T) {
	t.Parallel()
	w := newFleet(t)
	w.fleet("m0: { size: 1 }")
	w.must("apply")
	w.fleet("m1: { size: 1, test: { do: fail } }", "m3: { size: 1 }")
	plan := w.must("apply", "--dry-run", "-o", "json").stdout
	wantOutput(t, "changes", plan)
	if !strings.Contains(plan, `"dryRun":true`) || !strings.Contains(plan, `"summary":{"created":2,"deleted":1,"failed":0,"updated":0,"waiting":0}`) {
		t.Errorf("apply --dry-run = %s, want what it would do", plan)
	}
	r := w.up1x(opts{}, "apply", "-o", "json")
	wantAnswer(t, "apply", r, cli.ExitFailed, 3)
	var res struct {
		Changes []struct{ Op, Target string }
		Runs    []struct {
			Run, Target, Action, Phase, Next string
			Error                            struct{ Reason, Message string }
		}
		Summary map[string]int
	}
	if err := json.Unmarshal([]byte(r.stdout), &res); err != nil {
		t.Fatal(err)
	}
	for _, run := range res.Runs {
		switch run.Target {
		case "machine/m0":
			if run.Action != "remove" || run.Phase != "Succeeded" {
				t.Errorf("the delete = %+v, want it Succeeded", run)
			}
		case "machine/m1":
			if run.Phase != "Failed" || run.Error.Message != "failed on purpose" || run.Next != "" {
				t.Errorf("the Run that fails = %+v, want why", run)
			}
		case "machine/m3":
			if run.Phase != "AwaitingInput" || !strings.Contains(run.Next, "up1x approve "+run.Run+".") {
				t.Errorf("the Run that waits = %+v, want the command that approves it", run)
			}
		default:
			t.Errorf("apply tells of a Run on %q", run.Target)
		}
	}
	if s := res.Summary; s["created"] != 2 || s["deleted"] != 1 || s["failed"] != 1 || s["waiting"] != 1 {
		t.Errorf("summary = %v, want 2 created, 1 deleted, 1 failed and 1 waiting", s)
	}
	// What stays as it is has no change.
	w.fleet("m1: { size: 2 }")
	w.must("apply", "-o", "json")
	if out := w.must("apply", "-o", "json").stdout; !strings.Contains(out, `"changes":[],"runs":[],`) {
		t.Errorf("apply again = %s, want no change and no Run", out)
	}
}

func TestADryRunOfARunIsPrintedWithItsPlan(t *testing.T) {
	t.Parallel()
	w := applied(t)
	r := w.must("run", "m/m1", "--dry-run", "-o", "json")
	wantOutput(t, "run", r.stdout)
	if doc := wantDocument(t, "run --dry-run", "json", r); doc["dryRun"] != true || doc["phase"] != "Succeeded" || doc["plan"] == nil {
		t.Errorf("run --dry-run = %s, want the plan", r.stdout)
	}
}

func TestAnInterruptedCommandNamesTheRunThatGoesOn(t *testing.T) {
	w := newWSInProcess(t)
	w.must("trust")
	w.must("apply")
	gate := filepath.Join(t.TempDir(), "gate")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for ; ctx.Err() == nil; time.Sleep(20 * time.Millisecond) {
			if _, err := os.Stat(gate + ".started"); err == nil {
				cancel()
			}
		}
	}()
	r := w.inProcess(ctx, opts{}, []string{"run", "-C", w.dir, "m/m1", "--with", "do=wait", "--with", "file=" + gate, "-o", "json"})
	doc := wantDocument(t, "run", "json", r)
	wantError(t, "an interrupted run", doc, "Interrupted")
	if r.code != cli.ExitFailed || doc["run"] != name(w.lastRun()) || doc["phase"] != "Running" {
		t.Errorf("run = %d %q, want 1 and the Run %s", r.code, r.stdout, name(w.lastRun()))
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}
