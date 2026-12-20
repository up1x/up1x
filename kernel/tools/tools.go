// Package tools checks the programs that a Package needs on PATH, and
// their versions. It never installs them.
//
// A program is looked up in the folders of the PATH the kernel recorded,
// absolute ones only. A tool with a version requirement is run with its
// version arguments alone, by the path it was found at, without a shell,
// with a minimal environment and within Timeout. The first version in what
// it prints, such as 27.3.1 in "Docker version 27.3.1, build ce12230" or
// 1.27 in "go1.27", is completed to three numbers and matched against the
// requirement. What a program prints is kept for as long as the Checker
// lives, by the path it was found at, its real path, its modification
// time, its size and its arguments, so a program that is replaced is read
// again.
package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/semver"
)

// Timeout bounds one run of a program that prints its version.
const Timeout = 5 * time.Second

// Reasons of a Run that fails because of the tools of its Package.
const (
	// ReasonMissing: a program is not on PATH.
	ReasonMissing = "ToolMissing"
	// ReasonVersionMismatch: the version of a program could not be read
	// or does not match its requirement.
	ReasonVersionMismatch = "ToolVersionMismatch"
)

// maxOutput bounds what is kept of the output of a program.
const maxOutput = 64 << 10

// maxShown bounds the output that a message quotes.
const maxShown = 200

