// Command up1x-runtime is the plugin of the Package runtime: Networks,
// Volumes and Services in Docker, through the docker program.
//
// Every network, volume and container it creates carries the label
// dev.up1x.scope with the fencingScope of the Store, and it changes only
// what carries the label of its own Store. Removing a Service never
// removes a volume.
package main

import (
	"context"
	"os"

	"github.com/up1x/up1x/sdk"
)

// version is the version of the Package.
const version = "0.1.0-alpha.1"

// plugin holds what the handlers reach beyond their request, so that tests
// can stand in for Docker and the kernel.
type plugin struct {
	docker    dockerFunc
	setStatus func(ctx context.Context, ref sdk.ObjectRef, status map[string]any) (string, error)
	createRun func(ctx context.Context, n sdk.NewRun) (sdk.CreatedRun, error)
}

func main() {
	os.Exit(newServer().Main())
}

func newServer() *sdk.Server {
	s := sdk.NewServer(sdk.Info{Name: "runtime", Version: version, Kinds: []string{"Network", "Volume", "Service"}})
	p := &plugin{docker: runDocker, setStatus: s.SetStatus, createRun: s.CreateRun}
	s.Action("Network", "apply", p.networkApply)
	s.Action("Network", "remove", p.networkRemove)
	s.Action("Network", "adopt", p.networkAdopt)
	s.Action("Volume", "apply", p.volumeApply)
	s.Action("Volume", "remove", p.volumeRemove)
	s.Action("Service", "apply", p.serviceApply)
	s.Action("Service", "remove", p.serviceRemove)
	s.Action("Service", "adopt", p.serviceAdopt)
	s.Reconcile("Service", p.serviceReconcile)
	return s
}
