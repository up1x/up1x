package daemon_test

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/rbac"
)

func TestTheKernelOfAServerJudgesEachCaller(t *testing.T) {
	w := newWS(t)
	name, err := principal.Owner(false)
	if err != nil {
		t.Fatal(err)
	}
	w.write("up1x.yaml", files["up1x.yaml"]+"---\napiVersion: up1x.dev/v1alpha1\nkind: RoleBinding\nmetadata: { name: owners }\nspec: { role: owner, subjects: [\"user:"+name+"\"] }\n")
	w.apply()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- daemon.Run(ctx, daemon.Options{Dir: w.dir, Entry: "up1x.yaml", Version: "1.0.0", Program: kerneltest.Self(), Tick: 10 * time.Millisecond, Serve: true})
	}()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("kernel: %v", err)
		}
	}()
	sock, err := daemon.SocketPath(w.loc.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, markers := range [][]string{nil, {"CLAUDECODE"}} {
		var c net.Conn
		w.await("the kernel to listen", func() bool {
			c, err = (&net.Dialer{}).DialContext(t.Context(), "unix", sock)
			return err == nil
		})
		conn := jsonrpc.New(c, c, jsonrpc.Options{Closer: c})
		go func() { _ = conn.Serve(ctx) }()
		if err := conn.Call(t.Context(), api.MethodHello, api.HelloParams{Surface: "cli", Markers: markers}, nil); err != nil {
			t.Fatal(err)
		}
		err := conn.Call(t.Context(), daemon.MethodToolProblems, struct{}{}, nil)
		je, _ := errors.AsType[*jsonrpc.Error](err)
		if markers == nil && err != nil {
			t.Errorf("the owner is refused: %v", err)
		}
		if markers != nil && (je == nil || je.Data == nil || je.Data.Reason != rbac.ReasonForbidden) {
			t.Errorf("an agent without a Role gets %v, want %s", err, rbac.ReasonForbidden)
		}
		_ = c.Close()
	}
}
