package principal

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Type is the type of an origin principal.
type Type string

// Types of an origin principal.
const (
	TypeUser  Type = "user"
	TypeAgent Type = "agent"
)

// Kernel is the createdBy of a Run that the kernel created.
const Kernel = "kernel"

// OwnerGroup is the built-in group that holds the owner.
const OwnerGroup = "owner"

// Principal is an origin principal: a user, or an agent acting as a user.
type Principal struct {
	Type Type
	// Name is the name of the user, also for an agent.
	Name string
}

// User returns the principal user:<name>.
func User(name string) Principal { return Principal{Type: TypeUser, Name: name} }

// Agent returns the principal agent:<user>.
func Agent(user string) Principal { return Principal{Type: TypeAgent, Name: user} }

// String returns the principal as user:<name> or agent:<user>.
func (p Principal) String() string { return string(p.Type) + ":" + p.Name }

// IsAgent reports whether the principal is an agent.
func (p Principal) IsAgent() bool { return p.Type == TypeAgent }

// AsAgent returns the same user as an agent.
func (p Principal) AsAgent() Principal { return Agent(p.Name) }

// ErrInvalid reports text that is not a principal, surface or createdBy.
var ErrInvalid = errors.New("invalid principal")

// Parse reads user:<name> or agent:<user>.
func Parse(s string) (Principal, error) {
	t, name, ok := strings.Cut(s, ":")
	if !ok || name == "" || (t != string(TypeUser) && t != string(TypeAgent)) {
		return Principal{}, fmt.Errorf("%w: %q is not user:<name> or agent:<user>", ErrInvalid, s)
	}
	return Principal{Type: Type(t), Name: name}, nil
}

// MarshalText writes the principal as text.
func (p Principal) MarshalText() ([]byte, error) { return []byte(p.String()), nil }

// UnmarshalText reads the principal from text.
func (p *Principal) UnmarshalText(b []byte) error {
	v, err := Parse(string(b))
	if err != nil {
		return err
	}
	*p = v
	return nil
}

// Surface is how a Run reached the kernel.
type Surface string

// Surfaces. The list is closed.
const (
	CLI          Surface = "cli"
	TUI          Surface = "tui"
	Web          Surface = "web"
	MCP          Surface = "mcp"
	Chat         Surface = "chat"
	Event        Surface = "event"
	Orchestrator Surface = "orchestrator"
	Controller   Surface = "controller"
)

// Surfaces lists every surface.
var Surfaces = []Surface{CLI, TUI, Web, MCP, Chat, Event, Orchestrator, Controller}

// ParseSurface checks that s is a surface.
func ParseSurface(s string) (Surface, error) {
	if !slices.Contains(Surfaces, Surface(s)) {
		return "", fmt.Errorf("%w: unknown surface %q", ErrInvalid, s)
	}
	return Surface(s), nil
}

// CreatedByPlugin returns the createdBy of a Run that the plugin name
// created.
func CreatedByPlugin(name string) string { return "plugin:" + name }

// CheckCreatedBy checks that s is a principal, kernel or plugin:<name>.
func CheckCreatedBy(s string) error {
	if s == Kernel {
		return nil
	}
	if name, ok := strings.CutPrefix(s, "plugin:"); ok && name != "" {
		return nil
	}
	_, err := Parse(s)
	return err
}

// FromCaller returns the principal of a direct caller: the operating system
// user user, who came in through surface with the agent markers markers
// found in its client's environment. The surface mcp or any marker makes
// the caller an agent.
func FromCaller(user string, markers []string, surface Surface) (Principal, error) {
	if _, err := ParseSurface(string(surface)); err != nil {
		return Principal{}, err
	}
	if user == "" {
		return Principal{}, fmt.Errorf("%w: empty user name", ErrInvalid)
	}
	if surface == MCP || len(markers) > 0 {
		return Agent(user), nil
	}
	return User(user), nil
}

// Derive returns the origin principal of a Run that the kernel derives from
// causes, nearest first: the principal of its parent Run, the one who
// applied the spec, the principal of the Run that changed an output. An agent
// anywhere among the causes makes the result an agent. With agentic, the Run
// is the child of an agentic Action and is always an agent's.
func Derive(agentic bool, causes ...Principal) (Principal, error) {
	if len(causes) == 0 {
		return Principal{}, fmt.Errorf("%w: no cause", ErrInvalid)
	}
	p := causes[0]
	if agentic || slices.ContainsFunc(causes, Principal.IsAgent) {
		p = p.AsAgent()
	}
	return p, nil
}

// CEL is the variable principal of a Policy expression.
type CEL struct {
	Name    string   `json:"name"`
	Type    string   `json:"type"`
	Groups  []string `json:"groups"`
	Surface string   `json:"surface"`
}

// ForCEL returns the variable principal for p coming through surface. owner
// is the name of the owner, and groups are the local groups of the Project,
// whose members are written user:<name>. The owner, and an agent acting as
// the owner, is in the group owner.
func ForCEL(p Principal, surface Surface, owner string, groups map[string][]string) CEL {
	gs := Groups(p, owner, groups)
	return CEL{Name: p.Name, Type: string(p.Type), Groups: gs, Surface: string(surface)}
}

// Groups returns the sorted names of the groups p is in.
func Groups(p Principal, owner string, groups map[string][]string) []string {
	gs := []string{}
	if p.Name == owner {
		gs = append(gs, OwnerGroup)
	}
	user := User(p.Name).String()
	for g, members := range groups {
		if g != OwnerGroup && (slices.Contains(members, user) || slices.Contains(members, p.String())) {
			gs = append(gs, g)
		}
	}
	slices.Sort(gs)
	return gs
}
