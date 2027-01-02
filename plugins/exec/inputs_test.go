package exec

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/sdk"
)

// takesArgs are spec.inputs with the input args for the arguments after --.
var takesArgs = map[string]any{"properties": map[string]any{
	"args": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "x-up1x-args": true},
}}

// hostile are arguments that a shell would run something for.
var hostile = []string{"a", "b c", "--x", "; touch ran", "$(touch ran)", "`touch ran`", "&& touch ran", "| touch ran"}

// lines returns args as printf '%s\n' prints them.
func lines(args ...string) string { return strings.Join(args, "\n") + "\n" }

func wantNoFile(t *testing.T, name string) {
	t.Helper()
	if _, err := os.Stat(name); err == nil {
		t.Errorf("%s is there: something ran that must not", name)
	}
}

func TestTheArgumentsOfARunComeAfterThoseOfTheCommand(t *testing.T) {
	t.Parallel()
	k := start(t)
	ws := t.TempDir()
	for name, tc := range map[string]struct {
		inputs map[string]any
		want   string
	}{
		"arguments":     {map[string]any{"args": hostile}, lines(append([]string{"own"}, hostile...)...)},
		"an empty list": {map[string]any{"args": []string{}}, "own\n"},
		"no list":       {nil, "own\n"},
	} {
		spec := map[string]any{"argv": []string{"printf", `%s\n`, "own"}, "inputs": takesArgs}
		if o := k.invoke("Command", "c", "run", spec, tc.inputs, ws); o.err != nil || o.logs["stdout"] != tc.want {
			t.Errorf("%s: %v, stdout %q, want %q", name, o.err, o.logs["stdout"], tc.want)
		}
	}
	wantNoFile(t, filepath.Join(ws, "ran"))
	// The variable of the input stays, and one that nothing marks is a variable alone.
	spec := map[string]any{"argv": []string{"sh", "-c", `echo "$# $UP1X_INPUT_ARGS"`, "sh"}, "inputs": takesArgs}
	if o := k.invoke("Command", "c", "run", spec, map[string]any{"args": []string{"a", "b"}}, ws); o.logs["stdout"] != "2 [\"a\",\"b\"]\n" {
		t.Errorf("stdout = %q (%v), want two arguments and the variable", o.logs["stdout"], o.err)
	}
	delete(spec, "inputs")
	if o := k.invoke("Command", "c", "run", spec, map[string]any{"args": []string{"a", "b"}}, ws); o.logs["stdout"] != "0 [\"a\",\"b\"]\n" {
		t.Errorf("stdout = %q (%v), want no argument without x-up1x-args", o.logs["stdout"], o.err)
	}
}

func TestTheArgumentsOfARunAreThoseOfItsScript(t *testing.T) {
	t.Parallel()
	k := start(t)
	args := []string{"a", "b c", "-x", "$(touch ran)", "it's", "line\nbreak"}
	const shell = "read x <<E\nin\nE\necho $x\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done\necho \"$#\""
	const python = "import sys\nfor a in sys.argv[1:]: print(a)\nprint(len(sys.argv) - 1)\n"
	for name, tc := range map[string]struct {
		interpreter []string
		script      string
		first       string
	}{
		"no interpreter":      {nil, shell, "in\n"},
		"bash":                {[]string{"bash"}, shell, "in\n"},
		"the path of a shell": {[]string{"/bin/sh"}, shell, "in\n"},
		"a shell with -s":     {[]string{"bash", "-e", "-s", "--"}, shell, "in\n"},
		"python3":             {[]string{"python3", "-"}, python, ""},
	} {
		if len(tc.interpreter) > 0 {
			if _, err := exec.LookPath(tc.interpreter[0]); err != nil {
				t.Logf("%s: %v", name, err)
				continue
			}
		}
		ws := t.TempDir()
		spec := map[string]any{"script": tc.script, "inputs": takesArgs}
		if tc.interpreter != nil {
			spec["interpreter"] = tc.interpreter
		}
		if o := k.invoke("Command", "c", "run", spec, map[string]any{"args": args}, ws); o.err != nil || o.logs["stdout"] != tc.first+lines(append(args, "6")...) {
			t.Errorf("%s: %v, logs %q, want the arguments %q", name, o.err, o.logs, args)
		}
		if o := k.invoke("Command", "c", "run", spec, nil, ws); o.err != nil || o.logs["stdout"] != tc.first+"0\n" {
			t.Errorf("%s without arguments: %v, logs %q", name, o.err, o.logs)
		}
		wantNoFile(t, filepath.Join(ws, "ran"))
	}
}

