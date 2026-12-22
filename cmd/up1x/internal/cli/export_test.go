package cli

import (
	"context"
	"net"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/principal"
)

// RunOnServer is Run of a command on the kernel of a server, which takes no
// call before the hello, so that daemon.Connect does not reach it yet.
func RunOnServer(ctx context.Context, env *Env) int { return report(env, runOnServer(ctx, env)) }

func runOnServer(ctx context.Context, env *Env) error {
	cmd := env.Args[0]
	f, err := parseFlags(cmd, env.Args[1:])
	if err != nil {
		return err
	}
	s, err := open(env, f, true)
	if err != nil {
		return err
	}
	info, _, err := daemon.ReadInfo(s.loc.Dir)
	if err != nil {
		return err
	}
	nc, err := (&net.Dialer{}).DialContext(ctx, "unix", info.Socket)
	if err != nil {
		return err
	}
	conn := jsonrpc.New(nc, nc, jsonrpc.Options{Closer: nc})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = conn.Serve(context.WithoutCancel(ctx))
	}()
	defer func() {
		_ = nc.Close()
		<-done
	}()
	s.client = &daemon.Client{Conn: conn}
	var h api.Hello
	if err := conn.Call(ctx, api.MethodHello, api.HelloParams{Surface: string(principal.CLI), Markers: s.markers}, &h); err != nil {
		return err
	}
	s.principal = h.Principal
	return map[string]func(context.Context, *session, *flags) error{
		"apply": cmdApply, "approve": cmdApprove, "get": cmdGet, "run": cmdRun,
	}[cmd](ctx, s, f)
}
