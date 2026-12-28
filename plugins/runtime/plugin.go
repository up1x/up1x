// Package runtime is the plugin of the Package runtime: Networks and
// Volumes in Docker, through the docker program, and Services in Docker,
// under launchd or systemd, or, for development, as its own processes.
//
// Every network, volume, container and unit it creates carries a mark with
// the fencingScope of the Store, and it changes only what carries the mark
// of its own Store. Removing a Service never removes a volume.
package runtime

import (
	"context"
	"embed"
	"os"
	"time"

	"github.com/up1x/up1x/sdk"
)

// Files are the files of the Package.
//
//go:embed up1x-package.yaml defs
var Files embed.FS

// plugin holds what the handlers reach beyond their request, so that tests
// can stand in for Docker and the kernel.
type plugin struct {
	docker dockerFunc
	// run runs launchctl and systemctl as the user, and sudo a program as
	// root, which lookSystem finds.
	run        runFunc
	sudo       func(ctx context.Context, r *sdk.Request, c sdk.SudoCommand) (int, error)
	lookSystem func(name string) (string, error)
	// blob returns the content of a file of the workspace by its digest.
	blob func(ctx context.Context, r *sdk.Request, digest string) ([]byte, error)
	// secret returns the value of a key of a Secret that the Service refers to.
	secret func(ctx context.Context, r *sdk.Request, ref sdk.SecretRef) (string, error)
	// home is the HOME of the user.
	home string
	// root stands before the folders of the machine, empty but in tests.
	root string
	// unloadTimeout is how long launchd has to let go of a service.
	unloadTimeout time.Duration

	procs processes

	setStatus func(ctx context.Context, ref sdk.ObjectRef, status map[string]any) (string, error)
	createRun func(ctx context.Context, n sdk.NewRun) (sdk.CreatedRun, error)
}

// Main serves the plugin as version on standard input and output until the
// kernel stops it, and returns the exit code of the program.
func Main(version string, _ []string) int {
	s, p := newServer(version)
	defer p.procs.stopAll()
	return s.Main()
}

func newServer(version string) (*sdk.Server, *plugin) {
	s := sdk.NewServer(sdk.Info{Name: "runtime", Version: version, Kinds: []string{"Network", "Volume", "Service"}})
	p := &plugin{
		docker: runDocker, run: runProgram, sudo: sdk.Sudo, lookSystem: sdk.SystemProgramPath, unloadTimeout: defaultUnload,
		blob: func(ctx context.Context, r *sdk.Request, digest string) ([]byte, error) {
			return r.ReadBlob(ctx, digest)
		},
		secret: func(ctx context.Context, r *sdk.Request, ref sdk.SecretRef) (string, error) {
			return r.ResolveSecret(ctx, ref)
		},
		home: os.Getenv("HOME"), setStatus: s.SetStatus, createRun: s.CreateRun,
	}
	s.Action("Network", "apply", writesOutputs(p.networkApply))
	s.Action("Network", "remove", p.networkRemove)
	s.Action("Network", "adopt", p.networkAdopt)
	s.Action("Volume", "apply", writesOutputs(p.volumeApply))
	s.Action("Volume", "remove", p.volumeRemove)
	s.Action("Service", "apply", p.serviceApply)
	s.Action("Service", "remove", p.serviceRemove)
	s.Action("Service", "adopt", p.serviceAdopt)
	s.Reconcile("Network", p.resourceReconcile("network"))
	s.Reconcile("Volume", p.resourceReconcile("volume"))
	s.Reconcile("Service", p.serviceReconcile)
	s.Validate("Service", func(_ context.Context, o sdk.Object, _ []sdk.ValidateRef) ([]sdk.Problem, error) {
		return validate(&o), nil
	})
	return s, p
}
