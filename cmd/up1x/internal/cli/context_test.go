package cli_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/secret"
)

// memory is a keyring in memory.
type memory map[string]string

func (m memory) Get(service, account string) (string, error) {
	if v, ok := m[service+" "+account]; ok {
		return v, nil
	}
	return "", secret.ErrNotInKeyring
}

func (m memory) Set(service, account, v string) error {
	m[service+" "+account] = v
	return nil
}

func (m memory) Delete(service, account string) error {
	delete(m, service+" "+account)
	return nil
}

// config writes the configuration of the user of w.
func (w *ws) config(content string) {
	w.t.Helper()
	dir := filepath.Join(w.home(), "cfg", "up1x")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(content), 0o600); err != nil {
		w.t.Fatal(err)
	}
}

func TestATokenIsKeptForTheAddressOfItsContextAlone(t *testing.T) {
	w := newWSInProcess(t)
	w.listen = "127.0.0.1:0"
	w.serve()
	loc, err := w.location()
	if err != nil {
		t.Fatal(err)
	}
	info, _, err := daemon.ReadInfo(loc.Dir)
	if err != nil {
		t.Fatal(err)
	}
	keys := memory{}
	run := func(stdin string, env []string, args ...string) result {
		t.Helper()
		var out, errOut strings.Builder
		code := cli.Run(t.Context(), &cli.Env{
			Args: args, Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &errOut, Environ: append(os.Environ(), env...),
			Version: "1.0.0", Program: "/nonexistent", Terminal: func() bool { return false }, Keyring: keys,
		})
		return result{code: code, stdout: out.String(), stderr: errOut.String()}
	}
	made := run("", nil, "serve", "token", "create", "user:nobody", "-C", w.dir)
	token := strings.TrimSpace(made.stdout)
	if made.code != 0 || token == "" {
		t.Fatalf("serve token create = %d %q", made.code, made.stderr)
	}
	w.config("contexts: { team: { url: \"http://" + info.Address + "\" }, other: { url: \"http://localhost:1\" } }\n")

	if r := run("up1x_wrong\n", nil, "login", "team"); r.code == 0 || len(keys) != 0 {
		t.Errorf("login with a wrong token = %d %q, kept %v; want nothing kept", r.code, r.stderr, keys)
	}
	if r := run(token+"\n", nil, "login", "team"); r.code != 0 || len(keys) != 1 || !strings.Contains(r.stdout, "user:nobody") || strings.Contains(r.stdout+r.stderr, token) {
		t.Fatalf("login = %d %q %q, kept %d", r.code, r.stdout, r.stderr, len(keys))
	}
	// doctor of the user of the server asks its kernel all it tells an owner.
	if r := run("", nil, "doctor", "-C", w.dir); !strings.Contains(r.stdout, "kernel 1.0.0 runs") || strings.Contains(r.stdout, "could not be checked") || strings.Contains(r.stdout, "HelloFirst") {
		t.Errorf("doctor = %d %q %q", r.code, r.stdout, r.stderr)
	}
	// It is refused for want of a Role, so it got there.
	if r := run("", nil, "get", "machines", "--context", "team"); r.code != cli.ExitDenied || !strings.Contains(r.stderr, "user:nobody") {
		t.Errorf("get = %d %q, want the server to refuse user:nobody", r.code, r.stderr)
	}
	// The name now stands for another address, which never gets the token.
	w.config("contexts: { team: { url: \"http://localhost:" + info.Address[strings.LastIndex(info.Address, ":")+1:] + "\" } }\n")
	if r := run("", nil, "get", "machines", "--context", "team"); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "up1x login team") {
		t.Errorf("get at another address = %d %q, want a hint to log in", r.code, r.stderr)
	}
}

// headless is the keyring of a machine without a desktop session.
type headless struct{ memory }

func (headless) Get(string, string) (string, error) {
	return "", errors.New("read the keyring: dial unix /run/user/1000/bus: connect: no such file or directory")
}

func TestAMachineWithoutAKeyringIsToldWhereElseATokenGoes(t *testing.T) {
	w := newWSInProcess(t)
	w.config("contexts: { team: { url: \"http://127.0.0.1:1\" } }\n")
	var errOut strings.Builder
	code := cli.Run(t.Context(), &cli.Env{
		Args: []string{"get", "machines", "--context", "team"}, Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: &errOut, Environ: os.Environ(),
		Version: "1.0.0", Program: "/nonexistent", Terminal: func() bool { return false }, Keyring: headless{},
	})
	if code != cli.ExitFailed || !strings.Contains(errOut.String(), "no such file or directory; set UP1X_TOKEN instead") {
		t.Errorf("get = %d %q, want 1 and UP1X_TOKEN named", code, errOut.String())
	}
}

