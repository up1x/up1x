package api

import (
	"context"
	"os"
	"path/filepath"

	"github.com/up1x/up1x/kernel/sudoers"
	"github.com/up1x/up1x/kernel/userconfig"
)

// SudoRules is the result of api/sudoRules: every action with privilege root
// of the objects of the workspace.
type SudoRules struct {
	// User is the owner, whom the rules are for.
	User    string       `json:"user"`
	Actions []SudoAction `json:"actions"`
}

// SudoAction is an action with privilege root, with the rule of sudoers that
// lets it run without a password, or the reason there is none.
type SudoAction struct {
	// Target is the object, as <kind>/<name>. An object that has not been
	// rendered yet has neither Action nor Place, and a Reason.
	Target string `json:"target"`
	Action string `json:"action"`
	// Place is where the action raises its privileges.
	Place  string `json:"place"`
	Rule   string `json:"rule,omitzero"`
	Reason string `json:"reason,omitzero"`
}

// sudoRules suggests rules of sudoers for this machine. A reason may hold the
// words of a plugin, so it is made one line that can be printed.
func (s *Server) sudoRules(ctx context.Context) (SudoRules, error) {
	if _, err := s.installed(); err != nil {
		return SudoRules{}, err
	}
	found, err := s.Executor.RootActions(ctx, userconfig.LocalPlaces())
	if err != nil {
		return SudoRules{}, err
	}
	out := SudoRules{User: s.Owner, Actions: []SudoAction{}}
	for _, a := range found {
		sa := SudoAction{Target: a.Target, Action: a.Action, Place: a.Place, Reason: a.Why}
		if a.Why == "" {
			// A local kernel runs as its one user, the owner, whose id this is.
			rule, err := sudoers.Rule(s.Owner, os.Getuid(), a.Argv)
			if err == nil {
				err = sudoers.CheckProgram(a.Argv[0])
			}
			if err == nil {
				dir := a.Dir
				if !filepath.IsAbs(dir) {
					dir = filepath.Join(s.Store.Workspace(), dir)
				}
				err = sudoers.CheckArgs(a.Argv, dir)
			}
			if err != nil {
				sa.Reason = err.Error()
			} else {
				sa.Rule = rule
			}
		}
		sa.Reason = sudoers.Printable(sa.Reason)
		out.Actions = append(out.Actions, sa)
	}
	return out, nil
}
