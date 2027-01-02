package main

import (
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

// stored returns a digest of each file that holds the store of w.
func (w *world) stored() map[string][sha256.Size]byte {
	w.t.Helper()
	loc, err := w.location()
	if err != nil {
		w.t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(loc.Dir, "store.db*"))
	if err != nil || len(files) == 0 {
		w.t.Fatalf("the store has the files %v, %v", files, err)
	}
	out := map[string][sha256.Size]byte{}
	for _, f := range files {
		if strings.HasSuffix(f, "-shm") {
			continue // It tells who reads.
		}
		b, err := os.ReadFile(f)
		if err != nil {
			w.t.Fatal(err)
		}
		out[filepath.Base(f)] = sha256.Sum256(b)
	}
	return out
}

// described is what a document about kinds tells of where they come from.
type described struct {
	Source    string
	FileError struct{ Reason, Message string }
	Kinds     []struct{ Names struct{ Kind string } }
}

// describes runs up1x with args and -o json, and returns what it says of where the kinds come from.
func (w *world) describes(args ...string) (d described) {
	w.t.Helper()
	r := w.must(append(args, "-o", "json")...)
	document(w.t, "json", r)
	if err := json.Unmarshal([]byte(r.stdout), &d); err != nil {
		w.t.Fatal(err)
	}
	return d
}

// explains asks the agent for kind, and returns what it is told of where the kinds come from.
func (a *mcpAgent) explains(kind string) described {
	a.t.Helper()
	var out struct {
		Result struct {
			IsError           bool
			StructuredContent described
		}
	}
	line := a.line("tools/call", `,"name":"up1x_explain","arguments":{"kind":"`+kind+`"}`)
	if err := json.Unmarshal(line, &out); err != nil || out.Result.IsError {
		a.t.Errorf("up1x_explain %s = %s, %v", kind, line, err)
	}
	return out.Result.StructuredContent
}

func TestKindsAreDescribedBeforeTheFirstApplyWithoutStoringAnything(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.newFolder("shop", nil)
	w.must("init")
	w.must("expand") // It makes the store, and describes no kind.
	before := w.stored()
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"explain", "command"}, "  argv <[]string>"},
		{[]string{"explain", "command.spec.host"}, "FIELD: spec.host <string>"},
		{[]string{"api-resources"}, " Trigger "},
		{[]string{"schema", "sync"}, "schema.json"},
	} {
		if r := w.up1x(nil, c.args...); r.code != 0 || !strings.Contains(r.stdout, c.want) || r.stderr != "" {
			t.Errorf("up1x %s = %d\n%s\n%s\nwant %q and no warning", strings.Join(c.args, " "), r.code, r.stdout, r.stderr, c.want)
		}
	}
	if d := w.describes("explain", "command"); d.Source != "files" {
		t.Errorf("explain -o json has the source %q, want files", d.Source)
	}
	if d := w.agent().explains("command"); d.Source != "files" {
		t.Errorf("up1x_explain has the source %q, want files", d.Source)
	}
	if b, err := os.ReadFile(filepath.Join(w.ws, ".up1x", "schema.json")); err != nil || !strings.Contains(string(b), `"commands"`) {
		t.Errorf("schema.json has no commands: %v", err)
	}
	if diff := cmp.Diff(before, w.stored()); diff != "" {
		t.Errorf("the store changed (-before +after):\n%s", diff)
	}
	// Whatever needs an apply still says so.
	for _, args := range [][]string{{"get", "commands"}, {"run", "hello"}, {"delete", "--all"}, {"stop", "--all"}} {
		if r := w.up1x(nil, args...); r.code == 0 || !strings.Contains(r.stderr, "has not been applied yet; run up1x apply") {
			t.Errorf("up1x %s = %d %q, want it to ask for an apply", strings.Join(args, " "), r.code, r.stderr)
		}
	}
	if reason, _ := w.agent().refused("up1x_list", `{"kind":"commands"}`); reason != "WorkspaceNotLoaded" {
		t.Errorf("up1x_list is refused with %q, want WorkspaceNotLoaded", reason)
	}

	w.must("apply")
	// From then on the files do not matter.
	for name, content := range notes {
		w.write(name, content)
	}
	w.write("up1x.yaml", strings.Replace(w.entry(), "commands:", "packages: [./pkgs/notes]\ncommands:", 1)+"triggers: { nightly: { wen: tonight } }\n")
	if d := w.describes("explain", "command"); d.Source != "installed" || d.FileError.Message != "" {
		t.Errorf("explain after the apply has the source %q and says %q, want installed alone", d.Source, d.FileError.Message)
	}
	if r := w.up1x(nil, "explain", "note"); r.code != 2 {
		t.Errorf("explain of a kind that only the files have since the apply = %d %q, want 2", r.code, r.stdout)
	}
}

