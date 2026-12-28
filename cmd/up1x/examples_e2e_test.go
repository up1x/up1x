package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// TestEveryExampleIsApplied applies each folder of the examples, and has up1x check find
// no mistake in it.
func TestEveryExampleIsApplied(t *testing.T) {
	t.Parallel()
	folders, err := os.ReadDir("../../examples")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range folders {
		t.Run(d.Name(), func(t *testing.T) {
			t.Parallel()
			if _, err := os.Stat(filepath.Join("../../examples", d.Name(), "README.md")); err != nil {
				t.Error(err)
			}
			w := newWorldOf(t, d.Name())
			docks := strings.Contains(w.entry(), "backend: docker")
			if docks {
				needDocker(t)
				w.write("up1x.yaml", strings.Replace(w.entry(), ":8080:", ":"+freePorts(t)[0]+":", 1))
			}
			w.must("trust")
			w.must("check")
			w.must("apply")
			if docks {
				host := w.host("web")
				t.Cleanup(func() {
					if out, ok := docker(t, "container", "rm", "--force", host); !ok {
						t.Error(out)
					}
				})
				w.must("stop", "service/web")
			}
		})
	}
}

// lampServer is the API of the lamps in examples/lamp, and counts how often one was turned
// on.
func lampServer(t *testing.T) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	mux := http.NewServeMux()
	lit := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"lit": %t}`, n.Load() > 0)
	}
	mux.HandleFunc("GET /{lamp}", lit)
	mux.HandleFunc("POST /{lamp}/on", func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		lit(w, r)
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s, &n
}

// blocks returns the blocks of code in the language lang that the page name shows.
func blocks(t *testing.T, name, lang string) (shown []string) {
	t.Helper()
	page, err := os.ReadFile(filepath.Join("../..", name))
	if err != nil {
		t.Fatal(err)
	}
	for _, block := range fence.FindAllStringSubmatch(string(page), -1) {
		if block[1] == lang {
			shown = append(shown, block[2])
		}
	}
	return shown
}

func TestAnAgentReadsALampAndWaitsToTurnItOn(t *testing.T) {
	t.Parallel()
	s, turned := lampServer(t)
	w := newWorldOf(t, "lamp")
	w.write("up1x.yaml", strings.ReplaceAll(w.entry(), "http://127.0.0.1:8000", s.URL))
	w.must("trust")
	w.must("apply")
	agent := []string{"UP1X_AGENT=1"}
	if r := w.up1x(agent, "run", "kitchen"); r.code != 0 || r.stdout != "lit: false\n" {
		t.Errorf("run kitchen of an agent = %d %q %q, want what the lamp answers", r.code, r.stdout, r.stderr)
	}
	if r := w.up1x(agent, "run", "kitchen", "on"); r.code != 4 || turned.Load() != 0 {
		t.Errorf("run kitchen on of an agent = %d %q, and the lamp was turned on %d times; want it to wait", r.code, r.stderr, turned.Load())
	}
	// The Policy of the example lets a person go on.
	if r := w.up1x(nil, "run", "kitchen", "on"); r.code != 0 || r.stdout != "lit: true\n" || turned.Load() != 1 {
		t.Errorf("run kitchen on = %d %q %q, and the lamp was turned on %d times; want once", r.code, r.stdout, r.stderr, turned.Load())
	}
}

// TestTheReleaseOfTheExampleWaitsForTheApprovalOfItsDeploy runs what the README of
// examples/flow says, and approves the step that waits.
func TestTheReleaseOfTheExampleWaitsForTheApprovalOfItsDeploy(t *testing.T) {
	t.Parallel()
	var commands [][]string
	for line := range strings.Lines(blocks(t, "examples/flow/README.md", "sh")[0]) {
		if words := strings.Fields(line); words[0] == "up1x" {
			commands = append(commands, words[1:])
		}
	}
	if len(commands) != 2 {
		t.Fatalf("the README has the commands %q, want an apply and a run", commands)
	}
	w := newWorldOf(t, "flow")
	w.must("trust")
	w.must(commands[0]...)
	ended := make(chan result, 1)
	go func() { ended <- w.up1x(nil, commands[1]...) }()
	var id string
	if !eventually(func() bool {
		_, after, ok := strings.Cut(w.up1x(nil, "status").stdout, "up1x approve ")
		if ok {
			id = strings.Fields(after)[0]
		}
		return ok
	}) {
		t.Fatal("up1x status shows nothing that waits")
	}
	if got := w.runStatus(id); got["phase"] != "AwaitingInput" {
		t.Errorf("status of the Run that waits = %v", got)
	}
	select {
	case r := <-ended:
		t.Fatalf("the release ended before its approval: %d %q %q", r.code, r.stdout, r.stderr)
	default:
	}
	if r := w.must("approve", id); !strings.Contains(r.stdout+r.stderr, "Command/deploy") {
		t.Errorf("approve = %q %q, want it to be about deploy", r.stdout, r.stderr)
	}
	if r := <-ended; r.code != 0 || !strings.Contains(r.stderr, "Workflow/release run Succeeded") {
		t.Errorf("the release = %d %q %q, want it to succeed", r.code, r.stdout, r.stderr)
	}
}

// TestTheReadmeShowsAWorkspaceThatWorks runs each command that the README shows, with the
// kind Lamp of examples/lamp.
func TestTheReadmeShowsAWorkspaceThatWorks(t *testing.T) {
	file, commands := blocks(t, "README.md", "yaml")[0], blocks(t, "README.md", "sh")[0]
	const inDocker = `backend: docker, image: nginx:1.27-alpine, ports: ["127.0.0.1:8080:80"]`
	if !strings.Contains(file, inDocker) {
		t.Fatalf("the README has no web server with %s:\n%s", inDocker, file)
	}
	s, turned := lampServer(t)
	w := newWorldOf(t, "lamp")
	w.write("up1x.yaml", strings.NewReplacer("http://127.0.0.1:8000", s.URL, inDocker, `backend: process, command: [sleep, "600"]`).Replace(fromTheWorkingCopy(file)))
	n := 0
	for line := range strings.Lines(commands) {
		command, _, _ := strings.Cut(line, "#")
		words := strings.Fields(command)
		if words[0] != "up1x" {
			t.Fatalf("the README runs %q, which is not up1x", command)
		}
		r := w.atTerminal("y\n", words[1:]...)
		if r.code != 0 {
			t.Errorf("%s = %d %q %q", command, r.code, r.stdout, r.stderr)
		}
		if asks := strings.Contains(r.stdout+r.stderr, "Approve run/"); asks != strings.HasPrefix(command, "up1x run kitchen on") {
			t.Errorf("%s asks for an approval: %v; want it only to turn the lamp on", command, asks)
		}
		n++
	}
	if n < 5 || turned.Load() != 1 {
		t.Errorf("the README has %d commands, which turned the lamp on %d times; want at least 5, and once", n, turned.Load())
	}
}

// TestTheGuideOfPackagesShowsItsExample compares the files that the page shows with those
// of the example.
func TestTheGuideOfPackagesShowsItsExample(t *testing.T) {
	t.Parallel()
	shown := blocks(t, "docs/packages.md", "yaml")
	if len(shown) < 3 {
		t.Fatalf("the page shows %d files, want at least 3", len(shown))
	}
	for name, want := range map[string]string{
		"pkgs/lamp/up1x-package.yaml": shown[0], "up1x.yaml": edit(shown[1], shown[2]),
	} {
		data, err := os.ReadFile(filepath.Join("../../examples/lamp", name))
		if err != nil {
			t.Fatal(err)
		}
		content := string(data)
		for strings.HasPrefix(content, "#") { // what the page says in its own words
			_, content, _ = strings.Cut(content, "\n")
		}
		if content != want {
			t.Errorf("%s: the page shows\n%s\nand the example has\n%s", name, want, content)
		}
	}
	// What it says of a release is right too: up1x package build finds no mistake.
	w := newWorldOf(t, "lamp")
	if r := w.must("package", "build", "-C", "pkgs/lamp"); !strings.Contains(r.stdout, "it has no plugin, so the tag of its version is all a release needs") {
		t.Errorf("up1x package build = %q %q, want it valid", r.stdout, r.stderr)
	}
}

func TestCheckComparesAComposedKindWithTheKindsThatItUses(t *testing.T) {
	t.Parallel()
	w := newWorldOf(t, "lamp")
	w.must("trust")
	const name = "pkgs/lamp/up1x-package.yaml"
	data, err := os.ReadFile(filepath.Join(w.ws, name))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ old, wrong, want string }{
		{"baseURL:", "baseUrl:", `unknown field "baseUrl"; did you mean "baseURL"?`},
		{`"${self.spec.url}"`, "5", "got number, want string"},
		{`{ baseURL: "${self.spec.url}" }`, "{}", `missing required field "baseURL"`},
		{"url: { type: string", "url: { type: integer", "the expression gives integer, want string"},
		{"path: /on", "pathh: /on", `unknown field "pathh"; did you mean "path"?`},
		{"path: /on", "path: 5", "got number, want string"},
	} {
		w.write(name, strings.Replace(string(data), tc.old, tc.wrong, 1))
		r := w.up1x(nil, "check")
		if out := r.stdout + r.stderr; r.code == 0 || !strings.Contains(out, name+":") || !strings.Contains(out, tc.want) {
			t.Errorf("check with %s = %d %q, want %q", tc.wrong, r.code, out, tc.want)
		}
	}
}
