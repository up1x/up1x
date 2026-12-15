package main

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/up1x/up1x/sdk"
)

// remote is a Host with ssh: another machine, reached with the ssh program
// of the system.
type remote struct {
	// name is the Host, as host/<name>.
	name    string
	address string
	user    string
	// port is 0 when the configuration of ssh says.
	port     int
	identity *sdk.SecretRef
	// method is sudo or doas, and becomeUser the user it runs programs
	// as.
	method     string
	becomeUser string
	nopasswd   bool
	password   bool
}

var (
	// addressPattern keeps an address from reading as an option of ssh,
	// or as more than one word.
	addressPattern = regexp.MustCompile(`^[A-Za-z0-9_.:%][A-Za-z0-9_.:%-]{0,252}$`)
	userPattern    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)
)

// hostOf returns the machine that the Host o stands for: nil for
// host/local, this machine, or the remote one its ssh names. It refuses a
// Host that cannot be used, before anything runs.
func hostOf(o sdk.Object) (*remote, error) {
	name := o.Name()
	sshSpec, hasSSH := o.Spec["ssh"].(map[string]any)
	switch {
	case !hasSSH && name == "local":
		return nil, nil
	case !hasSSH:
		return nil, invalid("UnsupportedHost", "host/"+name+" has no ssh; only host/local runs programs on this machine")
	case name == "local":
		return nil, invalid("InvalidHost", "host/local is the machine of the kernel and cannot have ssh; name the other machine another Host")
	}
	h := &remote{name: "host/" + name, method: "sudo", becomeUser: "root"}
	bad := func(why string) error { return invalid("InvalidHost", "host/"+name+": "+why) }
	h.address, _ = sshSpec["address"].(string)
	if !addressPattern.MatchString(h.address) {
		return nil, bad(fmt.Sprintf("ssh.address %q is not a host name or an IP address", h.address))
	}
	if u, ok := sshSpec["user"]; ok {
		h.user, _ = u.(string)
		if !userPattern.MatchString(h.user) {
			return nil, bad(fmt.Sprintf("ssh.user %q is not a user name", h.user))
		}
	}
	if p, ok := sshSpec["port"]; ok {
		n, _ := p.(json.Number)
		port, err := n.Int64()
		if err != nil || port < 1 || port > 65535 {
			return nil, bad(fmt.Sprintf("ssh.port %v is not a port", p))
		}
		h.port = int(port)
	}
	if id, ok := sshSpec["identity"]; ok {
		ref, ok := sdk.SecretRefOf(id)
		if !ok {
			return nil, bad("ssh.identity is not a reference {secret, key}")
		}
		h.identity = &ref
	}
	if err := h.readBecome(o.Spec["become"], bad); err != nil {
		return nil, err
	}
	return h, nil
}

func (h *remote) readBecome(v any, bad func(string) error) error {
	if v == nil {
		return nil
	}
	b, ok := v.(map[string]any)
	if !ok {
		return bad("become is not an object")
	}
	if m, ok := b["method"]; ok {
		h.method, _ = m.(string)
		if h.method != "sudo" && h.method != "doas" {
			return bad(fmt.Sprintf("become.method %v is neither sudo nor doas", m))
		}
	}
	if u, ok := b["user"]; ok {
		h.becomeUser, _ = u.(string)
		if !userPattern.MatchString(h.becomeUser) {
			return bad(fmt.Sprintf("become.user %q is not a user name", h.becomeUser))
		}
	}
	h.nopasswd = b["nopasswd"] == true
	_, h.password = b["password"]
	if why := doasProblem(b); why != "" {
		return bad(why)
	}
	return nil
}

// doasProblem says why become, the become of a Host, cannot be used with
// doas, or returns "".
func doasProblem(become map[string]any) string {
	_, password := become["password"]
	if become["method"] != "doas" || (become["nopasswd"] == true && !password) {
		return ""
	}
	return "doas cannot read a password from its standard input, so become.method doas needs become.nopasswd true and no become.password, with a rule permit nopass in doas.conf"
}

// hostValidate refuses, as it is applied, a Host whose become cannot work.
func hostValidate(_ context.Context, o sdk.Object, _ []sdk.ValidateRef) ([]sdk.Problem, error) {
	b, _ := o.Spec["become"].(map[string]any)
	if why := doasProblem(b); why != "" {
		return []sdk.Problem{{Field: "/spec/become", Message: why}}, nil
	}
	return nil, nil
}

// sshArgs returns the arguments of ssh that run command on h, with the key
// that agent serves, if any. The options keep ssh from asking anything,
// from trusting or adding a host key it does not know, and from passing
// on the agent or forwarding ports. The address comes after --, so that
// it is never read as an option.
func (h *remote) sshArgs(agent *identityAgent, command string) []string {
	args := []string{
		"-T", "-x", "-a",
		"-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=yes",
		"-o", "UpdateHostKeys=no",
		"-o", "CheckHostIP=no",
		"-o", "ForwardAgent=no",
		"-o", "ClearAllForwardings=yes",
		"-o", "PermitLocalCommand=no",
		"-o", "ControlMaster=no",
		"-o", "ConnectTimeout=30",
	}
	if agent != nil {
		args = append(args, "-o", "IdentityAgent="+agent.socket, "-o", "IdentitiesOnly=yes", "-o", "IdentityFile="+agent.public)
	}
	if h.user != "" {
		args = append(args, "-l", h.user)
	}
	if h.port != 0 {
		args = append(args, "-p", fmt.Sprint(h.port))
	}
	return append(args, "--", h.address, command)
}

// at names the account of h for messages.
func (h *remote) at() string {
	if h.user == "" {
		return h.address
	}
	return h.user + "@" + h.address
}