func TestAWrongFileBeforeTheFirstApplyIsToldOfBesideTheKinds(t *testing.T) {
	t.Parallel()
	const wrongField = "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/notes]\ncommands: { job: { argv: [\"true\"] } }\ntriggers:\n  nightly: { wen: tonight }\n"
	for name, c := range map[string]struct {
		entry, place, source string
		// own reports that the kind of the local Package is there.
		own bool
	}{
		"a field that the kind has not": {wrongField, "up1x.yaml:6:", "files", true},
		"text that is no YAML":          {"up1x: 1\nproject: { name: shop\ncommands: {}\n", "up1x.yaml:", "builtIn", false},
		"a Package that is not there":   {"up1x: 1\nproject: { name: shop }\npackages: [./pkgs/nope]\n", "up1x.yaml:3:", "builtIn", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.newFolder("shop", notes)
			w.write("up1x.yaml", c.entry)
			for _, args := range [][]string{{"explain", "trigger"}, {"api-resources"}, {"schema", "sync"}} {
				r := w.up1x(nil, args...)
				if r.code != 0 || strings.Count(r.stderr, "\n") != 1 || !strings.Contains(r.stderr, c.place) {
					t.Errorf("up1x %s = %d\n%s\n%s\nwant it to answer, and one line that names %s", strings.Join(args, " "), r.code, r.stdout, r.stderr, c.place)
				}
			}
			for what, d := range map[string]described{"explain": w.describes("explain", "trigger"), "api-resources": w.describes("api-resources"), "up1x_explain": w.agent().explains("trigger")} {
				if d.Source != c.source || d.FileError.Reason != "InvalidSpec" || !strings.Contains(d.FileError.Message, c.place) {
					t.Errorf("%s tells %q and %+v, want %s and the place %s", what, d.Source, d.FileError, c.source, c.place)
				}
			}
			if doc := document(t, "json", w.must("schema", "sync", "-o", "json")); !strings.Contains(jsonOf(t, doc["warnings"]), c.place) {
				t.Errorf("schema sync -o json = %v, want a warning that names %s", doc, c.place)
			}
			schema, err := os.ReadFile(filepath.Join(w.ws, ".up1x", "schema.json"))
			if err != nil || !strings.Contains(string(schema), `"Trigger"`) || strings.Contains(string(schema), `"Note"`) != c.own {
				t.Errorf("schema.json has %d bytes, %v; want the kind Trigger in it, and Note: %t", len(schema), err, c.own)
			}
			r := w.up1x(nil, "explain", "note")
			if c.own != (r.code == 0) || !strings.Contains(r.stderr, c.place) {
				t.Errorf("explain note = %d %s, want it known: %t, and the place %s", r.code, r.stderr, c.own, c.place)
			}
			if !c.own {
				if _, message := w.agent().refused("up1x_explain", `{"kind":"note"}`); !strings.Contains(message, c.place) {
					t.Errorf("up1x_explain of a kind that the files do not give says %q, want the place %s too", message, c.place)
				}
			}
		})
	}
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// ownPlugin makes a new folder the workspace, with the Package watched but for its tool.
func (w *world) ownPlugin(ran string) {
	w.t.Helper()
	files := watched(ran)
	const def = "pkgs/watched/up1x-package.yaml"
	files[def], _, _ = strings.Cut(files[def], "tools:")
	w.newFolder("shop", files)
	if err := os.Chmod(filepath.Join(w.ws, "pkgs/watched/bin/run"), 0o700); err != nil {
		w.t.Fatal(err)
	}
}

