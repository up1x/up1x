package daemon

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/userconfig"
	"github.com/up1x/up1x/kernel/value"
)

const (
	// DefaultListen is where a server listens unless it is told otherwise.
	DefaultListen = "127.0.0.1:7315"
	// RPCPath is the path of the request that a client of a server upgrades to
	// the JSON-RPC of the socket.
	RPCPath = "/rpc"
	// RPCProtocol is the protocol that the request asks for.
	RPCProtocol = "up1x-jsonrpc/1"

	// maxHeader bounds the head of a request, and headerTime how long one may
	// take to arrive, the TLS handshake included.
	maxHeader  = 16 << 10
	headerTime = 10 * time.Second
	// answerTime bounds a request with its body and its answer. A webhook gives
	// its body a time of its own, and then as long to be taken.
	answerTime = 3 * headerTime

	// DefaultTokenAge is how long a token lasts unless it is told otherwise.
	DefaultTokenAge = 90 * 24 * time.Hour
	// tokenPrefix starts every token, so that one is known for what it is.
	tokenPrefix = "up1x_"
)

// The methods that manage the tokens of a server, on its socket alone.
const (
	// MethodCreateToken makes a token, and returns a NewToken.
	MethodCreateToken = "kernel/createToken"
	// MethodTokens returns a TokenList.
	MethodTokens = "kernel/tokens"
	// MethodRevokeToken revokes a token, and ends the connections made with it.
	MethodRevokeToken = "kernel/revokeToken"
)

// Reasons that refuse a call about the tokens of a server.
const (
	// ReasonAgentTokens refuses an agent, which never manages tokens.
	ReasonAgentTokens = "AgentCannotManageTokens"
	// ReasonNotAServer refuses a local kernel, which has none.
	ReasonNotAServer = "NotAServer"
)

// CreateTokenParams are the params of MethodCreateToken.
type CreateTokenParams struct {
	// Principal is who calls with the token: user:<name> or agent:<user>.
	Principal string `json:"principal"`
	// Expires is how long the token lasts, as a duration such as 720h;
	// DefaultTokenAge when empty.
	Expires string `json:"expires,omitzero"`
}

// TokenInfo is a token as it is listed.
type TokenInfo struct {
	ID        string    `json:"id"`
	Principal string    `json:"principal"`
	Created   time.Time `json:"created"`
	Expires   time.Time `json:"expires"`
}

// NewToken is a token just made. Token is told this once: the store keeps only
// its digest.
type NewToken struct {
	TokenInfo
	Token string `json:"token"`
}

// TokenList is the result of MethodTokens.
type TokenList struct {
	Tokens []TokenInfo `json:"tokens"`
}

// RevokeTokenParams are the params of MethodRevokeToken.
type RevokeTokenParams struct {
	ID string `json:"id"`
}

// ListenOptions say where a server listens on the network.
type ListenOptions struct {
	// Addr is the address, as host:port.
	Addr string
	// CertFile and KeyFile are the certificate and its key, in PEM. Without
	// them only an address of this machine is listened on, without TLS.
	CertFile, KeyFile string
}

// listen listens as o says. Without a certificate the address has to be one of
// this machine, as what is sent, tokens among it, is then in the clear.
func (o ListenOptions) listen(ctx context.Context) (net.Listener, error) {
	host, _, err := net.SplitHostPort(o.Addr)
	if err != nil {
		return nil, fmt.Errorf("listen on %q: %w; write it as host:port", o.Addr, err)
	}
	if (o.CertFile == "") != (o.KeyFile == "") {
		return nil, errors.New("--tls-cert and --tls-key go together")
	}
	const noTLS = "without --tls-cert and --tls-key a server listens on a loopback address only, such as " + DefaultListen
	if o.CertFile == "" && !userconfig.Loopback(host) {
		return nil, fmt.Errorf("listen on %s: %s", o.Addr, noTLS)
	}
	var cfg *tls.Config
	if o.CertFile != "" {
		cert, err := tls.LoadX509KeyPair(o.CertFile, o.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("read the certificate: %w", err)
		}
		cfg = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}}
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", o.Addr)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", o.Addr, err)
	}
	if cfg != nil {
		return tls.NewListener(ln, cfg), nil
	}
	// A name such as localhost stands for what the system says.
	if a, ok := ln.Addr().(*net.TCPAddr); !ok || !a.IP.IsLoopback() {
		_ = ln.Close()
		return nil, fmt.Errorf("listen on %s, which is %s: %s", o.Addr, ln.Addr(), noTLS)
	}
	return ln, nil
}

