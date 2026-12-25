package sudoers

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestArgumentsThatTheUserDecidesAboutAreRefused(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"work/sub", "sbin", "mine"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	at := func(p string) string { return filepath.Join(root, p) }
	for _, f := range []string{"work/deploy.sh", "work/sub/app.conf", "sbin/x.sh", "sbin/make", "sbin/cp", "sbin/nice", "mine/x.sh"} {
		if err := os.WriteFile(at(f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(at("mine/x.sh"), at("sbin/linked.sh")); err != nil {
		t.Fatal(err)
	}
	// The user can change what is in work and in mine alone.
	changes := func(p string, _ fs.FileInfo) (bool, error) {
		return strings.HasPrefix(p, at("work")) || strings.HasPrefix(p, at("mine")), nil
	}
	for _, tc := range []struct {
		argv []string
		dir  string
		want string
	}{
		{[]string{"/usr/bin/apt", "update"}, "work", ""},
		{[]string{"/usr/bin/id"}, "work", ""},
		{[]string{"/usr/bin/cat", at("sbin/x.sh"), "/dev/null", "-n"}, "work", ""},
		{[]string{"/usr/bin/id", "a=b"}, "work", ""},
		{[]string{"/usr/bin/cp", "sub/app.conf", "/etc/app.conf"}, "work", "is relative"},
		{[]string{"/usr/bin/cp", "./app.conf", "/etc/app.conf"}, "work/sub", `its argument "./app.conf" is relative`},
		// A rule holds in any folder, so what a relative path names here does not
		// matter: cp reads a file of this name in a folder of the user.
		{[]string{"/usr/bin/cp", "app.conf", "/etc/app.conf"}, "work", "is relative"},
		{[]string{"/usr/bin/cp", "x.sh", "/etc/x.sh"}, "sbin", "is relative"},
		{[]string{"/usr/bin/id", "x.sh"}, "sbin", "is relative"},
		{[]string{"/usr/bin/tar", "-xf", "app.tar"}, "work", "is relative"},
		{[]string{"/usr/bin/nice", at("sbin/cp"), "app.conf", "/etc/app.conf"}, "work", "is relative"},
		{[]string{"/usr/bin/env", at("sbin/nice"), at("sbin/cp"), "app.conf", "/etc/app.conf"}, "work", "is relative"},
		{[]string{"/usr/bin/nice", at("sbin/cp"), at("sbin/x.sh"), "/etc/x.sh"}, "work", ""},
		{[]string{"/usr/bin/sort", "-odeploy.sh"}, "work", "is relative"},
		{[]string{"/usr/bin/sort", "-ounknown"}, "work", ""},
		{[]string{"/usr/bin/awk", "-fprog.awk"}, "work", "awk runs what it is given"},
		{[]string{"/usr/bin/gawk", "-f", at("sbin/x.sh")}, "work", "gawk runs what it is given"},
		{[]string{"/usr/bin/apt", "install", "./x.deb"}, "work", "is relative"},
		{[]string{"/usr/bin/apt", "install", "nginx=1.2"}, "work", ""},
		{[]string{"/usr/bin/systemctl", "restart", "nginx"}, "work", ""},
		// What is not there yet, the user may put there.
		{[]string{"/usr/bin/cp", at("mine/none/app.conf"), "/etc/app.conf"}, "work", "can change " + at("mine")},
		{[]string{"/usr/bin/cp", at("sbin/none/app.conf"), "/etc/app.conf"}, "work", ""},
		// A path may follow a flag, or be one of several.
		{[]string{"/usr/sbin/nginx", "-c" + at("mine/x.sh")}, "work", "can change " + at("mine")},
		{[]string{"/usr/bin/docker", "run", "-v", at("mine") + ":/app", "web"}, "work", "can change " + at("mine")},
		{[]string{"/usr/bin/docker", "run", "-v", "/etc:/x," + at("mine"), "web"}, "work", "can change " + at("mine")},
		{[]string{"/usr/bin/curl", "-d@" + at("mine/x.sh"), "https://example.com/a"}, "work", "can change " + at("mine")},
		{[]string{"/usr/bin/curl", "-dx=1", "https://example.com/a"}, "work", ""},
		{[]string{"/usr/bin/curl", "file://" + at("mine/x.sh")}, "work", "can change " + at("mine")},
		{[]string{"/usr/bin/curl", "-d@deploy.sh"}, "work", "is relative"},
		{[]string{"/usr/sbin/nginx", "-csub/none.conf"}, "work", "is relative"},
		{[]string{"/usr/bin/docker", "run", "-v", "sub:/app", "web"}, "work", "is relative"},
		{[]string{"/usr/bin/docker", "run", "-v", "data:/app", "web"}, "work", ""},
		{[]string{"/usr/sbin/nginx", "-c" + at("sbin/x.sh")}, "work", ""},
		{[]string{"/usr/bin/docker", "compose", "up"}, "work", "docker compose reads what it does"},
		{[]string{"/usr/bin/podman", "compose", "up"}, "work", "podman compose reads what it does"},
		{[]string{"/usr/bin/docker", "pull", "ghcr.io/x/y"}, "work", "is relative"},
		{[]string{"/usr/bin/cat", at("mine/x.sh")}, "work", "can change " + at("mine")},
		{[]string{"/usr/bin/ls", at("mine")}, "work", "can change " + at("mine")},
		{[]string{"/usr/sbin/nginx", "--conf=sub/app.conf"}, "work", `its argument "--conf=sub/app.conf"`},
		{[]string{"/bin/sh", "deploy.sh"}, "work", `its argument "deploy.sh" is relative`},
		{[]string{"/bin/sh", "missing.sh"}, "work", "is not the absolute path"},
		{[]string{"/bin/sh"}, "work", "is not the absolute path"},
		{[]string{"/bin/sh", "-e", at("sbin/x.sh")}, "work", "is not the absolute path"},
		{[]string{"/bin/sh", at("sbin/x.sh")}, "work", ""},
		{[]string{"/bin/sh", at("sbin/x.sh"), "sub"}, "work", `its argument "sub"`},
		{[]string{"/bin/sh", at("mine/x.sh")}, "work", "can change " + at("mine")},
		{[]string{"/bin/sh", at("sbin/linked.sh")}, "work", "can change " + at("mine")},
		{[]string{"/bin/sh", at("sbin")}, "work", "is not a file"},
		{[]string{"/bin/sh", at("sbin/none.sh")}, "work", "no such file"},
		{[]string{"/usr/bin/python3.11", "x"}, "work", "python3.11 runs what it is given"},
		{[]string{"/usr/bin/make", "install"}, "work", "make reads what it does from the folder it starts in"},
		{[]string{"/usr/bin/make", at("sbin/x.sh")}, "work", "make reads what it does"},
		{[]string{"/usr/bin/env", at("sbin/make"), "install"}, "work", "make reads what it does"},
	} {
		err := checkArgs(tc.argv, at(tc.dir), changes)
		if (tc.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("checkArgs(%q) = %v, want it to say %q", tc.argv, err, tc.want)
		}
	}
}
