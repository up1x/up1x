package cli

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"strconv"
	"time"

	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/storeloc"
)

// cmdWorkspaceList runs up1x workspace list: the workspaces of the user, from
// the summaries their kernels wrote in the up1x folder, and with what the service manager
// says of their kernel services. It opens no store and starts no kernel. The global flags,
// such as -C, have no effect.
func cmdWorkspaceList(ctx context.Context, env *Env, _ *flags) error {
	stores, err := storeloc.Stores()
	if err != nil {
		return err
	}
	if len(stores) == 0 {
		say(env.Stdout, "%s\n", msg(msgNoWorkspaces))
		return nil
	}
	rows := [][]string{{"PROJECT", "WORKSPACE", "LAST ACTIVE", "PENDING INPUTS", "ACTIVE RUNS", "STATE", "SERVICE"}}
	for _, st := range stores {
		state := "loaded"
		if st.NotLoaded != "" {
			state = "not loaded"
		}
		if _, err := os.Stat(st.Workspace); errors.Is(err, fs.ErrNotExist) {
			state = "folder missing"
		}
		service := ""
		if svc := daemon.NewService(st.ID, daemon.ServiceOptions{}); svc.Installed() {
			service = "stopped"
			if svc.Running(ctx) {
				service = "running"
			}
		}
		rows = append(rows, []string{
			st.Project, st.Workspace, st.LastActive.Local().Format(time.DateTime),
			strconv.Itoa(st.PendingInputs), strconv.Itoa(st.ActiveRuns), state, service,
		})
	}
	printRows(env.Stdout, rows)
	return nil
}
