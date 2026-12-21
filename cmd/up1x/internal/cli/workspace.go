package cli

import (
	"strconv"
	"time"

	"github.com/up1x/up1x/kernel/storeloc"
)

// cmdWorkspace runs up1x workspace list: the workspaces of the user, from
// the summaries their kernels wrote in the state folder. It opens no store
// and starts no kernel.
func cmdWorkspace(env *Env, args []string) error {
	// Common flags, such as -C, are taken and have no effect.
	f, err := parseFlags("workspace", args)
	if err != nil {
		return err
	}
	if len(f.args) != 1 || f.args[0] != "list" {
		return usage("usage: up1x workspace list")
	}
	stores, err := storeloc.Stores()
	if err != nil {
		return err
	}
	if len(stores) == 0 {
		say(env.Stdout, "%s\n", msg(msgNoWorkspaces))
		return nil
	}
	rows := [][]string{{"WORKSPACE", "PROJECT", "LAST ACTIVE", "PENDING INPUTS", "ACTIVE RUNS"}}
	for _, st := range stores {
		rows = append(rows, []string{
			st.Workspace, st.Project, st.LastActive.Local().Format(time.DateTime),
			strconv.Itoa(st.PendingInputs), strconv.Itoa(st.ActiveRuns),
		})
	}
	printRows(env.Stdout, rows)
	return nil
}