func TestDescribingAKindBeforeTheFirstApplyRunsNoProgramOfAPackage(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ran := filepath.Join(t.TempDir(), "ran")
	w.ownPlugin(ran)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/watched]\nthings: { one: {} }\n")
	runOnce(t, filepath.Join(w.ws, "pkgs/watched/bin/run"), ran)
	for _, args := range [][]string{{"explain", "thing"}, {"api-resources"}, {"schema", "sync"}} {
		w.must(args...)
	}
	if d := w.agent().explains("thing"); d.Source != "files" {
		t.Errorf("up1x_explain has the source %q, want files", d.Source)
	}
	w.stopKernel() // A program that it started has left its mark by then.
	if _, err := os.Stat(ran); err == nil {
		t.Error("the plugin of the local Package ran before the first apply")
	}
	w.up1x(nil, "apply") // The plugin says nothing, so its Run fails.
	if _, err := os.Stat(ran); err != nil {
		t.Errorf("the plugin left no mark once the workspace was applied, so the test tells nothing: %v", err)
	}
}

func TestDescribingAKindBeforeTheFirstApplyFetchesNoPackage(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.ownPlugin("/dev/null")
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\ncommands: { job: { argv: [\"true\"] } }\n")
	w.fromOutside()
	w.write("up1x.yaml", strings.Replace(w.entry(), "packages: [", "packages: [./pkgs/watched, ", 1)+"---\napiVersion: notes.example.com/v1\nkind: Note\nmetadata: { name: todo }\nspec: {}\n")
	// The git of the source, which the one that fetches starts, writes its name there.
	trace := filepath.Join(t.TempDir(), "trace")
	f, err := os.OpenFile(filepath.Join(filepath.Dir(w.repo), ".gitconfig"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("[trace2]\n\teventTarget = " + trace + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	fetched := func() bool {
		b, _ := os.ReadFile(trace)
		return strings.Contains(string(b), "upload-pack")
	}
	for _, args := range [][]string{{"explain", "command"}, {"explain", "thing"}, {"api-resources"}, {"schema", "sync"}} {
		if r := w.up1x(nil, args...); r.code != 0 || strings.Count(r.stderr, "\n") != 1 || !strings.Contains(r.stderr, "not trusted") {
			t.Errorf("up1x %s = %d\n%s\n%s\nwant it to answer, and one line about the trust", strings.Join(args, " "), r.code, r.stdout, r.stderr)
		}
	}
	// A mistake in a Package of its own is told of, rather than the trust.
	w.write("pkgs/watched/defs/thing.yaml", "kind: [\n")
	if d := w.describes("api-resources"); d.Source != "builtIn" || !strings.Contains(d.FileError.Message, "thing.yaml:") {
		t.Errorf("api-resources with a broken local Package tells %q and %+v, want builtIn and the file", d.Source, d.FileError)
	}
	w.write("pkgs/watched/defs/thing.yaml", watched("/dev/null")["pkgs/watched/defs/thing.yaml"])
	d := w.describes("api-resources")
	if d.Source != "files" || d.FileError.Reason != "WorkspaceNotTrusted" {
		t.Errorf("api-resources tells %q and %+v, want files and WorkspaceNotTrusted", d.Source, d.FileError)
	}
	for _, k := range d.Kinds {
		if k.Names.Kind == "Note" {
			t.Error("the kind of the Package that is not trusted is there")
		}
	}
	if d := w.agent().explains("command"); d.FileError.Reason != "WorkspaceNotTrusted" {
		t.Errorf("up1x_explain tells %+v, want WorkspaceNotTrusted", d.FileError)
	}
	if fetched() {
		t.Error("the Package that is not trusted was fetched")
	}
	w.must("trust")
	if !fetched() {
		t.Error("the source notes no fetch once the workspace is trusted, so the test tells nothing")
	}
}
