package runtime

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/up1x/up1x/sdk"
)

const (
	backendDocker  = "docker"
	backendLaunchd = "launchd"
	backendSystemd = "systemd"
	backendProcess = "process"
)

// defaultUnload is how long launchd has to let go of a service it stops.
const defaultUnload = 30 * time.Second

// unit is a service of launchd or systemd.
type unit struct {
	backend string
	// system is true for a service of the machine, which root runs, and
	// false for one of the user.
	system bool
	// name is the name of the unit of systemd, with .service, or the label
	// of launchd.
	name string
}

// unitFor names the unit of the Service object for the Store whose
// fencingScope ends with short.
func unitFor(backend string, system bool, short, object string) unit {
	if backend == backendLaunchd {
		return unit{backend, system, "dev.up1x." + short + "." + object}
	}
	return unit{backend, system, "up1x-" + short + "-" + object + ".service"}
}

// path returns the file of u, given the HOME of the user.
func (u unit) path(home string) string {
	switch {
	case u.backend == backendLaunchd && u.system:
		return filepath.Join("/Library/LaunchDaemons", u.name+".plist")
	case u.backend == backendLaunchd:
		return filepath.Join(home, "Library", "LaunchAgents", u.name+".plist")
	case u.system:
		return filepath.Join("/etc/systemd/system", u.name)
	default:
		// The user manager reads ~/.config/systemd/user whatever
		// XDG_CONFIG_HOME says.
		return filepath.Join(home, ".config", "systemd", "user", u.name)
	}
}

// file returns the file of u.
func (p *plugin) file(u unit) string {
	if u.system {
		return filepath.Join(p.root, u.path(""))
	}
	return u.path(p.home)
}

// domain is the domain of launchd that u is in.
func (u unit) domain() string {
	if u.system {
		return "system"
	}
	return "gui/" + strconv.Itoa(os.Getuid())
}

// systemctl returns the arguments of systemctl for the manager of u.
func (u unit) systemctl(args ...string) []string {
	if u.system {
		return append([]string{"systemctl"}, args...)
	}
	return append([]string{"systemctl", "--user"}, args...)
}

// unitSpec is what a unit runs, and the marks of up1x it carries.
type unitSpec struct {
	object, scope string
	argv, env     []string
	dir, log      string
	restart, user string
	// config is the path of the config file the unit reads, and
	// configDigest the digest of what it holds, so that another content
	// makes another unit.
	config, configDigest string
	// agent marks its program as one that comes from an agent.
	agent bool
}

// file returns the content of the file of u.
func (u unit) file(s unitSpec) []byte {
	if s.agent {
		s.env = ofAgent(s.env)
	}
	if u.backend == backendLaunchd {
		return s.plist(u.name)
	}
	return s.systemd(u.system)
}

func (s unitSpec) systemd(system bool) []byte {
	var b strings.Builder
	quoted := make([]string, len(s.argv))
	for i, a := range s.argv {
		quoted[i] = systemdQuote(strings.ReplaceAll(a, "$", "$$"))
	}
	b.WriteString("[Unit]\nDescription=up1x service " + s.object + "\nX-Up1x-Scope=" + s.scope + "\n")
	if s.config != "" {
		b.WriteString("X-Up1x-Config=" + s.config + "\nX-Up1x-Config-Digest=" + s.configDigest + "\n")
	}
	b.WriteString("\n[Service]\nType=exec\nExecStart=" + strings.Join(quoted, " ") + "\n")
	b.WriteString("WorkingDirectory=" + strings.ReplaceAll(s.dir, "%", "%%") + "\n")
	for _, kv := range s.env {
		b.WriteString("Environment=" + systemdQuote(kv) + "\n")
	}
	if s.user != "" {
		b.WriteString("User=" + s.user + "\n")
	}
	restart, target := s.restart, "default.target"
	if restart == "never" {
		restart = "no"
	}
	if system {
		target = "multi-user.target"
	}
	// With RestartSec a program that ends at once never reaches the limit
	// of systemd of 5 starts in 10s, after which it would stay stopped.
	b.WriteString("Restart=" + restart + "\nRestartSec=5\n\n[Install]\nWantedBy=" + target + "\n")
	return []byte(b.String())
}

