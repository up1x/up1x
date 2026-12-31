// Package celtext gives a CEL environment the functions on text that every
// expression of up1x may use, those of the kernel and those that a plugin
// evaluates, such as split, trim and format.
//
// cel-go counts what a call costs once it has its result, which is too late
// for a function whose result may be as long as the product of its
// arguments: a text of a megabyte that replaces each of its own characters
// takes a terabyte first. Those calls are measured before they are made.
package celtext

import (
	"strings"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/cost"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"
	"cel.dev/cel-go/ext"
	"cel.dev/cel-go/interpreter"
)

// stringsVersion is the first version of the functions of ext.Strings that
// have a cost. It has the same functions as version 4.
const stringsVersion = 5

// Functions gives an environment the functions on text. A call that visits
// or builds more than limit characters ends the evaluation, as cel.CostLimit
// does with the same limit.
func Functions(limit int) cel.EnvOption {
	return cel.Lib(library{limit: limit})
}

type library struct{ limit int }

// CompileOptions implements cel.Library.
func (l library) CompileOptions() []cel.EnvOption {
	return []cel.EnvOption{ext.Strings(ext.StringsVersion(stringsVersion)), l.bound}
}

// ProgramOptions implements cel.Library. They give a cost to the functions
// that ext.Strings gives none.
func (library) ProgramOptions() []cel.ProgramOption {
	built := func(_ []ref.Val, result ref.Val) *uint64 {
		s, _ := result.(types.String)
		return new(uint64(len(s)) + 1)
	}
	return []cel.ProgramOption{cel.CostTrackerOptions(cost.OverloadTracker("string_format", built), cost.OverloadTracker("strings_quote", built))}
}

// bound makes each function whose work is more than linear measure its call
// first.
func (l library) bound(e *cel.Env) (*cel.Env, error) {
	for _, name := range []string{"replace", "join", "format", "indexOf", "lastIndexOf"} {
		f := e.Functions()[name]
		bindings, err := f.Bindings()
		if err != nil {
			return nil, err
		}
		calls := map[string]func(args ...ref.Val) ref.Val{}
		for _, b := range bindings {
			switch {
			case b.Unary != nil:
				calls[b.Operator] = func(args ...ref.Val) ref.Val { return b.Unary(args[0]) }
			case b.Binary != nil:
				calls[b.Operator] = func(args ...ref.Val) ref.Val { return b.Binary(args[0], args[1]) }
			default:
				calls[b.Operator] = b.Function
			}
		}
		var overloads []cel.FunctionOpt
		for _, o := range f.OverloadDecls() {
			overloads = append(overloads, cel.MemberOverload(o.ID(), o.ArgTypes(), o.ResultType(), l.measured(o.ID(), len(o.ArgTypes()), calls[o.ID()])))
		}
		if e, err = cel.Function(name, overloads...)(e); err != nil {
			return nil, err
		}
	}
	return e, nil
}

// measured is the binding of the overload id, with n arguments, that ends
// the evaluation in place of a call whose work goes over the limit.
func (l library) measured(id string, n int, call func(args ...ref.Val) ref.Val) cel.OverloadOpt {
	f := func(args ...ref.Val) ref.Val {
		if work(id, args, l.limit) > l.limit {
			// An error would be lost in an || whose other side is true.
			panic(interpreter.EvalCancelledError{Cause: interpreter.CostLimitExceeded, Message: "operation cancelled: actual cost limit exceeded"})
		}
		return call(args...)
	}
	switch n {
	case 1:
		return cel.UnaryBinding(func(a ref.Val) ref.Val { return f(a) })
	case 2:
		return cel.BinaryBinding(func(a, b ref.Val) ref.Val { return f(a, b) })
	default:
		return cel.FunctionBinding(f)
	}
}

// work returns how many characters the call of the overload id with args
// builds, or a tenth of those it compares, as cel-go counts them. It stops
// counting once over limit.
func work(id string, args []ref.Val, limit int) int {
	text := func(i int) string {
		s, _ := args[i].(types.String)
		return string(s)
	}
	switch id {
	case "string_replace_string_string", "string_replace_string_string_int":
		n := strings.Count(text(0), text(1))
		if len(args) == 4 {
			if most, _ := args[3].(types.Int); most >= 0 {
				n = min(n, int(most))
			}
		}
		return len(text(0)) + n*len(text(2))
	case "list_join":
		return size(args[0], 0, limit)
	case "list_join_string":
		return size(args[0], len(text(1)), limit)
	case "string_format":
		return len(text(0)) + size(args[1], 0, limit)
	default:
		return len(text(0)) * len(text(1)) / 10
	}
}

// size returns how long the text of v is, about, with sep characters more
// for each value inside it. It stops counting once over limit, as a list may
// hold the same one many times, and that another.
func size(v ref.Val, sep, limit int) int {
	total := 1
	add := func(v ref.Val) bool {
		total += sep + size(v, 0, limit-total)
		return total <= limit
	}
	switch x := v.(type) {
	case types.String:
		return len(x)
	case types.Bytes:
		return len(x)
	case traits.Mapper:
		for it := x.Iterator(); it.HasNext() == types.True; {
			k := it.Next()
			if !add(k) || !add(x.Get(k)) {
				break
			}
		}
	case traits.Lister:
		for it := x.Iterator(); it.HasNext() == types.True; {
			if !add(it.Next()) {
				break
			}
		}
	}
	return total
}
