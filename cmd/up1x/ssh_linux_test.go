package main

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// The tests here reach Hosts with the real ssh and sshd, with the users,
// keys and rules that hack/test/ssh.sh makes: accounts of this same machine.

func sshWorld(t *testing.T) *world {
	t.Helper()
	if os.Getenv("UP1X_TEST_SSH") == "" {
		t.Skip("needs the container of make test-ssh")
	}
	return newWorld(t)
}

// host returns a Host named name with spec, as a file of the workspace
// writes it.
func host(name, spec string) string {
	return "---\napiVersion: exec.up1x.dev/v1alpha1\nkind: Host\nmetadata: { name: " + name + " }\nspec: " + spec + "\n"
}

func (w *world) logOf(run map[string]any, log string) string {
	w.t.Helper()
	if f := failure(run); f != "" {
		e, _ := run["status"].(map[string]any)["error"].(map[string]any)
		return "failed " + f + ": " + fmt.Sprint(e["message"])
	}
	return strings.TrimSpace(log)
}

func TestSSHRunsOnAHostAndAsRootWithThePasswordOfBecome(t *testing.T) {
	password := os.Getenv("UP1X_TEST_SSH")
	w := sshWorld(t)
	w.write("up1x.yaml", w.entry()+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: srv-sudo }\nspec: {}\n"+
		host("server", "{ ssh: { address: localhost, user: srv }, become: { password: { secret: srv-sudo, key: value } } }"))
	w.must("apply")
	if r := w.up1xWithStdin(nil, password+"\n", "secret", "set", "srv-sudo"); r.code != 0 {
		t.Fatalf("secret set = %d %q", r.code, r.stderr)
	}
	outputs, _ := w.object("host/server")["status"].(map[string]any)["outputs"].(map[string]any)
	if outputs["user"] != "srv" || outputs["os"] != "linux" {
		t.Errorf("outputs of host/server = %v", outputs)
	}
	run, asked, log := w.approvedRun("", "host/server", "--", "uname", "-a")
	if got := w.logOf(run, log); !strings.HasPrefix(got, "Linux") || asked {
		t.Errorf("up1x run host/server -- uname -a: %q, asked %t", got, asked)
	}
	run, asked, log = w.approvedRun("", "host/server", "exec-root", "--", "id", "-u")
	if got := w.logOf(run, log); got != "0" || asked {
		t.Errorf("exec-root id -u: %q, asked %t; want 0 with the password of become", got, asked)
	}
	if strings.Contains(fmt.Sprint(run, log, w.must("get", "runs", "-o", "json").stdout), password) {
		t.Error("the Runs hold the password")
	}
}

func TestSSHAsksAgainOnceTheAddressOfTheHostChanges(t *testing.T) {
	password := os.Getenv("UP1X_TEST_SSH")
	w := sshWorld(t)
	entry := w.entry()
	w.write("up1x.yaml", entry+host("server", "{ ssh: { address: localhost, user: srv } }"))
	w.must("apply")
	root := func(wantAsked bool) {
		t.Helper()
		run, asked, log := w.approvedRun(password, "host/server", "exec-root", "--", "id", "-u")
		if got := w.logOf(run, log); got != "0" || asked != wantAsked {
			t.Errorf("exec-root id -u: %q, asked %t, want asked %t", got, asked, wantAsked)
		}
	}
	root(true)
	// The same Host keeps the password for a while.
	root(false)
	w.write("up1x.yaml", entry+host("server", "{ ssh: { address: 127.0.0.1, user: srv } }"))
	w.must("apply")
	root(true)
}

func TestSSHNopasswdHostLetsAnAllowedAgentRunAsRoot(t *testing.T) {
	w := sshWorld(t)
	w.write("up1x.yaml", w.entry()+host("np", "{ ssh: { address: localhost, user: srvnp }, become: { nopasswd: true } }")+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: agent-root }\n"+
		"spec:\n  match: { principals: [\"agent:"+os.Getenv("USER")+"\"], traits: { privilege: [root], reversibility: [irreversible], runsPrograms: true } }\n  decision: allow\n")
	w.must("apply")
	r := w.up1x([]string{"UP1X_AGENT=1"}, "run", "host/np", "exec-root", "--", "id", "-u")
	if r.code != 0 {
		t.Fatalf("exec-root by the agent = %d %q %q", r.code, r.stdout, r.stderr)
	}
	name := runName(t, r.stderr)
	if log := strings.TrimSpace(w.must("logs", name).stdout); log != "0" {
		t.Errorf("log = %q, want 0", log)
	}
	if ins := w.inputs(name); len(ins) != 0 {
		t.Errorf("Inputs of the Run = %v, want none", ins)
	}
}

func TestSSHRootKernelReachesAHostOnlyAsRoot(t *testing.T) {
	w := rootWorld(t)
	if os.Getenv("UP1X_TEST_SSH") == "" {
		t.Skip("needs the container of make test-ssh")
	}
	w.allowRoot()
	w.write("up1x.yaml", w.entry()+host("np", "{ ssh: { address: localhost, user: srvnp }, become: { nopasswd: true } }"))
	// The probe, with privilege user, fails as the exec below does.
	w.up1x(nil, "apply")
	run, _, log := w.approvedRun("", "host/np", "--", "id", "-u")
	if f := failure(run); f != "HostKeyUnknown" || !strings.Contains(w.logOf(run, log), "nobody") {
		t.Errorf("exec as runAs: %q", w.logOf(run, log))
	}
	run, _, log = w.approvedRun("", "host/np", "exec-root", "--", "id", "-u")
	if got := w.logOf(run, log); got != "0" {
		t.Errorf("exec-root: %q, want 0", got)
	}
}

func TestSSHDoctorNamesAHostWhoseLoginShellIsNotPOSIX(t *testing.T) {
	w := sshWorld(t)
	w.write("up1x.yaml", w.entry()+host("fish", "{ ssh: { address: localhost, user: srvfish } }"))
	if r := w.up1x(nil, "apply"); r.code == 0 {
		t.Errorf("apply of a Host whose login shell is fish = 0 %q", r.stdout)
	}
	// The failed converge says why.
	if r := w.up1x(nil, "doctor"); r.code != 1 || !strings.Contains(r.stdout, "host/fish is not Ready") || !strings.Contains(r.stdout, "not a POSIX shell") {
		t.Errorf("doctor = %d %q", r.code, r.stdout)
	}
}

func TestSSHCommandGetsItsArgumentsAndSecretInput(t *testing.T) {
	for _, root := range []bool{false, true} {
		w := sshWorld(t)
		w.write("up1x.yaml", strings.TrimRight(w.entry(), "\n")+deep+"    host: host/server\n    privileged: "+fmt.Sprint(root)+"\n"+
			host("server", "{ ssh: { address: localhost, user: srv } }"))
		w.must("apply")
		w.wantDeep(os.Getenv("UP1X_TEST_SSH"), root)
	}
}