// systemdQuote quotes v as one word of a unit file, with its specifiers
// escaped.
func systemdQuote(v string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%").Replace(v) + `"`
}

func (s unitSpec) plist(label string) []byte {
	var b bytes.Buffer
	str := func(v string) {
		b.WriteString("<string>")
		_ = xml.EscapeText(&b, []byte(v))
		b.WriteString("</string>")
	}
	key := func(k string) { b.WriteString("\t<key>" + k + "</key>") }
	entry := func(k, v string) {
		if v != "" {
			key(k)
			str(v)
			b.WriteString("\n")
		}
	}
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
`)
	entry("Label", label)
	entry("Up1xScope", s.scope)
	entry("Up1xConfig", s.config)
	entry("Up1xConfigDigest", s.configDigest)
	key("ProgramArguments")
	b.WriteString("<array>")
	for _, a := range s.argv {
		str(a)
	}
	b.WriteString("</array>\n")
	key("EnvironmentVariables")
	b.WriteString("<dict>")
	for _, kv := range s.env {
		k, v, _ := strings.Cut(kv, "=")
		b.WriteString("<key>")
		_ = xml.EscapeText(&b, []byte(k))
		b.WriteString("</key>")
		str(v)
	}
	b.WriteString("</dict>\n")
	entry("WorkingDirectory", s.dir)
	entry("StandardOutPath", s.log)
	entry("StandardErrorPath", s.log)
	entry("UserName", s.user)
	b.WriteString("\t<key>RunAtLoad</key><true/>\n")
	switch s.restart {
	case "always":
		b.WriteString("\t<key>KeepAlive</key><true/>\n")
	case "on-failure":
		b.WriteString("\t<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>\n")
	}
	b.WriteString(plistEnd)
	return b.Bytes()
}

// The marks of up1x in the file of a unit: the scope and the path of the
// config file, neither of which holds a character that is escaped.
var (
	scopeMark  = regexp.MustCompile(`(?m)^(?:X-Up1x-Scope=|\t<key>Up1xScope</key><string>)([^<\n]*)`)
	configMark = regexp.MustCompile(`(?m)^(?:X-Up1x-Config=|\t<key>Up1xConfig</key><string>)([^<\n]*)`)
)

func mark(re *regexp.Regexp, file []byte) string {
	if m := re.FindSubmatch(file); m != nil {
		return string(m[1])
	}
	return ""
}

// readUnit returns the content of the file of a unit, or nil when there is
// none. One that up1x did not write is a Conflict.
func readUnit(path string) ([]byte, error) {
	data, err := os.ReadFile(path) //nolint:gosec // the file of a unit, whose path the plugin makes
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if mark(scopeMark, data) == "" {
		return nil, notCreated(path)
	}
	return data, nil
}

func notCreated(path string) error {
	return &sdk.Error{Code: sdk.CodeConflict, Reason: "NotCreatedByUp1x", Message: path + " exists and up1x did not create it; remove it, or give the Service another name or path"}
}

// runFunc runs a program as the user and returns its standard output.
type runFunc func(ctx context.Context, argv ...string) ([]byte, error)

// runProgram runs a program of a service manager found on the PATH.
func runProgram(ctx context.Context, argv ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // launchctl or systemctl, with arguments the plugin makes
	if os.Getenv("XDG_RUNTIME_DIR") == "" {
		// systemctl --user finds the manager of the user there, and the
		// kernel does not pass it on.
		cmd.Env = append(os.Environ(), "XDG_RUNTIME_DIR=/run/user/"+strconv.Itoa(os.Getuid()))
	}
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return nil, &sdk.Error{Code: sdk.CodeInternalError, Reason: "ServiceManagerMissing", Message: argv[0] + " is not on the PATH, so this machine does not run Services of this backend"}
		}
		return out.Bytes(), fmt.Errorf("%s: %w: %s", strings.Join(argv, " "), err, strings.TrimSpace(errOut.String()))
	}
	return out.Bytes(), nil
}

