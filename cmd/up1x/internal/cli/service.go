package cli

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/sudoers"
	"github.com/up1x/up1x/kernel/workspace"
)

// offerService asks the person at the terminal, once for all of them, whether a kernel
// service should keep the objects that names holds going, and installs it with a yes.
// Without a terminal, or for an agent, it does nothing. What fails is told, and is no
// error: what the command did before stands.
func (s *session) offerService(ctx context.Context, names []string) error {
	if len(names) == 0 || !s.interactive() {
		return nil
	}
	yes, err := s.ask(ctx, msg(msgServiceQuestion, sudoers.Printable(strings.Join(names, ", "))))
	if err != nil {
		return err
	}
	if !yes {
		say(s.env.Stdout, "%s\n", msg(msgServiceLater))
		return nil
	}
	s.close()
	s.client = nil
	err = daemon.InstallServiceCommand(ctx, daemon.CommandOptions{
		Workspace: workspace.Query{File: filepath.Join(s.entry.Dir, s.entry.Name)},
		Version:   s.env.Version, Stdout: s.env.Stdout, Stderr: s.env.Stderr,
	}, false)
	if err != nil {
		say(s.env.Stderr, "warning: %s\n", msg(msgServiceFailed, errorText(err)))
	}
	return nil
}

// tellServiceLeft tells that the kernel service of the workspace stays, though an apply
// deleted or suspended the last active object of kinds. It may be there for something else.
func (s *session) tellServiceLeft(kinds []string) {
	if len(kinds) == 0 || s.remote != nil || !daemon.NewService(s.loc.ID, daemon.ServiceOptions{}).Installed() {
		return
	}
	say(s.env.Stderr, "note: %s\n", msg(msgServiceLeft, sudoers.Printable(strings.Join(kinds, " or "))))
}
