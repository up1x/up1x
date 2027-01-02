package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/storeloc"
)

// listedWorkspace is a workspace as up1x workspace list tells of it with -o.
type listedWorkspace struct {
	ID            string    `json:"id"`
	Project       string    `json:"project,omitzero"`
	Workspace     string    `json:"workspace"`
	LastActive    time.Time `json:"lastActive"`
	PendingInputs int       `json:"pendingInputs"`
	ActiveRuns    int       `json:"activeRuns"`
	Kernel        string    `json:"kernel"`
	Service       string    `json:"service,omitzero"`
	Problem       string    `json:"problem,omitzero"`
	NotLoaded     string    `json:"notLoaded,omitzero"`
}

// cmdWorkspaceList runs up1x workspace list: the workspaces of the user, from
// the summaries their kernels wrote in the up1x folder, with whether each kernel runs, and
// with what the service manager says of their kernel services. It opens no store and starts
// no kernel. The global flags, such as -C, have no effect.
func cmdWorkspaceList(ctx context.Context, env *Env, _ *flags) error {
	stores, err := storeloc.Stores()
	if err != nil {
		return err
	}
	items := []listedWorkspace{}
	for _, st := range stores {
		kernel := "stopped"
		if daemon.Runs(ctx, st.Dir) {
			kernel = "running"
		}
		problem := ""
		if st.NotLoaded != "" {
			problem = "does not load"
		}
		if _, err := os.Stat(st.Workspace); errors.Is(err, fs.ErrNotExist) {
			problem = "folder missing"
		}
		service := ""
		if svc := daemon.NewService(st.ID, daemon.ServiceOptions{}); svc.Installed() {
			service = "stopped"
			if svc.Running(ctx) {
				service = "running"
			}
		}
		items = append(items, listedWorkspace{
			ID: st.ID, Project: st.Project, Workspace: validText(st.Workspace), LastActive: st.LastActive.UTC(),
			PendingInputs: st.PendingInputs, ActiveRuns: st.ActiveRuns,
			Kernel: kernel, Service: service, Problem: problem, NotLoaded: validText(st.NotLoaded),
		})
	}
	if env.doc != nil {
		return env.print(map[string]any{"items": items})
	}
	if len(items) == 0 {
		say(env.Stdout, "%s\n", msg(msgNoWorkspaces))
		return nil
	}
	rows := [][]string{{"PROJECT", "WORKSPACE", "LAST ACTIVE", "PENDING INPUTS", "ACTIVE RUNS", "KERNEL", "SERVICE", "PROBLEM"}}
	for _, w := range items {
		rows = append(rows, []string{
			w.Project, w.Workspace, ago(w.LastActive),
			strconv.Itoa(w.PendingInputs), strconv.Itoa(w.ActiveRuns), w.Kernel, w.Service, w.Problem,
		})
	}
	printRows(env.Stdout, rows)
	return nil
}

// cmdWorkspaceRemove runs up1x workspace remove: it forgets a workspace, also one that is no
// longer in its folder, and never touches the files of the user.
func cmdWorkspaceRemove(ctx context.Context, env *Env, f *flags) error {
	const name = "workspace remove"
	s, err := begin(env, f)
	if err != nil {
		return err
	}
	if s.agent {
		env.fail(msg(msgAgentCannotRemove))
		return &exitError{code: ExitDenied}
	}
	if s.remote != nil {
		return notThere(name, s.remote.Name)
	}
	o := kernelOptions(env, f)
	locs, err := o.ToRemove()
	if err != nil {
		return usage("%v", err)
	}
	if len(locs) == 0 {
		say(env.Stdout, "%s\n", msg(msgNothingKept))
		return nil
	}
	var rs []*daemon.Removal
	defer func() {
		for _, r := range rs {
			_ = r.Close()
		}
	}()
	for _, loc := range locs {
		if on, ok := s.cfg.Workspaces[loc.Workspace]; ok {
			return notThere(name, on)
		}
		r, err := daemon.PrepareRemoval(ctx, loc)
		if err != nil {
			return usage("%v", err)
		}
		rs = append(rs, r)
	}
	if err := s.confirmRemove(ctx, rs, f.force); err != nil {
		return err
	}
	for _, r := range rs {
		keyStays, err := r.Remove(env.Keyring)
		if keyStays {
			say(env.Stdout, "%s\n", msg(msgRemovedKeyStays, r.KeyItem()))
		}
		if err != nil {
			return err
		}
		say(env.Stdout, "%s\n", msg(msgRemoved, r.Location.Workspace))
		if r.KeyMayStay {
			say(env.Stdout, "%s\n", msg(msgRemovedKeyMayStay, r.KeyItem()))
		}
		if r.Unread != nil && r.Scope != "" {
			say(env.Stdout, "%s\n", msg(msgRemovedAdopt, r.Scope))
		}
	}
	// They are all in the same folder.
	if dir := locs[0].Workspace; exists(dir) {
		say(env.Stdout, "%s\n", msg(msgRemovedFilesStay, dir))
	}
	return nil
}

