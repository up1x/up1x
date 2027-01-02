package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/daemon"
)

// serve runs up1x serve with args in the workspace of w until the test ends, and
// returns its address.
func (w *world) serve(args ...string) string {
	w.t.Helper()
	address, _ := w.server(args...)
	return address
}

// server is serve that also returns how to ask the server to stop, as systemd
// does, which gives what is closed once it has ended.
func (w *world) server(args ...string) (address string, stop func() <-chan struct{}) {
	w.t.Helper()
	cmd := exec.CommandContext(context.WithoutCancel(w.t.Context()), w.program, append([]string{"serve", "--listen", "127.0.0.1:0"}, args...)...)
	cmd.Dir, cmd.Env = w.ws, w.env
	var log bytes.Buffer
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		w.t.Fatal(err)
	}
	ended := make(chan struct{})
	var err error
	go func() {
		defer close(ended)
		err = cmd.Wait()
	}()
	stop = sync.OnceValue(func() <-chan struct{} {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		return ended
	})
	w.t.Cleanup(func() {
		if <-stop(); err != nil {
			w.t.Errorf("up1x serve: %v\n%s", err, log.String())
		}
	})
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
		if loc, err := w.location(); err == nil {
			if info, _, err := daemon.ReadInfo(loc.Dir); err == nil && info.Address != "" {
				return info.Address, stop
			}
		}
		if time.Now().After(deadline) {
			w.t.Fatal("up1x serve does not listen")
		}
	}
}