// The kernel takes arguments after -- for an input that is marked right in properties alone.
func TestOnlyAnInputMarkedInItsOwnSchemaIsTheArguments(t *testing.T) {
	t.Parallel()
	args := takesArgs["properties"].(map[string]any)["args"]
	ref := map[string]any{"$ref": "#/$defs/args"}
	for name, inputs := range map[string]map[string]any{
		"through $ref":         {"properties": map[string]any{"args": ref}, "$defs": map[string]any{"args": args}},
		"through allOf":        {"properties": map[string]any{"args": map[string]any{"allOf": []any{args}}}},
		"in an allOf of them":  {"allOf": []any{takesArgs}},
		"by a pattern":         {"properties": map[string]any{"args": map[string]any{}}, "patternProperties": map[string]any{"^a": args}},
		"through $ref and own": {"properties": map[string]any{"args": args, "more": ref}, "$defs": map[string]any{"args": args}},
	} {
		var want []string
		if name == "through $ref and own" {
			want = []string{"args"}
		}
		if got := argsInputs(map[string]any{"inputs": inputs}); !slices.Equal(got, want) {
			t.Errorf("%s: the inputs for the arguments = %q, want %q", name, got, want)
		}
	}
}

func TestACommandHasOneInputForItsArguments(t *testing.T) {
	t.Parallel()
	args := takesArgs["properties"].(map[string]any)["args"]
	spec := map[string]any{"argv": []any{"true"}, "inputs": map[string]any{"properties": map[string]any{"b": args, "a": args, "c": map[string]any{}}}}
	ps, err := commandValidate(t.Context(), sdk.Object{Spec: spec}, nil)
	if err != nil || len(ps) != 1 || ps[0].Field != "/spec/inputs" || !strings.Contains(ps[0].Message, "a, b") {
		t.Errorf("validate = %v, %v; want two inputs for the arguments refused", ps, err)
	}
	spec["inputs"] = takesArgs
	if ps, err := commandValidate(t.Context(), sdk.Object{Spec: spec}, nil); err != nil || len(ps) != 0 {
		t.Errorf("validate = %v, %v; want one input for the arguments accepted", ps, err)
	}
}

// kept is the Secret in which the kernel keeps a secret input of the Run of the tests.
const kept = "r1-input-in-0123456789"

func refTo(name string) map[string]any { return map[string]any{"secret": name, "key": "value"} }

