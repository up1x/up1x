package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// identityAgent serves one private key to ssh from memory, as an agent on
// a socket that only the user of the plugin can open. The key is never
// written to disk; only its public half is, for IdentityFile, so that ssh
// offers that key alone.
type identityAgent struct {
	dir    string
	socket string
	public string
	ln     net.Listener
	conns  sync.WaitGroup
	mu     sync.Mutex
	open   []net.Conn
}

// errKeyHasPassphrase refuses a key that needs a passphrase.
var errKeyHasPassphrase = errors.New("the key has a passphrase, which up1x cannot give it")

// serveIdentity starts an agent for the private key pem. Stop ends it and
// removes its folder.
func serveIdentity(ctx context.Context, pem string) (*identityAgent, error) {
	raw, err := ssh.ParseRawPrivateKey([]byte(pem))
	if _, ok := errors.AsType[*ssh.PassphraseMissingError](err); ok {
		return nil, errKeyHasPassphrase
	}
	if err != nil {
		return nil, errors.New("it is not a private key that ssh can use")
	}
	signer, err := ssh.NewSignerFromKey(raw)
	if err != nil {
		return nil, errors.New("it is not a private key that ssh can use")
	}
	keys := agent.NewKeyring()
	if err := keys.Add(agent.AddedKey{PrivateKey: raw}); err != nil {
		return nil, err
	}
	dir, err := agentDir()
	if err != nil {
		return nil, err
	}
	a := &identityAgent{dir: dir, socket: filepath.Join(dir, "agent"), public: filepath.Join(dir, "identity.pub")}
	if err := os.WriteFile(a.public, ssh.MarshalAuthorizedKey(signer.PublicKey()), 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", a.socket)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	if err := os.Chmod(a.socket, 0o600); err != nil {
		_ = ln.Close()
		_ = os.RemoveAll(dir)
		return nil, err
	}
	a.ln = ln
	a.conns.Go(func() { a.serve(keys) })
	return a, nil
}

func (a *identityAgent) serve(keys agent.Agent) {
	for {
		c, err := a.ln.Accept()
		if err != nil {
			return
		}
		a.mu.Lock()
		a.open = append(a.open, c)
		a.mu.Unlock()
		a.conns.Go(func() {
			_ = agent.ServeAgent(keys, c)
			_ = c.Close()
		})
	}
}

// Stop ends the agent and removes its socket and folder.
func (a *identityAgent) Stop() {
	_ = a.ln.Close()
	a.mu.Lock()
	for _, c := range a.open {
		_ = c.Close()
	}
	a.mu.Unlock()
	a.conns.Wait()
	_ = os.RemoveAll(a.dir)
}

// agentDir makes a folder that only the user of the plugin can open, in
// TMPDIR, or in /tmp when the path of a socket there would be too long.
func agentDir() (string, error) {
	parent := os.TempDir()
	// The path of a socket has at most 104 bytes on macOS.
	if len(parent) > 60 {
		parent = "/tmp"
	}
	return os.MkdirTemp(parent, "up1x-ssh-")
}
