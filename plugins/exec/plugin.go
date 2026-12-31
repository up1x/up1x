// Package exec is the plugin of the Package exec: it runs programs on
// the machine of the kernel, for the kinds Host and Command.
//
// Programs run from an argv, never through a shell; a script reaches its
// interpreter on standard input. Their standard output and error go to the
// log of the Run, or, for a Host, into an output of it. On Linux, a program run for an action with the privilege
// user cannot gain privileges (no_new_privs); one run for an action with the
// privilege root runs as root, through sudo.
package exec

import (
	"embed"

	"github.com/up1x/up1x/sdk"
)

// Files are the files of the Package.
//
//go:embed up1x-package.yaml defs objects
var Files embed.FS

// Main serves the plugin as version on standard input and output until the
// kernel stops it, and returns the exit code of the program. With args it is
// the program that sets no_new_privs instead: see runNoNewPrivs.
func Main(version string, args []string) int {
	if len(args) > 0 && args[0] == noNewPrivsCommand {
		return runNoNewPrivs(args[1:])
	}
	return newServer(version).Main()
}

func newServer(version string) *sdk.Server {
	s := sdk.NewServer(sdk.Info{Name: "exec", Version: version, Kinds: []string{kindHost, kindCommand}})
	s.Action(kindHost, "exec", hostExec)
	s.Action(kindHost, "exec-root", hostExec)
	s.Action(kindHost, "write", hostWrite)
	s.Action(kindHost, "probe", hostProbe)
	s.Action(kindCommand, "run", commandRun)
	s.PrivilegedArgv(kindHost, "exec", hostArgv)
	s.PrivilegedArgv(kindHost, "exec-root", hostArgv)
	s.PrivilegedArgv(kindCommand, "run", commandArgv)
	s.Validate(kindHost, hostValidate)
	s.Validate(kindCommand, commandValidate)
	return s
}
