// Package events is the plugin of the Package events: the kind Source,
// whose objects are sources of events from outside up1x. A Source of type
// cron emits on a schedule, one of type file when a file changes, one of type
// poll when what a URL answers changes, and one of type webhook when a request
// comes in at a server. The kind Trigger reads the
// events of a Source, or of the kernel, and runs actions for those that
// match.
//
// Each event gets an id that is the same for the same happening, so that
// a source that starts again after a restart, from the cursor it keeps in
// the status of its Source, adds no event twice.
package events

import (
	"context"
	"embed"
	"fmt"

	"github.com/up1x/up1x/sdk"
)

// Files are the files of the Package.
//
//go:embed up1x-package.yaml defs
var Files embed.FS

// kindSource is the kind the plugin serves.
const kindSource = "Source"

// Main serves the plugin as version on standard input and output until the
// kernel stops it, and returns the exit code of the program.
func Main(version string, _ []string) int { return newServer(version).Main() }

func newServer(version string) *sdk.Server {
	s := sdk.NewServer(sdk.Info{Name: "events", Version: version, Kinds: []string{kindSource, kindTrigger}})
	s.Validate(kindSource, func(_ context.Context, o sdk.Object, _ []sdk.ValidateRef) ([]sdk.Problem, error) {
		return check(o.Spec, s.Kernel().HasWebhooks()), nil
	})
	sources := &liveSources{}
	s.Source(kindSource, func(ctx context.Context, o sdk.Object) error {
		uid, _ := o.Metadata["uid"].(string)
		defer sources.start(o.Name(), uid)()
		return run(ctx, s, s.Kernel().HasWebhooks(), o)
	})
	s.Webhook(kindSource, hookOf, func(ctx context.Context, o sdk.Object, r sdk.WebhookRequest) error { return takeWebhook(ctx, s, o, r) })
	s.Validate(kindTrigger, func(_ context.Context, o sdk.Object, refs []sdk.ValidateRef) ([]sdk.Problem, error) {
		return validateTrigger(o, refs), nil
	})
	// A Trigger runs as a source does: from when its object is there until
	// it is gone, with the cursor it keeps in its status.
	s.Source(kindTrigger, func(ctx context.Context, o sdk.Object) error { return runTrigger(ctx, s, sources, o) })
	return s
}

// kernel is what a source asks of the kernel.
type kernel interface {
	EmitEvent(ctx context.Context, ev map[string]any) error
	SetStatus(ctx context.Context, ref sdk.ObjectRef, status map[string]any) (string, error)
}

// run runs the source of o until ctx is done.
func run(ctx context.Context, k kernel, webhooks bool, o sdk.Object) error {
	if problems := check(o.Spec, webhooks); len(problems) > 0 {
		return fmt.Errorf("%s: %s", problems[0].Field, problems[0].Message)
	}
	uid, _ := o.Metadata["uid"].(string)
	src := &source{k: k, ref: sdk.ObjectRef{APIVersion: o.APIVersion, Kind: o.Kind, Name: o.Name()}, uid: uid}
	src.of = cursorOf(o.Spec)
	// A cursor of where the spec no longer points would emit the difference
	// between two sources as a change: the source starts afresh instead.
	if o.Status["cursorOf"] == src.of {
		src.cursor, _ = o.Status["cursor"].(string)
	}
	if o.Spec["suspend"] == true {
		// The cursor stays where it is, so it goes on from there later.
		<-ctx.Done()
		return nil
	}
	switch o.Spec["type"] {
	case "cron":
		return runCron(ctx, src, o.Spec)
	case "file":
		return runFile(ctx, src, o.Spec)
	case "poll":
		return runPoll(ctx, src, o.Spec)
	case typeNameWebhook:
		// The kernel brings its requests to takeWebhook.
		<-ctx.Done()
		return nil
	}
	return fmt.Errorf("type %v has no source", o.Spec["type"])
}
