package daemon_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/userconfig"
)

// teamKinds returns the Definitions of a Note, which is data, and of a Team, a
// Composition of Notes that no Run converges: first, which holds its text, and those of
// more.
func teamKinds(more string) string {
	definition := func(kind, name, rest string) string {
		return "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: " + name + "s.dev.example.com }\nspec:\n" +
			"  group: dev.example.com\n  names: { kind: " + kind + ", plural: " + name + "s, singular: " + name + " }\n" +
			"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: { text: { type: string } } } } }]\n" + rest
	}
	return definition("Note", "note", "  owner: { plugin: dev }\n") + "---\n" + definition("Team", "team", "  owner: { compose: true }\n  compose:\n"+
		"    - { id: first, template: { apiVersion: dev.example.com/v1, kind: Note, spec: { text: \"${self.spec.text}\" } } }\n"+more)
}

func TestWhatEndsRightAfterAnApplyIsStoredByWhatThatInstalled(t *testing.T) {
	w := newDeployWS(t)
	entry, err := os.ReadFile(filepath.Join(w.dir, "up1x.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	w.write("up1x.yaml", string(entry)+"---\napiVersion: dev.example.com/v1\nkind: Team\nmetadata: { name: shop }\nspec: { text: \"${refs['host/web'].metadata.name}\" }\n")
	w.write("pkgs/dev/up1x-package.yaml", strings.Replace(files["pkgs/dev/up1x-package.yaml"], "kinds: [Host]", "kinds: [Host, Note]", 1))
	host, err := os.ReadFile(filepath.Join(w.dir, "pkgs/dev/defs/host.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	const spec = "        spec: { type: object, properties: { image: { type: string } } }\n"
	w.write("pkgs/dev/defs/host.yaml", strings.Replace(string(host), spec, spec+"        status: { type: object }\n", 1))
	w.configure(map[string]any{"kinds": []string{"Host", "Note"}})
	w.write("pkgs/dev/defs/team.yaml", teamKinds("    - { id: extra, template: { apiVersion: dev.example.com/v1, kind: Note, spec: { text: extra } } }\n"))
	converges := w.apply()
	w.start(daemon.Options{})
	w.awaitSucceeded(converges...)
	stored := func(name string) (ok bool) {
		w.withStore(func(s *store.Store) {
			page, err := s.List(t.Context(), store.ListOptions{APIVersion: "dev.example.com/v1", Kind: "Note"})
			if err != nil {
				t.Fatal(err)
			}
			for _, rec := range page.Items {
				ok = ok || rec.Object.Metadata.Name == name
			}
		})
		return ok
	}
	// The Team renders once web has outputs.
	written, err := w.deploy(map[string]any{"do": "status", "status": map[string]any{"outputs": map[string]any{"ok": true}}})
	if err != nil {
		t.Fatal(err)
	}
	w.awaitSucceeded(written)
	w.await("the children of the Team", func() bool { return stored("shop-first") && stored("shop-extra") })
	file := filepath.Join(t.TempDir(), "go")
	running := w.deploying(file)

	// The apply records the trust after it stored the rest, and waits there for as long
	// as another holds the folder.
	config, err := userconfig.Dir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(config, "trust.yaml")); err != nil {
		t.Fatal(err)
	}
	folder, err := os.Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = folder.Close() }()
	if err := unix.Flock(int(folder.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	w.write("pkgs/dev/defs/team.yaml", teamKinds(""))
	c, err := w.connect("1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if err := c.Call(t.Context(), api.MethodHello, api.HelloParams{Surface: "cli"}, new(api.Hello)); err != nil {
		t.Fatal(err)
	}
	applied := make(chan error, 1)
	go func() { applied <- c.Call(t.Context(), api.MethodApplyWorkspace, api.ApplyWorkspaceParams{}, nil) }()
	w.await("the apply to forget the child that the Definition no longer has", func() bool { return !stored("shop-extra") })

	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w.awaitSucceeded(running)
	w.await("the outcome of the Run", func() bool { c := w.runOf(running); return !c.Unsettled() })
	select {
	case err := <-applied:
		t.Fatalf("the apply ended before the Run did: %v", err)
	default:
	}
	if stored("shop-extra") {
		t.Error("the child that the Definition no longer has is back once a Run ended")
	}
	if err := folder.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-applied; err != nil {
		t.Fatal(err)
	}
	if stored("shop-extra") || !stored("shop-first") {
		t.Error("the children of the Team after the apply are not those of its Definition")
	}
}
