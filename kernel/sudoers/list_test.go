package sudoers_test

import (
	"testing"

	"github.com/up1x/up1x/kernel/sudoers"
)

func TestPasswordlessAllReadsTheListOfSudo(t *testing.T) {
	t.Parallel()
	const head = `Matching Defaults entries for budi on box:
    env_reset, mail_badpass, secure_path=/usr/sbin\:/usr/bin, use_pty

User budi may run the following commands on box:
`
	for name, tc := range map[string]struct {
		rules string
		want  bool
	}{
		"nothing":                       {"", false},
		"all with a password":           {"    (ALL : ALL) ALL\n", false},
		"all without":                   {"    (ALL : ALL) NOPASSWD: ALL\n", true},
		"as root":                       {"    (root) NOPASSWD: ALL\n", true},
		"as another user":               {"    (bob) NOPASSWD: ALL\n", false},
		"as several users":              {"    (bob, root) NOPASSWD: ALL\n", true},
		"more tags":                     {"    (ALL) SETENV: NOPASSWD: ALL\n", true},
		"an option":                     {"    (ALL) CWD=/tmp NOPASSWD: ALL\n", true},
		"after another command":         {"    (ALL) NOPASSWD: /bin/ls, ALL\n", true},
		"before another command":        {"    (ALL) NOPASSWD: ALL, PASSWD: /bin/ls\n", true},
		"with a password after a tag":   {"    (ALL) NOPASSWD: /bin/ls, PASSWD: ALL\n", false},
		"one command":                   {"    (root) NOPASSWD: /usr/bin/apt update\n", false},
		"a command with the word":       {"    (root) NOPASSWD: /usr/bin/apt x\\, ALL\n", false},
		"a command with a digest":       {"    (root) NOPASSWD: sha224:abc ALL\n", false},
		"a later rule asks":             {"    (ALL) NOPASSWD: ALL\n    (ALL : ALL) ALL\n", false},
		"a later rule does not ask":     {"    (ALL : ALL) ALL\n    (ALL) NOPASSWD: ALL\n", true},
		"a later rule for one command":  {"    (ALL) NOPASSWD: ALL\n    (root) /usr/bin/apt\n", true},
		"a later rule for another user": {"    (ALL) NOPASSWD: ALL\n    (bob) ALL\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := sudoers.PasswordlessAll(head + tc.rules); got != tc.want {
				t.Errorf("PasswordlessAll(%q) = %t, want %t", tc.rules, got, tc.want)
			}
		})
	}
}
