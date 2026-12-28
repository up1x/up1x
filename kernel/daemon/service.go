package daemon

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ServiceRunner runs a program of the service manager, such as launchctl
// or systemctl, and returns what it printed.
type ServiceRunner func(ctx context.Context, name string, args ...string) ([]byte, error)

// ExecRunner runs the program through the PATH and returns its standard
// output, and its standard error with the error when it fails.
func ExecRunner(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // launchctl, systemctl or loginctl, with arguments up1x makes
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// ErrNoService reports that the system has no user service manager that
// up1x knows.
var ErrNoService = errors.New("kernel services are supported on macOS and Linux only")

// ServiceOptions configure NewService.
type ServiceOptions struct {
	// GOOS defaults to runtime.GOOS: darwin uses launchd, linux systemd.
	GOOS string
	// Home defaults to $HOME.
	Home string
	// Run defaults to ExecRunner.
	Run ServiceRunner
}

// Service is the user service that runs the kernel of a workspace: a
// LaunchAgent on macOS, a unit of systemd --user on Linux. Never a
// LaunchDaemon or a unit of the system.
type Service struct {
	// Name is up1x-kernel-<hash>, the hash being that of the socket.
	Name string
	// Path is the file of the service, or empty when the system has none.
	Path string
	goos string
	run  ServiceRunner
}

// NewService returns the service of the workspace whose id is id.
func NewService(id string, opts ServiceOptions) *Service {
	if opts.GOOS == "" {
		opts.GOOS = runtime.GOOS
	}
	if opts.Home == "" {
		opts.Home = os.Getenv("HOME")
	}
	if opts.Run == nil {
		opts.Run = ExecRunner
	}
	s := &Service{Name: "up1x-kernel-" + workspaceHash(id), goos: opts.GOOS, run: opts.Run}
	if !filepath.IsAbs(opts.Home) {
		return s
	}
	switch opts.GOOS {
	case "darwin":
		s.Path = filepath.Join(opts.Home, "Library", "LaunchAgents", s.Name+".plist")
	case "linux":
		// The user manager reads ~/.config/systemd/user whatever the
		// XDG_CONFIG_HOME of the command says.
		s.Path = filepath.Join(opts.Home, ".config", "systemd", "user", s.Name+".service")
	default:
	}
	return s
}

// Installed reports whether the file of the service exists.
func (s *Service) Installed() bool {
	if s.Path == "" {
		return false
	}
	_, err := os.Lstat(s.Path)
	return err == nil
}

// Running reports whether the kernel of the service runs, as the service manager says. It
// starts nothing. A manager that does not answer runs none.
func (s *Service) Running(ctx context.Context) bool {
	if s.goos != "darwin" {
		// It fails for a unit in any other state than active.
		_, err := s.run(ctx, "systemctl", "--user", "is-active", "--quiet", s.unit())
		return err == nil
	}
	// One tab indents the fields of the service itself.
	out, err := s.run(ctx, "launchctl", "print", s.target())
	return err == nil && strings.Contains("\n"+string(out), "\n\tstate = running\n")
}

// ServiceSpec is what the service runs.
type ServiceSpec struct {
	// Args are the program and its arguments.
	Args []string
	// Env is the environment, as KEY=value.
	Env []string
	// Workspace is the folder of the workspace, which a person sees in what the manager
	// tells. It is not the working folder: a manager cannot start a program in a folder
	// that is gone, and tries again and again. Neither manager needs one named.
	Workspace string
	// Log is the file that receives what the kernel writes, on macOS; on
	// Linux it goes to the journal.
	Log string
}

// Install writes the file of the service, when it differs, and loads and
// starts the service. changed is false when the file was already there as
// it is: the service is then only started, when it does not run.
// stopOld runs before a changed service is loaded, to stop a kernel that
// would hold the store. When the manager fails to load it, the file is
// removed again, lest every client ask the manager for a service it does
// not know.
func (s *Service) Install(ctx context.Context, spec ServiceSpec, stopOld func() error) (changed bool, err error) {
	if s.Path == "" {
		return false, ErrNoService
	}
	content, err := s.file(spec)
	if err != nil {
		return false, err
	}
	old, err := os.ReadFile(s.Path)
	if err == nil && bytes.Equal(old, content) {
		return false, s.Start(ctx)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("read %s: %w", s.Path, err)
	}
	if err := stopOld(); err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o755); err != nil { //nolint:gosec // the user's own LaunchAgents or systemd folder
		return false, err
	}
	if err := os.WriteFile(s.Path, content, 0o600); err != nil {
		return false, err
	}
	if err := s.load(ctx); err != nil {
		_ = s.Uninstall(ctx)
		return true, err
	}
	return true, nil
}

func (s *Service) load(ctx context.Context) error {
	if s.goos == "darwin" {
		// A loaded LaunchAgent keeps its old definition until it is
		// unloaded; there may be none.
		if err := s.unload(ctx); err != nil {
			return err
		}
		_, err := s.run(ctx, "launchctl", "bootstrap", s.domain(), s.Path)
		return err
	}
	for _, args := range [][]string{{"daemon-reload"}, {"enable", s.unit()}, {"reset-failed", s.unit()}, {"restart", s.unit()}} {
		if _, err := s.run(ctx, "systemctl", append([]string{"--user"}, args...)...); err != nil && args[0] != "reset-failed" {
			return err
		}
	}
	return nil
}

