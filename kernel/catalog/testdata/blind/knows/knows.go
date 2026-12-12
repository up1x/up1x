package knows

import (
	_ "github.com/up1x/up1x/plugins/exec"
)

// group is the group of a plugin the kernel must not know.
const group = "exec.up1x.dev"

func kind() string {
	return "Host"
}

// An example from a domain the kernel must not know: an invoice.
func example() {}