// versionPatterns find a version: two or three numbers, or else, as 3 in
// k3d is none, a number alone. What follows, such as -1ubuntu1 or
// -eks-5e0fdde, is left out.
var versionPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(\d+)\.(\d+)(?:\.(\d+))?`),
	regexp.MustCompile(`(\d+)`),
}

// Error is a tool that fails its check.
type Error struct {
	// Reason is ReasonMissing or ReasonVersionMismatch.
	Reason string
	Tool   kinds.Tool
	Msg    string
}

// Error implements the error interface.
func (e *Error) Error() string { return e.Msg }

// CommandFunc returns the command that runs the program path with args
// and env, and what to call once it has run.
type CommandFunc func(ctx context.Context, path string, args, env []string) (cmd *exec.Cmd, done func(), err error)

// Options configure a Checker.
type Options struct {
	// Path is the list of folders, as PATH holds it, that programs are
	// looked up in, and the PATH they run with.
	Path string
	// Home is the HOME that programs run with.
	Home string
	// Command runs a program; nil runs it directly. A kernel that runs as
	// root runs it as its runAs user instead.
	Command CommandFunc
}

// Checker checks tools against one PATH and keeps what programs print.
type Checker struct {
	opts Options
	mu   sync.Mutex
	seen map[key]string
	// runs counts the programs run, for tests.
	runs int
}

// key is a program as it is on disk, and the arguments it ran with.
type key struct {
	// found is the path it was found at: a program may answer by the name
	// it runs as. path is its real path.
	found string
	path  string
	mtime time.Time
	size  int64
	args  string
}

// New returns a Checker.
func New(opts Options) *Checker {
	return &Checker{opts: opts, seen: map[key]string{}}
}

// Problems checks each tool and returns those that fail, in order. A nil
// Checker checks nothing. The error is that of ctx, once it ends.
func (c *Checker) Problems(ctx context.Context, ts []kinds.Tool) ([]*Error, error) {
	if c == nil {
		return nil, nil
	}
	var out []*Error
	for _, t := range ts {
		p, err := c.check(ctx, t)
		if err != nil {
			return nil, err
		}
		if p != nil {
			out = append(out, p)
		}
	}
	return out, nil
}

// Missing returns a problem for each tool that is not on PATH, in order. It
// runs nothing, so it also serves tools of Packages that nobody confirmed.
func (c *Checker) Missing(ts []kinds.Tool) []*Error {
	if c == nil {
		return nil
	}
	var out []*Error
	for _, t := range ts {
		if _, ok := c.lookPath(t.Name); !ok {
			out = append(out, c.missing(t))
		}
	}
	return out
}

func (c *Checker) missing(t kinds.Tool) *Error {
	return &Error{Reason: ReasonMissing, Tool: t, Msg: fmt.Sprintf("tool %s is not on PATH (%s)", t.Name, c.opts.Path)}
}

func (c *Checker) check(ctx context.Context, t kinds.Tool) (*Error, error) {
	prog, ok := c.lookPath(t.Name)
	if !ok {
		return c.missing(t), nil
	}
	if t.Version == "" {
		return nil, nil
	}
	mismatch := func(format string, args ...any) *Error {
		return &Error{Reason: ReasonVersionMismatch, Tool: t, Msg: fmt.Sprintf("tool %s: ", t) + fmt.Sprintf(format, args...)}
	}
	req, err := semver.ParseReq(t.Version)
	if err != nil {
		return mismatch("%v", err), nil
	}
	out, err := c.output(ctx, prog, t.Args())
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		return mismatch("%s %s: %v", prog, strings.Join(t.Args(), " "), err), nil
	}
	v, ok := firstVersion(out)
	if !ok {
		return mismatch("%s %s printed no version: %q", prog, strings.Join(t.Args(), " "), shown(out)), nil
	}
	if err := req.Check(v); err != nil {
		return mismatch("%s is version %s, which does not match %s", prog, v, req), nil
	}
	return nil, nil
}

// lookPath returns the path of the program name in the first absolute
// folder of the PATH of c that holds it. A name with a slash is never
// looked up.
func (c *Checker) lookPath(name string) (string, bool) {
	if name == "" || strings.ContainsRune(name, '/') {
		return "", false
	}
	for _, dir := range filepath.SplitList(c.opts.Path) {
		if !filepath.IsAbs(dir) {
			continue
		}
		p := filepath.Join(dir, name)
		info, err := os.Stat(p)
		if err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return p, true
		}
	}
	return "", false
}

// output returns what prog prints with args, from what c keeps when the
// file prog leads to has not changed since it ran. prog runs by the path
// it was found at, so a program that a link names, such as cargo for
// rustup, sees its own name.
func (c *Checker) output(ctx context.Context, prog string, args []string) (string, error) {
	file, err := filepath.EvalSymlinks(prog)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(file)
	if err != nil {
		return "", err
	}
	k := key{found: prog, path: file, mtime: info.ModTime(), size: info.Size(), args: strings.Join(args, "\x00")}
	c.mu.Lock()
	out, ok := c.seen[k]
	c.mu.Unlock()
	if ok {
		return out, nil
	}
	if out, err = c.run(ctx, prog, args); err != nil {
		return "", err
	}
	c.mu.Lock()
	c.seen[k] = out
	c.runs++
	c.mu.Unlock()
	return out, nil
}

// run runs prog with args within Timeout and returns what it printed.
func (c *Checker) run(ctx context.Context, prog string, args []string) (string, error) {
	tctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	env := []string{"PATH=" + c.opts.Path, "HOME=" + c.opts.Home, "LC_ALL=C"}
	command := c.opts.Command
	if command == nil {
		command = direct
	}
	cmd, done, err := command(tctx, prog, args, env)
	if err != nil {
		return "", err
	}
	defer done()
	buf := &capped{}
	cmd.Dir = "/"
	cmd.Stdout, cmd.Stderr = buf, buf
	cmd.WaitDelay = time.Second
	err = cmd.Run()
	if ctx.Err() == nil && tctx.Err() != nil {
		return "", fmt.Errorf("no answer within %s", Timeout)
	}
	if _, exited := errors.AsType[*exec.ExitError](err); err != nil && !exited {
		return "", err
	}
	// A program that exits with an error may still print its version.
	return buf.buf.String(), nil
}

// direct runs path itself.
func direct(ctx context.Context, path string, args, env []string) (*exec.Cmd, func(), error) {
	cmd := exec.CommandContext(ctx, path, args...) //nolint:gosec // a program the Package names, from the user's PATH, without a shell
	cmd.Env = env
	return cmd, func() {}, nil
}

// firstVersion returns the numbers of the first version in out, completed
// with .0 to three: the first with a dot, or else the first number.
func firstVersion(out string) (semver.Version, bool) {
	for _, pattern := range versionPatterns {
		for _, m := range pattern.FindAllStringSubmatch(out, -1) {
			if v, ok := versionOf(m[1:]); ok {
				return v, true
			}
		}
	}
	return semver.Version{}, false
}

// versionOf returns the version of the numbers parts, and false when one
// is too large.
func versionOf(parts []string) (semver.Version, bool) {
	var nums [3]uint64
	for i, s := range parts {
		if s == "" {
			continue
		}
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			return semver.Version{}, false
		}
		nums[i] = n
	}
	return semver.Version{Major: nums[0], Minor: nums[1], Patch: nums[2]}, true
}

// shown returns out trimmed for a message.
func shown(out string) string {
	out = strings.TrimSpace(out)
	if len(out) > maxShown {
		out = out[:maxShown] + "..."
	}
	return out
}

// capped keeps the first maxOutput bytes written to it and drops the rest,
// so a program that prints much never blocks. It is both the standard
// output and error of one command, which os/exec copies into from one
// goroutine.
type capped struct{ buf bytes.Buffer }

func (w *capped) Write(p []byte) (int, error) {
	w.buf.Write(p[:min(len(p), max(0, maxOutput-w.buf.Len()))])
	return len(p), nil
}
