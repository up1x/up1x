package sdk

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"maps"
	"os"
	"slices"
	"time"

	"github.com/up1x/up1x/sdk/internal/rpc"
)

// SourceFunc runs the event source of o, an object of a kind the plugin
// serves as a source, with its effective spec and the status it was last
// given, until ctx is done: the kernel stopped or replaced the source, or
// the plugin is shutting down. It is called outside a Run; it emits with
// Server.EmitEvent and keeps its cursor with Server.SetStatus. When it
// returns before ctx is done, with an error or not, it is called again
// after a backoff of a second, doubled up to a minute.
type SourceFunc func(ctx context.Context, o Object) error

// liveSource is a source that runs.
type liveSource struct {
	object Object
	stop   context.CancelFunc
	done   chan struct{}
}

// How long a source that ended on its own waits before it runs again: it
// doubles from sourceRestart up to sourceRestartMax.
const (
	sourceRestart    = time.Second
	sourceRestartMax = time.Minute
)

// Source registers what runs the event sources of the objects of kind. The
// kind must be one of Info.Kinds, and the manifest of the Package must
// name it in roles.sources.
func (s *Server) Source(kind string, h SourceFunc) {
	s.checkKind(kind)
	s.sources[kind] = h
}

func (s *Server) sourceKinds() []string { return slices.Sorted(maps.Keys(s.sources)) }

// SetStatus writes the status of an object whose kind the plugin owns,
// outside any Run, as a source keeps its cursor. The status is the whole
// of what the plugin wants there; members left out are removed. It
// returns the resourceVersion after the write.
func (s *Server) SetStatus(ctx context.Context, ref ObjectRef, status map[string]any) (string, error) {
	conn, err := s.connection("SetStatus")
	if err != nil {
		return "", err
	}
	var res statusResult
	if err := conn.Call(ctx, methodObjectStatus, statusParams{Object: ref, Status: status}, &res); err != nil {
		return "", kernelError(err)
	}
	return res.ResourceVersion, nil
}

func refOf(o *Object) ObjectRef {
	return ObjectRef{APIVersion: o.APIVersion, Kind: o.Kind, Namespace: o.Namespace(), Name: o.Name()}
}

// startSource answers source/start: it stops the source of the object, if
// one runs, and runs the new one until it is stopped.
func (s *Server) startSource(params jsontext.Value) (any, error) {
	var p sourceStartParams
	if err := rpc.Unmarshal(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	h := s.sources[p.Object.Kind]
	if h == nil {
		return nil, &rpc.Error{
			Code:    CodeNotFound,
			Message: "no source for kind " + p.Object.Kind,
			Data:    &rpc.ErrorData{Reason: "NoHandler"},
		}
	}
	ref := refOf(&p.Object)
	ref.Namespace = ""
	ctx, stop := context.WithCancel(context.Background())
	// The callback may call the kernel, or this Server, whose lock is free now.
	var res sourceStartResult
	if hook, ok := s.hooks[p.Object.Kind]; ok && s.Kernel().HasWebhooks() {
		res.Webhook = hook.of(p.Object)
	}
	ls := &liveSource{object: p.Object, stop: stop, done: make(chan struct{})}
	// The new source takes the place of the old one at once, and runs
	// once the old one has ended, so that starts in parallel leave one.
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sourcesClosed {
		stop()
		return nil, &rpc.Error{Code: CodeNotFound, Message: "the plugin is shutting down", Data: &rpc.ErrorData{Reason: "ShuttingDown"}}
	}
	old := s.live[ref]
	s.live[ref] = ls
	s.runs.Go(func() {
		defer close(ls.done)
		defer stop()
		if old != nil {
			old.stop()
			<-old.done
		}
		keepRunning(ctx, h, p.Object, ref.Name)
	})
	return res, nil
}

// keepRunning runs h until ctx is done, again after a backoff whenever it
// ends on its own, so that a source the kernel started keeps running.
func keepRunning(ctx context.Context, h SourceFunc, o Object, name string) {
	wait := sourceRestart
	for {
		err := h(ctx, o)
		if ctx.Err() != nil {
			return
		}
		fmt.Fprintf(os.Stderr, "source %s/%s ended (%v); it runs again in %s\n", o.Kind, name, err, wait)
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		wait = min(2*wait, sourceRestartMax)
	}
}

// stopSource answers source/stop.
func (s *Server) stopSource(params jsontext.Value) (any, error) {
	var p sourceStopParams
	if err := rpc.Unmarshal(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	p.Object.Namespace = ""
	s.stopLive(p.Object)
	return empty{}, nil
}

// stopLive stops the source of ref, if one runs, and waits until it ended.
func (s *Server) stopLive(ref ObjectRef) {
	s.mu.Lock()
	ls := s.live[ref]
	delete(s.live, ref)
	s.mu.Unlock()
	if ls != nil {
		ls.stop()
		<-ls.done
	}
}

// stopSources stops every source and waits until all ended.
func (s *Server) stopSources() {
	s.mu.Lock()
	s.sourcesClosed = true
	for _, ls := range s.live {
		ls.stop()
	}
	s.live = map[ObjectRef]*liveSource{}
	s.mu.Unlock()
	s.runs.Wait()
}
