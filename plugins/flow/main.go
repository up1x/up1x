// Command up1x-flow is the plugin of the Package flow: the kind Workflow,
// whose objects run steps on other objects. Each step is a child Run of the
// Run of the Workflow, judged by the Policies as any Run; a step may ask a
// person a question instead. The steps run in the order they are written,
// side by side in a parallel item, after the steps they read, and never
// in a loop.
package main

import (
	"context"
	"os"

	"github.com/up1x/up1x/sdk"
)

// version is the version of the Package.
const version = "0.1.0-alpha.1"

func main() {
	os.Exit(newServer().Main())
}

func newServer() *sdk.Server {
	s := sdk.NewServer(sdk.Info{Name: "flow", Version: version, Kinds: []string{kindWorkflow}})
	s.Validate(kindWorkflow, func(_ context.Context, o sdk.Object, _ []sdk.ValidateRef) ([]sdk.Problem, error) {
		_, ps := compile(o)
		return ps, nil
	})
	s.Calls(kindWorkflow, func(_ context.Context, o sdk.Object) ([]sdk.StaticCall, error) { return calls(o), nil })
	s.Action(kindWorkflow, "run", runWorkflow)
	return s
}
