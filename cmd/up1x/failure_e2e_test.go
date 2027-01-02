package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// changelog is an entry file whose last argument is a number.
const changelog = "up1x: 1\nproject: { name: shop }\n\ncommands:\n  hello: { argv: [echo, hi] }\n  changelog: { argv: [git, log, --oneline, -5] }\n"

func TestAnErrorShowsTheLineThatItIsAbout(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", changelog)
	const problem = " up1x.yaml:6:44  command/changelog: /spec/argv/3: got number, want string"
	const line = "\n     6 |   changelog: { argv: [git, log, --oneline, -5] }\n       |                                            ^^\n\n"
	for locale, signs := range map[string][2]string{"LC_ALL=en_US.UTF-8": {"✗", "✓"}, "LC_ALL=C": {"failed", "ok"}} {
		r := w.up1x([]string{locale}, "apply")
		t.Logf("%s up1x apply\n%s", locale, r.stderr)
		if want := signs[0] + problem + "\n" + line + "  nothing was applied (InvalidSpec)\n"; r.code != 2 || r.stdout != "" || r.stderr != want {
			t.Errorf("%s: apply = %d %q\n%s\nwant 2 and\n%s", locale, r.code, r.stdout, r.stderr, want)
		}
		// A check breaks a long line, and has the reason in it.
		r = w.up1x([]string{locale}, "check")
		if out := unwrapped(r.stdout); r.code != 2 || r.stderr != "" || !strings.Contains(out, "got number, want string (InvalidSpec)\n"+line+signs[0]+" 1 error\n") {
			t.Errorf("%s: check = %d %q\n%s\nwant 2 and the line", locale, r.code, r.stderr, r.stdout)
		}
	}
	r := w.up1x(nil, "apply", "-o", "json")
	if want := `{"error":{"code":-32016,"details":{"problems":[{"column":44,"file":"up1x.yaml","line":6,"message":"Command/changelog: /spec/argv/3: got number, want string"}]},` +
		`"message":"up1x.yaml:6:44: Command/changelog: /spec/argv/3: got number, want string","reason":"InvalidSpec"}}` + "\n"; r.code != 2 || r.stdout != want || r.stderr != "" {
		t.Errorf("apply -o json = %d %q %q, want 2 and %q", r.code, r.stdout, r.stderr, want)
	}
}

func TestACheckTellsWhatStopsWithTheKernelAndHowManyThereAre(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\n\nsources:\n  nightly: { type: cron, schedule: \"0 3 * * *\", timezone: UTC }\n")
	for locale, signs := range map[string][2]string{"LC_ALL=en_US.UTF-8": {"!", "✓"}, "LC_ALL=C": {"warn", "ok"}} {
		r := w.up1x([]string{locale}, "check")
		t.Logf("%s up1x check\n%s", locale, r.stdout)
		want := signs[0] + " up1x.yaml:5:3  source/nightly works only while the kernel runs, which stops 10 minutes after the last command (StopsWithKernel)"
		lines := strings.Split(strings.TrimSuffix(r.stdout, "\n"), "\n")
		if r.code != 0 || len(lines) != 5 || lines[0]+" "+strings.TrimSpace(lines[1]) != want ||
			lines[2] != "  keep it running:  up1x kernel install-service" || lines[3] != "" || lines[4] != signs[1]+" no errors, 1 warning" {
			t.Errorf("%s: check = %d\n%s\nwant %q, the command, and the counts", locale, r.code, r.stdout, want)
		}
	}
}

