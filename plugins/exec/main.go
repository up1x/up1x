// Command up1x-exec is the plugin of the Package exec: it runs programs on
// the machine of the kernel, for the kinds Host and Command.
//
// Programs run from an argv, never through a shell; a script reaches its
// interpreter on standard input. Their standard output and error go to the
// log of the Run. On Linux, a program run for an action with the privilege
// user cannot gain privileges (no_new_privs); one run for an action with the
// privilege root runs as root, through sudo.
package main

import (
	"os"

	"github.com/up1x/up1x/sdk"
)

// version is the version of the Package.
const version = "0.1.0-alpha.1"

func main() {
	if len(os.Args) > 1 && os.Args[1] == noNewPrivsCommand {
		os.Exit(runNoNewPrivs(os.Args[2:]))
	}
	os.Exit(newServer().Main())
}

func newServer() *sdk.Server {
	s := sdk.NewServer(sdk.Info{Name: "exec", Version: version, Kinds: []string{kindHost, kindCommand}})
	s.Action(kindHost, "exec", hostExec)
	s.Action(kindHost, "exec-root", hostExec)
	s.Action(kindHost, "probe", hostProbe)
	s.Action(kindCommand, "run", commandRun)
	s.PrivilegedArgv(kindHost, "exec", hostArgv)
	s.PrivilegedArgv(kindHost, "exec-root", hostArgv)
	s.PrivilegedArgv(kindCommand, "run", commandArgv)
	s.Validate(kindHost, hostValidate)
	s.Validate(kindCommand, commandValidate)
	return s
}
