package cli

import (
	"context"
	"encoding/json/jsontext"
	"time"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/value"
)

// cmdExpand writes the objects that the files of the workspace declare, each
// in full, as the documents of one file. It never writes a file itself.
func cmdExpand(ctx context.Context, s *session, f *flags) error {
	if len(f.args) > 0 {
		return usage("expand takes no arguments; -f names another entry file")
	}
	var raw jsontext.Value
	if err := s.call(ctx, api.MethodExpand, api.ExpandParams{Entry: s.entry.Name}, &raw); err != nil {
		return err
	}
	if f.output != "" {
		return s.printRaw(raw, f.output)
	}
	var res struct {
		Objects []any `json:"objects"`
	}
	if err := value.Unmarshal(raw, &res); err != nil {
		return err
	}
	for i, o := range res.Objects {
		if i > 0 {
			say(s.env.Stdout, "---\n")
		}
		if err := s.printYAML(o); err != nil {
			return err
		}
	}
	return nil
}

// rendered writes what the kernel rendered of the object ref names, as YAML
// unless format says otherwise.
func (s *session) rendered(ctx context.Context, ref api.Ref, format string) error {
	var raw jsontext.Value
	if err := s.call(ctx, api.MethodGet, api.GetParams{Ref: ref, Subresource: api.SubRendered}, &raw); err != nil {
		return err
	}
	if format == "" {
		format = "yaml"
	}
	return s.printRaw(raw, format)
}

// watchLimit bounds a watch, which ends when the user stops it: a call
// without a deadline would get a short one.
const watchLimit = 10 * 365 * 24 * time.Hour

// watch writes each change of the objects of the kind k, or of the one called
// name, from now on until ctx ends.
func (s *session) watch(ctx context.Context, k *api.KindInfo, name, format string) error {
	// The changes follow the list, so none is missed once the head of the
	// table is written.
	var list api.List
	if err := s.call(ctx, api.MethodList, api.ListParams{APIVersion: k.APIVersion, Kind: k.Names.Kind, Limit: 1}, &list); err != nil {
		return err
	}
	if name != "" {
		// A name that is mistyped would wait for ever.
		if err := s.call(ctx, api.MethodGet, api.GetParams{APIVersion: k.APIVersion, Kind: k.Names.Kind, Name: name}, nil); err != nil {
			return err
		}
	}
	head := append([]string{"EVENT"}, headOf(k)...)
	widths := make([]int, len(head))
	widths[0] = len("MODIFIED")
	c, err := s.dial(ctx, jsonrpc.HandlerFunc(func(_ context.Context, method string, params jsontext.Value) (any, error) {
		var ev api.WatchEvent
		if method != api.MethodWatchEvent {
			return nil, jsonrpc.NewError(jsonrpc.CodeMethodNotFound, "", "method "+method+" not found")
		}
		if err := value.Unmarshal(params, &ev); err != nil {
			return nil, err
		}
		if name != "" && ev.Key.Name != name {
			return nil, nil
		}
		if format != "" {
			if format == "yaml" {
				say(s.env.Stdout, "---\n")
			}
			return nil, s.printRaw(params, format)
		}
		o := object.Object{Kind: ev.Key.Kind, Metadata: object.Meta{Name: ev.Key.Name}}
		if ev.Object != nil {
			o = *ev.Object
		}
		printAligned(s.env.Stdout, [][]string{append([]string{ev.Type}, rowOf(k, o)...)}, widths)
		return nil, nil
	}))
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if format == "" {
		printAligned(s.env.Stdout, [][]string{head}, widths)
	}
	wctx, cancel := context.WithTimeout(ctx, watchLimit)
	defer cancel()
	err = c.Call(wctx, api.MethodWatch, api.WatchParams{APIVersion: k.APIVersion, Kind: k.Names.Kind, ResourceVersion: list.ResourceVersion}, nil)
	if ctx.Err() != nil {
		// The user stopped it.
		return nil
	}
	return err
}