func TestEachErrorOfTheFilesShowsItsLineUnlessASecretMayBeThere(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	const head, secret = "up1x: 1\nproject: { name: shop }\n", "hunter2"
	const long = "apiVersion: exec.up1x.dev/v1alpha1\nkind: Command\nmetadata: { name: job }\nspec: { argv: [echo, 5] }\n"
	for name, tc := range map[string]struct {
		files map[string]string
		args  string
		// want are parts of what is printed, and shown is how many lines of files are.
		want  []string
		shown int
	}{
		"in an included file": {
			map[string]string{"up1x.yaml": head + "include: [more/*.yaml]\n", "more/a.yaml": long},
			"apply",
			[]string{"✗ more/a.yaml:4:22  command/job: /spec/argv/1: got number", "\n     4 | spec: { argv: [echo, 5] }\n       |                      ^\n"},
			1,
		},
		"in a Package": {
			map[string]string{"up1x.yaml": head + "packages: [./gate]\n", "gate/up1x-package.yaml": "package: { name: gate, version: 1.0.0 }\nlicence: MIT\ndefinitions: 5\n"},
			"apply",
			[]string{"✗ gate/up1x-package.yaml:3:1  ", "\n     3 | definitions: 5\n       | ^^^^^^^^^^^\n"},
			1,
		},
		"more than one": {
			map[string]string{"up1x.yaml": head + "commands:\n  a: { argv: [echo, 5, 6] }\n"},
			"apply",
			[]string{"^\n\n✗ up1x.yaml:4:24  ", "^\n\n  nothing was applied (InvalidSpec)\n"},
			2,
		},
		"without a place in the files": {map[string]string{"up1x.yaml": head}, "apply --layer nope", []string{"(LayerNotFound)\n"}, 0},
		"in a file of manifests": {
			map[string]string{"up1x.yaml": head, "job.yaml": strings.Replace(long, "metadata: { name: job }", "metadata: { name: job, labels: 5 }", 1)},
			"apply -f job.yaml",
			[]string{"✗ job.yaml:3:24  ", "\n     3 | metadata: { name: job, labels: 5 }\n", "\n\n  nothing was applied\n"},
			1,
		},
		"of a secret that is written as it is": {
			map[string]string{"up1x.yaml": head + "commands:\n  a: { argv: [echo], secrets: { TOKEN: " + secret + " } }\n"},
			"apply",
			[]string{"✗ up1x.yaml:4:", "never written as it is", "nothing was applied"},
			0,
		},
		"of what shares the line of a secret": {
			map[string]string{"up1x.yaml": head + "commands:\n  a: { secrets: { TOKEN: " + secret + " }, argv: [echo, -5] }\n"},
			"apply",
			[]string{"got number, want string", "nothing was applied"},
			0,
		},
		"in a file that YAML does not read": {
			map[string]string{"up1x.yaml": head + "commands:\n  a: { secrets: { TOKEN: " + secret + " }, argv: [echo, -5]\n"},
			"apply",
			[]string{"✗ up1x.yaml:", "nothing was applied"},
			0,
		},
		"of a kind that is not installed": {
			map[string]string{"up1x.yaml": head + "---\napiVersion: gate.example.com/v1\nkind: Gate\nmetadata: { name: a }\nspec: { token: " + secret + " }\n"},
			"apply",
			[]string{"✗ up1x.yaml:", "nothing was applied"},
			0,
		},
	} {
		for _, p := range []string{"more", "gate", "job.yaml"} {
			if err := os.RemoveAll(filepath.Join(w.ws, p)); err != nil {
				t.Fatal(err)
			}
		}
		for file, text := range tc.files {
			w.write(file, text)
		}
		r := w.up1x(nil, strings.Fields(tc.args)...)
		if r.code != 2 || r.stdout != "" || strings.Count(r.stderr, "       | ") != tc.shown || strings.Contains(r.stderr, secret) || strings.Contains(r.stderr, "-320") {
			t.Errorf("an error %s = %d %q\n%s\nwant 2 and %d lines of files", name, r.code, r.stdout, r.stderr, tc.shown)
		}
		for _, want := range tc.want {
			if !strings.Contains(r.stderr, want) {
				t.Errorf("an error %s printed\n%s\nwant %q", name, r.stderr, want)
			}
		}
	}
}
