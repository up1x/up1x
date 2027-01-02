package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// commandManifest is a manifest of the Command name, which prints its name.
func commandManifest(name string) string {
	return "apiVersion: exec.up1x.dev/v1alpha1\nkind: Command\nmetadata: { name: " + name + " }\nspec: { argv: [echo, ran-" + name + "] }\n"
}

func TestAFileOfManifestsIsAppliedNextToTheFilesOfTheWorkspace(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	const root = "up1x: 1\nproject: { name: shop }\ncommands: { old: { argv: [echo, old] } }\n"
	w.write("up1x.yaml", root)
	w.must("apply")
	before := w.object("command/old")["metadata"]

	w.write("jobs/job.yaml", "# A job.\n"+commandManifest("job")+"---\n"+commandManifest("other"))
	if r := w.must("apply", "-f", "jobs/job.yaml", "--dry-run"); !strings.Contains(r.stdout, "  + command/job\n") {
		t.Errorf("the dry run prints %q, want the Command job", r.stdout)
	}
	if r := w.up1x(nil, "get", "command/job"); r.code == 0 {
		t.Error("a dry run stored the Command")
	}
	r := w.must("apply", "-f", "jobs/job.yaml")
	if n := strings.Count(r.stdout, "only in the store"); n != 1 || !strings.Contains(r.stdout, "command/job, command/other;") || !strings.Contains(r.stdout, "include") {
		t.Errorf("the apply prints %q, want one line that both are only in the store", r.stdout)
	}
	w.wantPrints("applied from its file", nil, "ran-job\n", "run", "job")
	if after := w.object("command/old")["metadata"]; !equalJSON(t, before, after) {
		t.Errorf("metadata of the other Command = %v, want %v", after, before)
	}
	// Neither apply takes away what the other one stored.
	w.write("up1x.yaml", root+"  # a comment\n")
	w.must("apply")
	w.write("jobs/job.yaml", commandManifest("job"))
	w.must("apply", "-f", "jobs/job.yaml")
	for _, name := range []string{"job", "other", "old"} {
		w.must("get", "command/"+name)
	}

	// The answer of the API alone goes to standard output with -o.
	if r := w.must("apply", "-f", "jobs/job.yaml", "-o", "json"); !strings.HasPrefix(r.stdout, "{") || strings.Contains(r.stdout, "only in the store") {
		t.Errorf("apply -o json prints %q", r.stdout)
	}
}

func TestAFileWithAProjectIsStillAnEntryFile(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\ncommands: { old: { argv: [echo, old] } }\n")
	w.must("apply")
	for name, content := range map[string]string{
		"short.yaml": "up1x: 1\nproject: { name: shop }\ncommands: { new: { argv: [echo, new] } }\n",
		"long.yaml":  commandManifest("new") + "---\napiVersion: up1x.dev/v1alpha1\nkind: Project\nmetadata: { name: shop }\nspec: {}\n",
	} {
		w.write(name, content)
		w.must("apply", "-f", name)
		w.must("get", "command/new", "-f", name)
		if r := w.up1x(nil, "get", "command/old", "-f", name); r.code == 0 {
			t.Errorf("%s: the Command that it does not declare is still there", name)
		}
		w.must("apply")
	}
	if r := w.up1x(nil, "-g", "apply", "-f", "short.yaml"); r.code != 2 || !strings.Contains(r.stderr, "each choose the workspace") {
		t.Errorf("-g with an entry file = %d %q, want a usage error", r.code, r.stderr)
	}
	// Any other command reads an entry file only.
	w.write("job.yaml", commandManifest("job"))
	if r := w.up1x(nil, "check", "-f", "job.yaml"); r.code == 0 || !strings.Contains(r.stdout+r.stderr, "declares no Project") {
		t.Errorf("check of manifests = %d %q %q, want that it declares no Project", r.code, r.stdout, r.stderr)
	}
}

