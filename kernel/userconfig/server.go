package userconfig

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"path/filepath"
	"slices"
)

// Context is a server that the user reaches from this machine.
type Context struct {
	// Name is the name of the context.
	Name string
	// URL is the address of the server, and CAFile the certificates that its own
	// is checked by; empty means those of the system.
	URL, CAFile string
}

// Serve are the settings of the servers of the user on this machine.
type Serve struct {
	// Listen is the address, and TLSCert and TLSKey the files of the certificate
	// and its key.
	Listen  string `json:"listen"`
	TLSCert string `json:"tlsCert"`
	TLSKey  string `json:"tlsKey"`
}

// Loopback reports whether host is an address of this machine alone: a loopback
// IP address, or localhost.
func Loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

// CheckURL returns an error unless s is the address of a server: https, or http
// for one of this machine, as a token goes there.
func CheckURL(s string) error {
	u, err := url.Parse(s)
	if err != nil {
		return fmt.Errorf("the address of a server: %w", err)
	}
	switch {
	case u.Scheme != "https" && u.Scheme != "http" || u.Hostname() == "" || u.Opaque != "":
		return fmt.Errorf("%q is no address of a server; write it as https://<host>[:<port>]", s)
	case u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/"):
		return fmt.Errorf("the address of a server is https://<host>[:<port>] alone, not %q", u.Redacted())
	case u.Scheme == "http" && !Loopback(u.Hostname()):
		return fmt.Errorf("%q would send the token in the clear; use https, as http is for a loopback address only", s)
	}
	return nil
}

// ContextNamed returns the context named name.
func (c *Config) ContextNamed(name string) (Context, error) {
	i := slices.IndexFunc(c.Contexts, func(x Context) bool { return x.Name == name })
	if i < 0 {
		return Context{}, fmt.Errorf("no context is named %q; add it to contexts in %s of your up1x folder, ~/.up1x unless %s says otherwise", name, configFile, EnvHome)
	}
	return c.Contexts[i], nil
}

// absolute returns an error unless p is empty or an absolute path.
func absolute(p string) error {
	if p != "" && !filepath.IsAbs(p) {
		return errors.New("must be an absolute path")
	}
	return nil
}