func TestCommandsAboutTokensTakeNoContextAndNoEndlessAge(t *testing.T) {
	w := newWSInProcess(t)
	w.config("contexts: { team: { url: \"http://127.0.0.1:1\" } }\n")
	for want, args := range map[string][]string{
		"--context cannot be given": {"serve", "token", "create", "user:budi", "--context", "team"},
		"it takes no --context":     {"login", "team", "--context", "team"},
		"longer than a token":       {"serve", "token", "create", "user:budi", "--expires", "999999999d"},
	} {
		if r := w.inProcess(t.Context(), opts{}, args); r.code != cli.ExitUsage || !strings.Contains(r.stderr, want) {
			t.Errorf("%v = %d %q, want 2 and %q", args, r.code, r.stderr, want)
		}
	}
}

func TestATokenLastsForSomeTime(t *testing.T) {
	w := newWSInProcess(t)
	// Some of these are more than a duration holds, and would come out above zero.
	for _, v := range []string{"0d", "-1d", "-200000d", "-213503d", "-99999999999999999999d", "-1h", "d"} {
		if r := w.inProcess(t.Context(), opts{}, []string{"serve", "token", "create", "user:budi", "--expires=" + v}); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "--expires takes a duration") {
			t.Errorf("--expires=%s = %d %q, want it refused", v, r.code, r.stderr)
		}
	}
}

func TestOnlyTheUserChoosesTheServerOfACommand(t *testing.T) {
	w := newWSInProcess(t)
	contexts := "contexts: { team: { url: \"http://127.0.0.1:1\" } }\n"
	w.config(contexts)
	const reach = "reach the server at http://127.0.0.1:1"
	token := []string{"UP1X_TOKEN=up1x_x"}
	bare := func(env []string, args ...string) result {
		t.Helper()
		t.Chdir(w.dir)
		return w.inProcess(t.Context(), opts{env: append(env, token...)}, args)
	}
	if r := bare(nil, "get", "machines", "--context", "team"); !strings.Contains(r.stderr, reach) {
		t.Errorf("--context = %d %q", r.code, r.stderr)
	}
	if r := bare([]string{"UP1X_CONTEXT=team"}, "get", "machines"); !strings.Contains(r.stderr, reach) {
		t.Errorf("UP1X_CONTEXT = %d %q", r.code, r.stderr)
	}
	for _, args := range [][]string{{"get", "machines", "--context", "team", "-C", w.dir}, {"get", "machines", "--context", "nowhere"}, {"get", "machines", "--context", "team", "-g"}} {
		if r := bare(nil, args...); r.code != cli.ExitUsage {
			t.Errorf("%v = %d %q, want 2", args, r.code, r.stderr)
		}
	}
	w.config(contexts + "workspaces: { " + w.dir + ": team }\n")
	if r := w.up1x(opts{env: token}, "get", "machines"); !strings.Contains(r.stderr, reach) {
		t.Errorf("a workspace of the context = %d %q", r.code, r.stderr)
	}
	// So does one that is named through a link, whatever names it.
	link := filepath.Join(w.home(), "link")
	if err := os.Symlink(w.dir, link); err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(link, "up1x.yaml")
	for what, r := range map[string]result{
		"-C":        bare(nil, "get", "machines", "-C", link),
		"UP1X_FILE": bare([]string{"UP1X_FILE=" + entry}, "get", "machines"),
	} {
		if !strings.Contains(r.stderr, reach) {
			t.Errorf("a workspace of the context through a link, by %s = %d %q", what, r.code, r.stderr)
		}
	}
	for _, f := range []string{entry, filepath.Join(w.dir, "up1x.yaml")} {
		if r := bare(nil, "get", "machines", "-f", f); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "-f cannot be given") {
			t.Errorf("-f %s of a workspace on a server = %d %q, want it refused", f, r.code, r.stderr)
		}
	}
	if r := w.up1x(opts{env: token}, "store", "backup", "x.db"); r.code != cli.ExitUsage {
		t.Errorf("store backup of a workspace on a server = %d %q, want 2", r.code, r.stderr)
	}
	// Nothing that a workspace holds names a server.
	w.config("")
	w.write("up1x.yaml", files()["up1x.yaml"]+"contexts: { team: { url: \"http://127.0.0.1:1\" } }\n", 0o600)
	if r := w.up1x(opts{}, "trust"); r.code != cli.ExitUsage {
		t.Errorf("a context in the files of the workspace = %d %q, want it refused", r.code, r.stderr)
	}
}
