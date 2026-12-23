package daemon_test

import (
	"bufio"
	"context"
	"encoding/json/jsontext"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/rbac"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
)

// server is the kernel of a server that runs in the test process.
type server struct {
	*ws
	url string
}

// serve starts the kernel of w as that of a server on a port of this machine.
func (w *ws) serve() *server {
	w.t.Helper()
	w.start(daemon.Options{Serve: true, Listen: &daemon.ListenOptions{Addr: "127.0.0.1:0"}})
	info, _, err := daemon.ReadInfo(w.loc.Dir)
	if err != nil || info.Address == "" {
		w.t.Fatalf("info = %+v (%v), want the address of the server", info, err)
	}
	return &server{ws: w, url: "http://" + info.Address}
}

// socket returns a connection to the socket of the server, which said hello with
// markers.
func (s *server) socket(markers ...string) *daemon.Client {
	s.t.Helper()
	c, err := s.connect("1.0.0")
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { _ = c.Close() })
	if err := c.Call(s.t.Context(), api.MethodHello, api.HelloParams{Surface: "cli", Markers: markers}, nil); err != nil {
		s.t.Fatal(err)
	}
	return c
}

func (s *server) token(who, expires string) daemon.NewToken {
	s.t.Helper()
	var t daemon.NewToken
	if err := s.socket().Call(s.t.Context(), daemon.MethodCreateToken, daemon.CreateTokenParams{Principal: who, Expires: expires}, &t); err != nil {
		s.t.Fatal(err)
	}
	return t
}

// remote connects with token over the network, without a hello.
func (s *server) remote(token string, h jsonrpc.Handler) (*daemon.Client, error) {
	c, err := daemon.ConnectRemote(s.t.Context(), daemon.RemoteOptions{URL: s.url, Token: token, Handler: h})
	if err == nil {
		s.t.Cleanup(func() { _ = c.Close() })
	}
	return c, err
}

// as is remote that said hello, with a token made for who.
func (s *server) as(who string) (*daemon.Client, api.Hello) {
	s.t.Helper()
	c, err := s.remote(s.token(who, "").Token, nil)
	if err != nil {
		s.t.Fatal(err)
	}
	var h api.Hello
	if err := c.Call(s.t.Context(), api.MethodHello, api.HelloParams{Surface: "cli"}, &h); err != nil {
		s.t.Fatal(err)
	}
	return c, h
}

func reasonOf(err error) string {
	if je, ok := errors.AsType[*jsonrpc.Error](err); ok {
		return je.Reason()
	}
	return ""
}

// me is the user who runs the tests, and so the server.
func me(t *testing.T) string {
	t.Helper()
	name, err := principal.Owner(true)
	if err != nil {
		t.Fatal(err)
	}
	return name
}

func TestAServerWithoutACertificateListensOnThisMachineOnly(t *testing.T) {
	w := newWS(t)
	cert, key := kerneltest.Certificate(t)
	for name, o := range map[string]daemon.ListenOptions{
		"every address":          {Addr: ":0"},
		"every IPv4 address":     {Addr: "0.0.0.0:0"},
		"another address":        {Addr: "192.0.2.1:7315"},
		"a name":                 {Addr: "example.com:7315"},
		"no port":                {Addr: "127.0.0.1"},
		"a certificate alone":    {Addr: "127.0.0.1:0", CertFile: cert},
		"a key alone":            {Addr: "127.0.0.1:0", KeyFile: key},
		"a certificate not read": {Addr: "127.0.0.1:0", CertFile: key, KeyFile: cert},
	} {
		err := daemon.Run(t.Context(), daemon.Options{Dir: w.dir, Entry: "up1x.yaml", Version: "1.0.0", Program: kerneltest.Self(), Serve: true, Listen: &o})
		if err == nil {
			t.Errorf("%s: the server starts", name)
		}
	}
	// It did not touch the store, which stays that of a local kernel.
	if _, err := os.Stat(w.loc.Database()); err == nil {
		t.Error("a server that cannot listen made a store")
	}
	w.start(daemon.Options{})
}

