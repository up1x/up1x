package cli

import (
	"context"
	"strconv"
	"time"

	"github.com/up1x/up1x/kernel/storeloc"
)

// cmdWorkspaceList runs up1x workspace list: the workspaces of the user, from
// the summaries their kernels wrote in the up1x folder. It opens no store
// and starts no kernel. The global flags, such as -C, have no effect.
func cmdWorkspaceList(_ context.Context, env *Env, _ *flags) error {
	stores, err := storeloc.Stores()
	if err != nil {
		return err
	}
	if len(stores) == 0 {
		say(env.Stdout, "%s\n", msg(msgNoWorkspaces))
		return nil
	}
	rows := [][]string{{"PROJECT", "WORKSPACE", "LAST ACTIVE", "PENDING INPUTS", "ACTIVE RUNS", "STATE"}}
	for _, st := range stores {
		state := "loaded"
		if st.NotLoaded != "" {
			state = "not loaded"
		}
		rows = append(rows, []string{
			st.Project, st.Workspace, st.LastActive.Local().Format(time.DateTime),
			strconv.Itoa(st.PendingInputs), strconv.Itoa(st.ActiveRuns), state,
		})
	}
	printRows(env.Stdout, rows)
	return nil
}
