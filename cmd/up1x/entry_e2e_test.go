package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestAnApplyReadsTheEntryFileOfItsCommand(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("other.yaml", strings.NewReplacer("  hello:", "  other:",
		"commands:\n", "policies:\n  - { name: extra, kind: Command, action: run, if: \"object.metadata.name == 'nobody'\", deny: no }\ncommands:\n").Replace(w.entry()))
	w.must("trust")
	want := func(name string) {
		t.Helper()
		if out := w.must("get", "commands").stdout; strings.Count(out, "\n") != 2 || !strings.Contains(out, "\n"+name+" ") {
			t.Errorf("the Commands are\n%s\nwant only %s", out, name)
		}
	}
	w.must("apply")
	want("hello")
	// The kernel started with up1x.yaml.
	w.must("apply", "-f", "other.yaml")
	want("other")
	// The next kernel takes up the file that was applied, whichever one the
	// command that starts it names.
	w.stopKernel()
	w.must("run", "command/other")
	w.must("apply")
	want("hello")
	w.stopKernel()
	w.must("get", "commands", "-f", "other.yaml")
	w.must("run", "command/hello")
	if out := w.must("apply").stdout; strings.Contains(out, "delete") {
		t.Errorf("up1x apply printed\n%s\nwant it to delete nothing", out)
	}
	want("hello")

	w.write("bad.yaml", "up1x: 2\n")
	for _, args := range [][]string{{"trust"}, {"lock", "update"}} {
		if r := w.up1x(nil, append(args, "-f", "bad.yaml")...); r.code == 0 || !strings.Contains(r.stderr, "bad.yaml") {
			t.Errorf("%v -f bad.yaml = %d %q, want the error in that file", args, r.code, r.stderr)
		}
	}
}

func TestTheFirstCommandsThatRunAtOnceUseOneStore(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var wg sync.WaitGroup
	for _, args := range [][]string{{"trust"}, {"status"}, {"audit", "export"}} {
		wg.Go(func() {
			if r := w.up1x(nil, args...); r.code != 0 {
				t.Errorf("up1x %s = %d\nstderr: %s", strings.Join(args, " "), r.code, r.stderr)
			}
		})
	}
	wg.Wait()
	stores, err := os.ReadDir(filepath.Join(w.envValue("XDG_STATE_HOME"), "up1x", "stores"))
	if err != nil || len(stores) != 1 {
		t.Errorf("the state folder holds the stores %v, %v; want one", stores, err)
	}
}
