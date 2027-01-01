// Package plugins holds the Packages that are part of the up1x program. The
// plugin of each still runs as a program of its own, up1x Command <name>, which
// the kernel starts as it does any plugin, and none of them knows the kernel.
// The Package flow has no plugin: the kernel runs the steps of its kind.
package plugins

import (
	"embed"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"

	"github.com/up1x/up1x/plugins/events"
	"github.com/up1x/up1x/plugins/exec"
	"github.com/up1x/up1x/plugins/http"
	"github.com/up1x/up1x/plugins/runtime"
)

// Command is the hidden command of up1x that runs a plugin.
const Command = "__plugin"

// flow holds the files of the Package flow.
//
//go:embed flow
var flow embed.FS

// Package is a Package that is part of up1x.
type Package struct {
	// Name is the name of the Package.
	Name string
	// Files are its files.
	Files fs.FS

	// main runs its plugin, or is nil when it has none.
	main func(version string, args []string) int
}

// Args are the arguments with which up1x runs the plugin of the Package, if it has one.
func (p Package) Args() []string {
	if p.main == nil {
		return nil
	}
	return []string{Command, p.Name}
}

// All returns the Packages, sorted by name.
func All() []Package {
	files, err := fs.Sub(flow, "flow")
	if err != nil {
		panic(err) // The name of the folder is written here.
	}
	return []Package{
		{Name: "events", Files: events.Files, main: events.Main},
		{Name: "exec", Files: exec.Files, main: exec.Main},
		{Name: "flow", Files: files},
		{Name: "http", Files: http.Files, main: http.Main},
		{Name: "runtime", Files: runtime.Files, main: runtime.Main},
	}
}

// Run runs the plugin that args, what follows Command, names, as version, and
// returns the exit code of the program.
func Run(version string, args []string, stderr io.Writer) int {
	all := slices.DeleteFunc(All(), func(p Package) bool { return p.main == nil })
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