func TestARequestWithoutAValidTokenLearnsNothing(t *testing.T) {
	s := newWS(t).serve()
	revoked := s.token("user:budi", "")
	if err := s.socket().Call(t.Context(), daemon.MethodRevokeToken, daemon.RevokeTokenParams{ID: revoked.ID}, nil); err != nil {
		t.Fatal(err)
	}
	expired := s.token("user:budi", "1ms")
	time.Sleep(5 * time.Millisecond)
	good := s.token("user:budi", "")
	bodies := map[string]bool{}
	for name, auth := range map[string]string{
		"none": "", "empty": "Bearer ", "wrong": "Bearer " + good.Token + "x", "its id": "Bearer " + good.ID, "no scheme": good.Token,
		"basic": "Basic " + good.Token, "revoked": "Bearer " + revoked.Token, "expired": "Bearer " + expired.Token,
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, s.url+daemon.RPCPath, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", auth)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", daemon.RPCProtocol)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s = %s, want 401", name, resp.Status)
		}
		bodies[string(body)] = true
	}
	if len(bodies) != 1 || !bodies["Unauthorized\n"] {
		t.Errorf("bodies = %v, want the same for each", bodies)
	}
	if _, err := s.remote(revoked.Token, nil); !errors.Is(err, daemon.ErrToken) {
		t.Errorf("connect with a revoked token = %v, want ErrToken", err)
	}
	// A token is not kept, nor told again.
	var list daemon.TokenList
	if err := s.socket().Call(t.Context(), daemon.MethodTokens, nil, &list); err != nil || len(list.Tokens) != 2 {
		t.Errorf("tokens = %+v (%v), want the two left", list, err)
	}
	files, err := filepath.Glob(filepath.Join(s.loc.Dir, "*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if data, err := os.ReadFile(name); err == nil && strings.Contains(string(data), strings.TrimPrefix(good.Token, "up1x_")) {
			t.Errorf("%s holds the token", name)
		}
	}
}

func TestARevokedOrExpiredTokenEndsItsConnections(t *testing.T) {
	s := newWS(t).serve()
	for how, end := range map[string]func(daemon.NewToken){
		"revoked": func(tk daemon.NewToken) {
			if err := s.socket().Call(t.Context(), daemon.MethodRevokeToken, daemon.RevokeTokenParams{ID: tk.ID}, nil); err != nil {
				t.Fatal(err)
			}
		},
		"expired": func(daemon.NewToken) {},
	} {
		expires := ""
		if how == "expired" {
			expires = "1s"
		}
		tk, other := s.token("user:"+me(t), expires), s.token("user:"+me(t), "")
		c, err := s.remote(tk.Token, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Call(t.Context(), api.MethodHello, api.HelloParams{Surface: "cli"}, nil); err != nil {
			t.Fatal(err)
		}
		stays, err := s.remote(other.Token, nil)
		if err != nil {
			t.Fatal(err)
		}
		end(tk)
		select {
		case <-c.Done():
		case <-time.After(30 * time.Second):
			t.Fatalf("%s: the connection goes on", how)
		}
		if err := c.Call(t.Context(), daemon.MethodStatus, nil, nil); err == nil {
			t.Errorf("%s: a call is answered after it", how)
		}
		if _, err := s.remote(tk.Token, nil); !errors.Is(err, daemon.ErrToken) {
			t.Errorf("%s: another connection = %v, want ErrToken", how, err)
		}
		// Another token of the same user is not touched.
		if err := stays.Call(t.Context(), api.MethodHello, api.HelloParams{Surface: "cli"}, nil); err != nil {
			t.Errorf("%s: the connection of another token: %v", how, err)
		}
	}
}

func TestATokenRevokedAfterABackupStaysRevokedInTheStoreRestored(t *testing.T) {
	w := newWS(t)
	backup := filepath.Join(t.TempDir(), "backup.db")
	hash := []byte("the hash of a token")
	w.withStore(func(s *store.Store) {
		if err := s.MarkServer(t.Context()); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		if err := s.CreateToken(t.Context(), store.Token{ID: "t1", Principal: "user:budi", Created: now, Expires: now.Add(time.Hour)}, hash, store.AuditEntry{Principal: "user:siti", Surface: "cli"}); err != nil {
			t.Fatal(err)
		}
		if err := s.Backup(t.Context(), backup, ""); err != nil {
			t.Fatal(err)
		}
		if err := s.RevokeToken(t.Context(), "t1", store.AuditEntry{Principal: "user:siti", Surface: "cli"}); err != nil {
			t.Fatal(err)
		}
	})
	for _, p := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(w.loc.Database() + p)
	}
	if _, err := daemon.Restore(t.Context(), w.loc, backup, daemon.RestoreOptions{Principal: "user:siti", Surface: "cli", Keyring: secret.NoKeyring{}}); err != nil {
		t.Fatal(err)
	}
	w.withStore(func(s *store.Store) {
		if _, err := s.TokenByHash(t.Context(), hash); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("the token of the backup: %v, want it gone", err)
		}
		if ok, err := s.OfServer(t.Context()); err != nil || !ok {
			t.Errorf("the store restored is that of a server: %t (%v), want it kept", ok, err)
		}
	})
}

