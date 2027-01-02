package cli

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/sudoers"
	"github.com/up1x/up1x/kernel/userconfig"
)

// sudoWarning warns when sudoers lets the user run everything as root
// without a password, and says so when sudo does not tell.
func sudoWarning(ctx context.Context, s *session, x *examination) {
	find := s.env.Sudo
	if find == nil {
		// As the plugins do: one in the PATH may be of any program of the user.
		find = func() (string, error) { return plugin.SystemProgram("sudo") }
	}
	path, err := find()
	if err != nil {
		x.note("", "there is no sudo that doctor can trust, which actions with privilege root need: %v", err)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "-n", "-l") //nolint:gosec // the sudo of the system
	// The list is then in English.
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		x.note("", "sudo does not list your rules without a password, so doctor cannot tell whether one lets you run everything without it (NOPASSWD: ALL)")
		return
	}
	if sudoers.PasswordlessAll(string(out)) {
		x.warn("up1x doctor --sudoers suggests rules for single commands instead", "sudoers lets you, and so every program that you run, do anything as root without a password (NOPASSWD: ALL)")
	}
}

// suggestSudoers prints the rules of sudoers that let the actions with
// privilege root of the workspace run without a password, and why the others
// get none. All it prints may stay in the file the rules go to. It starts the
// kernel, whose plugins say what they run, but changes nothing.
func suggestSudoers(ctx context.Context, s *session, output string) error {
	// What comes from a plugin must not pass for a rule.
	comment := func(format string, args ...any) {
		say(s.env.Stdout, "# %s\n", sudoers.Printable(sprintf(format, args...)))
	}
	if os.Getuid() == 0 {
		comment("up1x runs as root, so actions with privilege root run without sudo and need no rules.")
		if output != "" {
			return s.print(api.SudoRules{User: "root", Actions: []api.SudoAction{}})
		}
		return nil
	}
	var res api.SudoRules
	if err := s.call(ctx, api.MethodSudoRules, nil, &res); err != nil {
		return err
	}
	if output != "" {
		return s.print(res)
	}
	var rules, places []string
	actions, rest := map[string][]string{}, []api.SudoAction(nil)
	for _, a := range res.Actions {
		if a.Rule == "" {
			rest = append(rest, a)
			continue
		}
		if actions[a.Rule] == nil {
			rules = append(rules, a.Rule)
		}
		actions[a.Rule] = append(actions[a.Rule], a.Target+" "+a.Action)
		if p := nopasswdPlace(a.Place, s.cfg.SudoNopasswd); p != "" && !slices.Contains(places, p) {
			places = append(places, p)
		}
	}
	switch {
	case len(res.Actions) == 0:
		comment("No action of the workspace runs with privilege root.")
	case len(rules) == 0:
		comment("No action of the workspace can have a rule.")
	default:
		comment("Rules of sudoers that let %s run these actions as root without a password.", res.User)
		comment("up1x never changes sudoers. To install them: sudo visudo -f /etc/sudoers.d/up1x")
		comment("The last rule that matches counts, so they go after the other rules for %s.", res.User)
		comment("Any program that %s runs can then start these commands, in any folder. A rule", res.User)
		comment("says nothing of the files a command reads: whoever can change them decides")
		comment("what it does as root.")
		if len(places) > 0 {
			comment("up1x itself asks for a password until sudo.nopasswd in the user configuration")
			comment("lists %s; root actions there that have no rule then fail.", strings.Join(places, " and "))
		}
	}
	for _, r := range rules {
		say(s.env.Stdout, "\n")
		comment("%s", strings.Join(actions[r], ", "))
		say(s.env.Stdout, "%s\n", r)
	}
	if len(rest) > 0 {
		say(s.env.Stdout, "\n")
		comment("These need the password:")
	}
	for _, a := range rest {
		comment("%s: %s", strings.TrimSpace(a.Target+" "+a.Action), a.Reason)
	}
	return nil
}

// nopasswdPlace returns the name that sudo.nopasswd needs to list for
// place, or "" when nopasswd lists it already. The places of this machine
// stand for each other, as the kernel takes them, and are named local.
func nopasswdPlace(place string, nopasswd []string) string {
	local := userconfig.LocalPlaces()
	if !slices.Contains(local, place) {
		if slices.Contains(nopasswd, place) {
			return ""
		}
		return place
	}
	if slices.ContainsFunc(nopasswd, func(p string) bool { return slices.Contains(local, p) }) {
		return ""
	}
	return "local"
}
