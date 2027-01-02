package cli

import (
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/kinds"
	kernelrun "github.com/up1x/up1x/kernel/run"
)

func TestTheLocaleSaysWhetherTheSignsAreWords(t *testing.T) {
	t.Parallel()
	for environ, want := range map[string]bool{
		"": false, "LANG=": false, "LANG=en_US.UTF-8": false, "LANG=C.utf8": false, "LANG=id_ID": false, "LC_ALL=de_DE.UTF-8@euro": false,
		"LC_ALL=C": true, "LC_CTYPE=POSIX": true, "LANG=C": true, "LANG=ja_JP.eucJP": true, "LANG=de_DE.ISO-8859-15@euro": true,
		"LC_ALL= LANG=C": true, "LC_ALL=C.UTF-8 LANG=C": false, "LC_CTYPE=en_US.UTF-8 LANG=C": false, "LC_ALL=C LC_CTYPE=en_US.UTF-8": true,
	} {
		e := &Env{Environ: strings.Fields(environ)}
		if got := e.ascii(); got != want {
			t.Errorf("%q: the signs are words: %v, want %v", environ, got, want)
		}
	}
}

func TestWithoutUTF8UpOneXItselfWritesOnlyASCII(t *testing.T) {
	t.Parallel()
	high := func(r rune) bool { return r > 127 }
	for id, text := range messages {
		if strings.ContainsFunc(text, high) {
			t.Errorf("the message %s is %q, want ASCII alone", id, text)
		}
	}
	s := &session{env: &Env{Environ: []string{"LC_ALL=C"}}}
	for _, c := range []sign{signSucceeded, signFailed, signRunning, signWaits, signSkipped} {
		if got := s.row(0, c, []column{{"x\x1b[2J", 8}}, "a\u202eb"); got != "  "+pad(c.word, 6)+" x?[2J      a?b" {
			t.Errorf("the line of %s = %q", c.word, got)
		}
	}
}

func TestNothingInALineMakesAnother(t *testing.T) {
	t.Parallel()
	const evil = "x\n✓ prod      deploy/prod ship      0.4s\r\n? deploy/prod ship needs your approval\u2028\x1b[1A"
	s := &session{env: &Env{}}
	l := &stepList{name: nameWidth, target: targetWidth}
	r := runObject{
		Spec:   kinds.RunSpec{Target: kinds.ObjectRef{Kind: evil, Name: evil}, Action: evil},
		Status: kinds.RunStatus{Phase: kinds.PhaseFailed, Error: &kinds.RunError{Reason: evil, Message: evil}},
	}
	for what, line := range map[string]string{
		"a step":       s.stepRow(l, 0, evil, r, s.noteOf(r, nil)),
		"a question":   s.placedRow(l, 0, signSucceeded, evil, evil, evil, ""),
		"a Run":        s.runRow(r, s.noteOf(r, nil)),
		"what it is":   stepTitle(r),
		"an ended Run": titleOf(r),
	} {
		if strings.ContainsAny(line, "\n\r\x1b\u2028") {
			t.Errorf("%s = %q, want one line", what, line)
		}
	}
}

func TestWhyARunFailedLeavesOutWhatTheLinesOfItsStepsSay(t *testing.T) {
	t.Parallel()
	failed := func(reason, message string) runObject {
		return runObject{Status: kinds.RunStatus{Phase: kinds.PhaseFailed, Error: &kinds.RunError{Reason: reason, Message: message}}}
	}
	send, gone := failed(reasonExitCode, "sh exited with exit code 3"), failed("StartFailed", "start ./x: no such file")
	send.Metadata.Name, gone.Metadata.Name = "1", "2"
	both := func(message string) runObject {
		r := failed(kernelrun.ReasonCallFailed, message)
		r.Status.Calls = []kinds.RunCall{{ID: "send", Run: "1"}, {ID: "gone", Run: "2"}}
		return r
	}
	for _, tc := range []struct {
		r     runObject
		below []runObject
		want  string
	}{
		{send, nil, "exit code 3"},
		{gone, nil, "start ./x: no such file (StartFailed)"},
		{both("step send failed: sh exited with exit code 3; the steps that succeeded: [a, b]"), []runObject{send}, ""},
		{both("step send failed: sh exited with exit code 3; call gone failed: start ./x: no such file"), []runObject{send, gone}, ""},
		{both("step send failed: sh exited with exit code 3; step next: it reads what is not there"), []runObject{send}, "step next: it reads what is not there (CallFailed)"},
		// A step that the caller may not read has no line.
		{both("step send failed: sh exited with exit code 3"), nil, "step send failed: sh exited with exit code 3 (CallFailed)"},
	} {
		if got := causeOf(tc.r, tc.below); got != tc.want {
			t.Errorf("the cause of %q = %q, want %q", tc.r.Status.Error.Message, got, tc.want)
		}
	}
}