func TestACommandGetsTheValueOfASecretInput(t *testing.T) {
	t.Parallel()
	secret := map[string]any{"type": "string", "x-up1x-sensitive": true}
	object := func(k string, v any) map[string]any { return map[string]any{k: v} }
	for name, tc := range map[string]struct {
		schema map[string]any // of the input in
		input  any
		want   string
	}{
		"at the top":                {secret, refTo("s"), "hunter2-value"},
		"in an object":              {object("properties", object("p", secret)), map[string]any{"p": refTo("s"), "q": "x"}, `{"p":"hunter2-value","q":"x"}`},
		"in a list":                 {object("items", secret), []any{refTo("s")}, `["hunter2-value"]`},
		"first in a list":           {map[string]any{"prefixItems": []any{secret}, "items": map[string]any{}}, []any{refTo("s"), refTo("other")}, `["hunter2-value",{"key":"value","secret":"other"}]`},
		"by a pattern":              {object("patternProperties", object("^p", secret)), map[string]any{"p1": refTo("s")}, `{"p1":"hunter2-value"}`},
		"as any member":             {object("additionalProperties", secret), map[string]any{"z": refTo("s")}, `{"z":"hunter2-value"}`},
		"through $ref":              {object("$ref", "#/$defs/a~1b"), refTo("s"), "hunter2-value"},
		"through allOf":             {object("allOf", []any{map[string]any{}, object("$ref", "#/$defs/a~1b")}), refTo("s"), "hunter2-value"},
		"in a schema of itself":     {object("$ref", "#/$defs/tree"), map[string]any{"next": map[string]any{"pin": refTo("s")}}, `{"next":{"pin":"hunter2-value"}}`},
		"kept by the kernel anyhow": {object("$ref", "#pin"), refTo(kept), "hunter2-own"},
		"none":                      {secret, "", ""},
		"what no schema marks":      {object("type", "object"), refTo("s"), `{"key":"value","secret":"s"}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			k := start(t)
			k.secrets = map[string]string{"s/value": "hunter2-value", kept + "/value": "hunter2-own"}
			spec := map[string]any{"argv": []string{"sh", "-c", `printf %s "$UP1X_INPUT_IN"`}, "secrets": map[string]any{"S": refTo("s")}, "inputs": map[string]any{
				"properties": object("in", tc.schema),
				"$defs": map[string]any{
					"a/b":  secret,
					"pin":  map[string]any{"$anchor": "pin", "x-up1x-sensitive": true},
					"tree": object("properties", map[string]any{"pin": secret, "next": object("$ref", "#/$defs/tree")}),
				},
			}}
			if o := k.invoke("Command", "c", "run", spec, map[string]any{"in": tc.input}, t.TempDir()); o.err != nil || o.logs["stdout"] != tc.want {
				t.Errorf("run = %v, stdout %q, want %q", o.err, o.logs["stdout"], tc.want)
			}
		})
	}
}

func TestASecretInputThatTheCommandMayNotReadRunsNothing(t *testing.T) {
	t.Parallel()
	k := start(t)
	k.secrets = map[string]string{kept + "/value": "hunter2"}
	ws := t.TempDir()
	secret := map[string]any{"type": "string", "x-up1x-sensitive": true}
	spec := map[string]any{"argv": []string{"touch", "ran"}, "inputs": map[string]any{"properties": map[string]any{
		"password": secret, "login": map[string]any{"properties": map[string]any{"pin": secret}},
	}}}
	for _, inputs := range []map[string]any{{"password": refTo("other")}, {"login": map[string]any{"pin": refTo("other")}}} {
		o := k.invoke("Command", "c", "run", spec, inputs, ws)
		if reason(o) != "SecretNotReferenced" {
			t.Errorf("run with %v = %v, want it refused as the kernel does", inputs, o.err)
		}
	}
	// A secret never goes to the arguments, though the Command may read it.
	for name, args := range map[string]map[string]any{
		"an argument":   {"type": "array", "items": secret, "x-up1x-args": true},
		"all arguments": {"type": "array", "items": map[string]any{"type": "string"}, "x-up1x-args": true, "x-up1x-sensitive": true},
	} {
		spec["inputs"] = map[string]any{"properties": map[string]any{"args": args}}
		var given any = refTo(kept)
		if name == "an argument" {
			given = []any{given}
		}
		o := k.invoke("Command", "c", "run", spec, map[string]any{"args": given}, ws)
		if message, _ := o.err["message"].(string); reason(o) != "InvalidInput" || !strings.Contains(message, "holds a secret") {
			t.Errorf("a secret as %s = %v, want it refused", name, o.err)
		}
	}
	wantNoFile(t, filepath.Join(ws, "ran"))
}

// secretAndArgs is a Command that prints its arguments and the variable of a secret input.
func secretAndArgs(more map[string]any) (spec, inputs map[string]any) {
	spec = map[string]any{"argv": []string{"sh", "-c", `printf '%s\000' "$@"; printf %s "$UP1X_INPUT_PASSWORD"`, "sh", "own"}, "inputs": map[string]any{"properties": map[string]any{
		"args": takesArgs["properties"].(map[string]any)["args"], "password": map[string]any{"type": "string", "x-up1x-sensitive": true},
	}}}
	maps.Copy(spec, more)
	return spec, map[string]any{"args": awkward, "password": refTo(kept)}
}

// printed is what secretAndArgs prints when the password is hunter2-value.
var printed = "own\x00" + strings.Join(awkward, "\x00") + "\x00hunter2-value"

func TestExecGetsSecretsAsVariables(t *testing.T) {
	k, dir := fakeSSH(t)
	keyed := maps.Clone(server)
	keyed["ssh"] = map[string]any{"address": "10.0.0.9", "identity": refTo("key")}
	k.secrets = map[string]string{"s/value": "hunter2-value", "key/value": "hunter2-key"}
	inputs := func(script string, secrets, env map[string]any) map[string]any {
		return map[string]any{"argv": []any{"sh", "-c", script}, "secrets": secrets, "env": env}
	}
	for name, tt := range map[string]struct {
		host   string
		spec   map[string]any
		invoke func(string, string, string, map[string]any, map[string]any, string) outcome
	}{"on this machine": {"local", nil, k.invoke}, "over ssh": {"server", server, k.invoke}, "over ssh, as root": {"server", server, k.invokeRoot}} {
		if o := tt.invoke("Host", tt.host, "exec", tt.spec, inputs(`printf %s "$TOKEN"`, map[string]any{"TOKEN": refTo("s")}, nil), t.TempDir()); o.err != nil || o.logs["stdout"] != "hunter2-value" {
			t.Errorf("%s: exec = %v, stdout %q, want the value", name, o.err, o.logs["stdout"])
		}
		if tt.host != "local" && strings.Contains(strings.Join(argsOf(t, dir), "\n"), "hunter2") {
			t.Errorf("%s: the arguments of ssh hold the value", name)
		}
	}
	for name, tt := range map[string]struct {
		host    string
		spec    map[string]any
		secrets map[string]any
		env     map[string]any
		reason  string
	}{
		"one that the kernel does not give": {"local", nil, map[string]any{"TOKEN": refTo("other")}, nil, "SecretNotReferenced"},
		"the key of the Host":               {"server", keyed, map[string]any{"TOKEN": refTo("key")}, nil, "SecretNotReferenced"},
		"a name that env has too":           {"local", nil, map[string]any{"TOKEN": refTo("s")}, map[string]any{"TOKEN": "x"}, "InvalidInput"},
		"a value itself":                    {"local", nil, map[string]any{"TOKEN": "x"}, nil, "InvalidInput"},
	} {
		ws := t.TempDir()
		if o := k.invoke("Host", tt.host, "exec", tt.spec, inputs("touch ran", tt.secrets, tt.env), ws); reason(o) != tt.reason {
			t.Errorf("%s = %v, want %s", name, o.err, tt.reason)
		}
		wantNoFile(t, filepath.Join(ws, "ran"))
	}
}

func TestRemoteCommandsGetTheirArgumentsAndSecretInputs(t *testing.T) {
	k, dir := fakeSSH(t)
	k.hosts, k.secrets = map[string]map[string]any{"server": server}, map[string]string{kept + "/value": "hunter2-value"}
	spec, inputs := secretAndArgs(map[string]any{"host": "host/server"})
	for name, invoke := range map[string]func(string, string, string, map[string]any, map[string]any, string) outcome{"user": k.invoke, "root": k.invokeRoot} {
		if o := invoke("Command", "c", "run", spec, inputs, t.TempDir()); o.err != nil || o.logs["stdout"] != printed {
			t.Errorf("%s: run = %v, stdout %q, want %q", name, o.err, o.logs["stdout"], printed)
		}
		if args := strings.Join(argsOf(t, dir), "\n"); strings.Contains(args, "hunter2") || strings.Contains(args, "it's") {
			t.Errorf("%s: the arguments of ssh hold a value: %q", name, args)
		}
	}
	script := map[string]any{"host": "host/server", "inputs": takesArgs, "script": `for a in "$@"; do printf '%s\000' "$a"; done`}
	if o := k.invoke("Command", "c", "run", script, map[string]any{"args": awkward}, t.TempDir()); o.err != nil || o.logs["stdout"] != strings.Join(awkward, "\x00")+"\x00" {
		t.Errorf("script = %v, stdout %q, want its arguments", o.err, o.logs["stdout"])
	}
}