// folderList returns the paths of folders, each with its size.
func folderList(folders []store.ObjectFolder) string {
	list := make([]string, len(folders))
	for i, f := range folders {
		size, unit := float64(f.Size), "B"
		for _, next := range []string{"KiB", "MiB", "GiB"} {
			if size < 1024 {
				break
			}
			size, unit = size/1024, next
		}
		list[i] = fmt.Sprintf("%s (%s %s)", f.Path, strconv.FormatFloat(math.Round(size*10)/10, 'f', -1, 64), unit)
	}
	return strings.Join(list, ", ")
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// confirmRemove shows what goes with rs, and asks once for all of it. Without force it
// refuses what leaves something behind that up1x made.
func (s *session) confirmRemove(ctx context.Context, rs []*daemon.Removal, force bool) error {
	for _, r := range rs {
		if force {
			continue
		}
		if r.Missing {
			return usage("%s", msg(msgRemoveMissing, r.Location.Dir, r.Location.Workspace))
		}
		if r.Unread != nil {
			return usage("%s", msg(msgRemoveUnread, r.Location.Workspace, r.Unread))
		}
		if len(r.Left) > 0 {
			return usage("%s", msg(msgRemoveLeft, r.Location.Workspace, strings.Join(r.Left, ", ")))
		}
		if len(r.Folders) > 0 {
			return usage("%s", msg(msgRemoveFolders, r.Location.Workspace, folderList(r.Folders)))
		}
	}
	for _, r := range rs {
		if r.Missing {
			say(s.env.Stdout, "%s\n", msg(msgRemovesNoStore, r.Location.Workspace, r.Location.Dir))
			continue
		}
		project := "no Project yet"
		if r.Project != "" {
			project = "Project " + r.Project
		}
		if r.Unread != nil {
			say(s.env.Stdout, "%s\n", msg(msgRemovesUnread, r.Location.Workspace, project, r.Location.Dir, r.Unread))
		} else {
			say(s.env.Stdout, "%s\n", msg(msgRemovesWorkspace, r.Location.Workspace, project, r.Location.Dir, r.Runs, r.Secrets))
		}
		if r.Unnamed {
			say(s.env.Stdout, "%s\n", msg(msgRemoveUnnamed))
		}
		if r.Values {
			say(s.env.Stdout, "%s\n", msg(msgRemoveBackup))
		}
		if len(r.Left) > 0 {
			say(s.env.Stdout, "%s\n", msg(msgRemoveForced, strings.Join(r.Left, ", ")))
		}
		if len(r.Folders) > 0 {
			say(s.env.Stdout, "%s\n", msg(msgRemovesFolders, folderList(r.Folders)))
		}
	}
	if !s.interactive() {
		return usage("%s", msg(msgRemoveNeedsConfirm))
	}
	yes, err := s.ask(ctx, msg(msgRemoveQuestion))
	if err == nil && !yes {
		err = &exitError{code: ExitFailed}
	}
	return err
}