// remotes are the connections over the network, by the id of their token.
type remotes struct {
	mu    sync.Mutex
	conns map[string]map[*remote]bool
	// open counts those that a request was upgraded to.
	open sync.WaitGroup
}

// remote is one connection over the network, which cut ends at once.
type remote struct{ cut func() }

func (r *remotes) add(id string, c *remote) (remove func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.conns == nil {
		r.conns = map[string]map[*remote]bool{}
	}
	if r.conns[id] == nil {
		r.conns[id] = map[*remote]bool{}
	}
	r.conns[id][c] = true
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if delete(r.conns[id], c); len(r.conns[id]) == 0 {
			delete(r.conns, id)
		}
	}
}

// cut ends the connections made with the token id.
func (r *remotes) cut(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for c := range r.conns[id] {
		c.cut()
	}
}

// serveNetwork answers what comes in on ln until ctx ends.
func (k *Kernel) serveNetwork(ctx context.Context, ln net.Listener) {
	srv := httpServer(k.network(ctx), headerTime, answerTime)
	srv.ErrorLog = slog.NewLogLogger(k.opts.Logger.Handler(), slog.LevelDebug)
	closed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(closed)
		grace, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if srv.Shutdown(grace) != nil {
			_ = srv.Close()
		}
	})
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) && ctx.Err() == nil {
		k.opts.Logger.ErrorContext(ctx, "the network listener stopped", "err", err)
		k.halt()
	}
	if !stop() {
		<-closed
	}
	// The connections that were taken over end with ctx.
	k.remotes.open.Wait()
}

// httpServer returns the server of h, to which a request has to arrive within
// read, its body included unless h gives that another time, and which has to have
// sent its answer within answer. A connection that h takes over sets its own.
func httpServer(h http.Handler, read, answer time.Duration) *http.Server {
	srv := &http.Server{Handler: h, ReadTimeout: read, WriteTimeout: answer, IdleTimeout: time.Minute, MaxHeaderBytes: maxHeader}
	srv.Protocols = new(http.Protocols)
	// An upgrade needs a connection of its own.
	srv.Protocols.SetHTTP1(true)
	return srv
}

// network returns what answers the requests over the network, whose
// connections end with ctx.
func (k *Kernel) network(ctx context.Context) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(RPCPath, func(w http.ResponseWriter, r *http.Request) { k.upgrade(ctx, w, r) })
	mux.HandleFunc(run.HooksPath, func(w http.ResponseWriter, r *http.Request) {
		if k.executor.Draining() {
			// What comes of it would only wait for the next server, which the
			// sender may send it to again.
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}
		k.invoker.ServeWebhook(ctx, w, r)
	})
	return mux
}

// upgrade turns the request r of a client with a token into its connection to
// the API. Whoever has none learns nothing.
func (k *Kernel) upgrade(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	hash, ok := bearer(r)
	if !ok {
		unauthorized(w)
		return
	}
	t, err := k.store.TokenByHash(r.Context(), hash)
	if errors.Is(err, store.ErrNotFound) {
		unauthorized(w)
		return
	}
	var p principal.Principal
	if err == nil {
		p, err = principal.Parse(t.Principal)
	}
	if err != nil {
		k.opts.Logger.ErrorContext(ctx, "read a token", "err", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	if r.Method != http.MethodGet || !strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade") || r.Header.Get("Upgrade") != RPCProtocol {
		w.Header().Set("Upgrade", RPCProtocol)
		http.Error(w, "this address answers an upgrade to "+RPCProtocol+"; use up1x --context", http.StatusUpgradeRequired)
		return
	}
	k.remotes.open.Add(1)
	defer k.remotes.open.Done()
	nc, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		k.opts.Logger.ErrorContext(ctx, "take over a connection", "err", err)
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cut := func() {
		cancel()
		_ = nc.Close()
	}
	defer cut()
	defer k.remotes.add(t.ID, &remote{cut: cut})()
	// Whoever revokes the token from here on ends this connection; one revoked
	// just before is not there any more.
	if _, err := k.store.TokenByHash(ctx, hash); err != nil {
		return
	}
	expiry := time.AfterFunc(time.Until(t.Expires), cut)
	defer expiry.Stop()
	if err := nc.SetDeadline(time.Time{}); err != nil {
		return
	}
	if _, err := io.WriteString(nc, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: "+RPCProtocol+"\r\n\r\n"); err != nil {
		return
	}
	defer k.client()()
	conn := k.api.AcceptRemote(buf, nc, p, jsonrpc.HandlerFunc(k.handle), jsonrpc.Options{Logger: k.opts.Logger})
	if err := conn.Serve(ctx); err != nil {
		k.opts.Logger.DebugContext(ctx, "remote connection ended", "token", t.ID, "err", err)
	}
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
}

// bearer returns the digest of the token that r carries, and false without one.
func bearer(r *http.Request) ([]byte, bool) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || !strings.HasPrefix(token, tokenPrefix) {
		return nil, false
	}
	sum := sha256.Sum256([]byte(token))
	return sum[:], true
}

