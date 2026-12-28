// Package flow is the plugin of the Package flow: the kind Workflow,
// whose objects run steps on other objects. Each step is a child Run of the
// Run of the Workflow, judged by the Policies as any Run; a step may ask a
// person a question instead. The steps run in the order they are written,
// side by side in a parallel item, after the steps they read, and never
// in a loop.
package flow

import (
	"context"
	"embed"

	"github.com/up1x/up1x/sdk"
)

// Files are the files of the Package.
//
//go:embed up1x-package.yaml defs
var Files embed.FS

// Main serves the plugin as version on standard input and output until the
// kernel stops it, and returns the exit code of the program.
func Main(version string, _ []string) int { return newServer(version).Main() }

func newServer(version string) *sdk.Server {
	s := sdk.NewServer(sdk.Info{Name: "flow", Version: version, Kinds: []string{kindWorkflow}})
	s.Validate(kindWorkflow, func(_ context.Context, o sdk.Object, _ []sdk.ValidateRef) ([]sdk.Problem, error) {
		_, ps := compile(o)
		return ps, nil
	})
	s.Calls(kindWorkflow, func(_ context.Context, o sdk.Object) ([]sdk.StaticCall, error) { return calls(o), nil })
	s.Action(kindWorkflow, "run", runWorkflow)
	return s
}
