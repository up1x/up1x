package celtext_test

import (
	"errors"
	"strings"
	"testing"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/interpreter"

	"github.com/up1x/up1x/internal/celtext"
)

const limit = 1_000_000

// eval evaluates src, with text as the variable text and a list of n of it as list.
func eval(t *testing.T, src, text string, n int) (any, error) {
	t.Helper()
	env, err := cel.NewEnv(cel.Variable("text", cel.StringType), cel.Variable("list", cel.ListType(cel.StringType)), celtext.Functions(limit))
	if err != nil {
		t.Fatal(err)
	}
	ast, iss := env.Compile(src)
	if iss.Err() != nil {
		t.Fatalf("%s: %v", src, iss.Err())
	}
	prg, err := env.Program(ast, cel.CostLimit(limit))
	if err != nil {
		t.Fatal(err)
	}
	list := make([]string, n)
	for i := range list {
		list[i] = text
	}
	out, _, err := prg.Eval(map[string]any{"text": text, "list": list})
	if err != nil {
		return nil, err
	}
	return out.Value(), nil
}

func TestMeasuredFunctionsGiveWhatTheyGaveBefore(t *testing.T) {
	t.Parallel()
	for src, want := range map[string]any{
		`text.replace('a', 'bc')`:                          "bcxbcx",
		`text.replace('a', 'b', 1)`:                        "bxax",
		`text.replace('a', 'b', -1)`:                       "bxbx",
		`text.replace('', '.')`:                            ".a.x.a.x.",
		`list.join()`:                                      "axaxaxax",
		`list.join(', ')`:                                  "axax, axax",
		`text.indexOf('x')`:                                int64(1),
		`text.indexOf('x', 2)`:                             int64(3),
		`text.lastIndexOf('a')`:                            int64(2),
		`text.lastIndexOf('a', 1)`:                         int64(0),
		`'%s has %d: %s'.format([text, size(text), list])`: "axax has 4: [axax, axax]",
	} {
		if got, err := eval(t, src, "axax", 2); err != nil || got != want {
			t.Errorf("%s = %v, %v, want %v", src, got, err, want)
		}
	}
}

func TestACallThatWouldBuildTooMuchTextIsNotMade(t *testing.T) {
	t.Parallel()
	// Each would take tens of gigabytes, or minutes, if it were made.
	for _, src := range []string{
		`text.replace('a', text)`,
		`text.replace('a', text, 100000)`,
		`list.join(text)`,
		`list.join()`,
		`'%s'.format([list])`,
		`'%s'.format([list.map(a, list)])`,
		`'%s'.format([{'a': list}])`,
		`text.indexOf(text + 'b')`,
		`text.lastIndexOf('b' + text)`,
		`text.replace('a', text) == '' || true`,
	} {
		_, err := eval(t, src, strings.Repeat("a", 200_000), 200_000)
		cancelled, ok := errors.AsType[interpreter.EvalCancelledError](err)
		if !ok || cancelled.Cause != interpreter.CostLimitExceeded {
			t.Errorf("%s: %v, want the cost limit", src, err)
		}
	}
}

func TestTheTextOfManyCallsCounts(t *testing.T) {
	t.Parallel()
	// Each call alone stays far below the limit.
	for _, src := range []string{
		`list.map(a, text.replace('b', 'c')).size()`,
		`list.map(a, '%s'.format([text])).size()`,
		`list.map(a, strings.quote(text)).size()`,
		`list.map(a, text.split('')).size()`,
		`list.map(a, text.upperAscii()).size()`,
	} {
		_, err := eval(t, src, strings.Repeat("a", 1000), 100_000)
		cancelled, ok := errors.AsType[interpreter.EvalCancelledError](err)
		if !ok || cancelled.Cause != interpreter.CostLimitExceeded {
			t.Errorf("%s: %v, want the cost limit", src, err)
		}
	}
}
