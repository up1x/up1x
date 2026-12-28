// Package plugins holds the plugins that are part of the up1x program. Each
// still runs as a program of its own, up1x Command <name>, which the kernel
// starts as it does any plugin, and none of them knows the kernel.
package plugins

import (
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"

	"github.com/up1x/up1x/plugins/events"
	"github.com/up1x/up1x/plugins/exec"
	"github.com/up1x/up1x/plugins/flow"
	"github.com/up1x/up1x/plugins/http"
	"github.com/up1x/up1x/plugins/runtime"
)

// Command is the hidden command of up1x that runs a plugin.
const Command = "__plugin"

// Plugin is a plugin that is part of up1x.
type Plugin struct {
	// Name is the name of its Package.
	Name string
	// Files are the files of the Package.
	Files fs.FS

	main func(version string, args []string) int
}

// Args are the arguments with which up1x runs the plugin.
func (p Plugin) Args() []string { return []string{Command, p.Name} }

// All returns the plugins, sorted by name.
func All() []Plugin {
	return []Plugin{
		{Name: "events", Files: events.Files, main: events.Main},
		{Name: "exec", Files: exec.Files, main: exec.Main},
		{Name: "flow", Files: flow.Files, main: flow.Main},
		{Name: "http", Files: http.Files, main: http.Main},
		{Name: "runtime", Files: runtime.Files, main: runtime.Main},
	}
}

// Run runs the plugin that args, what follows Command, names, as version, and
// returns the exit code of the program.
func Run(version string, args []string, stderr io.Writer) int {
	all := All()
	names := make([]string, len(all))
	for i, p := range all {
		names[i] = p.Name
	}
	if len(args) == 0 {
		_, _ = fmt.Fprintf(stderr, "up1x: %s needs the name of a plugin of up1x: %s\n", Command, strings.Join(names, ", "))
		return 2
	}
	i := slices.Index(names, args[0])
	if i < 0 {
		_, _ = fmt.Fprintf(stderr, "up1x: up1x has no plugin %q; it has %s\n", args[0], strings.Join(names, ", "))
		return 2
	}
	return all[i].main(version, args[1:])
}