func TestAFileOfManifestsThatCannotBeAppliedStoresNothing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\ncommands: { old: { argv: [echo, old] } }\n")
	job := commandManifest("job")
	w.write("job.yaml", job)

	// Nobody applied the workspace yet, and an agent may not be the first.
	if r := w.up1x([]string{"UP1X_AGENT=1"}, "apply", "-f", "job.yaml"); r.code == 0 || !strings.Contains(r.stderr, "up1x apply") {
		t.Errorf("the first apply of an agent = %d %q, want it refused", r.code, r.stderr)
	}
	if r := w.up1x(nil, "apply", "-f", "job.yaml"); r.code == 0 || !strings.Contains(r.stderr, "up1x apply") {
		t.Errorf("manifests before the first apply of the owner = %d %q, want them refused", r.code, r.stderr)
	}
	w.must("apply")

	const kernel = "---\napiVersion: up1x.dev/v1alpha1\nkind: "
	for name, tt := range map[string]struct {
		content, want string
		env           []string
		args          []string
	}{
		"a Policy": {
			content: job + kernel + "Policy\nmetadata: { name: all }\nspec: { match: { kinds: [exec.up1x.dev/Command] }, decision: allow }\n", want: "put this one in up1x.yaml",
		},
		"a RoleBinding": {
			content: job + kernel + "RoleBinding\nmetadata: { name: all }\nspec: { role: dev, subjects: [\"user:ana\"] }\n", want: "put this one in up1x.yaml",
		},
		"a Definition":          {content: job + kernel + "Definition\nmetadata: { name: x.example.com }\nspec: {}\n", want: "Definitions come only from Packages"},
		"a Run":                 {content: job + kernel + "Run\nmetadata: { name: x }\nspec: {}\n", want: "written by the kernel"},
		"an invalid object":     {content: job + "---\n" + strings.Replace(commandManifest("bad"), "argv", "nothing", 1), want: "nothing"},
		"a field of up1x.yaml":  {content: job + "---\n" + commandManifest("old"), want: "change them there"},
		"a force of an agent":   {content: job + "---\n" + commandManifest("old"), env: []string{"UP1X_AGENT=1"}, args: []string{"--force"}, want: "an agent cannot force"},
		"--prune":               {content: job, args: []string{"--prune"}, want: "--prune is for the files of a workspace"},
		"--prune=false":         {content: job, args: []string{"--prune=false"}, want: "--prune is for the files of a workspace"},
		"--layer":               {content: job, args: []string{"--layer", "prod"}, want: "--layer is for the files of a workspace"},
		"--offline":             {content: job, args: []string{"--offline"}, want: "--offline is for the files of a workspace"},
		"a file with a comment": {content: "# Nothing yet.\n", want: "declares no object"},
		"an empty file":         {content: "", want: "declares no object"},
		"no YAML":               {content: "kind: [", want: "bad.yaml:2"},
	} {
		w.write("bad.yaml", tt.content)
		r := w.up1x(tt.env, append([]string{"apply", "-f", "bad.yaml"}, tt.args...)...)
		if r.code != 2 && r.code != 3 || !strings.Contains(r.stderr, tt.want) {
			t.Errorf("%s: apply = %d %q, want it refused with %q", name, r.code, r.stderr, tt.want)
		}
		if r := w.up1x(nil, "get", "command/job"); r.code == 0 {
			t.Fatalf("%s: the other object of the file is stored", name)
		}
	}
	if r := w.up1x(nil, "apply", "-f", "missing.yaml"); r.code != 2 || !strings.Contains(r.stderr, "missing.yaml") {
		t.Errorf("a file that is not there = %d %q", r.code, r.stderr)
	}
}

func TestAnAllowDoesNotCountForACommandOfAFileOfManifests(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\ncommands: { mine: { argv: [echo, mine] } }\n"+
		"traits: [{ kind: Command, action: run, set: { reversibility: irreversible } }]\n"+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: free }\nspec: { match: { names: [command/mine, command/job], actions: [run] }, decision: allow }\n")
	w.must("apply")
	w.write("job.yaml", commandManifest("job"))
	w.must("apply", "-f", "job.yaml")
	if r := w.up1x(nil, "run", "mine"); r.code != 0 {
		t.Errorf("run of the Command of the files = %d %q, want it allowed", r.code, r.stderr)
	}
	if r := w.up1x(nil, "run", "job"); r.code != 4 {
		t.Errorf("run of the Command of the manifests = %d %q, want it to wait for an approval", r.code, r.stderr)
	}
}

func TestAFileOfManifestsGoesToTheWorkspaceThatIsChosen(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\n")
	w.must("apply")
	w.must("-g", "init")
	w.must("-g", "apply")
	global := *w
	global.ws = filepath.Join(filepath.Dir(w.cfg), "global")
	t.Cleanup(global.stopKernel)
	below := filepath.Join(w.ws, "below")
	w.write("below/job.yaml", strings.Replace(commandManifest("below"), "[echo, ran-below]", "[cat, note]", 1))
	w.write("note", "the folder of the workspace\n")
	w.write("below/note", "the folder of the file\n")
	w.write("job.yaml", commandManifest("above"))

	// The file is found from the folder, and the paths in it from the workspace.
	if r := w.from(below, "apply", "-f", "job.yaml"); r.code != 0 {
		t.Fatalf("apply below = %d %q", r.code, r.stderr)
	}
	w.wantPrints("applied from below", nil, "the folder of the workspace\n", "run", "below")
	w.must("apply", "-C", "below", "-f", "job.yaml")

	if r := w.must("-g", "apply", "-f", "job.yaml"); !strings.Contains(r.stdout, "command/above") {
		t.Errorf("-g apply prints %q", r.stdout)
	}
	w.must("-g", "get", "command/above")
	if r := w.up1x(nil, "get", "command/above"); r.code == 0 {
		t.Error("-g apply -f stored the object in the workspace of the folder")
	}

	if r := w.up1xWithStdin(nil, commandManifest("piped"), "apply", "-f", "-"); r.code != 0 {
		t.Fatalf("apply -f - = %d %q", r.code, r.stderr)
	}
	w.must("get", "command/piped")
	if r := w.up1xWithStdin(nil, w.entry(), "apply", "-f", "-"); r.code != 2 {
		t.Errorf("an entry file on standard input = %d %q, want a usage error", r.code, r.stderr)
	}
	if _, err := os.Stat(filepath.Join(below, ".up1x")); err == nil {
		t.Error("the folder of the file became a workspace")
	}
}

