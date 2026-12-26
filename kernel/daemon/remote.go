package daemon

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/userconfig"
)

// ErrToken reports a server that does not take the token of the client.
var ErrToken = errors.New("the server does not take the token: it is wrong, expired or revoked")

// AwayError is wrapped by the error of ConnectRemote when the server did not answer, or a
// proxy did in its place: it may be there later, as one that restarts is.
type AwayError struct{ Err error }

func (e *AwayError) Error() string { return e.Err.Error() }

// Unwrap returns what went wrong.
func (e *AwayError) Unwrap() error { return e.Err }

// RemoteOptions configure ConnectRemote.
type RemoteOptions struct {
	// URL is the address of the server, and CAFile the certificates, in PEM,
	// that the one of the server is checked by; those of the system when empty.
	URL, CAFile string
	Token       string
	// Handler is that of ConnectOptions.
	Handler jsonrpc.Handler
}

// ConnectRemote returns a connection to the kernel of a server. The token goes to
// the address of o alone: no redirect is followed.
func ConnectRemote(ctx context.Context, o RemoteOptions) (*Client, error) {
	if err := userconfig.CheckURL(o.URL); err != nil {
		return nil, err
	}
	// The connection outlives ctx, which bounds only how long it takes to make.
	made, end := context.WithCancelCause(context.WithoutCancel(ctx))
	cancel := func() { end(nil) }
	stop := context.AfterFunc(ctx, func() { end(context.Cause(ctx)) })
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment, TLSHandshakeTimeout: headerTime, ResponseHeaderTimeout: headerTime, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
	tr.Protocols = new(http.Protocols)
	tr.Protocols.SetHTTP1(true)
	fail := func(err error) (*Client, error) {
		stop()
		cancel()
		tr.CloseIdleConnections()
		return nil, fmt.Errorf("reach the server at %s: %w", o.URL, err)
	}
	if o.CAFile != "" {
		pem, err := os.ReadFile(o.CAFile)
		if err != nil {
			return fail(err)
		}
		tr.TLSClientConfig.RootCAs = x509.NewCertPool()
		if !tr.TLSClientConfig.RootCAs.AppendCertsFromPEM(pem) {
			return fail(fmt.Errorf("%s holds no certificate in PEM", o.CAFile))
		}
	}
	req, err := http.NewRequestWithContext(made, http.MethodGet, strings.TrimSuffix(o.URL, "/")+RPCPath, http.NoBody)
	if err != nil {
		return fail(err)
	}
	req.Header.Set("Authorization", "Bearer "+o.Token)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", RPCProtocol)
	hc := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := hc.Do(req)
	if err != nil {
		return fail(&AwayError{err})
	}
	rw, ok := resp.Body.(io.ReadWriteCloser)
	if resp.StatusCode != http.StatusSwitchingProtocols || resp.Header.Get("Upgrade") != RPCProtocol || !ok {
		_ = resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusUnauthorized:
			return fail(ErrToken)
		case resp.StatusCode >= 300 && resp.StatusCode < 400:
			return fail(fmt.Errorf("it answers with a redirect (%s), which is not followed: the token is for that address alone", resp.Status))
		}
		return fail(&AwayError{fmt.Errorf("it is no up1x server: it answers %s", resp.Status)})
	}
	if !stop() {
		// ctx ended as the connection was made.
		_ = rw.Close()
		return fail(&AwayError{context.Cause(ctx)})
	}
	conn := jsonrpc.New(rw, rw, jsonrpc.Options{Closer: rw, Handler: o.Handler})
	c := &Client{Conn: conn, nc: rw, done: make(chan struct{})}
	go func() {
		defer close(c.done)
		defer cancel()
		_ = conn.Serve(context.WithoutCancel(ctx))
	}()
	return c, nil
}
