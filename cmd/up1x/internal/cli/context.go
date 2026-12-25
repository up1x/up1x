package cli

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/storeloc"
	"github.com/up1x/up1x/kernel/userconfig"
	"github.com/up1x/up1x/kernel/workspace"
)

const (
	// envContext names the context of a command, unless --context does, and
	// envToken holds the token for it, for a machine without a keyring.
	envContext = "UP1X_CONTEXT"
	envToken   = "UP1X_TOKEN"
)

// localCommands work on the files, the store or the kernel of this machine.
var localCommands = []string{"doctor", "store", "schema"}

// namedContext returns the context that --context or the environment names, or
// nil without one. It takes the place of a workspace on this machine, so naming
// one of these too leaves it open which is meant.
func namedContext(env *Env, f *flags, cfg *userconfig.Config) (*userconfig.Context, error) {
	name, from := f.context, "--context"
	if name == "" {
		name, from = env.getenv(envContext), envContext
	}
	if name == "" {
		return nil, nil
	}
	if f.dir != "" || f.file != "" || f.global {
		return nil, usage("%s names a server, whose workspace is there, so -C, -f and -g cannot be given with it", from)
	}
	x, err := cfg.ContextNamed(name)
	if err != nil {
		return nil, usage("%s: %v", from, err)
	}
	return &x, nil
}

// tokenItem returns the item of the keyring that holds the token of x. The
// address is part of it, so that a token never goes to another one that the
// name of the context stands for later.
func tokenItem(x userconfig.Context) (service, account string) {
	return "up1x.dev/context/" + x.Name, x.URL
}

func (e *Env) keyring() secret.Keyring {
	if e.Keyring != nil {
		return e.Keyring
	}
	return secret.SystemKeyring()
}

// tokenOf returns the token for x.
func (e *Env) tokenOf(x userconfig.Context) (string, error) {
	if t := e.getenv(envToken); t != "" {
		return t, nil
	}
	t, err := e.keyring().Get(tokenItem(x))
	if errors.Is(err, secret.ErrNotInKeyring) || errors.Is(err, secret.ErrNoKeyring) {
		return "", usage("no token for %s at %s is kept here; run up1x login %s, or set %s", x.Name, x.URL, x.Name, envToken)
	}
	return t, err
}

// dialRemote is dial of a server.
func (s *session) dialRemote(ctx context.Context, handler jsonrpc.Handler) (*daemon.Client, error) {
	token, err := s.env.tokenOf(*s.remote)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, daemon.StartTimeout)
	defer cancel()
	c, err := daemon.ConnectRemote(ctx, daemon.RemoteOptions{URL: s.remote.URL, CAFile: s.remote.CAFile, Token: token, Handler: handler})
	if errors.Is(err, daemon.ErrToken) {
		return nil, fmt.Errorf("%w; run up1x login %s", err, s.remote.Name)
	}
	return c, err
}

// tellServer says, before an apply through a context, which folder it applies.
func (s *session) tellServer(ctx context.Context) error {
	if s.remote == nil {
		return nil
	}
	var st daemon.Status
	if err := s.call(ctx, daemon.MethodStatus, nil, &st); err != nil {
		return err
	}
	where := "its folder"
	if st.Workspace != "" {
		where = "the folder " + st.Workspace
	}
	say(s.env.Stderr, "%s\n", msg(msgAppliesOnServer, where, s.remote.Name, s.remote.URL))
	return nil
}

// cmdLogin keeps the token of a server in the keyring, once the server took it.
func cmdLogin(ctx context.Context, env *Env, args []string) error {
	f, err := parseFlags("login", args)
	if err != nil {
		return err
	}
	if len(f.args) != 1 || f.context != "" {
		return usage("usage: up1x login <context>; it takes no --context")
	}
	cfg, err := readConfig()
	if err != nil {
		return err
	}
	x, err := cfg.ContextNamed(f.args[0])
	if err != nil {
		return usage("%v", err)
	}
	var b []byte
	defer func() { clear(b[:cap(b)]) }()
	if env.stdinTerminal() {
		say(env.Stderr, "%s", msg(msgTokenPrompt, x.Name, x.URL))
		b, err = env.readHidden()
		say(env.Stderr, "\n")
	} else if b, err = readAllClearing(env.Stdin); err == nil {
		b = trimLineEnd(b)
	}
	if err != nil {
		return err
	}
	token := string(b)
	if token == "" {
		return usage("the token is empty")
	}
	s := &session{env: &Env{Environ: append(append([]string{}, env.Environ...), envToken+"="+token)}, remote: &x, cfg: cfg, markers: principal.Markers(env.Environ)}
	defer s.close()
	if _, err := s.connect(ctx); err != nil {
		return err
	}
	service, account := tokenItem(x)
	if err := env.keyring().Set(service, account, token); err != nil {
		return fmt.Errorf("%w; set %s instead", err, envToken)
	}
	say(env.Stdout, "%s\n", msg(msgLoggedIn, x.Name, x.URL, s.principal))
	return nil
}