// do runs a program that changes u: as root, through the Run r, for a
// service of the machine.
func (p *plugin) do(ctx context.Context, r *sdk.Request, u unit, stdin string, argv ...string) error {
	if !u.system {
		_, err := p.run(ctx, argv...)
		return err
	}
	// Never one of the PATH of the user, which any program of theirs can
	// change.
	path, err := p.lookSystem(argv[0])
	if err != nil {
		return &sdk.Error{Code: sdk.CodeInternalError, Reason: "ServiceManagerMissing", Message: err.Error()}
	}
	argv = append([]string{path}, argv[1:]...)
	code, err := p.sudo(ctx, r, sdk.SudoCommand{Argv: argv, Stdin: stdin})
	if err == nil && code != 0 {
		err = &sdk.Error{
			Code: sdk.CodeInternalError, Reason: "ExitCode",
			Message: fmt.Sprintf("%s exited with exit code %d", strings.Join(argv, " "), code), Details: map[string]any{"exitCode": code},
		}
	}
	return err
}

// exitCode returns the exit code of the program that do ran, when that is
// why err is there, and 0 otherwise.
func exitCode(err error) int {
	if e, ok := errors.AsType[*exec.ExitError](err); ok {
		return e.ExitCode()
	}
	if e, ok := errors.AsType[*sdk.Error](err); ok {
		code, _ := mapOf(e.Details)["exitCode"].(int)
		return code
	}
	return 0
}

// writeAs writes as root the file $1 with the mode $2 and the owner $3, in
// one step. The file it writes first has a name that nobody can guess and
// put a link at. Its PATH is its own, as a sudo without secure_path keeps
// that of the user.
const writeAs = `set -eu; PATH=/usr/bin:/bin:/usr/sbin:/sbin; export PATH; umask 022; d="${1%/*}"; mkdir -p "$d/"; ` +
	`t=$(mktemp "$d/.up1x-XXXXXXXXXX"); trap 'rm -f "$t"' EXIT; cat >"$t"; chown "$3" "$t"; chmod "$2" "$t"; mv -f "$t" "$1"`

// writeUnit writes the file of u, which everyone may read for a service of
// the machine, so that the controller, which is not root, finds its marks.
func (p *plugin) writeUnit(ctx context.Context, r *sdk.Request, u unit, data []byte) error {
	if u.system {
		return p.do(ctx, r, u, string(data), "sh", "-c", writeAs, "sh", p.file(u), "0644", "0")
	}
	return writeFile(p.file(u), data)
}

// writeConfig writes the config file of s, which may hold a password, so
// that only the user that the program runs as can read it.
func (p *plugin) writeConfig(ctx context.Context, r *sdk.Request, u unit, s unitSpec, data []byte) error {
	switch {
	case !u.system:
		return writeFile(s.config, data)
	case s.user != "":
		// Never the group: that of every user of macOS is staff.
		return p.do(ctx, r, u, string(data), "sh", "-c", writeAs, "sh", s.config, "0400", s.user)
	default:
		return p.do(ctx, r, u, string(data), "sh", "-c", writeAs, "sh", s.config, "0600", "0")
	}
}