// certificate writes the certificate for 127.0.0.1 that httptest signs itself,
// and its key, and returns their paths.
func certificate(t *testing.T) (cert, key string) {
	t.Helper()
	s := httptest.NewTLSServer(nil)
	defer s.Close()
	c := s.TLS.Certificates[0]
	pk, err := x509.MarshalPKCS8PrivateKey(c.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cert, key = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	copyPEM := func(name, typ string, der []byte) {
		if err := os.WriteFile(name, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	copyPEM(cert, "CERTIFICATE", c.Certificate[0])
	copyPEM(key, "PRIVATE KEY", pk)
	return cert, key
}

// person is a user of a server on another machine: one with a configuration of
// their own, and no workspace.
type person struct {
	t   *testing.T
	dir string
	env []string
}

func newPerson(t *testing.T, config, token string) *person {
	t.Helper()
	home := t.TempDir()
	cfg := filepath.Join(home, ".up1x")
	if err := os.MkdirAll(cfg, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "config.yaml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return &person{t: t, dir: home, env: []string{
		"HOME=" + home, "UP1X_HOME=", "PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.TempDir(), "UP1X_CONTEXT=team", "UP1X_TOKEN=" + token,
	}}
}

func (p *person) command(args ...string) *exec.Cmd {
	cmd := exec.CommandContext(p.t.Context(), built.up1x, args...)
	cmd.Dir, cmd.Env = p.dir, p.env
	return cmd
}

func (p *person) up1x(args ...string) result {
	p.t.Helper()
	cmd := p.command(args...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil && cmd.ProcessState == nil {
		p.t.Fatal(err)
	}
	return result{code: cmd.ProcessState.ExitCode(), stdout: out.String(), stderr: errOut.String()}
}

func TestTwoPeopleShareAServerOverTLS(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", w.entry()+"policies:\n  - { name: hello-runs-freely, kind: Command, action: run, when: \"object.metadata.name == 'hello'\", allow: true }\n"+
		"  - { name: ops-agree, kind: Command, action: run, approve: ops }\n"+"  - { name: exec-runs-freely, kind: Host, action: exec, allow: true }\n"+"groups: { ops: [\"user:joko\"] }\n"+
		// The Package brings the Host of this machine to a local kernel only.
		"---\napiVersion: exec.up1x.dev/v1alpha1\nkind: Host\nmetadata: { name: local }\nspec: {}\n"+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: Role\nmetadata: { name: ops }\nspec: { rules: [{ kinds: [exec.up1x.dev/Command], verbs: [get, list, watch, approve] }] }\n"+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: RoleBinding\nmetadata: { name: ops }\nspec: { role: ops, subjects: [\"user:joko\"] }\n"+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: RoleBinding\nmetadata: { name: owners }\nspec: { role: owner, subjects: [\"user:siti\"] }\n")
	// The operator tried it on a local kernel, which gives way to the server.
	w.must("apply", "--save-only")
	cert, key := certificate(t)
	address := w.serve("--tls-cert", cert, "--tls-key", key)
	w.must("apply", "--save-only")
	config := "contexts: { team: { url: \"https://" + address + "\", caFile: " + cert + " } }\n"
	token := func(who string) string { return strings.TrimSpace(w.must("serve", "token", "create", who).stdout) }
	siti, joko := newPerson(t, config, token("user:siti")), newPerson(t, config, token("user:joko"))

	// joko follows the Commands from another machine.
	watch := joko.command("get", "command/hello", "-w")
	out, err := watch.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := watch.Start(); err != nil {
		t.Fatal(err)
	}
	seen := make(chan string)
	go func() {
		defer close(seen)
		for sc := bufio.NewScanner(out); sc.Scan(); {
			seen <- sc.Text()
		}
	}()
	if head := <-seen; !strings.HasPrefix(head, "EVENT") {
		t.Fatalf("the watch starts with %q", head)
	}

	w.write("up1x.yaml", strings.Replace(w.entry(), "hello from up1x", "hello from the team", 1))
	r := siti.up1x("apply")
	if r.code != 0 || !strings.Contains(r.stderr, w.ws) || !strings.Contains(r.stderr, "team") {
		t.Fatalf("apply by siti = %d %q %q, want the folder of the server named", r.code, r.stdout, r.stderr)
	}
	select {
	case line := <-seen:
		if !strings.HasPrefix(line, "MODIFIED") || !strings.Contains(line, "hello") {
			t.Errorf("the watch gives %q, want the change", line)
		}
	case <-time.After(time.Minute):
		t.Error("the watch gives no change")
	}
	_ = watch.Process.Kill()
	for range seen {
	}
	_ = watch.Wait()

	if r = joko.up1x("apply"); r.code != 3 || !strings.Contains(r.stderr, "Forbidden") {
		t.Errorf("apply by joko = %d %q, want 3", r.code, r.stderr)
	}
	if r = siti.up1x("run", "command/hello", "run"); r.code != 4 {
		t.Fatalf("run by siti = %d %q %q, want 4", r.code, r.stdout, r.stderr)
	}
	if r = siti.up1x("run", "host/local", "exec", "--with", `argv=["false"]`); r.code != 1 {
		t.Fatalf("exec by siti = %d %q %q, want 1", r.code, r.stdout, r.stderr)
	}
	var list struct {
		Items []struct {
			Metadata struct{ Name string }
			Status   struct{ Phase string }
		}
	}
	if err := json.Unmarshal([]byte(joko.up1x("get", "runs", "-o", "json").stdout), &list); err != nil {
		t.Fatal(err)
	}
	waiting := ""
	for _, o := range list.Items {
		if o.Status.Phase == "AwaitingInput" {
			waiting = o.Metadata.Name
		}
	}
	// joko sees the Commands and what waits for him, but not the Host.
	if r = joko.up1x("status"); r.code != 0 || !strings.Contains(r.stdout, "  commands   hello\n") || strings.Contains(r.stdout, "local") ||
		!strings.Contains(r.stdout, "? waits for you\n      command/hello  ") || !strings.Contains(r.stdout, "up1x approve "+waiting[len(waiting)-8:]+"\n") ||
		strings.Contains(r.stdout, "failed") {
		t.Errorf("status by joko = %d %q %q, want what he may list", r.code, r.stdout, r.stderr)
	}
	if r = siti.up1x("status"); r.code != 0 || !strings.Contains(r.stdout, "  hosts      local\n") || !strings.Contains(r.stdout, "✗ failed last time\n      host/local exec  ") {
		t.Errorf("status by siti = %d %q %q, want the Host too", r.code, r.stdout, r.stderr)
	}
	if r = siti.up1x("approve", waiting); r.code != 3 {
		t.Errorf("siti approves her own Run = %d %q, want 3", r.code, r.stderr)
	}
	if r = joko.up1x("approve", waiting, "--wait", "1m"); r.code != 0 {
		t.Fatalf("approve by joko = %d %q %q, want 0", r.code, r.stdout, r.stderr)
	}
	if r = siti.up1x("logs", waiting); r.code != 0 || !strings.Contains(r.stdout, "hello from the team") {
		t.Errorf("logs by siti = %d %q", r.code, r.stdout)
	}

	// The lines of the files of the server are not shown, nor those of a file here with the name of one.
	entry := w.entry()
	w.write("up1x.yaml", strings.Replace(entry, "argv: [", "argv: [5, ", 1))
	if err := os.WriteFile(filepath.Join(siti.dir, "up1x.yaml"), []byte(w.entry()), 0o600); err != nil {
		t.Fatal(err)
	}
	if r = siti.up1x("apply"); r.code != 2 || !strings.Contains(r.stderr, "✗ up1x.yaml:") || !strings.Contains(r.stderr, "\n  nothing was applied (InvalidSpec)\n") || strings.Contains(r.stderr, " | ") {
		t.Errorf("apply of a mistake by siti = %d %q, want 2 and its place without the line", r.code, r.stderr)
	}
	w.write("up1x.yaml", entry)

	// Commands that need this machine say so, and so does a revoked token.
	if r = siti.up1x("doctor"); r.code != 2 || !strings.Contains(r.stderr, "this machine") {
		t.Errorf("doctor = %d %q, want 2", r.code, r.stderr)
	}
	for line := range strings.SplitSeq(w.must("serve", "token", "list").stdout, "\n") {
		if f := strings.Fields(line); len(f) > 1 && f[1] == "user:joko" {
			w.must("serve", "token", "revoke", f[0])
		}
	}
	if r = joko.up1x("get", "commands"); r.code == 0 || !strings.Contains(r.stderr, "up1x login team") {
		t.Errorf("get by joko with a revoked token = %d %q, want a hint to log in", r.code, r.stderr)
	}
}

func TestACommandThatWaitsForItsRunOutlastsARestartOfTheServer(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	gate := filepath.Join(t.TempDir(), "gate")
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\n"+
		"policies: [{ name: runs-freely, kind: Command, action: run, allow: true }]\n"+
		"commands:\n  slow: { argv: [sh, -c, 'touch "+gate+".started; while [ ! -e "+gate+" ]; do sleep 0.1; done; echo done'] }\n"+
		"---\napiVersion: exec.up1x.dev/v1alpha1\nkind: Host\nmetadata: { name: local }\nspec: {}\n"+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: RoleBinding\nmetadata: { name: owners }\nspec: { role: owner, subjects: [\"user:siti\"] }\n")
	// A command makes the store, where serve looks for the address.
	w.must("status")
	address, stop := w.server()
	w.must("apply")
	siti := newPerson(t, "contexts: { team: { url: \"http://"+address+"\" } }\n", strings.TrimSpace(w.must("serve", "token", "create", "user:siti").stdout))
	cmd := siti.command("run", "command/slow")
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if !eventually(func() bool { _, err := os.Stat(gate + ".started"); return err == nil }) {
		t.Fatal("the Run does not start")
	}

	ended := stop()
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	<-ended
	// Whoever waits finds nobody there for a while.
	time.Sleep(time.Second)
	w.server("--listen", address)
	if err := cmd.Wait(); err != nil || out.String() != "done\n" || !strings.Contains(errOut.String(), "✓ command/slow succeeded") {
		t.Errorf("the command ended with %v, %q and %q; want what became of the Run", err, out.String(), errOut.String())
	}
}
