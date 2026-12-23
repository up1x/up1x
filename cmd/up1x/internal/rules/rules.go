// Package rules holds what up1x check looks for in objects of the kinds that
// the official Packages bring. The kernel knows none of these kinds, so the
// up1x program hands it these rules. spec/check.md lists what they find.
package rules

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/up1x/up1x/kernel/check"
	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/value"
)

// Codes of the findings.
const (
	SecretInLog            = "SecretInLog"
	EventInArguments       = "EventInArguments"
	InvalidVolume          = "InvalidVolume"
	ServicesWithoutNetwork = "ServicesWithoutNetwork"
	ProcessBackend         = "ProcessBackend"
	KernelInSystemService  = "KernelInSystemService"
	UnverifiedWebhook      = "UnverifiedWebhook"
	SourceReadsServer      = "SourceReadsServer"
)

// serviceKind is the kind that the rules of a Service and of a Composition
// of Services look for.
const serviceKind = "runtime.up1x.dev/Service"

// sourceKind is the kind of the event sources, whose types file and poll read
// files and URLs without a Run.
const sourceKind = "events.up1x.dev/Source"

// Official returns the rules for the kinds of the official Packages.
func Official() []check.Rule {
	return []check.Rule{of("exec.up1x.dev/Command", command), of(serviceKind, service), of("events.up1x.dev/Trigger", trigger), of(sourceKind, source), of(kinds.Group+"/"+kinds.Role, role), networks}
}

// of returns rule for the objects of the kind named kind alone.
func of(kind string, rule check.Rule) check.Rule {
	return func(t *check.Target) []check.Finding {
		if t.Kind.Name() != kind {
			return nil
		}
		return rule(t)
	}
}

func finding(t *check.Target, level check.Level, code, ptr, msg, suggestion string) check.Finding {
	return check.Finding{Level: level, Code: code, Message: msg, Suggestion: suggestion, Object: t.Name()}.At(t.Position(ptr))
}

var (
	// secretPaths match the folders and files where secrets commonly are.
	secretPaths = regexp.MustCompile(`(?:^|[^\w.-])(\.(?:ssh|aws|env(?:\.[\w-]+)*))(?:$|[^\w.-])`)
	// kernelCommand matches up1x kernel with any flags of up1x before it.
	kernelCommand = regexp.MustCompile(`(?:^|[\s/;&"'])up1x(?:\s+-\S+(?:\s+[^-\s]\S*)?)*\s+kernel(?:$|[\s;&"'])`)
)

// command finds a Command that names where secrets commonly are and whose
// output is stored.
func command(t *check.Target) []check.Finding {
	if t.Spec["logs"] == "ephemeral" {
		return nil
	}
	var out []check.Finding
	for _, field := range []string{"argv", "script", "env", "workdir"} {
		check.EachString(t.Spec[field], "/spec/"+field, func(ptr, s string) {
			if m := secretPaths.FindStringSubmatch(s); m != nil && len(out) == 0 {
				out = append(out, finding(t, check.LevelWarning, SecretInLog, ptr,
					fmt.Sprintf("%s names %s, which holds secrets, and its output is stored with each Run", t.Name(), m[1]), "set logs: ephemeral"))
			}
		})
	}
	return out
}

// service finds what a Service should not be.
func service(t *check.Target) []check.Finding {
	var out []check.Finding
	if t.Spec["backend"] == "process" {
		out = append(out, finding(t, check.LevelWarning, ProcessBackend, "/spec/backend",
			t.Name()+" has backend: process, which is for development: it stops when the kernel does",
			"use backend: launchd or systemd, or keep the kernel running with up1x kernel install-service"))
	}
	var argv []string
	for _, field := range []string{"entrypoint", "command"} {
		check.EachString(t.Spec[field], "", func(_, s string) { argv = append(argv, s) })
	}
	if t.Spec["scope"] == "system" && kernelCommand.MatchString(strings.Join(argv, " ")) {
		out = append(out, finding(t, check.LevelError, KernelInSystemService, "/spec/scope",
			t.Name()+" runs up1x kernel as a service of the machine; the kernel never runs as root",
			"install it as a service of the user with up1x kernel install-service"))
	}
	volumes, _ := t.Spec["volumes"].([]any)
	for i, v := range volumes {
		m, ok := v.(map[string]any)
		if !ok || expr.ContainsUnknown(v) {
			// A template gives it, from outputs that are not there yet.
			continue
		}
		if m["volume"] == nil && m["bind"] == nil {
			out = append(out, finding(t, check.LevelError, InvalidVolume, "/spec/volumes/"+strconv.Itoa(i),
				fmt.Sprintf("volume %d of %s names neither a Volume nor a folder of the workspace; there are no anonymous volumes", i+1, t.Name()),
				"write volume: volume/<name> with a Volume, or bind: <folder>"))
		}
	}
	return out
}

