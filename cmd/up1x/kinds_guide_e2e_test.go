package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const kindsGuide = "docs/kinds.md"

// archiveBytes is the size of an archive, which is not the same with each tar.
var archiveBytes = regexp.MustCompile(`bytes: [1-9][0-9]*`)

// from returns the file with block in place of its end, from the key that block starts with.
func from(t *testing.T, file, block string) string {
	t.Helper()
	key, _, _ := strings.Cut(block, "\n")
	at := strings.Index(file, key+"\n")
	if at < 0 {
		t.Fatalf("the file has no %q:\n%s", key, file)
	}
	return file[:at] + block
}

// TestTheGuideToAKindEndsWithItsExamples follows the page: it writes each file that it shows,
// runs each command, in their order, and compares what these print with what the page says.
func TestTheGuideToAKindEndsWithItsExamples(t *testing.T) {
	t.Parallel()
	example := func(name string) string {
		data, err := os.ReadFile(filepath.Join("../../examples", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	page, err := os.ReadFile(filepath.Join("../..", kindsGuide))
	if err != nil {
		t.Fatal(err)
	}
	w := newWorldOf(t, "chain")
	chain := w.ws
	w.ws = filepath.Dir(w.ws)
	var kind string
	files := []func(block string){
		func(b string) { kind = b; w.write("pkgs/archive/up1x-package.yaml", kind) },
		func(b string) { w.write("up1x.yaml", b) },
		func(b string) { kind = from(t, kind, b); w.write("pkgs/archive/up1x-package.yaml", kind) },
		func(b string) { kind = from(t, kind, b); w.write("pkgs/archive/up1x-package.yaml", kind) },
		func(b string) { w.write("up1x.yaml", b) },
		func(b string) {
			w.stopKernel()
			w.ws = chain
			if !strings.HasSuffix(example("chain/pkgs/web/up1x-package.yaml"), b) {
				t.Errorf("examples/chain does not end its Package with what the page shows:\n%s", b)
			}
		},
		func(b string) {
			if b != example("chain/up1x.yaml") {
				t.Errorf("examples/chain has another up1x.yaml than the page:\n%s", b)
			}
		},
	}
	commands := 0
	for _, block := range fence.FindAllStringSubmatch(string(page), -1) {
		switch block[1] {
		case "yaml":
			if len(files) == 0 {
				t.Fatalf("the page has one file more than the test knows:\n%s", block[2])
			}
			files[0](block[2])
			files = files[1:]
		case "sh":
			w.write("send.sh", block[2])
		case "console":
			for part := range strings.SplitSeq("\n"+block[2], "\n$ ") {
				if part == "" {
					continue
				}
				command, printed, _ := strings.Cut(part, "\n")
				commands++
				got := w.typed(command)
				t.Logf("$ %s\n%s%s", command, got.stdout, got.stderr)
				if got.code != 0 {
					t.Fatalf("%s = %d %q %q", command, got.code, got.stdout, got.stderr)
				}
				same := func(text string) []string {
					return strings.Split(archiveBytes.ReplaceAllString(steady(text), "bytes: N"), "\n")
				}
				have := same(got.stdout + got.stderr)
				for _, line := range same(printed) {
					// At a terminal it asks for the value.
					if line != "" && line != "..." && line != "Value of secret/storage key value:" && !slices.Contains(have, line) {
						t.Errorf("%s does not print %q, as the page says, but\n%s", command, line, strings.Join(have, "\n"))
					}
				}
			}
		default:
			t.Fatalf("the page has a block of %s", block[1])
		}
		if len(files) == 2 {
			for name, want := range map[string]string{"pkgs/archive/up1x-package.yaml": kind, "up1x.yaml": w.entry()} {
				if got := example("archive/" + name); got != want {
					t.Errorf("examples/archive has another %s than the end of the page:\n%s\nwant\n%s", name, got, want)
				}
			}
			for _, name := range []string{"send.sh", "notes/monday.txt"} {
				if data, err := os.ReadFile(filepath.Join(w.ws, name)); err != nil || string(data) != example("archive/"+name) {
					t.Errorf("examples/archive has another %s than the page: %q, %v", name, data, err)
				}
			}
		}
	}
	if len(files) != 0 || commands < 12 {
		t.Errorf("the page has %d commands and %d files less than the test knows", commands, len(files))
	}

	// What the page says of the next applies.
	w.write("pages/index.html", "<h1>Hi</h1>\n")
	w.must("check")
	if r := w.must("apply", "--dry-run"); !strings.Contains(r.stdout, "Bundle/pages") {
		t.Errorf("apply --dry-run = %q %q, want the Bundle whose folder changed", r.stdout, r.stderr)
	}
	// The path of the folder is that from the workspace, wherever one applies.
	w.ws = filepath.Join(chain, "pages")
	w.must("apply")
	w.ws = chain
	site := filepath.Join(w.ws, "public", "blog")
	if data, err := os.ReadFile(filepath.Join(site, "index.html")); err != nil || string(data) != "<h1>Hi</h1>\n" {
		t.Errorf("the site has the page %q, %v; want the new one", data, err)
	}
	entry, _, _ := strings.Cut(w.entry(), "sites:")
	w.write("up1x.yaml", entry)
	if r := w.must("apply"); !strings.Contains(r.stdout, "Site/blog remove Succeeded") {
		t.Errorf("apply without the site = %q, want it removed", r.stdout)
	}
	if _, err := os.Stat(site); err == nil {
		t.Errorf("%s is still there", site)
	}
}

// typed runs a command of the page in the folder where the reader is.
func (w *world) typed(command string) result {
	w.t.Helper()
	if dir, ok := strings.CutPrefix(command, "cd "); ok {
		w.ws = filepath.Join(w.ws, dir)
		return result{}
	}
	args, ok := strings.CutPrefix(command, "up1x ")
	if !ok {
		cmd := exec.CommandContext(w.t.Context(), "sh", "-c", command)
		cmd.Dir = w.ws
		if out, err := cmd.CombinedOutput(); err != nil {
			w.t.Fatalf("%s: %v: %s", command, err, out)
		}
		return result{}
	}
	stdin := ""
	if strings.HasPrefix(args, "secret set") {
		stdin = "my-secret-token\n"
	}
	return w.up1xWithStdin(nil, stdin, strings.Fields(args)...)
}