// unload unloads the LaunchAgent, when it is loaded, and waits until
// launchd has let go of it: bootout returns before, and a bootstrap in
// between fails.
func (s *Service) unload(ctx context.Context) error {
	if _, err := s.run(ctx, "launchctl", "bootout", s.target()); err != nil {
		return nil //nolint:nilerr // not loaded, so nothing to unload
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return poll(ctx, "launchd to unload "+s.Name, func() (bool, error) {
		_, err := s.run(ctx, "launchctl", "print", s.target())
		return err != nil, nil
	})
}

// Uninstall stops the service and removes its file, even when the manager
// fails to stop it, and then says why.
func (s *Service) Uninstall(ctx context.Context) error {
	if s.Path == "" {
		return ErrNoService
	}
	var stopErr, reloadErr error
	if s.goos == "darwin" {
		stopErr = s.unload(ctx)
	} else {
		_, stopErr = s.run(ctx, "systemctl", "--user", "disable", "--now", s.unit())
	}
	rmErr := os.Remove(s.Path)
	if errors.Is(rmErr, fs.ErrNotExist) {
		rmErr = nil
	}
	if s.goos != "darwin" {
		_, reloadErr = s.run(ctx, "systemctl", "--user", "daemon-reload")
	}
	return errors.Join(stopErr, rmErr, reloadErr)
}

// Start asks the service manager to start the service, which does nothing
// when it runs.
func (s *Service) Start(ctx context.Context) error {
	if s.goos != "darwin" {
		// A unit that failed too often in a row is not started again
		// until its failures are forgotten.
		_, _ = s.run(ctx, "systemctl", "--user", "reset-failed", s.unit())
		_, err := s.run(ctx, "systemctl", "--user", "start", s.unit())
		return err
	}
	if _, err := s.run(ctx, "launchctl", "kickstart", s.target()); err == nil {
		return nil
	}
	// Not loaded, as when the file was put there by hand.
	_, err := s.run(ctx, "launchctl", "bootstrap", s.domain(), s.Path)
	return err
}

// LogHint says where what the kernel of the service writes goes, for the
// store folder storeDir.
func (s *Service) LogHint(storeDir string) string {
	if s.goos == "darwin" {
		return filepath.Join(storeDir, LogFile)
	}
	return "journalctl --user -u " + s.unit()
}

// Linger reports whether systemd keeps the services of the user running
// while the user is not logged in. It is true on other systems.
func (s *Service) Linger(ctx context.Context) bool {
	if s.goos != "linux" {
		return true
	}
	out, err := s.run(ctx, "loginctl", "show-user", strconv.Itoa(os.Getuid()), "--property=Linger", "--value")
	return err == nil && strings.TrimSpace(string(out)) == "yes"
}

func (s *Service) unit() string   { return s.Name + ".service" }
func (s *Service) domain() string { return "gui/" + strconv.Itoa(os.Getuid()) }
func (s *Service) target() string { return s.domain() + "/" + s.Name }

func (s *Service) file(spec ServiceSpec) ([]byte, error) {
	for _, v := range slices.Concat(spec.Args, spec.Env, []string{spec.Workspace, spec.Log}) {
		if strings.ContainsAny(v, "\n\r\x00") {
			return nil, fmt.Errorf("the kernel service cannot hold %q: it has a line end or NUL", v)
		}
	}
	if s.goos == "darwin" {
		return plist(s.Name, spec), nil
	}
	return systemdUnit(spec), nil
}

func plist(label string, spec ServiceSpec) []byte {
	var b bytes.Buffer
	str := func(v string) {
		b.WriteString("<string>")
		_ = xml.EscapeText(&b, []byte(v))
		b.WriteString("</string>")
	}
	key := func(k string) { b.WriteString("\t<key>" + k + "</key>") }
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
`)
	key("Label")
	str(label)
	b.WriteString("\n")
	key("ProgramArguments")
	b.WriteString("<array>")
	for _, a := range spec.Args {
		str(a)
	}
	b.WriteString("</array>\n")
	key("EnvironmentVariables")
	b.WriteString("<dict>")
	for _, kv := range spec.Env {
		k, v, _ := strings.Cut(kv, "=")
		b.WriteString("<key>")
		_ = xml.EscapeText(&b, []byte(k))
		b.WriteString("</key>")
		str(v)
	}
	b.WriteString("</dict>\n")
	key("StandardOutPath")
	str(spec.Log)
	b.WriteString("\n")
	key("StandardErrorPath")
	str(spec.Log)
	b.WriteString("\n")
	// Started at login, and again only when it fails: a kernel that stops
	// cleanly was asked to, or has no workspace any more.
	b.WriteString("\t<key>RunAtLoad</key><true/>\n")
	b.WriteString("\t<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>\n")
	b.WriteString("</dict>\n</plist>\n")
	return b.Bytes()
}

func systemdUnit(spec ServiceSpec) []byte {
	var b strings.Builder
	quoted := make([]string, len(spec.Args))
	for i, a := range spec.Args {
		quoted[i] = systemdQuote(strings.ReplaceAll(a, "$", "$$"))
	}
	b.WriteString("[Unit]\nDescription=up1x kernel of " + strings.ReplaceAll(spec.Workspace, "%", "%%") + "\n\n[Service]\n")
	b.WriteString("ExecStart=" + strings.Join(quoted, " ") + "\n")
	for _, kv := range spec.Env {
		b.WriteString("Environment=" + systemdQuote(kv) + "\n")
	}
	// Started again only when it fails: a kernel that stops cleanly was
	// asked to, or has no workspace any more.
	b.WriteString("Restart=on-failure\nRestartSec=5\n\n[Install]\nWantedBy=default.target\n")
	return []byte(b.String())
}

// systemdQuote quotes v as one word of a unit file, with its specifiers
// escaped.
func systemdQuote(v string) string {
	v = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%").Replace(v)
	return `"` + v + `"`
}