// trigger finds the Runs of a Trigger that take the arguments of a command
// from an event.
func trigger(t *check.Target) []check.Finding {
	var out []check.Finding
	runs, _ := t.Spec["run"].([]any)
	for i, r := range runs {
		m, _ := r.(map[string]any)
		target, _ := m["target"].(string)
		action, _ := m["action"].(string)
		with, _ := m["with"].(map[string]any)
		kind, _, _ := strings.Cut(target, "/")
		k, err := t.Catalog.Lookup(kind)
		if err != nil {
			// The Trigger finds no such object either.
			continue
		}
		input := k.ArgsInput(action)
		if input == "" {
			continue
		}
		check.EachString(with[input], fmt.Sprintf("/spec/run/%d/with/%s", i, input), func(ptr, s string) {
			if expr.TemplateUses(s, "event") {
				out = append(out, finding(t, check.LevelWarning, EventInArguments, ptr,
					fmt.Sprintf("%s puts a value of an event in the arguments of %s of %s; whoever sends the event chooses it", t.Name(), action, target),
					"run a Command with the value as an input, which it reads from its environment"))
			}
		})
	}
	return out
}

// source finds a Source that anyone on the network may send events to.
func source(t *check.Target) []check.Finding {
	if t.Spec["type"] != "webhook" || t.Spec["insecure"] != true {
		return nil
	}
	return []check.Finding{finding(t, check.LevelWarning, UnverifiedWebhook, "/spec/insecure",
		t.Name()+" takes any request: whoever reaches the server chooses its events, and so what its Triggers run",
		"write verify, with a Secret that the sender signs with")}
}

// role finds a Role that lets whoever has it read any file and URL that the
// server can, through a Source.
func role(t *check.Target) []check.Finding {
	var spec kinds.RoleSpec
	if err := value.UnmarshalValue(t.Spec, &spec); err != nil {
		return nil
	}
	var out []check.Finding
	for i, r := range spec.Rules {
		if r.When == "" && slices.Contains(r.Kinds, sourceKind) && slices.Contains(r.Verbs, kinds.VerbApply) {
			out = append(out, finding(t, check.LevelWarning, SourceReadsServer, fmt.Sprintf("/spec/rules/%d", i),
				t.Name()+" grants apply on any Source: one of type file or poll reads the files and URLs that the server can reach",
				"limit it with when: \"object.spec.type == 'webhook'\""))
		}
	}
	return out
}

// networks finds the Services of a Composition that read the outputs of
// another one but share no Network with it.
func networks(t *check.Target) []check.Finding {
	comp := t.Kind.Composition()
	if comp == nil || t.Result == nil {
		return nil
	}
	var out []check.Finding
	for _, from := range comp.Children {
		for _, to := range from.After {
			if apart(t.Result.ChildByID(from.ID), t.Result.ChildByID(to)) {
				out = append(out, finding(t, check.LevelWarning, ServicesWithoutNetwork, "",
					fmt.Sprintf("the Service %s of %s reads the outputs of the Service %s but shares no Network with it, so it cannot reach it by name", from.ID, t.Name(), to),
					"add a Network to the Composition and list it in networks of both"))
			}
		}
	}
	return out
}

// apart reports whether a and b are Services in Docker without a Network in
// common.
func apart(a, b *render.Child) bool {
	var names [2][]string
	for i, ch := range []*render.Child{a, b} {
		if ch == nil || ch.Result == nil || ch.Result.Kind.Name() != serviceKind || ch.Result.Spec["backend"] != "docker" {
			return false
		}
		list, _ := ch.Result.Spec["networks"].([]any)
		for _, n := range list {
			s, ok := n.(string)
			if !ok {
				// A Network whose name is not known yet may be the same.
				return false
			}
			names[i] = append(names[i], s[strings.LastIndex(s, "/")+1:])
		}
	}
	return !slices.ContainsFunc(names[0], func(n string) bool { return slices.Contains(names[1], n) })
}