// client counts a client until the function it returns is called.
func (k *Kernel) client() (gone func()) {
	k.mu.Lock()
	k.clients++
	k.mu.Unlock()
	return func() {
		k.mu.Lock()
		k.clients--
		k.lastSeen = time.Now()
		k.mu.Unlock()
	}
}

// manageTokens answers the methods about tokens, for a person who owns the
// server.
func (k *Kernel) manageTokens(ctx context.Context, method string, params jsontext.Value) (any, error) {
	if !k.opts.Serve {
		return nil, jsonrpc.NewError(jsonrpc.CodeInvalidRequest, ReasonNotAServer, "this kernel is no server, so it has no tokens; run up1x serve")
	}
	c, ok := api.CallerOf(ctx)
	if !ok || c.Principal.IsAgent() {
		return nil, jsonrpc.NewError(jsonrpc.CodeDenied, ReasonAgentTokens, "an agent never manages the tokens of a server; ask its owner")
	}
	by := store.AuditEntry{Principal: c.Principal.String(), Surface: string(c.Surface)}
	switch method {
	case MethodCreateToken:
		var p CreateTokenParams
		if err := value.Unmarshal(params, &p); err != nil {
			return nil, invalidParams("%v", err)
		}
		return k.createToken(ctx, p, by)
	case MethodRevokeToken:
		var p RevokeTokenParams
		if err := value.Unmarshal(params, &p); err != nil {
			return nil, invalidParams("%v", err)
		}
		err := k.store.RevokeToken(ctx, p.ID, by)
		if errors.Is(err, store.ErrNotFound) {
			return nil, jsonrpc.NewError(jsonrpc.CodeNotFound, "NotFound", err.Error())
		}
		if err != nil {
			return nil, err
		}
		k.remotes.cut(p.ID)
		return struct{}{}, nil
	}
	list, err := k.store.Tokens(ctx)
	out := TokenList{Tokens: []TokenInfo{}}
	for _, t := range list {
		out.Tokens = append(out.Tokens, infoOf(t))
	}
	return out, err
}

func (k *Kernel) createToken(ctx context.Context, p CreateTokenParams, by store.AuditEntry) (any, error) {
	who, err := principal.Parse(p.Principal)
	if err != nil {
		return nil, invalidParams("a token is one of user:<name> or agent:<user>: %v", err)
	}
	age := DefaultTokenAge
	if p.Expires != "" {
		if age, err = time.ParseDuration(p.Expires); err != nil || age <= 0 {
			return nil, invalidParams("a token lasts a duration such as 720h, not %q", p.Expires)
		}
	}
	now := time.Now()
	expires := now.Add(age)
	if last := time.Unix(0, math.MaxInt64); expires.After(last) {
		return nil, invalidParams("a token lasts until the year %d at most; ask for less than %s", last.UTC().Year(), p.Expires)
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("make a token: %w", err)
	}
	token := tokenPrefix + base64.RawURLEncoding.EncodeToString(raw)
	hash := sha256.Sum256([]byte(token))
	t := store.Token{ID: ids.New(), Principal: who.String(), Created: now, Expires: expires}
	if err := k.store.CreateToken(ctx, t, hash[:], by); err != nil {
		return nil, err
	}
	return NewToken{TokenInfo: infoOf(t), Token: token}, nil
}

func infoOf(t store.Token) TokenInfo {
	return TokenInfo{ID: t.ID, Principal: t.Principal, Created: t.Created.UTC(), Expires: t.Expires.UTC()}
}

func invalidParams(format string, args ...any) error {
	return jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams", fmt.Sprintf(format, args...))
}