func TestTokensAndTheProcessAreManagedOnTheSocketByAPerson(t *testing.T) {
	s := newWS(t).serve()
	owner, h := s.as("user:" + me(t))
	if !h.Server || h.Principal != "user:"+me(t) {
		t.Errorf("hello = %+v, want the server to say so", h)
	}
	var st daemon.Status
	if err := owner.Call(t.Context(), daemon.MethodStatus, nil, &st); err != nil || !st.Server || st.Workspace != s.loc.Workspace {
		t.Errorf("status = %+v (%v), want all of it for an owner", st, err)
	}
	calls := map[string]any{
		daemon.MethodCreateToken: daemon.CreateTokenParams{Principal: "user:eve"}, daemon.MethodTokens: nil,
		daemon.MethodRevokeToken: daemon.RevokeTokenParams{ID: "x"}, daemon.MethodShutdown: nil,
		daemon.MethodToolProblems: nil, daemon.MethodSecretProblems: nil,
	}
	for method, params := range calls {
		if err := owner.Call(t.Context(), method, params, nil); reasonOf(err) != api.ReasonSocketOnly {
			t.Errorf("%s of an owner over the network = %v, want %s", method, err, api.ReasonSocketOnly)
		}
	}
	// The user of the server is an owner, and their agent has no right at all.
	agent := s.socket("CLAUDECODE")
	for method, params := range calls {
		if err := agent.Call(t.Context(), method, params, nil); reasonOf(err) != rbac.ReasonForbidden {
			t.Errorf("%s of an agent on the socket = %v, want %s", method, err, rbac.ReasonForbidden)
		}
	}
	// The token of an agent makes an agent of whoever holds it.
	if _, h := s.as("agent:" + me(t)); h.Principal != "agent:"+me(t) {
		t.Errorf("hello with the token of an agent = %+v", h)
	}
	for _, who := range []string{"budi", "group:dev", "plugin:x", "user:"} {
		if err := s.socket().Call(t.Context(), daemon.MethodCreateToken, daemon.CreateTokenParams{Principal: who}, nil); err == nil {
			t.Errorf("a token for %q was made", who)
		}
	}
	// Before a hello the network answers nothing.
	c, err := s.remote(s.token("user:budi", "").Token, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Call(t.Context(), daemon.MethodStatus, nil, nil); reasonOf(err) != "HelloFirst" {
		t.Errorf("status before a hello over the network = %v, want HelloFirst", err)
	}
	if err := c.Call(t.Context(), api.MethodHello, api.HelloParams{Surface: "cli"}, nil); err != nil {
		t.Fatal(err)
	}
	st = daemon.Status{}
	if err := c.Call(t.Context(), daemon.MethodStatus, nil, &st); err != nil || st.Workspace != "" || st.PID != 0 || st.Version != "1.0.0" {
		t.Errorf("status of someone without a Role = %+v (%v), want its version only", st, err)
	}
}

func TestAnAgentWithTheRoleOwnerStillManagesNoTokens(t *testing.T) {
	w := newWS(t)
	w.write("up1x.yaml", files["up1x.yaml"]+"---\napiVersion: up1x.dev/v1alpha1\nkind: RoleBinding\nmetadata: { name: owners }\nspec: { role: owner, subjects: [\"agent:"+me(t)+"\"] }\n")
	w.apply()
	s := w.serve()
	for _, method := range []string{daemon.MethodCreateToken, daemon.MethodTokens, daemon.MethodRevokeToken} {
		if err := s.socket("CLAUDECODE").Call(t.Context(), method, map[string]any{}, nil); reasonOf(err) != daemon.ReasonAgentTokens {
			t.Errorf("%s of an agent = %v, want %s", method, err, daemon.ReasonAgentTokens)
		}
	}
}

func TestTheUserOfANewServerAppliesWithoutARoleBinding(t *testing.T) {
	s := newWS(t).serve()
	c := s.socket()
	if err := c.Call(t.Context(), api.MethodTrust, api.TrustParams{}, nil); err != nil {
		t.Fatalf("trust: %v", err)
	}
	if err := c.Call(t.Context(), api.MethodApplyWorkspace, api.ApplyWorkspaceParams{SaveOnly: true}, nil); err != nil {
		t.Fatalf("apply: %v", err)
	}
	other, _ := s.as("user:nobody-has-this-name")
	for _, method := range []string{api.MethodApplyWorkspace, api.MethodDiscover, api.MethodList} {
		if err := other.Call(t.Context(), method, map[string]any{"apiVersion": "dev.example.com/v1", "kind": "Host"}, nil); reasonOf(err) != rbac.ReasonForbidden && jsonrpc.CodeOf(err) != jsonrpc.CodeInvalidParams {
			t.Errorf("%s of a user without a RoleBinding = %v, want %s", method, err, rbac.ReasonForbidden)
		}
	}
}

func TestALocalKernelNeverOpensTheStoreOfAServer(t *testing.T) {
	w := newWS(t)
	w.withStore(func(s *store.Store) {
		if err := s.MarkServer(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
	err := daemon.Run(t.Context(), daemon.Options{Dir: w.dir, Entry: "up1x.yaml", Version: "1.0.0", Program: kerneltest.Self()})
	if !errors.Is(err, daemon.ErrServerStore) || !strings.Contains(err.Error(), "up1x serve") {
		t.Errorf("a local kernel = %v, want ErrServerStore that names up1x serve", err)
	}
	w.serve()
}

func TestNoRedirectOfAServerIsFollowed(t *testing.T) {
	var got atomic.Int32
	thief := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { got.Add(1) }))
	defer thief.Close()
	moved := httptest.NewServer(http.RedirectHandler(thief.URL+daemon.RPCPath, http.StatusTemporaryRedirect))
	defer moved.Close()
	_, err := daemon.ConnectRemote(t.Context(), daemon.RemoteOptions{URL: moved.URL, Token: "up1x_secret"})
	if err == nil || !strings.Contains(err.Error(), "redirect") || got.Load() != 0 {
		t.Errorf("connect = %v after %d requests to the other address, want it refused and none", err, got.Load())
	}
	for _, url := range []string{"http://example.com", "https://user:pass@example.com", "ftp://127.0.0.1", "https://example.com/path"} {
		if _, err := daemon.ConnectRemote(t.Context(), daemon.RemoteOptions{URL: url, Token: "up1x_secret"}); err == nil {
			t.Errorf("%s is taken for a server", url)
		}
	}
}

func TestAClientOfAServerChecksItsCertificate(t *testing.T) {
	w := newWS(t)
	cert, key := kerneltest.Certificate(t)
	w.start(daemon.Options{Serve: true, Listen: &daemon.ListenOptions{Addr: "127.0.0.1:0", CertFile: cert, KeyFile: key}})
	info, _, err := daemon.ReadInfo(w.loc.Dir)
	if err != nil {
		t.Fatal(err)
	}
	s := &server{ws: w, url: "https://" + info.Address}
	token := s.token("user:"+me(t), "").Token
	if _, err := s.remote(token, nil); err == nil {
		t.Error("the client takes a certificate that nobody it knows signed")
	}
	c, err := daemon.ConnectRemote(t.Context(), daemon.RemoteOptions{URL: s.url, CAFile: cert, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if err := c.Call(t.Context(), api.MethodHello, api.HelloParams{Surface: "cli"}, nil); err != nil {
		t.Error(err)
	}
}

func TestAWatchOverTheNetworkReceivesChanges(t *testing.T) {
	w := newWS(t)
	w.apply()
	s := w.serve()
	events := make(chan string, 100)
	h := jsonrpc.HandlerFunc(func(_ context.Context, method string, _ jsontext.Value) (any, error) {
		if method == api.MethodWatchEvent {
			events <- method
		}
		return nil, nil
	})
	c, err := s.remote(s.token("user:"+me(t), "").Token, h)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Call(t.Context(), api.MethodHello, api.HelloParams{Surface: "cli"}, nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		_ = c.Call(ctx, api.MethodWatch, api.WatchParams{APIVersion: "dev.example.com/v1", Kind: "Host"}, nil)
	}()
	local := s.socket()
	if err := local.Call(t.Context(), api.MethodTrust, api.TrustParams{}, nil); err != nil {
		t.Fatal(err)
	}
	// Each apply is another change, as the watch starts on its own time.
	w.await("a change to arrive", func() bool {
		w.write("up1x.yaml", entry+"---\napiVersion: dev.example.com/v1\nkind: Host\nmetadata: { name: web }\nspec: { image: v"+time.Now().Format("150405.000000")+" }\n")
		if err := local.Call(t.Context(), api.MethodApplyWorkspace, api.ApplyWorkspaceParams{SaveOnly: true}, nil); err != nil {
			t.Fatal(err)
		}
		return len(events) > 0
	})
}

func TestAHeadThatIsTooLongIsRefused(t *testing.T) {
	s := newWS(t).serve()
	nc, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", strings.TrimPrefix(s.url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = nc.Close() }()
	go func() {
		_, _ = io.WriteString(nc, "GET /rpc HTTP/1.1\r\nHost: x\r\nX-Long: "+strings.Repeat("a", 64<<10)+"\r\n\r\n")
	}()
	line, _ := bufio.NewReader(nc).ReadString('\n')
	if !strings.Contains(line, "431") {
		t.Errorf("answer = %q, want 431", line)
	}
}