// sitePackage is a Package with the data kind Page, whose body names a file.
const sitePackage = `package: { name: site, version: 1.0.0 }
---
apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: pages.site.example.com }
spec:
  group: site.example.com
  names: { kind: Page, plural: pages, singular: page }
  owner: { data: true }
  versions: [{ name: v1, schema: { spec: { type: object, properties: { body: { type: string, format: up1x-file } } } } }]
`

func TestAFileThatAManifestNamesIsReadFromTheWorkspace(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("pkgs/site/up1x-package.yaml", sitePackage)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/site]\n")
	w.write("body.txt", "of the workspace")
	w.write("below/body.txt", "beside the manifest")
	w.write("below/page.yaml", "apiVersion: site.example.com/v1\nkind: Page\nmetadata: { name: home }\nspec: { body: body.txt }\n")
	w.must("apply")
	if r := w.from(filepath.Join(w.ws, "below"), "apply", "-f", "page.yaml"); r.code != 0 {
		t.Fatalf("apply = %d %q", r.code, r.stderr)
	}
	digest := func(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }
	if out := w.must("get", "page/home", "--rendered", "-o", "json").stdout; !strings.Contains(out, digest("of the workspace")) || strings.Contains(out, digest("beside the manifest")) {
		t.Errorf("the rendered Page is %s, want the file of the workspace", out)
	}
}

func TestAFileThatAGlobalManifestNamesIsNeverTheUserConfiguration(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	user := filepath.Dir(w.cfg)
	global := *w
	global.ws = filepath.Join(user, "global")
	w.config("env: { allow: [E2E_NAME] }\n")
	global.write("pkgs/site/up1x-package.yaml", sitePackage)
	global.write("up1x.yaml", "up1x: 1\nproject: { name: mine }\npackages: [./pkgs/site]\n")
	global.write("body.txt", "of the workspace")
	page := func(body string) string {
		return "apiVersion: site.example.com/v1\nkind: Page\nmetadata: { name: home }\nspec: { body: " + body + " }\n"
	}
	global.write("page.yaml", page("body.txt"))
	w.must("-g", "apply")
	t.Cleanup(global.stopKernel)
	// A file of the workspace is read, so only where the others lead refuses them.
	w.must("-g", "apply", "-f", filepath.Join(global.ws, "page.yaml"))
	for link, target := range map[string]string{"config-link": "../config.yaml", "trust-link": filepath.Join(user, "trust.yaml"), "up": ".."} {
		if err := os.Symlink(target, filepath.Join(global.ws, link)); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"config.yaml", "trust.yaml"} {
		if _, err := os.Stat(filepath.Join(user, name)); err != nil {
			t.Fatal(err)
		}
		link := strings.TrimSuffix(name, ".yaml") + "-link"
		for body, want := range map[string]string{
			"../" + name: "the path leads out of the workspace",
			link:         link + " leads out of the workspace through a symbolic link",
			"up/" + name: "up/" + name + " leads out of the workspace through a symbolic link",
		} {
			global.write("page.yaml", page(body))
			if r := w.up1x(nil, "-g", "apply", "-f", filepath.Join(global.ws, "page.yaml")); r.code == 0 || !strings.Contains(r.stderr, want) {
				t.Errorf("a Page of %s = %d %q %q, want %q", body, r.code, r.stdout, r.stderr, want)
			}
		}
	}
}

func TestAScheduleInAFileOfManifestsIsWarnedOf(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.withStandIn()
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\n")
	w.must("apply")
	w.write("night.yaml", "apiVersion: events.up1x.dev/v1alpha1\nkind: Source\nmetadata: { name: night }\nspec: { type: cron, schedule: \"0 3 * * *\", timezone: UTC }\n")
	p := w.onTerminal("apply", "-f", "night.yaml")
	p.sees(asksForService + "Source/night goes on? [y/N] ")
	p.types("n\n")
	if code := p.ends(); code != 0 || !strings.Contains(p.screen(), stopsNight) {
		t.Errorf("apply = %d\n%s\nwant %q", code, p.screen(), stopsNight)
	}
}

// equalJSON reports whether a and b are the same as JSON.
func equalJSON(t *testing.T, a, b any) bool {
	t.Helper()
	x, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	y, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return string(x) == string(y)
}
