package cli

import (
	"context"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/kinds"
)

// maxLines is how many lines a screen has at once at most.
const maxLines = 10

// screen is a terminal whose last lines tell how Runs go, one each. Whatever
// else the command writes there takes their place.
type screen struct {
	out io.Writer
	// size returns the columns and the rows of the terminal, which may change. Nil is a
	// terminal that does not tell.
	size func() (columns, rows int, err error)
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
	c := &screen{out: s.env.Stdout, width: 80, most: maxLines}
	if f, ok := s.env.Stdout.(*os.File); ok {
		c.size = func() (int, int, error) { return term.GetSize(int(f.Fd())) }
	}
	c.fit()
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

// fit takes the size that the terminal has now.
func (c *screen) fit() {
	if c.size == nil {
		return
	}
	if columns, rows, err := c.size(); err == nil && columns > 0 && rows > 0 {
		c.width, c.most = columns, max(1, min(maxLines, rows-1))
	}
}

// draw puts lines, cut to the width of the screen, in place of those it has.
func (c *screen) draw(lines []string) {
	if c.inLine {
		return
	}
	c.fit()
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
// have not ended: first, the first of them as it is now with its steps, and the
// others as they were in the last second.
func (s *session) tellProgress(ctx context.Context, runs []string, first []runObject, shown map[string]*shownLog) {
	c := s.screen
	if c == nil {
		return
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
			if err := s.callOnce(ctx, api.MethodGet, api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name}, &r); err != nil {
				break // The next look at the first of runs says what is wrong.
			}
			if shown[name].ended = r.Status.Phase.Final(); !shown[name].ended {
				c.others = append(c.others, r)
			}
		}
		c.asked = time.Now()
	}
	// The screen cuts its lines, which it can where nothing but text is in them.
	defer func(was bool) { s.styled = was }(s.styled)
	s.styled = false
	lines := s.progressOf(ctx, first)
	for _, r := range c.others {
		// Any other ended since the others were asked, or is the first now.
		if slices.Contains(runs[1:], r.Metadata.Name) {
			lines = append(lines, s.runRow(r, ""))
		}
	}
	c.draw(lines[:min(len(lines), c.most)])
}

// progressOf returns a line for each of runs, a Run and those of its steps that have not ended,
// each step below the one that runs it. Of a Run that is told as a whole the line is that of its
// steps, once there are some.
func (s *session) progressOf(ctx context.Context, runs []runObject) (lines []string) {
	top := runs[0]
	if len(runs) == 1 || !s.whole() {
		lines = append(lines, s.runRow(top, ""))
	}
	if len(runs) == 1 {
		return lines
	}
	list, level := s.listOf(ctx, top), map[string]int{}
	if !s.whole() {
		level[top.Metadata.Name] = 1
	}
	above := map[string]runObject{top.Metadata.Name: top}
	for _, r := range runs[1:] {
		at := level[r.Spec.ParentRun]
		level[r.Metadata.Name], above[r.Metadata.Name] = at+1, r
		lines = append(lines, s.stepRow(list, at, stepName(above[r.Spec.ParentRun], r), r, ""))
	}
	return lines
}

// ageOfRun returns how long ago the Run r began to run, or was made when it has
// not.
func ageOfRun(r runObject) time.Duration {
	from, ok := timeOf(r.Status.StartedAt)
	if !ok {
		from, _ = ids.Time(r.Metadata.Name)
	}
	return max(0, time.Since(from))
}
