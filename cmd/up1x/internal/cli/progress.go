package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
)

// screen is a terminal whose last lines tell how Runs go, one each. Whatever
// else the command writes there takes their place.
type screen struct {
	out io.Writer
	// width is that of a line, and most the number of lines that it has at once.
	width, most int
	lines       []string
	// inLine is set while the cursor is behind a text without a line end, such
	// as a question, which the lines would run into.
	inLine bool

	// others are the Runs but the first of those waited for, as they were at
	// asked.
	others []runObject
	asked  time.Time
}

// showProgress makes a command that may write escapes tell how Runs go, with
// tellProgress, until the function that it returns ends that.
func (s *session) showProgress() (stop func()) {
	if !s.styled {
		return func() {}
	}
	c := &screen{out: s.env.Stdout, width: 80, most: 10}
	if f, ok := s.env.Stdout.(*os.File); ok {
		if w, h, err := term.GetSize(int(f.Fd())); err == nil && w > 0 && h > 0 {
			c.width, c.most = w, max(1, min(c.most, h-1))
		}
	}
	env, program := s.env, s.program
	s.env, s.screen = env.writingTo(over{c, env.Stdout}, over{c, env.Stderr}), c
	if program != nil {
		s.program = over{c, program}
	}
	return func() {
		c.draw(nil)
		s.env, s.screen, s.program = env, nil, program
	}
}

// over writes to w what takes the place of the lines of a screen.
type over struct {
	*screen
	w io.Writer
}

func (o over) Write(b []byte) (int, error) {
	if len(b) > 0 {
		o.draw(nil)
		o.inLine = b[len(b)-1] != '\n'
	}
	return o.w.Write(b)
}

// typed tells that the user ended the line that a question began.
func (c *screen) typed() {
	if c != nil {
		c.inLine = false
	}
}

// draw puts lines, cut to the width of the screen, in place of those it has.
func (c *screen) draw(lines []string) {
	if c.inLine {
		return
	}
	for i, l := range lines {
		if r := []rune(l); len(r) >= c.width {
			lines[i] = string(r[:c.width-1])
		}
	}
	if slices.Equal(lines, c.lines) {
		return
	}
	var b strings.Builder
	if n := len(c.lines); n > 0 {
		// Each line is cleared, from the last one up.
		b.WriteString("\r\x1b[K" + strings.Repeat("\x1b[A\x1b[K", n-1))
	}
	b.WriteString(strings.Join(lines, "\n"))
	c.lines = lines
	_, _ = io.WriteString(c.out, b.String())
}

// tellProgress tells on the screen, if there is one, how those of runs go that
// have not ended: first, the first of them as it is now, and the others as
// they were in the last second.
func (s *session) tellProgress(ctx context.Context, runs []string, first runObject, shown map[string]*shownLog) error {
	c := s.screen
	if c == nil {
		return nil
	}
	if time.Since(c.asked) >= time.Second {
		c.others = nil
		for _, name := range runs[1:] {
			if len(c.others)+1 >= c.most {
				break
			}
			if shown[name].ended {
				continue
			}
			var r runObject
			if err := s.call(ctx, api.MethodGet, api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name}, &r); errors.Is(err, jsonrpc.ErrClosed) {
				break // The kernel stopped. The command goes on with the next one.
			} else if err != nil {
				return err
			}
			if shown[name].ended = r.Status.Phase.Final(); !shown[name].ended {
				c.others = append(c.others, r)
			}
		}
		c.asked = time.Now()
	}
	var lines []string
	for i, r := range append([]runObject{first}, c.others...) {
		if i > 0 && r.Metadata.Name == first.Metadata.Name {
			continue // It was one of the others until the one before it ended.
		}
		lines = append(lines, titleOf(r)+" "+string(r.Status.Phase)+" "+ageOfRun(r).Truncate(time.Second).String())
	}
	c.draw(lines)
	return nil
}

// ageOfRun returns how long ago the Run r began to run, or was made when it has
// not.
func ageOfRun(r runObject) time.Duration {
	from, err := time.Parse(time.RFC3339Nano, r.Status.StartedAt)
	if err != nil {
		from, _ = ids.Time(r.Metadata.Name)
	}
	return max(0, time.Since(from))
}
