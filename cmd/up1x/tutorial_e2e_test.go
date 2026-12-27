package main

import (
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const tutorial = "../../docs/getting-started.md"

// fence is a block of code of a page: its language and its lines.
var fence = regexp.MustCompile("(?ms)^```([a-z]+)\n(.*?)^```$")

// section is a key at the top level of a YAML file with what it holds.
var section = regexp.MustCompile(`(?m)^([a-z]+):.*\n(?: .*\n)*`)

// commented is a line of the Service that up1x init leaves out as a comment, or of its
// Package.
var commented = regexp.MustCompile(`(?m)^(  )?# (services:|  .*|- runtime@.*)$`)

// edit returns the YAML file with the sections of block in place of its own, and those
// that it does not have at its end.
func edit(file, block string) string {
	for _, s := range section.FindAllStringSubmatch(block, -1) {
		old := slices.DeleteFunc(section.FindAllString(file, -1), func(have string) bool { return !strings.HasPrefix(have, s[1]+":") })
		if len(old) == 0 {
			file += "\n" + s[0]
			continue
		}
		file = strings.Replace(file, old[0], s[0], 1)
	}
	return file
}

// freePorts returns two ports of this machine that nothing listens on.
func freePorts(t *testing.T) [2]string {
	t.Helper()
	var ports [2]string
	for i := range ports {
		l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = l.Close() }()
		_, ports[i], _ = net.SplitHostPort(l.Addr().String())
	}
	return ports
}