// cmdServeToken manages the tokens of the server of the workspace, through its
// socket.
func cmdServeToken(ctx context.Context, env *Env, args []string) error {
	f, err := parseFlags("serve token", args)
	if err != nil {
		return err
	}
	const how = "usage: up1x serve token create <user:name | agent:name> [--expires 90d], up1x serve token list, or up1x serve token revoke <id>"
	if len(f.args) == 0 {
		return usage(how)
	}
	if f.context != "" {
		return usage("up1x serve token works on the machine of the server alone, so --context cannot be given; run it there, in the folder of the workspace")
	}
	s, err := openServer(ctx, env, f)
	if err != nil {
		return err
	}
	defer s.close()
	switch sub, rest := f.args[0], f.args[1:]; {
	case sub == "create" && len(rest) == 1:
		var t daemon.NewToken
		p := daemon.CreateTokenParams{Principal: rest[0]}
		if f.expires > 0 {
			p.Expires = f.expires.String()
		}
		if err := s.call(ctx, daemon.MethodCreateToken, p, &t); err != nil {
			return err
		}
		if f.output != "" {
			return s.print(t, f.output)
		}
		// The token alone goes to stdout, so that it can be piped on.
		say(env.Stderr, "%s\n", msg(msgTokenMade, t.ID, t.Principal, t.Expires.Format(time.RFC3339)))
		say(env.Stdout, "%s\n", t.Token)
		return nil
	case sub == "list" && len(rest) == 0:
		var l daemon.TokenList
		if err := s.call(ctx, daemon.MethodTokens, nil, &l); err != nil {
			return err
		}
		if f.output != "" {
			return s.print(l, f.output)
		}
		rows := [][]string{{"ID", "PRINCIPAL", "CREATED", "EXPIRES"}}
		for _, t := range l.Tokens {
			rows = append(rows, []string{t.ID, t.Principal, t.Created.Format(time.RFC3339), t.Expires.Format(time.RFC3339)})
		}
		printRows(env.Stdout, rows)
		return nil
	case sub == "revoke" && len(rest) == 1 && f.output == "":
		if err := s.call(ctx, daemon.MethodRevokeToken, daemon.RevokeTokenParams{ID: rest[0]}, nil); err != nil {
			return err
		}
		say(env.Stdout, "%s\n", msg(msgTokenRevoked, rest[0]))
		return nil
	}
	return usage(how)
}

// openServer opens a session on the socket of the server of the workspace, which
// it never starts.
func openServer(ctx context.Context, env *Env, f *flags) (*session, error) {
	cfg, err := readConfig()
	if err != nil {
		return nil, err
	}
	if f.dir == "" {
		if f.dir, err = os.Getwd(); err != nil {
			return nil, err
		}
	}
	e, err := workspace.Find(workspace.Query{Dir: f.dir, File: f.file, Global: f.global})
	if err != nil {
		return nil, usage("%v", err)
	}
	s := &session{env: env, entry: e, cfg: cfg, markers: principal.Markers(env.Environ)}
	if s.loc, err = storeloc.Find(e.Dir); err != nil {
		return nil, err
	}
	if s.client, err = daemon.Dial(ctx, s.loc); err != nil {
		return nil, usage("the server of %s does not answer (%v); start it with up1x serve", e.Dir, err)
	}
	return s, s.hello(ctx, s.client)
}

var errTooLong = errors.New("that is longer than a token can last; ask for less")

// ageOf reads a duration such as 90d or 720h.
func ageOf(v string) (time.Duration, error) {
	if days, ok := strings.CutSuffix(v, "d"); ok {
		n, err := strconv.Atoi(days)
		if n <= 0 {
			return 0, err
		}
		if errors.Is(err, strconv.ErrRange) || n > int(math.MaxInt64/(24*time.Hour)) {
			return 0, errTooLong
		}
		return time.Duration(n) * 24 * time.Hour, err
	}
	return time.ParseDuration(v)
}

// mine reports whether the caller may answer the Input named name, as a server
// says: an approval may be someone else's to give, and then nothing is asked.
func (s *session) mine(ctx context.Context, name string) (bool, error) {
	if !s.server {
		return true, nil
	}
	err := s.call(ctx, api.MethodAnswer, api.AnswerParams{Input: name, DryRun: true}, nil)
	if je, ok := errors.AsType[*jsonrpc.Error](err); ok && (je.Code == jsonrpc.CodeDenied || je.Code == jsonrpc.CodeConflict) {
		return false, nil
	}
	return err == nil, err
}