func (p *plugin) removeFor(ctx context.Context, r *sdk.Request, u unit, path string) error {
	if u.system {
		return p.do(ctx, r, u, "", "rm", "-f", "--", path)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// load makes the service manager read the file of u again and run it.
func (p *plugin) load(ctx context.Context, r *sdk.Request, u unit) error {
	if u.backend == backendLaunchd {
		// A loaded service keeps its old definition until it is unloaded.
		if err := p.halt(ctx, r, u); err != nil {
			return err
		}
		return p.do(ctx, r, u, "", "launchctl", "bootstrap", u.domain(), p.file(u))
	}
	for _, args := range [][]string{{"daemon-reload"}, {"enable", "--", u.name}, {"restart", "--", u.name}} {
		if err := p.do(ctx, r, u, "", u.systemctl(args...)...); err != nil {
			return err
		}
	}
	return nil
}

// plistEnd ends the file of a service of launchd, and disabledKey comes before it
// in that of one that is suspended, which launchd then does not load by itself.
const (
	plistEnd    = "</dict>\n</plist>\n"
	disabledKey = "\t<key>Disabled</key><true/>\n"
)

// suspend stops u, whose file holds data, so that the service manager does not
// run it again either when the user logs in or the machine starts. A load, which
// writes another file, takes that back.
func (p *plugin) suspend(ctx context.Context, r *sdk.Request, u unit, data []byte) error {
	if u.backend == backendSystemd {
		return p.do(ctx, r, u, "", u.systemctl("disable", "--now", "--", u.name)...)
	}
	if !bytes.Contains(data, []byte(disabledKey)) {
		off := slices.Concat(bytes.TrimSuffix(data, []byte(plistEnd)), []byte(disabledKey+plistEnd))
		if err := p.writeUnit(ctx, r, u, off); err != nil {
			return err
		}
	}
	return p.halt(ctx, r, u)
}

// halt stops u, which launchd then forgets. A unit that the service manager
// does not know is fine.
func (p *plugin) halt(ctx context.Context, r *sdk.Request, u unit) error {
	o, err := p.unitState(ctx, u)
	if err != nil || o.missing {
		return err
	}
	if u.backend == backendSystemd {
		return p.do(ctx, r, u, "", u.systemctl("stop", "--", u.name)...)
	}
	if err := p.do(ctx, r, u, "", "launchctl", "bootout", u.domain()+"/"+u.name); err != nil && exitCode(err) != launchdInProgress {
		// It may have ended by itself since.
		if o, serr := p.unitState(ctx, u); serr == nil && o.missing {
			return nil
		}
		return err
	}
	// bootout returns before launchd has let go of the service, and a
	// bootstrap in between fails.
	for deadline := time.Now().Add(p.unloadTimeout); ; {
		if o, err := p.unitState(ctx, u); err != nil || o.missing {
			return err
		}
		if time.Now().After(deadline) {
			return sdk.Errorf("UnloadTimeout", fmt.Sprintf("launchd did not let go of %s in %s", u.name, p.unloadTimeout))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// removeUnit stops u, whose file at path holds data, and removes it and
// its config file.
func (p *plugin) removeUnit(ctx context.Context, r *sdk.Request, u unit, path string, data []byte) error {
	if err := p.halt(ctx, r, u); err != nil {
		return err
	}
	if u.backend == backendSystemd && data != nil {
		if err := p.do(ctx, r, u, "", u.systemctl("disable", "--", u.name)...); err != nil {
			return err
		}
	}
	if c := mark(configMark, data); c != "" {
		if err := p.removeFor(ctx, r, u, c); err != nil {
			return err
		}
	}
	// The file goes last: while it is there, a remove that failed is tried
	// again as a whole.
	if err := p.removeFor(ctx, r, u, path); err != nil {
		return err
	}
	if u.backend == backendSystemd {
		return p.do(ctx, r, u, "", u.systemctl("daemon-reload")...)
	}
	return nil
}

// observed is what the controller saw of a Service.
type observed struct {
	ready  bool
	reason string
	// repair is set when a Run of apply should run it again.
	repair bool
	// missing is set when the service manager does not know the unit.
	missing       bool
	pid, restarts int
	// detail is how the service manager names the state.
	detail string
	// outputs are those of a container that is there.
	outputs map[string]any
}

const (
	// launchdMissing is the exit code of launchctl print for a service
	// that is not loaded.
	launchdMissing = 113
	// launchdInProgress is the exit code of launchctl bootout for a service
	// whose program takes a while to end: launchd goes on unloading it.
	launchdInProgress = 36
)

// unitState asks the service manager for the state of u, which it tells
// anyone. Its repair does not know the restart policy: see repairs.
func (p *plugin) unitState(ctx context.Context, u unit) (observed, error) {
	gone := observed{missing: true, reason: "ServiceMissing", repair: true}
	if u.backend == backendLaunchd {
		out, err := p.run(ctx, "launchctl", "print", u.domain()+"/"+u.name)
		if exitCode(err) == launchdMissing {
			return gone, nil
		}
		if err != nil {
			return observed{}, err
		}
		return launchdState(string(out)), nil
	}
	out, err := p.run(ctx, u.systemctl("show", "--property=LoadState,ActiveState,SubState,MainPID,NRestarts,Result", "--", u.name)...)
	if err != nil {
		return observed{}, err
	}
	v := fields(string(out), "=")
	// A unit whose file is gone while its program runs is not found, and
	// active.
	if s := v["ActiveState"]; v["LoadState"] == "not-found" && (s == "" || s == "inactive" || s == "failed") {
		return gone, nil
	}
	o := observed{detail: v["ActiveState"] + "/" + v["SubState"]}
	o.pid, _ = strconv.Atoi(v["MainPID"])
	o.restarts, _ = strconv.Atoi(v["NRestarts"])
	switch v["ActiveState"] {
	case "active":
		o.ready, o.reason = true, "Running"
	case "failed":
		o.reason = "Failed"
	case "inactive":
		o.reason = "Exited"
	default:
		o.reason = "Restarting"
	}
	return o, nil
}

// launchdState reads what launchctl print says of a loaded service, whose
// own fields are indented by one tab. launchd itself runs a service that
// KeepAlive keeps again, as long as it is loaded.
func launchdState(out string) observed {
	var own strings.Builder
	for line := range strings.Lines(out) {
		if strings.HasPrefix(line, "\t") && !strings.HasPrefix(line, "\t\t") {
			own.WriteString(line)
		}
	}
	v := fields(own.String(), " = ")
	o := observed{detail: v["state"]}
	o.pid, _ = strconv.Atoi(v["pid"])
	runs, _ := strconv.Atoi(v["runs"])
	o.restarts = max(runs-1, 0)
	switch code := v["last exit code"]; {
	case v["state"] == "running":
		o.ready, o.reason = true, "Running"
	case v["last terminating signal"] != "", code == "" && v["last exit reason"] != "":
		// It has no exit code then.
		o.reason = "Failed"
	case code == "0":
		o.reason = "Exited"
	case code == "" || strings.HasPrefix(code, "("):
		o.reason = "Starting"
	default:
		o.reason = "Failed"
	}
	return o
}

func fields(text, sep string) map[string]string {
	out := map[string]string{}
	for line := range strings.Lines(text) {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), sep); ok {
			out[k] = v
		}
	}
	return out
}

// repairs says whether a Run of apply should run again the unit that o was
// seen of, as its restart policy says that it should run. A loaded service
// of launchd never needs one.
func repairs(u unit, o observed, restart string) bool {
	if o.missing || u.backend == backendLaunchd {
		return o.missing
	}
	return o.reason == "Exited" && restart == "always" || o.reason == "Failed" && restart != "never"
}

// own returns the unit of r.Object in this Store, the path of its file and
// what that holds, nil when there is none. One of another Store is a
// Conflict, unless it is the one at takes, which an adopt removes.
func (p *plugin) own(r *sdk.Request, backend string, system bool, takes string) (u unit, path string, data []byte, err error) {
	scope, err := scopeOf(r)
	if err != nil {
		return u, "", nil, err
	}
	u = unitFor(backend, system, sdk.ScopeShort(scope), r.Object.Name())
	if path = p.file(u); path == takes {
		return u, path, nil, nil
	}
	if data, err = readUnit(path); err == nil {
		err = sdk.CheckScope(mark(scopeMark, data), scope)
	}
	return u, path, data, err
}

// unitPlan is what an apply of a unit does, once everything that can refuse
// it was checked.
type unitPlan struct {
	unit
	spec unitSpec
	cfg  *configFile
	// old is what the file of the unit holds, nil when there is none.
	old []byte
}

// planUnit checks the unit of r.Object and changes nothing. taken is what
// the file at takes holds, the unit of another Store that an adopt removes
// first, with its config file.
func (p *plugin) planUnit(ctx context.Context, r *sdk.Request, backend string, system bool, takes string, taken []byte) (*unitPlan, error) {
	u, _, old, err := p.own(r, backend, system, takes)
	if err != nil {
		return nil, err
	}
	s, cfg, err := p.unitSpec(ctx, r, u, r.FencingScope)
	if err != nil {
		return nil, err
	}
	if cfg != nil && system && s.config != mark(configMark, old) && s.config != mark(configMark, taken) {
		// Only a file that is surely not there is one to write.
		if _, err := os.Lstat(s.config); err == nil {
			return nil, notCreated(s.config)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, &sdk.Error{Code: sdk.CodeConflict, Reason: "ConfigPathUnknown", Message: "cannot tell whether config.path exists already, and it is never written over: " + err.Error()}
		}
	}
	return &unitPlan{unit: u, spec: s, cfg: cfg, old: old}, nil
}

// unitApply writes the file of the unit of r.Object and runs it, or runs
// it again when the file changed or it stopped.
func (p *plugin) unitApply(ctx context.Context, r *sdk.Request, backend string, system bool) (*sdk.Result, error) {
	plan, err := p.planUnit(ctx, r, backend, system, "", nil)
	if err != nil {
		return nil, err
	}
	return p.runPlan(ctx, r, plan)
}

func (p *plugin) runPlan(ctx context.Context, r *sdk.Request, plan *unitPlan) (*sdk.Result, error) {
	u, s := plan.unit, plan.spec
	out := &sdk.Result{Outputs: map[string]any{"unit": u.name}}
	if s.log != "" {
		out.Outputs["log"] = s.log
		if err := os.MkdirAll(filepath.Dir(s.log), 0o700); err != nil {
			return nil, err
		}
	}
	content := u.file(s)
	same := bytes.Equal(plan.old, content)
	other := s
	other.agent = !s.agent
	if same || bytes.Equal(plan.old, u.file(other)) {
		if o, err := p.unitState(ctx, u); err != nil || o.ready && !isSuspended(&r.Object) {
			return out, err
		}
	}
	if !same {
		// It stops before its file changes: an apply that fails on the way
		// then finds it stopped, and the next one writes and runs all again.
		// The file names the config file before that is written, so that the
		// next one knows it for its own.
		if err := p.halt(ctx, r, u); err != nil {
			return nil, err
		}
		if c := mark(configMark, plan.old); c != "" && c != s.config {
			if err := p.removeFor(ctx, r, u, c); err != nil {
				return nil, err
			}
		}
		if err := p.writeUnit(ctx, r, u, content); err != nil {
			return nil, err
		}
	}
	if plan.cfg != nil {
		if err := p.writeConfig(ctx, r, u, s, plan.cfg.data); err != nil {
			return nil, err
		}
	}
	if isSuspended(&r.Object) {
		return out, p.suspend(ctx, r, u, content)
	}
	return out, p.load(ctx, r, u)
}

// unitSuspend stops the unit of r.Object, and keeps its file and its config file.
func (p *plugin) unitSuspend(ctx context.Context, r *sdk.Request, backend string, system bool) (*sdk.Result, error) {
	u, _, data, err := p.own(r, backend, system, "")
	if err != nil {
		return nil, err
	}
	if data == nil {
		// Its program may run on without the file.
		return &sdk.Result{}, p.halt(ctx, r, u)
	}
	out := maps.Clone(mapOf(r.Object.Status["outputs"]))
	if out == nil {
		out = map[string]any{}
	}
	out["unit"] = u.name
	return &sdk.Result{Outputs: out}, p.suspend(ctx, r, u, data)
}

// unitSpec returns what the unit u of r.Object runs, and its config file.
func (p *plugin) unitSpec(ctx context.Context, r *sdk.Request, u unit, scope string) (unitSpec, *configFile, error) {
	var none unitSpec
	spec := r.Object.Spec
	cfg, err := p.readConfig(ctx, r)
	if err != nil {
		return none, nil, err
	}
	s := unitSpec{object: r.Object.Name(), scope: scope, dir: "/", agent: r.FromAgent}
	s.restart, _ = spec["restart"].(string)
	s.user, _ = spec["user"].(string)
	dir := ""
	if !u.system {
		if dir, err = stateFolder(s.object); err != nil {
			return none, nil, err
		}
		s.dir = p.home
		s.env = []string{"HOME=" + p.home, "USER=" + os.Getenv("USER"), "PATH=" + os.Getenv("PATH")}
		if u.backend == backendLaunchd {
			s.log = filepath.Join(dir, "output.log")
		}
	}
	if cfg != nil {
		s.configDigest = cfg.digest
		if s.config = cfg.path; s.config == "" {
			s.config = filepath.Join(dir, "config", cfg.name)
		}
	}
	argv, env := command(&r.Object, s.config)
	s.env = append(s.env, env...)
	if !filepath.IsAbs(argv[0]) {
		// The validation lets a name without a path through only for a unit
		// of the user, whose service manager has another PATH.
		if argv[0], err = exec.LookPath(argv[0]); err != nil {
			return none, nil, &sdk.Error{Code: sdk.CodeInvalidInput, Reason: sdk.ReasonStartFailed, Message: err.Error()}
		}
	}
	s.argv = argv
	for _, v := range append(append([]string{s.dir, s.log}, s.argv...), s.env...) {
		if strings.ContainsAny(v, "\n\r\x00") {
			return none, nil, &sdk.Error{Code: sdk.CodeInvalidInput, Reason: "InvalidSpec", Message: fmt.Sprintf("a %s service cannot hold %q: it has a line end or NUL", u.backend, v)}
		}
	}
	return s, cfg, nil
}

// unitRemove stops the unit of r.Object and removes its file and its config
// file. One that is gone already is fine.
func (p *plugin) unitRemove(ctx context.Context, r *sdk.Request, backend string, system bool) (*sdk.Result, error) {
	u, path, data, err := p.own(r, backend, system, "")
	if err != nil {
		return nil, err
	}
	return &sdk.Result{}, p.removeUnit(ctx, r, u, path, data)
}

// unitAdopt takes over the unit that another Store made for an object of
// the same name: it removes that one, whose name holds its Store, and runs
// that of this Store.
func (p *plugin) unitAdopt(ctx context.Context, r *sdk.Request, backend string, system bool) (*sdk.Result, error) {
	scope, err := scopeOf(r)
	if err != nil {
		return nil, err
	}
	found, err := filepath.Glob(p.file(unitFor(backend, system, "????????", r.Object.Name())))
	if err != nil {
		return nil, err
	}
	var path string
	var data []byte
	for _, f := range found {
		d, err := readUnit(f)
		if err != nil {
			return nil, err
		}
		from := mark(scopeMark, d)
		if from == scope || r.FromScope != "" && from != r.FromScope {
			continue
		}
		if path != "" {
			return nil, &sdk.Error{Code: sdk.CodeConflict, Reason: "SeveralScopes", Message: fmt.Sprintf("%s and %s are of different stores; name the one to take over with --from-scope", path, f)}
		}
		path, data = f, d
	}
	if path == "" && isSuspended(&r.Object) {
		// That of this Store may run still.
		return p.unitSuspend(ctx, r, backend, system)
	}
	if path == "" {
		// Nothing to take over: the converge runs it.
		return &sdk.Result{}, nil
	}
	old := unit{backend, system, strings.TrimSuffix(filepath.Base(path), ".plist")}
	// What can refuse the unit of this Store does so before the other goes.
	plan, err := p.planUnit(ctx, r, backend, system, path, data)
	if err != nil {
		return nil, err
	}
	if err := p.removeUnit(ctx, r, old, path, data); err != nil {
		return nil, err
	}
	return p.runPlan(ctx, r, plan)
}