// TestTheTutorialEndsWithItsExample follows the tutorial: it makes each change that the
// page shows and runs each command, in their order.
func TestTheTutorialEndsWithItsExample(t *testing.T) {
	page, err := os.ReadFile(tutorial)
	if err != nil {
		t.Fatal(err)
	}
	example, err := os.ReadFile("../../examples/runtime/up1x.yaml")
	if err != nil {
		t.Fatal(err)
	}
	noDocker := dockerAnswers(t)
	ports := freePorts(t)
	// The copy of the test differs from the file of the reader where that would need a
	// release, or a port that may be taken.
	freed := strings.NewReplacer(":8080:", ":"+ports[0]+":", ":8090:", ":"+ports[1]+":")
	inDocker := regexp.MustCompile(`backend: docker\n    image: .*\n    ports: \["127.0.0.1:(\d+):80"\]`)
	inTest := func(file string) string {
		if noDocker != nil {
			file = inDocker.ReplaceAllString(file, "backend: process\n    command: [sleep, \"$1\"]")
		}
		return freed.Replace(fromTheWorkingCopy(file))
	}
	var container string
	t.Cleanup(func() {
		if container != "" {
			docker(t, "container", "rm", "--force", container)
		}
	})
	serves := func(port int) func(*world) {
		return func(w *world) {
			if noDocker != nil {
				return
			}
			container = w.host("web")
			if !eventually(func() bool { return strings.Contains(w.fetch("http://127.0.0.1:"+ports[port]), "Welcome to nginx!") }) {
				t.Errorf("the web server does not answer at port %s", ports[port])
			}
		}
	}

	w := newWorldOf(t, "runtime")
	w.env = append(w.env, "NO_COLOR=1")
	w.ws = filepath.Join(w.repo, "examples", "my-site") // the paths of the Packages lead from there
	var file, before, asked string
	steps := []struct {
		command string
		typed   string // at a terminal, or "" without one
		code    int
		want    string // in what the command prints, and in what the page says it prints
		undo    bool   // the reader takes the last change of the file back first
		after   func(*world)
	}{
		{command: "mkdir my-site"},
		{command: "cd my-site"},
		{command: "up1x init", want: "up1x apply", after: func(w *world) {
			file = w.entry()
			w.write("up1x.yaml", inTest(file))
		}},
		{command: "up1x apply", typed: "y\n", want: "Trust it as it is now? [y/N]"},
		{command: "up1x run hello", want: "hello from up1x"},
		{command: "up1x apply", typed: "y\n", want: "Install these Packages? [y/N]", after: serves(0)},
		{command: "up1x apply --dry-run", want: "update Service/web (apply)", after: serves(0)},
		{command: "up1x apply", want: "Service/web apply Succeeded", after: serves(1)},
		{command: "up1x apply", undo: true, want: "Service/web apply Succeeded", after: serves(0)},
		{command: "up1x apply", want: "create Command/reset"},
		{command: "up1x run reset", typed: "y\n", want: "why: the Policy ask-before-reset asks first"},
		{command: "UP1X_AGENT=1 up1x run reset", code: 4, want: "Command/reset run awaits approval"},
		{command: "UP1X_AGENT=1 up1x approve", code: 3, want: "AgentAnswer"},
		{command: "up1x approve", typed: "y\n", want: "Command/reset run Succeeded"},
		{command: "up1x delete --all", typed: "y\n", want: "4 objects will be deleted. Delete them all? [y/N]"},
	}
	for _, block := range fence.FindAllStringSubmatch(string(page), -1) {
		switch block[1] {
		case "yaml":
			// The page tells the reader to take the comment signs away.
			if !strings.Contains(file, block[2]) {
				file = commented.ReplaceAllString(file, "$1$2")
			}
			before, file = file, edit(file, block[2])
			w.write("up1x.yaml", inTest(file))
			continue
		case "console":
		default:
			t.Fatalf("a block in %s is neither yaml nor console", block[1])
		}
		for part := range strings.SplitSeq("\n"+block[2], "\n$ ") {
			if part == "" {
				continue
			}
			command, printed, _ := strings.Cut(part, "\n")
			if len(steps) == 0 {
				t.Fatalf("the page has the command %q, and the test ends before it", command)
			}
			step := steps[0]
			steps = steps[1:]
			// The id of a Run is that of the machine where the page was written.
			if _, _, ok := strings.Cut(command, "up1x approve "); ok {
				command = command[:strings.LastIndex(command, " ")]
			}
			if command != step.command {
				t.Fatalf("the page has the command %q, and the test expects %q", command, step.command)
			}
			if step.undo {
				file = before
				w.write("up1x.yaml", inTest(file))
			}
			got := w.follow(command, step.typed, asked)
			t.Logf("$ %s\n%s%s", command, got.stdout, got.stderr)
			if text := got.stdout + got.stderr; got.code != step.code || !strings.Contains(text, step.want) {
				t.Fatalf("%s = %d, want %d and %q", command, got.code, step.code, step.want)
			}
			if !strings.Contains(printed, step.want) {
				t.Errorf("the page does not have %q in what %s prints", step.want, command)
			}
			if got.code == 4 {
				asked = awaited(t, got)
			}
			if step.after != nil {
				step.after(w)
			}
		}
	}
	if len(steps) != 0 {
		t.Errorf("the page ends before %q", steps[0].command)
	}
	if out, ok := docker(t, "container", "inspect", container); ok && container != "" {
		t.Errorf("the container is still there: %s", out)
	}
	if file != string(example) {
		t.Errorf("the file at the end of the page is\n%s\nand the example is\n%s", file, example)
	}
}

// follow runs a command of the tutorial, with the id asked of a Run after up1x approve.
func (w *world) follow(command, typed, asked string) result {
	w.t.Helper()
	switch command {
	case "mkdir my-site":
		if err := os.Mkdir(w.ws, 0o700); err != nil {
			w.t.Fatal(err)
		}
		return result{}
	case "cd my-site": // where every command of w runs
		return result{}
	}
	line, agent := strings.CutPrefix(command, "UP1X_AGENT=1 ")
	args := strings.Fields(line)[1:]
	if args[0] == "approve" {
		args = append(args, asked)
	}
	if typed != "" {
		return w.atTerminal(typed, args...)
	}
	if agent {
		return w.up1x([]string{"UP1X_AGENT=1"}, args...)
	}
	return w.up1x(nil, args...)
}

// fetch returns what url answers, or "" without an answer.
func (w *world) fetch(url string) string {
	req, err := http.NewRequestWithContext(w.t.Context(), http.MethodGet, url, http.NoBody)
	if err != nil {
		w.t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return string(body)
}
