package daemon

import (
	"bufio"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/userconfig"
)

func TestAConnectionThatSendsNoBodyIsAnswered(t *testing.T) {
	const read = 100 * time.Millisecond
	taken := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/rpc", func(w http.ResponseWriter, _ *http.Request) { unauthorized(w) })
	// One that gives the body a time of its own, as a webhook does.
	mux.HandleFunc("/hooks/", func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(time.Minute))
		close(taken)
		if b, err := io.ReadAll(r.Body); err != nil || string(b) != "body" {
			t.Errorf("body = %q, %v", b, err)
		}
	})
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := httpServer(mux, read, 30*time.Second)
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()
	send := func(path, length string) (net.Conn, *bufio.Reader) {
		c, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		_ = c.SetDeadline(time.Now().Add(30 * time.Second))
		_, _ = io.WriteString(c, "POST "+path+" HTTP/1.1\r\nHost: x\r\nContent-Length: "+length+"\r\n\r\n")
		return c, bufio.NewReader(c)
	}
	c, r := send("/rpc", "1000")
	defer func() { _ = c.Close() }()
	b, err := io.ReadAll(r)
	if err != nil || !strings.HasPrefix(string(b), "HTTP/1.1 401") {
		t.Errorf("answer = %q, %v; want 401 and the connection closed", b, err)
	}
	hook, r := send("/hooks/x", "4")
	defer func() { _ = hook.Close() }()
	<-taken
	time.Sleep(2 * read)
	_, _ = io.WriteString(hook, "body")
	if line, err := r.ReadString('\n'); !strings.Contains(line, "200") {
		t.Errorf("answer to a body with a time of its own = %q, %v; want 200", line, err)
	}
}

func TestTheSudoCacheOfAServerHasNoOneOwner(t *testing.T) {
	for serve, want := range map[bool]string{false: "budi", true: ""} {
		k := &Kernel{owner: "budi", opts: Options{Serve: serve, Logger: slog.New(slog.DiscardHandler)}}
		got := k.privilege(&userconfig.Config{})()
		if got.Owner != want {
			t.Errorf("serve %t: the owner of the cache is %q, want %q", serve, got.Owner, want)
		}
		// The password that one person types for a Run is asked again for the next.
		if (got.Cache == 0) != serve {
			t.Errorf("serve %t: a password is kept for %s", serve, got.Cache)
		}
	}
}
