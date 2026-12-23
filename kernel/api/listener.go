package api

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/principal"
)

// MethodHello is the first call of a client on a connection: it names the
// surface it comes through and the agent markers it found in its
// environment. Every other method waits for it.
const MethodHello = "api/hello"

// ReasonPeerNotOwner refuses a connection from another user than the one
// the kernel runs as.
const ReasonPeerNotOwner = "PeerNotOwner"

// HelloParams are the params of api/hello.
type HelloParams struct {
	// Surface is cli, tui, web or mcp.
	Surface string `json:"surface"`
	// Markers are the names of the agent markers the client found.
	Markers []string `json:"markers,omitzero"`
}

// Hello is the result of api/hello: the principal the kernel gives the
// connection.
type Hello struct {
	Principal string `json:"principal"`
	Surface   string `json:"surface"`
	// Server is true for the kernel of a server, which judges what the
	// principal may do: an approval may be someone else's to give.
	Server bool `json:"server,omitzero"`
}

// clientSurfaces are the surfaces a client may name.
var clientSurfaces = []principal.Surface{principal.CLI, principal.TUI, principal.Web, principal.MCP}

// peerUID reads the user at the other end of a connection. Tests replace
// it.
var peerUID = func(c net.Conn) (int, error) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return 0, fmt.Errorf("a %T is not a unix socket", c)
	}
	return socketPeer(uc)
}

// Conn is one client connection to the API.
type Conn struct {
	server *Server
	// user is the name of the user who calls: that of the kernel on its socket,
	// and that of the token on a remote connection. agent is true for the token
	// of an agent, which is one whatever the client says of itself.
	user  string
	agent bool
	// remote is true for a connection that did not come through the socket.
	remote bool
	// extra answers the methods that are not the API's, such as those of
	// the kernel process.
	extra jsonrpc.Handler

	mu     sync.Mutex
	caller *Caller
	rpc    *jsonrpc.Conn
}

// Accept checks that the client at c is the user the kernel runs as, and
// returns its connection, which serves the API once the client said hello.
// extra answers the methods outside the API.
func (s *Server) Accept(c net.Conn, user string, extra jsonrpc.Handler, opts jsonrpc.Options) (*Conn, error) {
	uid, err := peerUID(c)
	if err != nil {
		return nil, err
	}
	if uid != os.Getuid() {
		e := jsonrpc.NewError(jsonrpc.CodeDenied, ReasonPeerNotOwner,
			fmt.Sprintf("user %d cannot reach the kernel of user %d; local mode serves one user, and up1x serve serves many", uid, os.Getuid()))
		// The refusal is the one message the other user gets, before the
		// connection is closed; no method is read.
		if b, err := jcs.Marshal(map[string]any{"jsonrpc": "2.0", "id": nil, "error": e}); err == nil {
			_ = c.SetWriteDeadline(time.Now().Add(time.Second))
			_, _ = c.Write(append(b, '\n'))
		}
		return nil, e
	}
	return (&Conn{server: s, user: user, extra: extra}).on(c, c, opts), nil
}

// AcceptRemote returns the connection of a client that reached a server over
// the network with a token of p: what it sends is read from r, and w closes it.
func (s *Server) AcceptRemote(r io.Reader, w io.WriteCloser, p principal.Principal, extra jsonrpc.Handler, opts jsonrpc.Options) *Conn {
	return (&Conn{server: s, user: p.Name, agent: p.IsAgent(), remote: true, extra: extra}).on(r, w, opts)
}

func (c *Conn) on(r io.Reader, w io.WriteCloser, opts jsonrpc.Options) *Conn {
	opts.Handler, opts.Closer = jsonrpc.HandlerFunc(c.handle), w
	c.rpc = jsonrpc.New(r, w, opts)
	return c
}

// callerKey is the key of the Caller in the context of a method of the process.
type callerKey struct{}

// CallerOf returns who calls a method of the kernel process, and false before
// they said hello.
func CallerOf(ctx context.Context) (Caller, bool) {
	c, ok := ctx.Value(callerKey{}).(Caller)
	return c, ok
}

// ReasonSocketOnly refuses, over the network, a method that a server answers on
// its socket alone.
const ReasonSocketOnly = "SocketOnly"

// Serve serves the connection until it closes or ctx ends.
func (c *Conn) Serve(ctx context.Context) error { return c.rpc.Serve(ctx) }

func (c *Conn) handle(ctx context.Context, method string, params jsontext.Value) (any, error) {
	if method == MethodHello {
		return c.hello(params)
	}
	c.mu.Lock()
	caller := c.caller
	c.mu.Unlock()
	open := slices.Contains(c.server.OpenMethods, method)
	if caller == nil {
		if c.extra != nil && !c.remote && (!c.server.Serve || open) {
			return c.extra.Handle(ctx, method, params)
		}
		return nil, jsonrpc.NewError(jsonrpc.CodeInvalidRequest, "HelloFirst", "call "+MethodHello+" first")
	}
	switch method {
	case MethodGet, MethodList, MethodWatch, MethodApply, MethodApplyWorkspace, MethodRevert, MethodUpdateLock, MethodTrust, MethodDelete, MethodAdopt,
		MethodRun, MethodAnswer, MethodCancel, MethodDiscover, MethodSchema, MethodExplain, MethodFilesSchema, MethodExpand, MethodCheck, MethodSetSecretValue, MethodSudoRules, MethodBackup, MethodAudit:
		return c.server.Handle(ctx, *caller, method, params)
	}
	// On a server the other methods of the process are for owners, on its
	// socket.
	if !open {
		if err := c.server.mayCall(ctx, *caller, method); err != nil {
			return nil, wireError(err)
		}
		if c.remote {
			return nil, jsonrpc.NewError(jsonrpc.CodeDenied, ReasonSocketOnly, method+" is answered on the machine of the server only")
		}
	}
	if c.extra != nil {
		return c.extra.Handle(context.WithValue(ctx, callerKey{}, *caller), method, params)
	}
	return nil, jsonrpc.NewError(jsonrpc.CodeMethodNotFound, "", "method "+method+" not found")
}

func (c *Conn) hello(params jsontext.Value) (any, error) {
	var p HelloParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	surface, err := principal.ParseSurface(p.Surface)
	if err != nil || !slices.Contains(clientSurfaces, surface) {
		return nil, invalid("surface %q is not one a client comes through: cli, tui, web or mcp", p.Surface)
	}
	pr, err := principal.FromCaller(c.user, p.Markers, surface)
	if err != nil {
		return nil, invalid("%v", err)
	}
	if c.agent {
		pr = pr.AsAgent()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.caller != nil {
		return nil, invalid("%s was already called on this connection", MethodHello)
	}
	c.caller = &Caller{Principal: pr, Surface: surface, Notify: c.rpc.Notify}
	return Hello{Principal: pr.String(), Surface: string(surface), Server: c.server.Serve}, nil
}
